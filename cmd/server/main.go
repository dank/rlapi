package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"encoding/xml"
	"fmt"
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

// Official season launch times. Rocket League announced Season 24 for
// September 23, 2026 at 9 AM Pacific (16:00 UTC).
// Add a new entry here when Rocket League officially announces another season.
// RL_SEASON can temporarily override this calendar if needed.
var seasonStarts = []struct {
	Name  string
	Start time.Time
}{
	{"Season 23", time.Date(2026, 6, 10, 16, 0, 0, 0, time.UTC)},
	{"Season 24", time.Date(2026, 9, 23, 16, 0, 0, 0, time.UTC)},
}

func currentSeason(now time.Time) string {
	if override := strings.TrimSpace(os.Getenv("RL_SEASON")); override != "" {
		if strings.HasPrefix(strings.ToLower(override), "season ") {
			return override
		}
		return "Season " + override
	}

	for i := len(seasonStarts) - 1; i >= 0; i-- {
		if !now.Before(seasonStarts[i].Start) {
			return seasonStarts[i].Name
		}
	}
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
		case <-ctx.Done():
			c.mu.Lock()
			snapshot := c.snapshot
			c.mu.Unlock()
			if snapshot != nil { return snapshot, true, nil }
			return nil, false, ctx.Err()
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
			peaks := recordAndLoadPeaks(rankPlayerID, snapshot.skills)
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

var bridgeClient = &http.Client{
	Timeout: 20 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse },
}

func readBridgeBody(r io.Reader) ([]byte, error) {
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil { return nil, err }
	if len(data) > limit { return nil, fmt.Errorf("bridge response exceeds size limit") }
	return data, nil
}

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

	data, err := readBridgeBody(resp.Body)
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

	data, err := readBridgeBody(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("peak bridge returned HTTP %d", resp.StatusCode)
	}
	return data, nil
}

// Send all three main playlists in one Worker request, then retrieve their
// stored peaks. D1 only replaces a record when the new MMR is higher.
func recordAndLoadPeaks(playerID string, skills []rlapi.Skill) []HistoricalPeak {
	season := currentSeason(time.Now())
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

// A bounded global failure budget protects admin credentials even behind proxies.
var adminFailures = newUnlockLimiter()

func adminOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ip := clientIP(r)
		expected := os.Getenv("WEBADMIN_PASSWORD")
		_, password, ok := r.BasicAuth()
		want := sha256.Sum256([]byte(expected))
		got := sha256.Sum256([]byte(password))
		valid := expected != "" && ok && subtle.ConstantTimeCompare(want[:], got[:]) == 1
		if !valid {
			if wait := adminFailures.wait(ip, time.Now()); wait > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
				http.Error(w, "Too many attempts", http.StatusTooManyRequests)
				return
			}
			adminFailures.fail(ip, time.Now())
			w.Header().Set("WWW-Authenticate", `Basic realm="Rocket League API"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		// Reject cross-site browser requests to state-changing admin endpoints.
		if r.URL.Path != "/auth/status" && r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		adminFailures.reset(ip)
		next(w, r)
	}
}

// Rate-limit expensive public endpoints globally and per verified client.
// A fixed window bounds memory and ensures cache hits remain inexpensive.
type requestBudget struct {
	mu sync.Mutex
	start time.Time
	total int
	clients map[string]int
}

func (b *requestBudget) allow(ip string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.start.IsZero() || now.Sub(b.start) >= time.Minute {
		b.start = now
		b.total = 0
		b.clients = make(map[string]int)
	}
	if b.total >= 600 || (os.Getenv("TRUSTED_PROXY_CIDRS") != "" && b.clients[ip] >= 120) { return false }
	b.total++
	b.clients[ip]++
	return true
}

func protectHTTP(next http.Handler) http.Handler {
	budget := &requestBudget{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		// Existing theme SVGs, inline boot scripts and styles need inline support.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https://*.steamstatic.com https://cdn.jsdelivr.net; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		switch r.URL.Path {
		case "/get-skills", "/get-rank", "/player-profile":
			if !budget.allow(clientIP(r), time.Now()) {
				w.Header().Set("Retry-After", "60")
				writeJSON(w, http.StatusTooManyRequests, map[string]string{"error":"Too many requests"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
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
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil { host = r.RemoteAddr }
	peer := net.ParseIP(host)
	trusted := func(ip net.IP) bool {
		if ip == nil { return false }
		for _, raw := range strings.Split(os.Getenv("TRUSTED_PROXY_CIDRS"), ",") {
			_, block, err := net.ParseCIDR(strings.TrimSpace(raw))
			if err == nil && block.Contains(ip) { return true }
		}
		return false
	}
	if !trusted(peer) { return host }
	// Walk right-to-left, dropping only explicitly trusted proxy hops.
	hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for n := len(hops)-1; n >= 0; n-- {
		ip := net.ParseIP(strings.TrimSpace(hops[n]))
		if ip == nil { return host }
		if !trusted(ip) { return ip.String() }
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
		if r.URL.Path != "/style.css" && r.URL.Path != "/app.js" { http.NotFound(w, r); return }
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

	mux.HandleFunc("GET /{$}", dashboardHandler)
	mux.HandleFunc("GET /stats", dashboardHandler)
	mux.HandleFunc("GET /player-profile", playerProfileHandler)

	mux.Handle("GET /badges/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") { http.NotFound(w, r); return }
		w.Header().Set("Cache-Control", "public, max-age=86400")
		http.StripPrefix("/badges/", http.FileServer(http.Dir("./badge"))).ServeHTTP(w, r)
	}))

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
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		snapshot, stale, err := app.sharedStats(ctx)
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Player statistics temporarily unavailable"})
			return
		}
		response := make(map[string]json.RawMessage, len(snapshot.response)+3)
		for key, value := range snapshot.response { response[key] = value }
		peaks := app.cachedPeaks(snapshot)
		peaksJSON, _ := json.Marshal(peaks)
		response["HistoricalPeaks"] = peaksJSON
		response["StatsFetchedAt"], _ = json.Marshal(snapshot.fetchedAt)
		response["StatsStale"], _ = json.Marshal(stale)
		writeJSON(w, http.StatusOK, response)
	})

	mux.HandleFunc("GET /get-rank", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		snapshot, stale, err := app.sharedStats(ctx)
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
	server := &http.Server{
		Addr: ":"+port,
		Handler: protectHTTP(mux),
		ReadHeaderTimeout: 5*time.Second,
		ReadTimeout: 15*time.Second,
		WriteTimeout: 45*time.Second,
		IdleTimeout: 60*time.Second,
		MaxHeaderBytes: 32 << 10,
	}
	log.Fatal(server.ListenAndServe())
}
