package main

import (
	"context"
	"crypto/sha256"
	"crypto/rand"
	"encoding/base64"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"regexp"
	"runtime"
	"runtime/metrics"
	"sort"
	"io"
	"io/fs"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dank/rlapi"
)

//go:embed web/index.html web/style.css web/app.js
var dashboardFiles embed.FS

var rankPlayerID = os.Getenv("RL_PLAYER_ID")

func trackerURL() string {
	return "https://rocketleague.tracker.network/rocket-league/profile/steam/" + steamProfileID + "/overview"
}

var shortRankNames = []string{
	"U",
	"B I", "B II", "B III",
	"S I", "S II", "S III",
	"G I", "G II", "G III",
	"P I", "P II", "P III",
	"D I", "D II", "D III",
	"C I", "C II", "C III",
	"GC I", "GC II", "GC III",
	"SSL",
}

var divisionNames = []string{"I", "II", "III", "IV"}

// Season lookup is isolated from the authenticated game connection. It runs
// only during the existing peak synchronization, never on the rank request path.
const officialSeasonURL = "https://www.rocketleague.com/"
const officialPatchURL = "https://www.rocketleague.com/news/tag/patch-notes"

var seasonLookup struct {
	mu sync.Mutex
	number int
	checkedAt time.Time
	confirmedAt time.Time
}
var seasonHTTP = &http.Client{Timeout: 8 * time.Second}
var seasonHeading = regexp.MustCompile(`(?is)<h[23]\b[^>]*>(.*?)</h[23]>`)
var seasonTag = regexp.MustCompile(`(?s)<[^>]*>`)
var seasonTitle = regexp.MustCompile(`(?i)^Season\s+([0-9]{1,3})$`)
var seasonArticleLink = regexp.MustCompile(`(?i)href\s*=\s*["']((?:https://www\.rocketleague\.com)?/news/[a-z0-9-]+/?)["']`)
var seasonLaunch = regexp.MustCompile(`(?i)Season\s+([0-9]{1,3})\s+(?:launches|starts|begins|kicks off)\s+(?:on\s+)?([A-Za-z]+\s+[0-9]{1,2},\s+[0-9]{4})`)

func officialSeasonPage(endpoint string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil { return "", err }
	req.Header.Set("Accept", "text/html")
	resp, err := seasonHTTP.Do(req)
	if err != nil { return "", err }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { return "", fmt.Errorf("season source HTTP %d", resp.StatusCode) }
	if resp.Request.URL.Hostname() != "www.rocketleague.com" && resp.Request.URL.Hostname() != "rocketleague.com" {
		return "", fmt.Errorf("unexpected season source")
	}
	const maxPage = 8 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPage+1))
	if err != nil { return "", err }
	if len(body) > maxPage { return "", fmt.Errorf("season source too large") }
	return string(body), nil
}

func seasonText(raw string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(html.UnescapeString(seasonTag.ReplaceAllString(raw, " ")), "\u200b", "")), " ")
}

func homepageSeason(raw string) int {
	found := 0
	for _, heading := range seasonHeading.FindAllStringSubmatch(raw, -1) {
		match := seasonTitle.FindStringSubmatch(seasonText(heading[1]))
		if match == nil { continue }
		n, err := strconv.Atoi(match[1])
		if err != nil || n < 1 { continue }
		if found != 0 && found != n { return 0 }
		found = n
	}
	return found
}

// A date-only announcement cannot establish the exact start hour. Conservatively
// wait until that calendar date has ended in Pacific time (UTC-8 upper bound).
func confirmedSeasonLaunch(raw string, number int, now time.Time) bool {
	for _, match := range seasonLaunch.FindAllStringSubmatch(seasonText(raw), -1) {
		n, _ := strconv.Atoi(match[1])
		if n != number { continue }
		date, err := time.Parse("January 2, 2006", match[2])
		if err != nil { date, err = time.Parse("Jan 2, 2006", match[2]) }
		if err == nil && !now.Before(date.Add(32*time.Hour)) { return true }
	}
	return false
}

func detectOfficialSeason(now time.Time) (int, error) {
	home, err := officialSeasonPage(officialSeasonURL)
	if err != nil { return 0, err }
	number := homepageSeason(home)
	// Season 24's launch is already verified; reject older cached homepages.
	if number < 24 { return 0, fmt.Errorf("active season heading missing or outdated") }
	if number == 24 { return number, nil }

	// A homepage can advertise the next season early. Require matching official
	// launch-date text before accepting any new season.
	index, err := officialSeasonPage(officialPatchURL)
	if err != nil { return 0, err }
	seen := make(map[string]bool)
	checked := 0
	for _, match := range seasonArticleLink.FindAllStringSubmatch(index, -1) {
		link := match[1]
		if strings.HasPrefix(link, "/") { link = "https://www.rocketleague.com"+link }
		if seen[link] || !strings.Contains(link, "patch-notes") { continue }
		seen[link] = true
		checked++
		article, err := officialSeasonPage(link)
		if err == nil && confirmedSeasonLaunch(article, number, now) { return number, nil }
		if checked >= 5 { break }
	}
	return 0, fmt.Errorf("official launch date not yet confirmed for season %d", number)
}

func currentSeason(now time.Time) string {
	if override := strings.TrimSpace(os.Getenv("RL_SEASON")); override != "" {
		if strings.HasPrefix(strings.ToLower(override), "season ") { return override }
		return "Season " + override
	}
	seasonLookup.mu.Lock()
	defer seasonLookup.mu.Unlock()
	if seasonLookup.checkedAt.IsZero() || time.Since(seasonLookup.checkedAt) >= 6*time.Hour {
		seasonLookup.checkedAt = time.Now()
		number, err := detectOfficialSeason(now)
		if err == nil && number >= seasonLookup.number {
			seasonLookup.number = number
			seasonLookup.confirmedAt = now
		} else {
			log.Printf("Official season verification unavailable: %v", err)
			seasonLookup.confirmedAt = time.Time{}
		}
	}
	if seasonLookup.number > 0 && !seasonLookup.confirmedAt.IsZero() && !now.Before(seasonLookup.confirmedAt) {
		return fmt.Sprintf("Season %d", seasonLookup.number)
	}
	// Do not permanently stamp an unverified season on a new peak.
	return "Season unknown"
}

type App struct {
	stats statsCache
	mu           sync.Mutex
	egs          *rlapi.EGS
	rpc          *rlapi.PsyNetRPC
	device       *rlapi.DeviceAuthResponse
	refreshToken string
	accessToken  string
	accountID    string
	expiresAt    time.Time
	authState    string
	authError    string
	persistPending bool
	persistRetry time.Time
	authRetry time.Time
	authFailures int
	manualRequired bool
	deviceDeadline time.Time
	bridgeStatus string
	epicStatus string
	psyStatus string
}

// A snapshot is immutable once published. Both public endpoints share it.
type statsSnapshot struct {
	skills []rlapi.Skill
	rewards rlapi.RewardLevels
	response map[string]json.RawMessage
	fetchedAt time.Time
}

