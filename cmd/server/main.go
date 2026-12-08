package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"regexp"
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
	result, err := a.rpc.GetPlayerSkill(ctx, rlapi.PlayerID(rankPlayerID))
	if err != nil { return nil, err }
	raw, err := json.Marshal(result)
	if err != nil { return nil, err }
	var response map[string]json.RawMessage
	if err := json.Unmarshal(raw, &response); err != nil { return nil, err }
	return &statsSnapshot{skills: result.Skills, response: response, fetchedAt: time.Now().UTC()}, nil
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

func bridge(method, token string) ([]byte, error) {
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
func peakBridge(method, playerID string, payload interface{}) ([]byte, error) {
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

	rpc, err := psynet.AuthPlayer(a.accessToken, a.accountID, "")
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
		token, err := a.egs.RefreshEOSToken(a.refreshToken)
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
	w.Header().Set("Cache-Control", "public, max-age=300")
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
var twitchUptimePattern = regexp.MustCompile(`(?i)^[0-9]+ (?:days?|hours?|minutes?|seconds?)(?:,? [0-9]+ (?:days?|hours?|minutes?|seconds?))*package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"regexp"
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
	result, err := a.rpc.GetPlayerSkill(ctx, rlapi.PlayerID(rankPlayerID))
	if err != nil { return nil, err }
	raw, err := json.Marshal(result)
	if err != nil { return nil, err }
	var response map[string]json.RawMessage
	if err := json.Unmarshal(raw, &response); err != nil { return nil, err }
	return &statsSnapshot{skills: result.Skills, response: response, fetchedAt: time.Now().UTC()}, nil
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

// Keep peak persistence separate from Nightbot's latency-sensitive rank path.
// At most one peak sync runs at once, and cached snapshots do not repeat it.
func (a *App) cachedPeaks(snapshot *statsSnapshot) []HistoricalPeak {
	c := &a.stats
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peakChecked != snapshot && !c.peakBusy && c.snapshot == snapshot {
		c.peakBusy = true
		go func() {
			peaks := recordAndLoadPeaks(rankPlayerID, snapshot.skills, snapshot.fetchedAt)
			c.mu.Lock()
			defer c.mu.Unlock()
			if len(peaks) > 0 { c.peaks = peaks }
			c.peakChecked = snapshot
			c.peakBusy = false
		}()
	}
	if c.peaks == nil { return []HistoricalPeak{} }
	return c.peaks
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

func bridge(method, token string) ([]byte, error) {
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
func peakBridge(method, playerID string, payload interface{}) ([]byte, error) {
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
func recordAndLoadPeaks(playerID string, skills []rlapi.Skill, observedAt time.Time) []HistoricalPeak {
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

	if len(records) > 0 {
		payload := map[string]interface{}{
			"player_id": playerID,
			"records":   records,
		}
		if _, err := peakBridge(http.MethodPost, playerID, payload); err != nil {
			log.Printf("Could not save historical peaks: %v", err)
		}
	}

	data, err := peakBridge(http.MethodGet, playerID, nil)
	if err != nil {
		log.Printf("Could not load historical peaks: %v", err)
		return []HistoricalPeak{}
	}

	var response struct {
		Success bool             `json:"success"`
		Peaks   []HistoricalPeak `json:"peaks"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		log.Printf("Could not parse historical peaks: %v", err)
		return []HistoricalPeak{}
	}
	if response.Peaks == nil {
		return []HistoricalPeak{}
	}
	return response.Peaks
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

	rpc, err := psynet.AuthPlayer(a.accessToken, a.accountID, "")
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
		token, err := a.egs.RefreshEOSToken(a.refreshToken)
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
	w.Header().Set("Cache-Control", "public, max-age=300")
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

)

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

func main() {
	app := &App{
		egs:       rlapi.NewEGS(),
		authState: "not_authenticated",
	}
	go app.maintainAuth()

	limiter := newUnlockLimiter()
	mux := http.NewServeMux()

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
	dashboardHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		w.Header().Set("Cache-Control", "no-store, max-age=0")
		_, _ = io.WriteString(w, strings.ReplaceAll(versionedHTML, "{{TRACKER_URL}}", trackerURL()))
	}

	mux.HandleFunc("GET /", dashboardHandler)
	mux.HandleFunc("GET /stats", dashboardHandler)
	mux.HandleFunc("GET /player-profile", playerProfileHandler)
	mux.HandleFunc("GET /twitch-live", twitchLiveHandler)

	mux.Handle("GET /badges/", http.StripPrefix(
		"/badges/",
		http.FileServer(http.Dir("./badge")),
	))

	// Theme artwork (katana, backgrounds, peak-card decorations).
	mux.Handle("GET /assets/", assetsHandler())

	// Secret-key check for the hidden themes (keys live in THEME_SECRET_CODE and THEME_SECRET_CODE_NARUTO).
	mux.HandleFunc("POST /unlock-theme", themeUnlockHandler(limiter))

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

	mux.HandleFunc("GET /get-skills", func(w http.ResponseWriter, r *http.Request) {
		snapshot, stale, err := app.sharedStats(r.Context())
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
	})

	mux.HandleFunc("GET /get-rank", func(w http.ResponseWriter, r *http.Request) {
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
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf("Rocket League API listening on port %s", port)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}