type statsCache struct {
	mu sync.Mutex
	snapshot *statsSnapshot
	inFlight chan struct{}
	retryAt time.Time
	lastErr error
	peaks []HistoricalPeak
	peakChecked *statsSnapshot
	peakBusy bool
	peakRetryAt time.Time
	peakStatus string
}

func statsTTL() time.Duration {
	raw := strings.TrimSpace(os.Getenv("STATS_CACHE_TTL"))
	if raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 && n <= 300 {
			return time.Duration(n)*time.Second
		}
		if d, err := time.ParseDuration(raw); err == nil && d >= time.Second && d <= 5*time.Minute {
			return d
		}
	}
	return 15*time.Second
}

func (a *App) fetchStatsSnapshot() (*statsSnapshot, error) {
	if _, _, err := rlapi.ParsePlayerID(rankPlayerID); rankPlayerID == "" || err != nil {
		return nil, fmt.Errorf("player ID missing or invalid")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.ensureAuthLocked(); err != nil { return nil, err }
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	started:=time.Now()
	result, err := a.rpc.GetPlayerSkill(ctx, rlapi.PlayerID(rankPlayerID))
	dependencyResult("PsyNet player skill",started,err)
	if err != nil { return nil, err }
	raw, err := json.Marshal(result)
	if err != nil { return nil, err }
	var response map[string]json.RawMessage
	if err := json.Unmarshal(raw, &response); err != nil { return nil, err }
	return &statsSnapshot{skills: result.Skills, rewards: result.RewardLevels, response: response, fetchedAt: time.Now().UTC()}, nil
}

func (a *App) sharedStats(ctx context.Context) (*statsSnapshot, bool, error) {
	c := &a.stats
	for {
		c.mu.Lock()
		now := time.Now()
		if c.snapshot != nil && now.Sub(c.snapshot.fetchedAt) < statsTTL() {
			snapshot := c.snapshot
			c.mu.Unlock()
			return snapshot, false, nil
		}
		if now.Before(c.retryAt) {
			snapshot, err := c.snapshot, c.lastErr
			c.mu.Unlock()
			if snapshot != nil { return snapshot, true, nil }
			return nil, false, err
		}
		wait := c.inFlight
		if wait == nil {
			wait = make(chan struct{})
			c.inFlight = wait
			go func(done chan struct{}) {
				snapshot, err := a.fetchStatsSnapshot()
				c.mu.Lock()
				if err == nil {
					c.snapshot = snapshot
					c.retryAt = time.Time{}
				} else {
					log.Printf("Statistics refresh failed: %v", err)
					c.retryAt = time.Now().Add(15*time.Second)
				}
				c.lastErr = err
				c.inFlight = nil
				close(done)
				c.mu.Unlock()
			}(wait)
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done(): return nil, false, ctx.Err()
		case <-wait:
		}
	}
}

// Publish existing D1 records before doing season discovery or saving new peaks.
// A failed read/write remains retryable even for the same cached snapshot.
func (a *App) cachedPeaks(snapshot *statsSnapshot) ([]HistoricalPeak, string) {
	c := &a.stats
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peakChecked != snapshot && !c.peakBusy && c.snapshot == snapshot && !time.Now().Before(c.peakRetryAt) {
		c.peakBusy = true
		c.peakStatus = "syncing"
		go func() {
			peaks, err := loadHistoricalPeaks(rankPlayerID)
			if err == nil {
				c.mu.Lock()
				c.peaks = peaks
				c.mu.Unlock()
			} else {
				log.Printf("Could not load historical peaks: %v", err)
			}
			// Season lookup must never delay publication of already saved records.
			saved, saveErr := saveHistoricalPeaks(rankPlayerID, snapshot.skills, snapshot.fetchedAt)
			if saveErr != nil {
				log.Printf("Could not save historical peaks: %v", saveErr)
			}
			if saved {
				updated, readErr := loadHistoricalPeaks(rankPlayerID)
				if readErr == nil {
					peaks, err = updated, nil
				} else {
					err = readErr
					log.Printf("Could not reload historical peaks: %v", readErr)
				}
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			if err == nil { c.peaks = peaks }
			if err == nil && saveErr == nil {
				c.peakChecked = snapshot
				c.peakRetryAt = time.Time{}
				c.peakStatus = "ready"
			} else {
				c.peakRetryAt = time.Now().Add(15*time.Second)
				c.peakStatus = "unavailable"
			}
			c.peakBusy = false
		}()
	}
	if c.peaks == nil {
		status := c.peakStatus
		if status == "" { status = "syncing" }
		return []HistoricalPeak{}, status
	}
	return c.peaks, c.peakStatus
}

type HistoricalPeak struct {
	PlayerID        string  `json:"player_id"`
	PlaylistID      int     `json:"playlist_id"`
	PeakMMR         float64 `json:"peak_mmr"`
	Tier            int     `json:"tier"`
	Division        int     `json:"division"`
	Season          string  `json:"season"`
	FirstRecordedAt string  `json:"first_recorded_at"`
}

var bridgeClient = &http.Client{Timeout: 20 * time.Second}

func bridge(method, token string) (output []byte, resultErr error) {
 start:=time.Now();defer func(){dependencyResult("Cloudflare auth bridge",start,resultErr)}()
	endpoint := os.Getenv("AUTH_BRIDGE_URL")
	secret := os.Getenv("AUTH_BRIDGE_SECRET")

	if endpoint == "" || secret == "" {
		return nil, fmt.Errorf("authentication bridge is not configured")
	}

	var body io.Reader
	if method == http.MethodPost {
		data, err := json.Marshal(map[string]string{"refresh_token": token})
		if err != nil {
			return nil, err
		}
		body = strings.NewReader(string(data))
	}

	req, err := http.NewRequest(method, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := bridgeClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("bridge returned HTTP %d", resp.StatusCode)
	}
	return data, nil
}

func saveToken(token string) error {
	_, err := bridge(http.MethodPost, token)
	return err
}

// peakBridge calls the authenticated /internal/peaks endpoint on the same
// Cloudflare Worker used by the authentication bridge.
func peakBridge(method, playerID string, payload interface{}) (output []byte, resultErr error) {
 start:=time.Now();defer func(){dependencyResult("Cloudflare peak bridge",start,resultErr)}()
	baseURL := strings.TrimRight(os.Getenv("AUTH_BRIDGE_URL"), "/")
	secret := os.Getenv("AUTH_BRIDGE_SECRET")
	if baseURL == "" || secret == "" {
		return nil, fmt.Errorf("peak bridge is not configured")
	}

	baseURL = strings.TrimSuffix(baseURL, "/internal/auth")
	endpoint := baseURL + "/internal/peaks"

	var body io.Reader
	if method == http.MethodGet {
		endpoint += "?player_id=" + url.QueryEscape(playerID)
	}
	if method == http.MethodPost {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = strings.NewReader(string(data))
	}

	req, err := http.NewRequest(method, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := bridgeClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("peak bridge returned HTTP %d: %s", resp.StatusCode, string(data))
	}
	return data, nil
}

// Send all three main playlists in one Worker request, then retrieve their
// stored peaks. D1 only replaces a record when the new MMR is higher.
func saveHistoricalPeaks(playerID string, skills []rlapi.Skill, observedAt time.Time) (bool, error) {
	season := currentSeason(observedAt)
	records := make([]map[string]interface{}, 0, 3)

	for _, skill := range skills {
		if skill.Playlist != 10 && skill.Playlist != 11 && skill.Playlist != 13 {
			continue
		}
		if skill.Tier <= 0 {
			continue
		}

		mmr := skill.MMR*20 + 100
		if math.IsNaN(mmr) || math.IsInf(mmr, 0) || mmr < 0 || mmr > 5000 {
			continue
		}

		records = append(records, map[string]interface{}{
			"playlist_id": skill.Playlist,
			"mmr":         mmr,
			"tier":        skill.Tier,
			"division":    skill.Division,
			"season":      season,
		})
	}

	if len(records) == 0 { return false, nil }
	payload := map[string]interface{}{
		"player_id": playerID,
		"records": records,
	}
	_, err := peakBridge(http.MethodPost, playerID, payload)
	return err == nil, err
}

func loadHistoricalPeaks(playerID string) ([]HistoricalPeak, error) {
	data, err := peakBridge(http.MethodGet, playerID, nil)
	if err != nil { return nil, err }
	var response struct {
		Success bool             `json:"success"`
		Peaks []HistoricalPeak   `json:"peaks"`
	}
	if err := json.Unmarshal(data, &response); err != nil { return nil, err }
	if !response.Success { return nil, fmt.Errorf("peak bridge did not confirm success") }
	if response.Peaks == nil { response.Peaks = []HistoricalPeak{} }
	return response.Peaks, nil
}

func (a *App) connectLocked() error {
	if a.rpc != nil {
		a.rpc.Close()
		a.rpc = nil
	}

	psynet := rlapi.NewPsyNet()
	version := os.Getenv("RL_GAME_VERSION")
	feature := os.Getenv("RL_FEATURE_SET")
	secret := os.Getenv("RL_BUILD_SECRET")

	if version != "" || feature != "" || secret != "" {
		if version == "" || feature == "" || secret == "" {
			return fmt.Errorf("RL_GAME_VERSION, RL_FEATURE_SET and RL_BUILD_SECRET must all be configured together")
		}
		psynet.SetVersion(version, feature)
		psynet.SetBuildSecret(secret)
	}

	started:=time.Now()
	rpc, err := psynet.AuthPlayer(a.accessToken, a.accountID, "")
	dependencyResult("PsyNet login",started,err)
	if err != nil {
		return err
	}
	a.rpc = rpc
	return nil
}

// All token rotation, persistence and PsyNet connection changes are serialized
// by App.mu. Never replace a fresh in-memory token with an older D1 token.
func (a *App) installTokenLocked(token *rlapi.EOSTokenResponse) error {
	if token == nil || token.RefreshToken == "" || token.AccessToken == "" || token.AccountID == "" {
		return fmt.Errorf("Epic returned incomplete credentials")
	}
	if a.rpc != nil {
		a.rpc.Close()
		a.rpc = nil
	}
	a.refreshToken = token.RefreshToken
	a.accessToken = token.AccessToken
	a.accountID = token.AccountID
	a.expiresAt = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)
	if parsed, err := time.Parse(time.RFC3339, token.ExpiresAt); err == nil {
		a.expiresAt = parsed
	}
	a.epicStatus = "authenticated"
	a.manualRequired = false
	a.persistPending = true
	a.persistRetry = time.Time{}
	// Store in RAM before attempting the bridge. The current process remains
	// usable during D1 outages, although a restart before persistence is risky.
	a.persistLocked()
	return nil
}

func (a *App) persistLocked() {
	if !a.persistPending || time.Now().Before(a.persistRetry) {
		return
	}
	if err := saveToken(a.refreshToken); err != nil {
		a.bridgeStatus = "save_pending"
		a.persistRetry = time.Now().Add(15*time.Second)
		log.Println("Authentication bridge save failed; retaining latest token in memory")
		return
	}
	a.persistPending = false
	a.persistRetry = time.Time{}
	a.bridgeStatus = "saved"
}

func (a *App) authFailureLocked(stage string, err error) error {
	a.authFailures++
	delay := []time.Duration{5*time.Second, 15*time.Second, 30*time.Second, 60*time.Second}
	idx := a.authFailures-1
	if idx >= len(delay) { idx = len(delay)-1 }
	a.authRetry = time.Now().Add(delay[idx])
	a.authState = "recovering"
	a.authError = stage + " temporarily unavailable"
	log.Printf("Authentication recovery: %s failed; retry in %s", stage, delay[idx])
	return fmt.Errorf("%s: %w", stage, err)
}

func invalidRefresh(err error) bool {
	if err == nil { return false }
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "invalid_grant") ||
		strings.Contains(msg, "invalid_refresh_token") ||
		strings.Contains(msg, "refresh_token_not_found") ||
		strings.Contains(msg, "refresh_token_expired")
}

func (a *App) ensureAuthLocked() error {
	// Manual device authorization owns the token lifecycle until it finishes.
	if a.authState == "awaiting_authorization" && time.Now().After(a.deviceDeadline) {
		a.device = nil
		a.authState = "recovering"
	}
	if a.authState == "starting" || a.authState == "processing" || a.authState == "awaiting_authorization" {
		if a.rpc != nil && a.rpc.IsConnected() && time.Now().Before(a.expiresAt) { return nil }
		return fmt.Errorf("manual authorization in progress")
	}
	a.persistLocked()
	if a.manualRequired {
		return fmt.Errorf("manual Epic authorization required")
	}
	usable := a.rpc != nil && a.rpc.IsConnected() && time.Now().Before(a.expiresAt)
	if time.Now().Before(a.authRetry) {
		if usable { return nil }
		return fmt.Errorf("authentication recovery is waiting to retry")
	}
	if a.refreshToken == "" {
		data, err := bridge(http.MethodGet, "")
		if err != nil {
			a.bridgeStatus = "unavailable"
			return a.authFailureLocked("bridge read", err)
		}
		var saved struct { RefreshToken string `json:"refresh_token"` }
		if err := json.Unmarshal(data, &saved); err != nil {
			a.bridgeStatus = "invalid_response"
			return a.authFailureLocked("bridge read", err)
		}
		if saved.RefreshToken == "" {
			a.bridgeStatus = "no_token"
			a.manualRequired = true
			a.authState = "manual_required"
			a.authError = "No saved Epic credentials"
			return fmt.Errorf("manual Epic authorization required")
		}
		a.bridgeStatus = "loaded"
		a.refreshToken = saved.RefreshToken
	}
	if a.accessToken == "" || time.Until(a.expiresAt) < 5*time.Minute {
		started:=time.Now()
		token, err := a.egs.RefreshEOSToken(a.refreshToken)
		dependencyResult("Epic token refresh",started,err)
		if err != nil {
			a.epicStatus = "refresh_failed"
			if invalidRefresh(err) {
				a.manualRequired = true
				a.authState = "manual_required"
				a.authError = "Epic rejected the refresh token"
				return fmt.Errorf("manual Epic authorization required")
			}
			failure := a.authFailureLocked("Epic refresh", err)
			if usable { return nil }
			return failure
		}
		if err := a.installTokenLocked(token); err != nil {
			return a.authFailureLocked("Epic token", err)
		}
	}
	if a.rpc == nil || !a.rpc.IsConnected() {
		if err := a.connectLocked(); err != nil {
			a.psyStatus = "disconnected"
			return a.authFailureLocked("PsyNet", err)
		}
	}
	a.psyStatus = "connected"
	a.authState = "authenticated"
	a.authError = ""
	a.authFailures = 0
	a.authRetry = time.Time{}
	return nil
}

// The HTTP listener can start immediately; this worker restores and maintains
// authentication even without a visitor. It stops with the Render process.
func (a *App) maintainAuth() {
	ticker := time.NewTicker(5*time.Second)
	defer ticker.Stop()
	for {
		a.mu.Lock()
		_ = a.ensureAuthLocked()
		a.mu.Unlock()
		<-ticker.C
	}
}

func adminOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		expected := os.Getenv("WEBADMIN_PASSWORD")
		_, password, ok := r.BasicAuth()
		if expected == "" || !ok || password != expected {
			w.Header().Set("WWW-Authenticate", `Basic realm="Rocket League API"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, value interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeText(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = fmt.Fprint(w, message)
}

func formatRank(skill rlapi.Skill) string {
	mmr := int(math.Round(skill.MMR*20 + 100))
	if skill.Tier < 0 || skill.Tier >= len(shortRankNames) {
		return fmt.Sprintf("Unknown | %d MMR | WS: %+d", mmr, skill.WinStreak)
	}
	rank := shortRankNames[skill.Tier]
	if skill.Tier == 0 || skill.Tier == 22 {
		return fmt.Sprintf("%s | %d MMR | WS: %+d", rank, mmr, skill.WinStreak)
	}
	if skill.Division < 0 || skill.Division >= len(divisionNames) {
		return fmt.Sprintf("%s | %d MMR | WS: %+d", rank, mmr, skill.WinStreak)
	}
	return fmt.Sprintf("%s Div %s | %d MMR | WS: %+d", rank, divisionNames[skill.Division], mmr, skill.WinStreak)
}

// ---------------------------------------------------------------------------
// Theme secret-key validation
// ---------------------------------------------------------------------------

const (
	unlockWindow    = 10 * time.Minute // how long a failed attempt counts
	unlockMaxPerIP  = 5                // failed attempts allowed per client in the window
	unlockMaxGlobal = 40               // failed attempts allowed overall (backstop if IP headers are spoofed)
)

type unlockLimiter struct {
	mu     sync.Mutex
	perIP  map[string][]time.Time
	global []time.Time
}

func newUnlockLimiter() *unlockLimiter {
	return &unlockLimiter{perIP: make(map[string][]time.Time)}
}

func pruneAttempts(list []time.Time, now time.Time) []time.Time {
	cut := 0
	for cut < len(list) && now.Sub(list[cut]) >= unlockWindow {
		cut++
	}
	return list[cut:]
}

// wait returns how long the client must wait before trying again (0 = allowed).
func (l *unlockLimiter) wait(ip string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.global = pruneAttempts(l.global, now)
	attempts := pruneAttempts(l.perIP[ip], now)
	if len(attempts) == 0 {
		delete(l.perIP, ip)
	} else {
		l.perIP[ip] = attempts
	}

	var wait time.Duration
	if len(attempts) >= unlockMaxPerIP {
		wait = unlockWindow - now.Sub(attempts[0])
	}
	if len(l.global) >= unlockMaxGlobal {
		if w := unlockWindow - now.Sub(l.global[0]); w > wait {
			wait = w
		}
	}
	return wait
}

func (l *unlockLimiter) fail(ip string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.perIP) > 10000 { // memory guard
		l.perIP = make(map[string][]time.Time)
	}
	l.perIP[ip] = append(l.perIP[ip], now)
	l.global = append(l.global, now)
}

func (l *unlockLimiter) reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.perIP, ip)
}

// clientIP prefers the proxy headers set by Cloudflare / the hosting platform.
// Those headers can be spoofed when the app is reached directly, which is why
// the limiter also has a global cap.
func clientIP(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); v != "" {
		return v
	}
	if v := r.Header.Get("X-Forwarded-For"); v != "" {
		return strings.TrimSpace(strings.Split(v, ",")[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Each secret key unlocks one hidden theme.
var themeKeys = []struct{ Theme, Env string }{
	{"kaoruko", "THEME_SECRET_CODE"},
	{"naruto", "THEME_SECRET_CODE_NARUTO"},
}

// themeUnlockHandler checks the submitted key against the keys in the
// environment (THEME_SECRET_CODE and THEME_SECRET_CODE_NARUTO).
// The secret never appears in the page or in any response.
func themeUnlockHandler(limiter *unlockLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		configured := 0
		for _, k := range themeKeys {
			if strings.TrimSpace(os.Getenv(k.Env)) != "" {
				configured++
			}
		}
		if configured == 0 {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Theme unlock is not configured"})
			return
		}

		ip := clientIP(r)
		if wait := limiter.wait(ip, time.Now()); wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many attempts"})
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		var body struct {
			Code string `json:"code"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request"})
			return
		}

		// Hash both values so the comparison is constant-time and length-independent.
		given := sha256.Sum256([]byte(strings.TrimSpace(body.Code)))
		matched := ""
		for _, k := range themeKeys { // always checks every key, no early exit
			secret := strings.TrimSpace(os.Getenv(k.Env))
			if secret == "" {
				continue
			}
			wanted := sha256.Sum256([]byte(secret))
			if subtle.ConstantTimeCompare(given[:], wanted[:]) == 1 && matched == "" {
				matched = k.Theme
			}
		}
		if matched == "" {
			limiter.fail(ip, time.Now())
			time.Sleep(300 * time.Millisecond) // slows down guessing
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Incorrect secret key"})
			return
		}

		limiter.reset(ip)
		writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "theme": matched})
	}
}

// ---------------------------------------------------------------------------
// Steam profile (display name + avatar for the dashboard header)
// ---------------------------------------------------------------------------

const (
	steamProfileID       = "76561198841328944"
	defaultProfileName   = "SQQP JR."
	defaultProfileAvatar = "https://avatars.fastly.steamstatic.com/0ff7d5dfc5c1241a2ba30e49a36cfcc87426a366_full.jpg"
)

type profileInfo struct {
	Name   string `json:"name"`
	Avatar string `json:"avatar"`
}

var (
	profileMu      sync.Mutex
	profileCache   = profileInfo{Name: defaultProfileName, Avatar: defaultProfileAvatar}
	profileFetched time.Time
	steamClient    = &http.Client{Timeout: 8 * time.Second}
)

func fetchSteamProfile() (profileInfo, error) {
	resp, err := steamClient.Get("https://steamcommunity.com/profiles/" + steamProfileID + "/?xml=1")
	if err != nil {
		return profileInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return profileInfo{}, fmt.Errorf("steam returned HTTP %d", resp.StatusCode)
	}

	var doc struct {
		Name   string `xml:"steamID"`
		Avatar string `xml:"avatarFull"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return profileInfo{}, err
	}

	name := strings.TrimSpace(doc.Name)
	avatar := strings.TrimSpace(doc.Avatar)
	if name == "" {
		return profileInfo{}, fmt.Errorf("steam profile has no name (is it public?)")
	}
	if u, err := url.Parse(avatar); err != nil || u.Scheme != "https" || !strings.HasSuffix(u.Hostname(), ".steamstatic.com") {
		avatar = defaultProfileAvatar
	}
	return profileInfo{Name: name, Avatar: avatar}, nil
}

// playerProfileHandler always answers 200 with usable data: live Steam values
// when available (cached 30 min), otherwise the last good / default values.
func playerProfileHandler(w http.ResponseWriter, r *http.Request) {
	profileMu.Lock()
	defer profileMu.Unlock()

	if time.Since(profileFetched) > 30*time.Minute {
		if info, err := fetchSteamProfile(); err == nil {
			profileCache = info
			profileFetched = time.Now()
		} else {
			log.Printf("Could not refresh Steam profile: %v", err)
			profileFetched = time.Now().Add(-25 * time.Minute) // retry in ~5 minutes
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(profileCache)
}

// assetsHandler serves ./assets without directory listings.
func assetsHandler() http.Handler {
	files := http.StripPrefix("/assets/", http.FileServer(http.Dir("./assets")))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=3600")
		files.ServeHTTP(w, r)
	})
}

// A single shared cache for the fixed Twitch channel. Independent of game auth.
var twitchLiveCache struct {
	mu sync.Mutex
	expires time.Time
	live bool
}
var twitchStatusClient = &http.Client{Timeout: 5*time.Second}
var twitchUptimePattern = regexp.MustCompile(`(?i)^[0-9]+ (?:days?|hours?|minutes?|seconds?)(?:,? [0-9]+ (?:days?|hours?|minutes?|seconds?))*$`)

func twitchLiveHandler(w http.ResponseWriter, r *http.Request) {
	twitchLiveCache.mu.Lock()
	if time.Now().After(twitchLiveCache.expires) {
		live := false
		resp, err := twitchStatusClient.Get("https://decapi.me/twitch/uptime/il3mrr")
		if err == nil {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1024))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && readErr == nil {
				live = twitchUptimePattern.MatchString(strings.TrimSpace(string(body)))
			}
		}
		twitchLiveCache.live = live
		twitchLiveCache.expires = time.Now().Add(time.Minute)
	}
	live := twitchLiveCache.live
	twitchLiveCache.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]bool{"live":live})
}

func historyBridge(method string, payload interface{}) (output []byte, resultErr error) {
 start:=time.Now();defer func(){dependencyResult("Cloudflare history bridge",start,resultErr)}()
 base := strings.TrimSuffix(strings.TrimRight(os.Getenv("AUTH_BRIDGE_URL"), "/"), "/internal/auth")
 secret := os.Getenv("AUTH_BRIDGE_SECRET")
 if base == "" || secret == "" { return nil, fmt.Errorf("history bridge not configured") }
 endpoint := base + "/internal/history"
 var body io.Reader
 if method == http.MethodGet { endpoint += "?player_id=" + url.QueryEscape(rankPlayerID) } else {
  data, err := json.Marshal(payload); if err != nil { return nil, err }; body = strings.NewReader(string(data))
 }
 req, err := http.NewRequest(method, endpoint, body); if err != nil { return nil, err }
 req.Header.Set("Authorization", "Bearer "+secret)
 req.Header.Set("Content-Type", "application/json")
 resp, err := bridgeClient.Do(req); if err != nil { return nil, err }; defer resp.Body.Close()
 if resp.StatusCode != http.StatusOK { return nil, fmt.Errorf("history bridge HTTP %d", resp.StatusCode) }
 return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}


// Beta telemetry: bounded route aggregates, no request URLs, credentials,
// account identifiers, client IPs or bodies. All counters reset on restart.
var perfStarted = time.Now()
type dependencySample struct {Count uint64 `json:"count"`; Failures uint64 `json:"failures"`; LastMS float64 `json:"last_ms"`; LastOK bool `json:"last_ok"`; At time.Time `json:"at"`}
var dependencyState=struct{sync.Mutex; values map[string]dependencySample}{values:make(map[string]dependencySample)}
func dependencyResult(name string,start time.Time,err error){
 dependencyState.Lock();defer dependencyState.Unlock()
 v:=dependencyState.values[name];v.Count++;if err!=nil{v.Failures++};v.LastMS=float64(time.Since(start))/float64(time.Millisecond);v.LastOK=err==nil;v.At=time.Now().UTC();dependencyState.values[name]=v
}
func dependencySnapshot() map[string]dependencySample{
 dependencyState.Lock();defer dependencyState.Unlock()
 result:=make(map[string]dependencySample,len(dependencyState.values));for k,v:=range dependencyState.values{result[k]=v};return result
}
var debugSessions = struct {
 sync.Mutex
 tokens map[[32]byte]time.Time
 failures int
 retryAt time.Time
}{tokens:make(map[[32]byte]time.Time)}
func debugConfigured() bool {return os.Getenv("DEBUG_USERNAME")!="" && os.Getenv("DEBUG_PASSWORD")!=""}
func debugAuthorized(r *http.Request) bool {
 if !debugConfigured(){return false}
 c,err:=r.Cookie("__Host-rl_debug");if err!=nil{return false}
 hash:=sha256.Sum256([]byte(c.Value))
 debugSessions.Lock();defer debugSessions.Unlock()
 expiry,ok:=debugSessions.tokens[hash]
 return ok && time.Now().Before(expiry)
}
func ownerDashboardOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !debugAuthorized(r) {
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Owner sign-in required"})
			return
		}
		next(w, r)
	}
}

func debugSameOrigin(r *http.Request) bool {
 u,err:=url.Parse(r.Header.Get("Origin"))
 return err==nil && u.Scheme=="https" && strings.EqualFold(u.Host,r.Host)
}
func debugLogin(w http.ResponseWriter,r *http.Request){
 if !debugSameOrigin(r){writeJSON(w,403,map[string]string{"error":"Same-origin HTTPS required"});return}
 if !debugConfigured(){writeJSON(w,503,map[string]string{"error":"Set DEBUG_USERNAME and DEBUG_PASSWORD on Render"});return}
 r.Body=http.MaxBytesReader(w,r.Body,4096)
 var input struct{Username string;Password string}
 if json.NewDecoder(r.Body).Decode(&input)!=nil{writeJSON(w,400,map[string]string{"error":"Invalid login"});return}
 debugSessions.Lock();defer debugSessions.Unlock()
 now:=time.Now()
 if !now.Before(debugSessions.retryAt){debugSessions.failures=0;debugSessions.retryAt=now.Add(5*time.Minute)}
 if debugSessions.failures>=12{w.Header().Set("Retry-After","300");writeJSON(w,429,map[string]string{"error":"Too many attempts. Try again later."});return}
 uh,ph:=sha256.Sum256([]byte(os.Getenv("DEBUG_USERNAME"))),sha256.Sum256([]byte(os.Getenv("DEBUG_PASSWORD")))
 iu,ip:=sha256.Sum256([]byte(input.Username)),sha256.Sum256([]byte(input.Password))
 if subtle.ConstantTimeCompare(uh[:],iu[:]) & subtle.ConstantTimeCompare(ph[:],ip[:]) !=1{debugSessions.failures++;writeJSON(w,401,map[string]string{"error":"Invalid credentials"});return}
 debugSessions.failures=0
 for key,expiry:=range debugSessions.tokens{if !now.Before(expiry){delete(debugSessions.tokens,key)}}
 if len(debugSessions.tokens)>=32{for key:=range debugSessions.tokens{delete(debugSessions.tokens,key);break}}
 nonce:=make([]byte,32);if _,err:=rand.Read(nonce);err!=nil{writeJSON(w,500,map[string]string{"error":"Session creation failed"});return}
 token:=base64.RawURLEncoding.EncodeToString(nonce);expiry:=now.Add(8*time.Hour)
 debugSessions.tokens[sha256.Sum256([]byte(token))]=expiry
 http.SetCookie(w,&http.Cookie{Name:"__Host-rl_debug",Value:token,Path:"/",Secure:true,HttpOnly:true,SameSite:http.SameSiteStrictMode,Expires:expiry,MaxAge:28800})
 writeJSON(w,200,map[string]bool{"authenticated":true})
}
func debugLogout(w http.ResponseWriter,r *http.Request){
 if !debugSameOrigin(r){writeJSON(w,403,map[string]string{"error":"Same-origin HTTPS required"});return}
 if c,err:=r.Cookie("__Host-rl_debug");err==nil{debugSessions.Lock();delete(debugSessions.tokens,sha256.Sum256([]byte(c.Value)));debugSessions.Unlock()}
 http.SetCookie(w,&http.Cookie{Name:"__Host-rl_debug",Value:"",Path:"/",Secure:true,HttpOnly:true,SameSite:http.SameSiteStrictMode,MaxAge:-1})
 writeJSON(w,200,map[string]bool{"authenticated":false})
}

type perfRoute struct {
 Count uint64
 Failures uint64
 ClientErrors uint64
 Bytes uint64
 TotalMS float64
 MaxMS float64
 Recent [128]float64
}
var perfState = struct {
 sync.Mutex
 active int
 routes map[string]*perfRoute
}{routes:make(map[string]*perfRoute)}
type perfWriter struct { http.ResponseWriter; status int; bytes uint64; started time.Time }
func (w *perfWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *perfWriter) WriteHeader(status int) {
 if w.status!=0 {return}
 w.status=status
 w.Header().Add("Server-Timing",fmt.Sprintf("app;dur=%.2f",float64(time.Since(w.started))/float64(time.Millisecond)))
 w.ResponseWriter.WriteHeader(status)
}
func (w *perfWriter) Write(p []byte)(int,error) {
 if w.status==0 {w.WriteHeader(http.StatusOK)}
 n,err:=w.ResponseWriter.Write(p);w.bytes+=uint64(n);return n,err
}
func perfRouteName(path string) string {
 switch path {
 case "/", "/stats": return "Dashboard HTML"
 case "/get-skills": return "Skills API"
 case "/get-rank": return "Rank API"
 case "/mmr-history": return "History API"
 case "/internal/collect-mmr": return "History collector"
 case "/player-profile": return "Profile API"
 case "/twitch-live": return "Twitch status"
 case "/health": return "Health"
 case "/unlock-theme": return "Theme unlock"
 }
 if strings.HasPrefix(path,"/static/"){return "Frontend files"}
 if strings.HasPrefix(path,"/assets/"){return "Artwork"}
 if strings.HasPrefix(path,"/badges/"){return "Badges"}
 if strings.HasPrefix(path,"/auth/"){return "Authentication"}
 return "Other"
}
func perfMiddleware(next http.Handler) http.Handler {
 return http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
  if strings.HasPrefix(r.URL.Path,"/debug/") {next.ServeHTTP(w,r);return}
  start:=time.Now();pw:=&perfWriter{ResponseWriter:w,started:start}
  perfState.Lock();perfState.active++;perfState.Unlock()
  defer func(){
   elapsed:=float64(time.Since(start))/float64(time.Millisecond)
   perfState.Lock();defer perfState.Unlock();perfState.active--
   key:=perfRouteName(r.URL.Path);m:=perfState.routes[key];if m==nil {m=&perfRoute{};perfState.routes[key]=m}
   m.Recent[m.Count%128]=elapsed;m.Count++;m.TotalMS+=elapsed;m.Bytes+=pw.bytes
   if elapsed>m.MaxMS {m.MaxMS=elapsed}
   if pw.status>=500 {m.Failures++} else if pw.status>=400 {m.ClientErrors++}
  }()
  next.ServeHTTP(pw,r)
 })
}
func perfSnapshot(a *App) map[string]interface{} {
 var memory runtime.MemStats
 runtime.ReadMemStats(&memory)
 sample:=[]metrics.Sample{{Name:"/cpu/classes/total:cpu-seconds"},{Name:"/cpu/classes/idle:cpu-seconds"}}
 metrics.Read(sample)
 var cpu,capacity interface{}
 if sample[0].Value.Kind()==metrics.KindFloat64 && sample[1].Value.Kind()==metrics.KindFloat64 {
  total:=sample[0].Value.Float64();idle:=sample[1].Value.Float64();cpu=total-idle;capacity=total
 }
 routes:=make([]map[string]interface{},0)
 perfState.Lock();active:=perfState.active
 var count,failures,bytes uint64
 for name,m:=range perfState.routes {
  n:=int(m.Count);if n>len(m.Recent){n=len(m.Recent)}
  values:=append([]float64(nil),m.Recent[:n]...);sort.Float64s(values)
  p95:=0.0;if n>0 {p95=values[int(math.Ceil(float64(n)*.95))-1]}
  routes=append(routes,map[string]interface{}{"route":name,"requests":m.Count,"server_errors":m.Failures,"client_errors":m.ClientErrors,"bytes":m.Bytes,"avg_ms":m.TotalMS/float64(m.Count),"p95_ms":p95,"max_ms":m.MaxMS,"window_samples":n})
  count+=m.Count;failures+=m.Failures;bytes+=m.Bytes
 }
 perfState.Unlock()
 sort.Slice(routes,func(i,j int)bool{return routes[i]["route"].(string)<routes[j]["route"].(string)})
 cache:=map[string]interface{}{"ttl_seconds":statsTTL().Seconds(),"available":false}
 if a.stats.mu.TryLock(){
  if a.stats.snapshot!=nil {cache["available"]=true;cache["age_seconds"]=time.Since(a.stats.snapshot.fetchedAt).Seconds()}
  cache["refreshing"]=a.stats.inFlight!=nil;cache["last_refresh_failed"]=a.stats.lastErr!=nil
  cache["peak_syncing"]=a.stats.peakBusy;cache["peak_status"]=a.stats.peakStatus
  a.stats.mu.Unlock()
 }else{cache["busy"]=true}
 var connected interface{}
 if a.mu.TryLock(){connected=a.rpc!=nil && a.rpc.IsConnected() && time.Now().Before(a.expiresAt);a.mu.Unlock()}
 return map[string]interface{}{"beta":true,"dependencies":dependencySnapshot(),"revision":os.Getenv("RENDER_GIT_COMMIT"),"sampled_at":time.Now().UTC(),"uptime_seconds":time.Since(perfStarted).Seconds(),"requests":count,"server_errors":failures,"bytes":bytes,"in_flight":active,"routes":routes,"go_version":runtime.Version(),"logical_cpus":runtime.NumCPU(),"gomaxprocs":runtime.GOMAXPROCS(0),"goroutines":runtime.NumGoroutine(),"heap_bytes":memory.HeapAlloc,"heap_reserved_bytes":memory.HeapSys,"runtime_sys_bytes":memory.Sys,"gc_cycles":memory.NumGC,"gc_pause_total_ms":float64(memory.PauseTotalNs)/1e6,"go_cpu_seconds":cpu,"go_capacity_seconds":capacity,"game_connected":connected,"cache":cache}
}

func main() {
	app := &App{
		egs:       rlapi.NewEGS(),
		authState: "not_authenticated",
	}
	go app.maintainAuth()

	limiter := newUnlockLimiter()
	mux := http.NewServeMux()
	if err := registerBeta(mux); err != nil {
		log.Printf("Dark Crimson beta unavailable: %v", err)
		unavailable := func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "Beta temporarily unavailable", http.StatusServiceUnavailable)
		}
		mux.HandleFunc("GET /beta", unavailable)
		mux.HandleFunc("GET /beta/", unavailable)
	}

	staticFS, err := fs.Sub(dashboardFiles, "web")
	if err != nil {
		log.Fatal(err)
	}
	staticHandler := http.FileServer(http.FS(staticFS))
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The CSS and JS can be cached independently from the dynamic HTML.
		w.Header().Set("Cache-Control", "public, max-age=3600")
		staticHandler.ServeHTTP(w, r)
	})))

	dashboardHTML, err := dashboardFiles.ReadFile("web/index.html")
	if err != nil {
		log.Fatal(err)
	}
	// Content-derived URLs ensure every deployed frontend revision gets a new
	// cache key, while unchanged assets can still be served from browser cache.
	versionedHTML := string(dashboardHTML)
	for _, name := range []string{"style.css", "app.js"} {
		data, err := dashboardFiles.ReadFile("web/" + name)
		if err != nil {
			log.Fatal(err)
		}
		sum := sha256.Sum256(data)
		path := "/static/" + name
		versionedHTML = strings.ReplaceAll(versionedHTML, path, fmt.Sprintf("%s?v=%x", path, sum[:12]))
	}
	// The sign-in response omits the dashboard markup and its asset references.
	beforeMain, mainAndAfter, foundMain := strings.Cut(versionedHTML, "<main>")
	_, afterMain, foundEnd := strings.Cut(mainAndAfter, "</main>")
	if !foundMain || !foundEnd {
		log.Fatal("dashboard template is missing <main>")
	}
	loginHTML := beforeMain + afterMain
	dashboardHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		w.Header().Set("Cache-Control", "no-store, max-age=0")
		debugTest := r.URL.Path == "/debug/test"
		debugEntry := r.URL.Path == "/debug" || r.URL.Query().Get("debug") == "1"
		authorized := debugAuthorized(r)
		page := versionedHTML
		var className string
		switch {
		case !authorized:
			className = "debug-entry login-required"
			if !debugTest && !debugEntry {
				className += " site-entry"
			}
			page = strings.Replace(loginHTML, `aria-label="Owner debug login" hidden`, `aria-label="Owner debug login"`, 1)
			message := "Sign in with your owner credentials."
			if !debugConfigured() {
				message = "Owner sign-in is unavailable. Configure DEBUG_USERNAME and DEBUG_PASSWORD."
			}
			page = strings.Replace(page, `<p id="perfLoginStatus" role="status"></p>`, `<p id="perfLoginStatus" role="status">`+message+`</p>`, 1)
		case debugTest:
			className = "debug-test"
			if r.URL.Query().Get("safe") == "1" {
				className += " debug-safe"
			}
		case debugEntry:
			className = "debug-entry debug-authorized"
		}
		if className != "" {
			page = strings.Replace(page, `<html lang="en">`, `<html lang="en" class="`+className+`">`, 1)
		}
		_, _ = io.WriteString(w, strings.ReplaceAll(page, "{{TRACKER_URL}}", trackerURL()))
	}

	mux.HandleFunc("GET /", dashboardHandler)
	mux.HandleFunc("GET /stats", dashboardHandler)
	mux.HandleFunc("GET /debug", dashboardHandler)
	mux.HandleFunc("GET /debug/test", dashboardHandler)
	mux.HandleFunc("GET /player-profile", ownerDashboardOnly(playerProfileHandler))
	mux.HandleFunc("GET /twitch-live", twitchLiveHandler)

	mux.Handle("GET /badges/", http.StripPrefix(
		"/badges/",
		http.FileServer(http.Dir("./badge")),
	))

	// Theme artwork (katana, backgrounds, peak-card decorations).
	mux.Handle("GET /assets/", assetsHandler())

	// Secret-key check for the hidden themes (keys live in THEME_SECRET_CODE and THEME_SECRET_CODE_NARUTO).
	mux.HandleFunc("POST /unlock-theme", themeUnlockHandler(limiter))

	// Opt-in debug endpoint. Only aggregate, non-secret process measurements.
	mux.HandleFunc("POST /debug/login",debugLogin)
	mux.HandleFunc("POST /debug/logout",debugLogout)
	mux.HandleFunc("GET /debug/session",func(w http.ResponseWriter,r *http.Request){
	 writeJSON(w,200,map[string]bool{"configured":debugConfigured(),"authenticated":debugAuthorized(r)})
	})
	mux.HandleFunc("GET /debug/performance",func(w http.ResponseWriter,r *http.Request){
	 if !debugAuthorized(r){writeJSON(w,401,map[string]string{"error":"Debug login required"});return}
	 writeJSON(w,http.StatusOK,perfSnapshot(app))
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if !app.mu.TryLock() {
			writeJSON(w, http.StatusOK, map[string]interface{}{"online": true, "authenticated": nil, "busy": true})
			return
		}
		connected := app.rpc != nil && app.rpc.IsConnected() && time.Now().Before(app.expiresAt)
		app.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]bool{"online": true, "authenticated": connected})
	})

	mux.HandleFunc("GET /auth/start", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		if app.authState == "processing" || app.authState == "starting" {
			app.mu.Unlock()
			writeJSON(w, http.StatusConflict, map[string]string{"error": "Authorization already in progress"})
			return
		}
		app.authState = "starting"
		app.device = nil
		app.mu.Unlock()
		device, err := app.egs.AuthenticateWithDevice()
		app.mu.Lock()
		if err != nil {
			app.authState = "failed"
			app.authError = "Could not start device authorization"
			app.mu.Unlock()
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Could not start device authorization"})
			return
		}
		app.device = device
		app.deviceDeadline = time.Now().Add(time.Duration(device.ExpiresIn)*time.Second)
		app.authState = "awaiting_authorization"
		app.authError = ""
		app.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"verification_url": device.VerificationURI,
			"user_code":        device.UserCode,
			"expires_in":       device.ExpiresIn,
		})
	}))

	mux.HandleFunc("POST /auth/complete", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		device := app.device
		if device == nil || app.authState != "awaiting_authorization" || time.Now().After(app.deviceDeadline) {
			app.mu.Unlock()
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Start authentication first"})
			return
		}
		app.authState = "processing"
		app.mu.Unlock()

		go func() {
			token, err := app.egs.WaitForDeviceAuthorization(device)
			app.mu.Lock()
			defer app.mu.Unlock()
			app.device = nil
			if err == nil { err = app.installTokenLocked(token) }
			if err != nil {
				app.authState = "failed"
				app.authError = "Device authorization failed"
				return
			}
			app.authState = "recovering"
			app.authFailures = 0
			app.authRetry = time.Time{}
			_ = app.ensureAuthLocked()
		}()
		writeJSON(w, http.StatusOK, map[string]string{"status": "processing"})
	}))

	mux.HandleFunc("GET /auth/status", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		defer app.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status": app.authState, "error": app.authError,
			"epic": app.epicStatus, "psynet": app.psyStatus, "bridge": app.bridgeStatus,
			"connected": app.rpc != nil && app.rpc.IsConnected(),
			"token_save_pending": app.persistPending, "manual_required": app.manualRequired,
			"expires_at": app.expiresAt, "retry_at": app.authRetry,
		})
	}))

 mux.HandleFunc("POST /internal/collect-mmr", func(w http.ResponseWriter,r *http.Request) {
  secret := os.Getenv("AUTH_BRIDGE_SECRET")
  if secret == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+secret)) != 1 {
   writeJSON(w,http.StatusUnauthorized,map[string]string{"error":"Unauthorized"}); return
  }
  snapshot, stale, err := app.sharedStats(r.Context())
  if err != nil || stale || time.Since(snapshot.fetchedAt)>90*time.Second {
   writeJSON(w,http.StatusServiceUnavailable,map[string]string{"error":"Fresh stats unavailable"}); return
  }
  records := make([]map[string]interface{},0,3)
  season := currentSeason(snapshot.fetchedAt)
  for _, skill := range snapshot.skills {
   if skill.Playlist != 10 && skill.Playlist != 11 && skill.Playlist != 13 { continue }
   mmr := math.Round(skill.MMR*20+100)
   if skill.Tier<0 || skill.Tier>22 || math.IsNaN(mmr) || math.IsInf(mmr,0) || mmr<0 || mmr>10000 { continue }
   records=append(records,map[string]interface{}{
    "playlist_id":skill.Playlist, "mmr":int(mmr), "raw_mmr":skill.MMR,
    "tier":skill.Tier, "division":skill.Division, "matches_played":skill.MatchesPlayed,
    "win_streak":skill.WinStreak, "placement_matches":skill.PlacementMatchesPlayed,
    "season":season, "mu":skill.Mu, "sigma":skill.Sigma,
    "reward_level":snapshot.rewards.SeasonLevel, "reward_wins":snapshot.rewards.SeasonLevelWins,
   })
  }
  if len(records)==0 { writeJSON(w,http.StatusOK,map[string]int{"changed":0}); return }
  data,err := historyBridge(http.MethodPost,map[string]interface{}{"player_id":rankPlayerID,"records":records,"observed_at":snapshot.fetchedAt.Unix()})
  if err != nil { log.Printf("MMR history collection: %v",err); writeJSON(w,http.StatusBadGateway,map[string]string{"error":"History write failed"}); return }
  w.Header().Set("Content-Type","application/json"); w.Header().Set("Cache-Control","no-store"); _,_=w.Write(data)
 })
 mux.HandleFunc("GET /mmr-history",ownerDashboardOnly(func(w http.ResponseWriter,r *http.Request){
  data,err:=historyBridge(http.MethodGet,nil)
  if err!=nil {writeJSON(w,http.StatusServiceUnavailable,map[string]string{"error":"History unavailable"});return}
  w.Header().Set("Content-Type","application/json");w.Header().Set("Cache-Control","no-store");_,_=w.Write(data)
 }))

	mux.HandleFunc("GET /get-skills", ownerDashboardOnly(func(w http.ResponseWriter, r *http.Request) {
		phaseStart:=time.Now()
		snapshot, stale, err := app.sharedStats(r.Context())
		w.Header().Set("Server-Timing",fmt.Sprintf("stats;dur=%.2f",float64(time.Since(phaseStart))/float64(time.Millisecond)))
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Player statistics temporarily unavailable"})
			return
		}
		response := make(map[string]json.RawMessage, len(snapshot.response)+3)
		for key, value := range snapshot.response { response[key] = value }
		peaks, peakStatus := app.cachedPeaks(snapshot)
		response["HistoricalPeaksStatus"], _ = json.Marshal(peakStatus)
		peaksJSON, _ := json.Marshal(peaks)
		response["HistoricalPeaks"] = peaksJSON
		response["StatsFetchedAt"], _ = json.Marshal(snapshot.fetchedAt)
		response["StatsStale"], _ = json.Marshal(stale)
		writeJSON(w, http.StatusOK, response)
	}))

	mux.HandleFunc("GET /get-rank", ownerDashboardOnly(func(w http.ResponseWriter, r *http.Request) {
		snapshot, stale, err := app.sharedStats(r.Context())
		if err != nil {
			writeText(w, http.StatusServiceUnavailable, "Rank unavailable: statistics temporarily unavailable")
			return
		}
		var ones, twos rlapi.Skill
		foundOnes, foundTwos := false, false
		for _, skill := range snapshot.skills {
			switch skill.Playlist {
			case 10:
				ones, foundOnes = skill, true
			case 11:
				twos, foundTwos = skill, true
			}
		}
		onesText, twosText := "Unavailable", "Unavailable"
		if foundOnes {
			onesText = formatRank(ones)
		}
		if foundTwos {
			twosText = formatRank(twos)
		}
		message := fmt.Sprintf("1s: %s | 2s: %s", onesText, twosText)
		if stale { message += " (cached; live update unavailable)" }
		writeText(w, http.StatusOK, message)
	}))

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf("Rocket League API listening on port %s", port)
	log.Fatal(http.ListenAndServe(":"+port, perfMiddleware(mux)))
}
