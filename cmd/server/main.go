package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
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

const rankPlayerID = "Epic|db7d4a06fec3433bb3d2248a5c28ba10|0"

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

func (a *App) acceptToken(token *rlapi.EOSTokenResponse) error {
	if token.RefreshToken == "" {
		return fmt.Errorf("Epic returned an empty refresh token")
	}
	if err := saveToken(token.RefreshToken); err != nil {
		return err
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	a.refreshToken = token.RefreshToken
	a.accessToken = token.AccessToken
	a.accountID = token.AccountID
	a.expiresAt = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)

	if token.ExpiresAt != "" {
		if parsed, err := time.Parse(time.RFC3339, token.ExpiresAt); err == nil {
			a.expiresAt = parsed
		}
	}
	return a.connectLocked()
}

func (a *App) restoreAuth() {
	data, err := bridge(http.MethodGet, "")
	if err != nil {
		log.Printf("Could not load saved authentication: %v", err)
		return
	}

	var result struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		log.Println("Could not parse saved authentication")
		return
	}
	if result.RefreshToken == "" {
		log.Println("No saved Epic authentication")
		return
	}

	token, err := a.egs.RefreshEOSToken(result.RefreshToken)
	if err != nil {
		log.Printf("Saved authentication could not be refreshed: %v", err)
		return
	}
	if err := a.acceptToken(token); err != nil {
		log.Printf("Could not connect to PsyNet: %v", err)
		return
	}

	a.mu.Lock()
	a.authState = "authenticated"
	a.authError = ""
	a.mu.Unlock()
	log.Println("Epic authentication restored")
}

func (a *App) ensureAuthLocked() error {
	if a.refreshToken == "" {
		return fmt.Errorf("Epic authentication required")
	}

	if time.Until(a.expiresAt) < 5*time.Minute {
		token, err := a.egs.RefreshEOSToken(a.refreshToken)
		if err != nil {
			return err
		}
		if token.RefreshToken == "" {
			return fmt.Errorf("Epic returned an empty refresh token")
		}
		if err := saveToken(token.RefreshToken); err != nil {
			return err
		}

		a.refreshToken = token.RefreshToken
		a.accessToken = token.AccessToken
		a.accountID = token.AccountID
		a.expiresAt = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)

		if token.ExpiresAt != "" {
			if parsed, err := time.Parse(time.RFC3339, token.ExpiresAt); err == nil {
				a.expiresAt = parsed
			}
		}
		if err := a.connectLocked(); err != nil {
			return err
		}
	}

	if a.rpc == nil || !a.rpc.IsConnected() {
		return a.connectLocked()
	}
	return nil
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

// themeUnlockHandler checks the submitted key against THEME_SECRET_CODE.
// The secret never appears in the page or in any response.
func themeUnlockHandler(limiter *unlockLimiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret := strings.TrimSpace(os.Getenv("THEME_SECRET_CODE"))
		if secret == "" {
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
		wanted := sha256.Sum256([]byte(secret))
		if subtle.ConstantTimeCompare(given[:], wanted[:]) != 1 {
			limiter.fail(ip, time.Now())
			time.Sleep(300 * time.Millisecond) // slows down guessing
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Incorrect secret key"})
			return
		}

		limiter.reset(ip)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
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

const dashboardHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="theme-color" content="#050505">
<title>Rocket League Stats</title>
<script>
/* Apply the saved theme before first paint so there is no flash. */
(function(){
  var t="bw";
  try{
    if(sessionStorage.getItem("rlThemeUnlocked")==="1" && sessionStorage.getItem("rlTheme")==="kaoruko") t="kaoruko";
  }catch(e){}
  document.documentElement.setAttribute("data-theme",t);
})();
</script>
<style>
/* Registered colour properties let the whole palette animate between themes. */
@property --bg { syntax:"<color>"; inherits:true; initial-value:#050505; }
@property --panel { syntax:"<color>"; inherits:true; initial-value:#111111; }
@property --panel2 { syntax:"<color>"; inherits:true; initial-value:#1c1c1c; }
@property --border { syntax:"<color>"; inherits:true; initial-value:#2c2c2c; }
@property --border-hover { syntax:"<color>"; inherits:true; initial-value:#6e6e6e; }
@property --feature-border { syntax:"<color>"; inherits:true; initial-value:#555555; }
@property --text { syntax:"<color>"; inherits:true; initial-value:#f4f4f4; }
@property --muted { syntax:"<color>"; inherits:true; initial-value:#9b9b9b; }
@property --accent { syntax:"<color>"; inherits:true; initial-value:#ffffff; }
@property --accent-dark { syntax:"<color>"; inherits:true; initial-value:#0a0a0a; }
@property --glow { syntax:"<color>"; inherits:true; initial-value:#1c1c1c; }
@property --feature-glow { syntax:"<color>"; inherits:true; initial-value:#ffffff1a; }
@property --avatar-start { syntax:"<color>"; inherits:true; initial-value:#2b2b2b; }
@property --shadow { syntax:"<color>"; inherits:true; initial-value:#00000073; }
@property --shadow-strong { syntax:"<color>"; inherits:true; initial-value:#000000bf; }

/* Theme 1: Black & White (default) */
:root {
  color-scheme:dark;
  --bg:#050505; --panel:rgba(14,14,14,.55); --panel2:rgba(26,26,26,.60);
  --border:#2c2c2c; --border-hover:#6e6e6e; --feature-border:#555555;
  --text:#f4f4f4; --muted:#9b9b9b; --accent:#ffffff; --accent-dark:#0a0a0a;
  --glow:#1c1c1c; --feature-glow:rgba(255,255,255,.10); --avatar-start:#2b2b2b;
  --shadow:rgba(0,0,0,.45); --shadow-strong:rgba(0,0,0,.75);
  --error-bg:#2b1416; --error-border:#7a3a40; --error-text:#ffd9dc;
  --ok-bg:#1d1d1d; --ok-border:#6e6e6e; --ok-text:#f4f4f4;
  transition:
    --bg 800ms ease, --panel 800ms ease, --panel2 800ms ease, --border 800ms ease,
    --border-hover 800ms ease, --feature-border 800ms ease, --text 800ms ease,
    --muted 800ms ease, --accent 800ms ease, --accent-dark 800ms ease, --glow 800ms ease,
    --feature-glow 800ms ease, --avatar-start 800ms ease, --shadow 800ms ease,
    --shadow-strong 800ms ease;
}
/* Theme 2: Kaoruko (unlocked with the secret key) */
:root[data-theme="kaoruko"] {
  color-scheme:light;
  --bg:#fbeef0; --panel:rgba(255,248,249,.55); --panel2:rgba(253,234,239,.60);
  --border:#ebc3cd; --border-hover:#d98ca1; --feature-border:#d79aab;
  --text:#4b2f39; --muted:#8a6874; --accent:#b84f6d; --accent-dark:#ffffff;
  --glow:#f8d4dc; --feature-glow:rgba(228,140,166,.30); --avatar-start:#f7d6de;
  --shadow:rgba(184,79,109,.14); --shadow-strong:rgba(184,79,109,.30);
  --error-bg:#ffe3e7; --error-border:#e39aa7; --error-text:#7a2a3a;
  --ok-bg:#fff0f3; --ok-border:#d98ca1; --ok-text:#4b2f39;
}

* { box-sizing:border-box; }
[hidden] { display:none !important; }
body {
  margin:0; min-height:100vh;
  background:radial-gradient(ellipse at 50% -20%,var(--glow) 0%,transparent 55%),var(--bg);
  color:var(--text);
  font-family:Inter,"Plus Jakarta Sans",-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;
}

/* Theme artwork: two layers cross-fade when the theme changes. */
.bg-layer {
  position:fixed; inset:0; z-index:0; pointer-events:none; opacity:0;
  background-repeat:no-repeat; transition:opacity 800ms ease;
}
.bg-bw {
  background-image:linear-gradient(rgba(0,0,0,.10),rgba(0,0,0,.10)),url("/assets/bg-blackwhite.jpg");
  background-size:auto,auto 100%; background-position:0 0,right bottom;
}
.bg-kaoruko {
  background-image:linear-gradient(rgba(255,255,255,.03),rgba(255,255,255,.03)),url("/assets/bg-kaoruko.jpg");
  background-size:auto,cover; background-position:0 0,15% 100%;
}
@media(max-aspect-ratio:1/1) {
  .bg-bw { background-size:auto,cover; background-position:0 0,center bottom; }
}
:root:not([data-theme="kaoruko"]) .bg-bw { opacity:1; }
:root[data-theme="kaoruko"] .bg-kaoruko { opacity:1; }

main { position:relative; z-index:1; width:min(1050px,100%); margin:auto; padding:35px 20px 60px; }
header { text-align:center; margin-bottom:18px; position:relative; padding:0 240px; }
h1 { font-size:clamp(24px,5vw,36px); letter-spacing:.13em; margin:0; font-weight:850; }
.subtitle { color:var(--muted); font-size:12px; margin-top:3px; }
.profile-wrap { display:flex; justify-content:center; margin-top:17px; }
.avatar {
  width:43px; height:43px; border-radius:50%; display:grid; place-items:center; overflow:hidden;
  background:linear-gradient(145deg,var(--avatar-start),var(--panel2));
  border:1px solid var(--accent); color:var(--accent); flex-shrink:0;
}
.avatar { position:relative; }
.avatar svg { width:25px; height:25px; }
.avatar img { position:absolute; inset:0; width:100%; height:100%; object-fit:cover; display:block; }
.player-name { font-size:15px; font-weight:800; }
.profile-meta { text-align:left; }
a.profile-card { color:inherit; text-decoration:none; cursor:pointer; }
.tracker-link {
  position:absolute; right:0; top:0; display:inline-flex; align-items:center; justify-content:center;
  gap:7px; min-height:42px; padding:0 13px; border:1px solid var(--border); border-radius:10px;
  background:var(--panel2); color:var(--text); text-decoration:none; font-size:11px; font-weight:800;
  transition:border-color .25s,color .25s,transform .25s;
}
.tracker-link:hover { border-color:var(--accent); color:var(--accent); transform:translateY(-1px); }
.header-actions { display:flex; justify-content:center; gap:10px; margin-top:17px; }
button {
  border:0; border-radius:10px; padding:12px 18px; min-height:44px; font-weight:750;
  cursor:pointer; font-size:13px; font-family:inherit; transition:opacity .2s,transform .2s,border-color .25s,color .25s;
}
button:active { transform:scale(.97); }
button:disabled { opacity:.55; cursor:wait; }
button:focus-visible,input:focus-visible { outline:2px solid var(--accent); outline-offset:2px; }
.primary-btn { background:var(--accent); color:var(--accent-dark); }
.primary-btn:hover:not(:disabled) { opacity:.88; }
.secondary-btn { background:var(--panel2); border:1px solid var(--border); color:var(--text); }
.secondary-btn:hover { border-color:var(--border-hover); }
.header-left { position:absolute; left:0; top:0; display:flex; gap:8px; }
.theme-toggle,.social-toggle {
  display:inline-flex; align-items:center; gap:7px; min-height:42px; padding:0 15px;
  border:1px solid var(--border); border-radius:10px; background:var(--panel2);
  color:var(--text); font-size:11px; font-weight:850; letter-spacing:.06em; text-transform:uppercase;
}
.theme-toggle:hover,.social-toggle:hover { border-color:var(--accent); color:var(--accent); }
.social-toggle svg { width:15px; height:15px; flex-shrink:0; }
.status { text-align:center; color:var(--muted); font-size:12px; margin:13px 0 22px; }
.error {
  background:var(--error-bg); border:1px solid var(--error-border); color:var(--error-text);
  padding:14px; border-radius:10px; margin-bottom:18px; font-size:13px;
}
.section-heading { display:flex; align-items:center; gap:10px; margin:28px 0 13px; }
.section-heading h2 { font-size:15px; letter-spacing:.09em; text-transform:uppercase; margin:0; }
.section-heading span { height:1px; flex:1; background:var(--border); }

.card, .reward-box {
  background:linear-gradient(145deg,var(--panel2),var(--panel));
  border:1px solid var(--border); min-width:0;
  box-shadow:0 6px 20px var(--shadow);
  -webkit-backdrop-filter:blur(3px); backdrop-filter:blur(3px);
  transition:transform .3s ease,box-shadow .3s ease,border-color .3s ease;
}
.card { border-radius:17px; padding:20px; }
.profile-card { display:inline-flex; align-items:center; gap:12px; padding:10px 20px 10px 12px; border-radius:14px; }
.reward-grid { display:grid; grid-template-columns:repeat(2,minmax(0,1fr)); gap:12px; }
.reward-box { border-radius:13px; padding:15px; }
.reward-box .stat-value { font-size:23px; }
.reward-note { color:var(--muted); font-size:11px; line-height:1.6; margin-top:10px; grid-column:1/-1; }
@media(hover:hover) {
  .card:hover,.reward-box:hover {
    transform:translateY(-4px); border-color:var(--border-hover); box-shadow:0 16px 34px var(--shadow-strong);
  }
}

.featured {
  position:relative; overflow:hidden; padding:25px; border-color:var(--feature-border);
  background:radial-gradient(ellipse at 100% 0%,var(--feature-glow),transparent 55%),
    linear-gradient(135deg,var(--panel2),var(--panel) 75%);
}
.featured::before {
  content:""; position:absolute; inset:0; z-index:2; pointer-events:none;
  background:linear-gradient(115deg,transparent 35%,rgba(255,255,255,.08) 50%,transparent 65%);
  transform:translateX(-130%);
}
/* Theme-specific decoration in the top-right corner (never affects layout). */
.peak-art {
  position:absolute; top:14px; right:14px; z-index:0; width:clamp(96px,16vw,160px); height:auto;
  opacity:0; pointer-events:none; user-select:none; transition:opacity 800ms ease;
  -webkit-mask-image:radial-gradient(ellipse closest-side,#000 55%,transparent 100%);
  mask-image:radial-gradient(ellipse closest-side,#000 55%,transparent 100%);
}
:root:not([data-theme="kaoruko"]) .peak-art-bw { opacity:.14; mix-blend-mode:screen; }
:root[data-theme="kaoruko"] .peak-art-kaoruko { opacity:.15; mix-blend-mode:multiply; }
.featured-label { position:relative; z-index:1; color:var(--accent); font-size:11px; font-weight:800; letter-spacing:.15em; text-transform:uppercase; }
.featured-content { display:flex; align-items:center; gap:22px; margin-top:18px; position:relative; z-index:1; }
.rank-emblem { width:100px; height:100px; flex-shrink:0; display:grid; place-items:center; }
.rank-emblem img { width:100%; height:100%; object-fit:contain; }
.featured-mode { color:var(--muted); font-size:13px; margin-bottom:6px; }
.featured-rank { font-size:clamp(23px,5vw,33px); font-weight:900; line-height:1.2; }
.featured-division { color:var(--muted); font-size:13px; margin-top:5px; }
.featured-mmr { font-size:28px; font-weight:900; margin-top:17px; font-variant-numeric:tabular-nums; }
.featured-mmr small,.mode-mmr small { font-size:11px; color:var(--muted); font-weight:600; }
.featured-record { color:var(--muted); font-size:12px; margin-top:8px; line-height:1.6; }
.featured-stats {
  display:grid; grid-template-columns:repeat(2,minmax(0,1fr)); gap:12px;
  border-top:1px solid var(--border); margin-top:22px; padding-top:17px; position:relative; z-index:1;
}
.stat-label { color:var(--muted); font-size:10px; text-transform:uppercase; letter-spacing:.07em; }
.stat-value { font-size:16px; font-weight:800; margin-top:6px; overflow-wrap:anywhere; font-variant-numeric:tabular-nums; }
.mode-grid { display:grid; grid-template-columns:repeat(2,minmax(0,1fr)); gap:13px; }
.mode-card { padding:18px; }
.mode-top { display:flex; align-items:center; gap:13px; }
.mode-emblem { width:65px; height:65px; flex-shrink:0; }
.mode-emblem img { width:100%; height:100%; object-fit:contain; }
.badge-fallback { color:var(--muted); font-size:10px; }
.mode-name { color:var(--muted); font-size:12px; margin-bottom:5px; }
.mode-rank { font-size:18px; font-weight:850; }
.mode-division { color:var(--muted); font-size:11px; margin-top:3px; }
.mode-mmr { font-size:25px; font-weight:900; margin-top:17px; font-variant-numeric:tabular-nums; }
.mode-stats { display:grid; grid-template-columns:repeat(2,minmax(0,1fr)); gap:13px; border-top:1px solid var(--border); margin-top:15px; padding-top:14px; }
.mode-stats .stat-value { font-size:14px; }
.unavailable { color:var(--muted); font-size:13px; margin-top:15px; }
footer { text-align:center; color:var(--muted); font-size:11px; margin-top:38px; line-height:1.8; }

/* Entrance animations: items stay hidden until the Katana reveal. */
body:not(.revealed) .reveal-item { opacity:0; }
.revealed .reveal-item {
  animation:cardIn .7s cubic-bezier(.2,.7,.2,1) backwards;
  animation-delay:calc(var(--i,0) * 85ms + 150ms);
}
.revealed .featured.reveal-item {
  animation:featuredIn 1s cubic-bezier(.16,.8,.2,1) backwards;
  animation-delay:calc(var(--i,0) * 85ms + 150ms);
}
.revealed .featured::before { animation:sheen 1.5s ease 1s both; }
.revealed .no-enter { animation:none; }
@keyframes cardIn { from { opacity:0; translate:0 16px; } to { opacity:1; translate:0 0; } }
@keyframes featuredIn {
  from { opacity:0; translate:0 26px; scale:.965; filter:blur(6px); }
  to { opacity:1; translate:0 0; scale:1; filter:blur(0); }
}
@keyframes sheen { from { transform:translateX(-130%); } to { transform:translateX(130%); } }

/* Theme picker / secret-key popup */
.modal-backdrop {
  position:fixed; inset:0; z-index:10000; display:flex; align-items:center; justify-content:center; padding:16px;
  background:rgba(0,0,0,.5); -webkit-backdrop-filter:blur(10px); backdrop-filter:blur(10px);
  opacity:0; visibility:hidden; transition:opacity .3s ease,visibility .3s ease;
}
.modal-backdrop.open { opacity:1; visibility:visible; }
@supports not ((backdrop-filter:blur(1px)) or (-webkit-backdrop-filter:blur(1px))) {
  body.modal-open main,body.modal-open .bg-layer { filter:blur(8px); }
}
.modal-box {
  width:min(380px,100%); padding:22px; border-radius:17px;
  background:linear-gradient(var(--panel2),var(--panel2)),var(--bg);
  border:1px solid var(--border-hover); color:var(--text); box-shadow:0 24px 60px rgba(0,0,0,.45);
  transform:translateY(12px) scale(.97); transition:transform .3s ease;
}
.modal-backdrop.open .modal-box { transform:none; }
.modal-box h3 { margin:0; font-size:17px; letter-spacing:.04em; }
.modal-text { margin:8px 0 16px; color:var(--muted); font-size:13px; line-height:1.55; }
.modal-input {
  width:100%; min-height:46px; padding:0 14px; border-radius:10px; font-size:16px; font-family:inherit;
  background:rgba(127,127,127,.14); border:1px solid var(--border-hover); color:var(--text);
}
.modal-message { margin-top:12px; padding:10px 12px; border-radius:10px; font-size:13px; line-height:1.45;
  background:var(--error-bg); border:1px solid var(--error-border); color:var(--error-text); }
.modal-message.ok { background:var(--ok-bg); border-color:var(--ok-border); color:var(--ok-text); }
.modal-actions { display:flex; justify-content:flex-end; gap:10px; margin-top:18px; }
.theme-options { display:grid; gap:10px; margin-top:16px; }
.theme-option {
  display:flex; align-items:center; gap:12px; width:100%; text-align:left; padding:12px 14px;
  background:rgba(127,127,127,.12); border:1px solid var(--border); color:var(--text);
}
.theme-option:hover { border-color:var(--border-hover); }
.theme-option[aria-pressed="true"] { border-color:var(--accent); }
.swatch { width:26px; height:26px; border-radius:50%; flex-shrink:0; border:1px solid rgba(127,127,127,.5); }
.swatch-bw { background:linear-gradient(135deg,#050505 50%,#ffffff 50%); }
.swatch-kaoruko { background:linear-gradient(135deg,#fbeef0 50%,#d98ca1 50%); }
.shake { animation:shake .35s ease; }
@keyframes shake { 20%,60% { transform:translateX(-6px); } 40%,80% { transform:translateX(6px); } }

/* Social links popup */
.social-list { display:grid; gap:10px; margin-top:16px; }
.social-row {
  display:flex; align-items:center; gap:13px; width:100%; padding:12px 14px; border-radius:12px; text-align:left;
  background:rgba(127,127,127,.12); border:1px solid var(--border); color:var(--text);
  text-decoration:none; font-size:14px; font-weight:750; cursor:pointer;
  transition:border-color .25s,transform .25s;
}
.social-row:hover { border-color:var(--border-hover); }
.social-row svg { width:24px; height:24px; flex-shrink:0; }
.social-text { display:flex; flex-direction:column; gap:2px; min-width:0; }
.social-text small { color:var(--muted); font-size:12px; font-weight:600; overflow-wrap:anywhere; }

/* Katana loading screen (always dark, independent of the website theme). */
#loadingScreen {
  position:fixed; inset:0; z-index:9999; overflow:hidden;
  background:radial-gradient(ellipse at 50% 55%,#1a1a1a 0%,#000 62%);
  transition:opacity .6s ease,visibility .6s ease;
}
#loadingScreen.loader-hidden { opacity:0; visibility:hidden; pointer-events:none; }
.katana-stage { position:absolute; inset:0; }
.katana-beam {
  position:absolute; left:50%; bottom:0; width:min(300px,70vw); height:100%;
  transform-origin:50% 100%; transform:translateX(-50%) scaleY(.2);
  background:radial-gradient(ellipse at 50% 100%,rgba(255,255,255,.10),transparent 70%);
  -webkit-mask-image:linear-gradient(to top,#000 20%,transparent 100%);
  mask-image:linear-gradient(to top,#000 20%,transparent 100%);
  animation:katanaBeam 2.8s cubic-bezier(.5,0,.2,1) forwards;
}
.katana-mover {
  --katana-h:min(74vh,640px);
  position:absolute; left:50%; top:0; height:var(--katana-h); width:calc(var(--katana-h) * .394); opacity:0;
  transform:translate(-50%,80vh); transform:translate(-50%,80dvh);
  animation:katanaRise 2.8s cubic-bezier(.5,0,.2,1) forwards,katanaFade .9s ease-out forwards;
}
@supports (height:1dvh) { .katana-mover { --katana-h:min(74dvh,640px); } }
.katana-art {
  --katana-rotate:0deg; /* 0deg = hilt on top. Use 180deg if you want the tip to lead upward. */
  position:relative; width:100%; height:100%;
  filter:drop-shadow(0 0 10px rgba(255,255,255,.3));
  transform:rotate(var(--katana-rotate));
}
.katana-art img { display:block; width:100%; height:100%; }
.art-layer { position:absolute; inset:0; }
/* The sword stays steady in the middle; the smoke on both sides drifts. */
.art-sword {
  -webkit-mask-image:linear-gradient(to right,transparent 33%,#000 39%,#000 62%,transparent 68%);
  mask-image:linear-gradient(to right,transparent 33%,#000 39%,#000 62%,transparent 68%);
}
.art-smoke {
  -webkit-mask-image:linear-gradient(to right,#000 33%,transparent 39%,transparent 62%,#000 68%);
  mask-image:linear-gradient(to right,#000 33%,transparent 39%,transparent 62%,#000 68%);
  transform-origin:50% 85%;
}
.smoke-a { animation:smokeA 3.4s ease-in-out infinite alternate; }
.smoke-b { opacity:.5; filter:blur(1.5px); animation:smokeB 4.6s ease-in-out infinite alternate; }
.katana-mover.no-img { width:3px; background:linear-gradient(to bottom,#fff,rgba(255,255,255,.1)); }
.loader-text {
  position:absolute; left:0; right:0; z-index:2; text-align:center; padding:0 18px;
  bottom:calc(env(safe-area-inset-bottom,0px) + 28px);
}
.loader-title { color:#f4f4f4; font-size:16px; font-weight:850; letter-spacing:.2em; }
.loader-subtitle { color:#8d8d8d; font-size:12px; margin-top:9px; }
@keyframes katanaRise {
  from { transform:translate(-50%,80vh); transform:translate(-50%,80dvh); }
  to { transform:translate(-50%,5vh); transform:translate(-50%,5dvh); }
}
@keyframes katanaFade { from { opacity:0; } to { opacity:1; } }
@keyframes smokeA {
  0% { transform:translate(-5px,3px) skewX(-2.5deg) scale(1,1); }
  50% { transform:translate(3px,-6px) skewX(1.5deg) scale(1.01,1.015); }
  100% { transform:translate(6px,-12px) skewX(3deg) scale(1.02,1.03); }
}
@keyframes smokeB {
  0% { transform:translate(7px,-4px) skewX(3deg) scale(1.02,1.01); }
  50% { transform:translate(-4px,-10px) skewX(-2deg) scale(1,1.03); }
  100% { transform:translate(-8px,-16px) skewX(-3.5deg) scale(1.03,1.04); }
}
@keyframes katanaBeam {
  from { transform:translateX(-50%) scaleY(.2); }
  to { transform:translateX(-50%) scaleY(.95); }
}

@media(max-width:1100px) {
  header { padding:54px 0 0; }
  .tracker-link { position:static; margin-top:15px; }
}
@media(max-width:700px) {
  main { padding:27px 13px 45px; }
  header { padding:54px 0 0; }
  .tracker-link { position:static; margin-top:15px; }
  .header-actions { margin-top:13px; }
  .mode-grid { grid-template-columns:1fr; }
  .featured { padding:20px; }
  .featured-content { gap:14px; }
  .rank-emblem { width:78px; height:78px; }
  .featured-stats { gap:7px; }
  .stat-value { font-size:14px; }
  .peak-art { top:10px; right:10px; width:100px; }
}
@media(prefers-reduced-motion:reduce) {
  :root { transition:none; }
  .bg-layer,.peak-art,.modal-backdrop,.modal-box,#loadingScreen { transition-duration:.01ms; }
  .katana-mover { animation:none; opacity:1; transform:translate(-50%,5vh); transform:translate(-50%,5dvh); }
  .katana-beam { animation:none; transform:translateX(-50%) scaleY(.95); }
  .art-smoke { animation:none; }
  .revealed .reveal-item,.revealed .featured.reveal-item,.revealed .featured::before,.shake { animation:none; }
  .card,.reward-box { transition:none; }
  .card:hover,.reward-box:hover { transform:none; }
}
</style>
<noscript><style>.reveal-item{opacity:1 !important}#loadingScreen{display:none}</style></noscript>
</head>
<body>
<div id="loadingScreen" role="status" aria-live="polite">
  <div class="katana-stage" aria-hidden="true">
    <div class="katana-beam"></div>
    <div class="katana-mover" id="katanaMover">
      <div class="katana-art">
        <div class="art-layer art-sword"><img src="/assets/katana.png" alt="" decoding="async"
          onerror="this.style.display='none';document.getElementById('katanaMover').classList.add('no-img')"></div>
        <div class="art-layer art-smoke smoke-a"><img src="/assets/katana.png" alt="" decoding="async"></div>
        <div class="art-layer art-smoke smoke-b"><img src="/assets/katana.png" alt="" decoding="async"></div>
      </div>
    </div>
  </div>
  <div class="loader-text">
    <div class="loader-title">ROCKET LEAGUE STATS</div>
    <div class="loader-subtitle">Loading your competitive profile...</div>
  </div>
</div>

<div class="bg-layer bg-bw" aria-hidden="true"></div>
<div class="bg-layer bg-kaoruko" aria-hidden="true"></div>

<main>
<header>
  <h1 class="reveal-item" style="--i:0">ROCKET LEAGUE STATS</h1>
  <div class="header-left">
    <button class="theme-toggle" id="themeToggle" type="button" aria-haspopup="dialog">Change Theme</button>
    <button class="social-toggle" id="socialToggle" type="button" aria-haspopup="dialog">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="6" cy="12" r="2.6"/><circle cx="18" cy="6" r="2.6"/><circle cx="18" cy="18" r="2.6"/><path d="M8.3 10.8l7.4-3.6M8.3 13.2l7.4 3.6"/></svg>
      Socials
    </button>
  </div>
  <div class="profile-wrap">
    <a class="card profile-card reveal-item" style="--i:1" href="https://steamcommunity.com/profiles/76561198841328944" target="_blank" rel="noopener noreferrer" title="Open Steam profile">
      <div class="avatar" id="avatar">
        <img id="avatarImg" src="https://avatars.fastly.steamstatic.com/0ff7d5dfc5c1241a2ba30e49a36cfcc87426a366_full.jpg" alt="Player avatar" referrerpolicy="no-referrer" onerror="this.style.display='none'">
        <svg viewBox="0 0 24 24" fill="none" aria-hidden="true">
          <circle cx="12" cy="8" r="4" fill="currentColor" opacity=".9"/>
          <path d="M4 21c0-4.2 3.4-7 8-7s8 2.8 8 7" fill="currentColor" opacity=".65"/>
        </svg>
      </div>
      <div class="profile-meta">
        <div class="player-name" id="playerName">SQQP JR.</div>
        <div class="subtitle">Competitive profile</div>
      </div>
    </a>
  </div>
  <a class="tracker-link" href="https://rocketleague.tracker.network/rocket-league/profile/epic/db7d4a06fec3433bb3d2248a5c28ba10/overview" target="_blank" rel="noopener noreferrer">
    Tracker.gg Stats <span aria-hidden="true">&#8599;</span>
  </a>
  <div class="header-actions">
    <button class="primary-btn" id="refresh" type="button">&#8635; Refresh stats</button>
  </div>
</header>

<div class="section-heading"><h2>Season rewards</h2><span></span></div>
<section class="reward-grid" id="rewards">
  <div class="reward-box reveal-item" style="--i:2"><div class="stat-label">Season reward level</div><div class="stat-value" id="rewardLevel">&#8212;</div></div>
  <div class="reward-box reveal-item" style="--i:3"><div class="stat-label">Reward-level wins</div><div class="stat-value" id="rewardWins">&#8212;</div></div>
  <div class="reward-note">Reward-level wins are a separate API field, not your total match wins.</div>
</section>

<div class="status" id="status">Loading player statistics...</div>
<div id="error"></div>

<div class="section-heading"><h2>Historical highest rank</h2><span></span></div>
<section class="card featured reveal-item" id="featured" style="--i:4">
  <img class="peak-art peak-art-bw" src="/assets/peak-blackwhite.png" alt="" aria-hidden="true" decoding="async" onerror="this.style.display='none'">
  <img class="peak-art peak-art-kaoruko" src="/assets/peak-kaoruko.png" alt="" aria-hidden="true" decoding="async" onerror="this.style.display='none'">
  <div class="featured-label">Highest recorded competitive peak</div>
  <div class="featured-content">
    <div class="rank-emblem" id="peakEmblem"></div>
    <div>
      <div class="featured-mode" id="peakMode">Loading...</div>
      <div class="featured-rank" id="peakRank">&#8212;</div>
      <div class="featured-division" id="peakDivision"></div>
      <div class="featured-mmr"><span id="peakMMR">&#8212;</span> <small>MMR</small></div>
      <div class="featured-record" id="peakRecord">Waiting for historical records...</div>
    </div>
  </div>
  <div class="featured-stats">
    <div><div class="stat-label">Current matches played</div><div class="stat-value" id="peakMatches">&#8212;</div></div>
    <div><div class="stat-label">Current win streak</div><div class="stat-value" id="peakStreak">&#8212;</div></div>
  </div>
</section>

<div class="section-heading"><h2>Main competitive modes</h2><span></span></div>
<section class="mode-grid" id="mainModes"></section>

<footer>
  Live competitive statistics from Rocket League.<br>
  Historical peaks are recorded from the first successful website check.
</footer>
</main>

<div class="modal-backdrop" id="socialModal" aria-hidden="true">
  <div class="modal-box" role="dialog" aria-modal="true" aria-label="Social links">
    <h3>Socials</h3>
    <div class="social-list">
      <a class="social-row" href="https://www.twitch.tv/il3mrr" target="_blank" rel="noopener noreferrer">
        <svg viewBox="0 0 24 24" fill="currentColor" fill-rule="evenodd" aria-hidden="true"><path d="M4 2.5h17v11.2l-4.8 4.8h-3.9L9.5 21.3v-2.8H4Zm2 1.8v12.4h4.9v2.3l2.3-2.3h3.9l2.9-2.9V4.3Zm5.3 2.9h1.7v5h-1.7Zm4.7 0h1.7v5H16Z"/></svg>
        <span class="social-text"><span>Twitch</span><small>il3mrr</small></span>
      </a>
      <a class="social-row" href="https://steamcommunity.com/profiles/76561198841328944" target="_blank" rel="noopener noreferrer">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" aria-hidden="true"><circle cx="12" cy="12" r="10"/><circle cx="15.4" cy="9.6" r="3"/><circle cx="8.6" cy="15.2" r="2" fill="currentColor"/><path d="M10.4 13.9l3-2.4"/></svg>
        <span class="social-text"><span>Steam</span><small>SQQP JR.</small></span>
      </a>
      <button class="social-row" id="discordCopy" type="button">
        <svg viewBox="0 0 24 24" fill="currentColor" fill-rule="evenodd" aria-hidden="true"><path d="M5.2 5.9C7.3 4.4 9.4 3.8 9.4 3.8l.5 1.1c.7-.1 1.4-.2 2.1-.2s1.4.1 2.1.2l.5-1.1s2.100.6 4.200 2.100c2 3 2.700 6.300 2.400 9.800-1.500 1.100-3.100 1.800-4.700 2.300l-1.100-1.700c.6-.2 1.100-.5 1.600-.8l-.4-.3c-3 1.400-6.200 1.400-9.200 0l-.4.300c.5.300 1 .6 1.600.8l-1.100 1.700c-1.600-.5-3.200-1.200-4.700-2.300-.3-3.500.4-6.800 2.400-9.800ZM9.200 10.300a1.500 1.700 0 1 0 0 3.400 1.500 1.700 0 0 0 0-3.400Zm5.600 0a1.500 1.700 0 1 0 0 3.400 1.500 1.700 0 0 0 0-3.400Z"/></svg>
        <span class="social-text"><span>Discord</span><small id="discordSub">kui1._ &middot; tap to copy</small></span>
      </button>
    </div>
    <div class="modal-actions"><button class="secondary-btn" id="socialClose" type="button">Close</button></div>
  </div>
</div>

<div class="modal-backdrop" id="themeModal" aria-hidden="true">
  <div class="modal-box" role="dialog" aria-modal="true" aria-label="Change theme">
    <div id="unlockView">
      <h3>Unlock theme</h3>
      <p class="modal-text">Enter the secret key to unlock a hidden theme.</p>
      <form id="unlockForm" autocomplete="off" novalidate>
        <input class="modal-input" id="secretKey" type="password" name="secret" placeholder="Secret key"
          aria-label="Secret key" autocomplete="off" autocapitalize="off" autocorrect="off" spellcheck="false" maxlength="128">
        <div class="modal-message" id="unlockMessage" role="alert" hidden></div>
        <div class="modal-actions">
          <button class="secondary-btn" id="unlockCancel" type="button">Cancel</button>
          <button class="primary-btn" id="unlockSubmit" type="submit">Unlock</button>
        </div>
      </form>
    </div>
    <div id="pickView" hidden>
      <h3>Choose theme</h3>
      <div class="theme-options">
        <button class="theme-option" type="button" data-theme-choice="bw" aria-pressed="false"><span class="swatch swatch-bw"></span>Black &amp; White</button>
        <button class="theme-option" type="button" data-theme-choice="kaoruko" aria-pressed="false"><span class="swatch swatch-kaoruko"></span>Secret Theme</button>
      </div>
      <div class="modal-actions"><button class="secondary-btn" id="pickClose" type="button">Close</button></div>
    </div>
  </div>
</div>

<script>
const PLAYER_ID = "Epic|db7d4a06fec3433bb3d2248a5c28ba10|0";
const DASH = "\u2014";
const KATANA_MS = 2800; /* keep in sync with the 2.8s katana animations in the CSS */
const reduceMotion = !!(window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches);
const rankNames = [
  "Unranked",
  "Bronze I","Bronze II","Bronze III",
  "Silver I","Silver II","Silver III",
  "Gold I","Gold II","Gold III",
  "Platinum I","Platinum II","Platinum III",
  "Diamond I","Diamond II","Diamond III",
  "Champion I","Champion II","Champion III",
  "Grand Champion I","Grand Champion II","Grand Champion III",
  "Supersonic Legend"
];
const rankBadgeFiles = [
  "unranked.png",
  "B1.png","B2.png","B3.png",
  "S1.png","S2.png","S3.png",
  "G1.png","G2.png","G3.png",
  "P1.png","P2.png","P3.png",
  "D1.png","D2.png","D3.png",
  "C1.png","C2.png","C3.png",
  "GC1.png","GC2.png","GC3.png",
  "SSL.png"
];
const playlistNames = {10:"1v1 Duel",11:"2v2 Doubles",13:"3v3 Standard"};
const mainPlaylistIDs = [10,11,13];

/* ---------- Themes: Black & White (bw) and Kaoruko ---------- */
const SESSION_UNLOCK_KEY = "rlThemeUnlocked";
const SESSION_THEME_KEY = "rlTheme";
const THEME_COLORS = {bw:"#050505", kaoruko:"#fbeef0"};

function sessionGet(key) { try { return sessionStorage.getItem(key); } catch (_) { return null; } }
function sessionSet(key,value) { try { sessionStorage.setItem(key,value); } catch (_) {} }
function isUnlocked() { return sessionGet(SESSION_UNLOCK_KEY)==="1"; }

function applyTheme(name) {
  const next=name==="kaoruko" && isUnlocked() ? "kaoruko" : "bw";
  document.documentElement.setAttribute("data-theme",next);
  sessionSet(SESSION_THEME_KEY,next);
  const meta=document.querySelector('meta[name="theme-color"]');
  if(meta) meta.setAttribute("content",THEME_COLORS[next]);
  document.querySelectorAll("[data-theme-choice]").forEach(btn=>{
    btn.setAttribute("aria-pressed",btn.getAttribute("data-theme-choice")===next?"true":"false");
  });
}

const themeModal=document.getElementById("themeModal");
const unlockView=document.getElementById("unlockView");
const pickView=document.getElementById("pickView");
const unlockForm=document.getElementById("unlockForm");
const secretKey=document.getElementById("secretKey");
const unlockMessage=document.getElementById("unlockMessage");
const unlockSubmit=document.getElementById("unlockSubmit");
let lastFocus=null;
let closeTimer=null;

function showUnlockMessage(text,ok) {
  unlockMessage.textContent=text;
  unlockMessage.classList.toggle("ok",!!ok);
  unlockMessage.hidden=false;
  if(!ok && !reduceMotion) {
    secretKey.classList.remove("shake");
    void secretKey.offsetWidth;
    secretKey.classList.add("shake");
  }
}
function openThemeModal() {
  clearTimeout(closeTimer);
  lastFocus=document.activeElement;
  const unlocked=isUnlocked();
  unlockView.hidden=unlocked;
  pickView.hidden=!unlocked;
  unlockMessage.hidden=true;
  secretKey.value="";
  themeModal.classList.add("open");
  themeModal.setAttribute("aria-hidden","false");
  document.body.classList.add("modal-open");
  setTimeout(()=>{
    const target=unlocked?pickView.querySelector("[data-theme-choice]"):secretKey;
    if(target) target.focus();
  },60);
}
function closeThemeModal() {
  clearTimeout(closeTimer);
  themeModal.classList.remove("open");
  themeModal.setAttribute("aria-hidden","true");
  document.body.classList.remove("modal-open");
  secretKey.value="";
  if(lastFocus && lastFocus.focus) lastFocus.focus();
}
function setUnlockBusy(busy) {
  unlockSubmit.disabled=busy;
  unlockSubmit.textContent=busy?"Checking...":"Unlock";
}
async function submitSecret(event) {
  event.preventDefault();
  const code=secretKey.value.trim();
  if(!code) { showUnlockMessage("Enter the secret key.",false); return; }
  setUnlockBusy(true);
  try {
    const response=await fetch("/unlock-theme",{
      method:"POST",
      headers:{"Content-Type":"application/json"},
      body:JSON.stringify({code:code}),
      cache:"no-store"
    });
    if(response.ok) {
      sessionSet(SESSION_UNLOCK_KEY,"1");
      secretKey.value="";
      showUnlockMessage("Theme unlocked.",true);
      applyTheme("kaoruko");
      closeTimer=setTimeout(closeThemeModal,800);
      return;
    }
    let message="Incorrect secret key. Please try again.";
    if(response.status===429) {
      const seconds=Number(response.headers.get("Retry-After"))||60;
      message="Too many attempts. Try again in "+Math.max(1,Math.ceil(seconds/60))+" min.";
    } else if(response.status===503) {
      message="Theme unlocking is not configured on the server.";
    } else if(response.status!==401) {
      message="Could not verify the key (HTTP "+response.status+").";
    }
    showUnlockMessage(message,false);
    secretKey.select();
  } catch (_) {
    showUnlockMessage("Could not reach the server. Check your connection.",false);
  } finally {
    setUnlockBusy(false);
  }
}
function modalFocusables() {
  const view=isUnlocked()?pickView:unlockView;
  return Array.prototype.slice.call(view.querySelectorAll("button,input")).filter(el=>!el.disabled&&el.offsetParent!==null);
}
function initAppearance() {
  try { localStorage.removeItem("rlStatsAppearance"); } catch (_) {}
  applyTheme(document.documentElement.getAttribute("data-theme"));

  document.getElementById("themeToggle").addEventListener("click",openThemeModal);
  document.getElementById("unlockCancel").addEventListener("click",closeThemeModal);
  document.getElementById("pickClose").addEventListener("click",closeThemeModal);
  unlockForm.addEventListener("submit",submitSecret);
  document.querySelectorAll("[data-theme-choice]").forEach(btn=>{
    btn.addEventListener("click",()=>{
      applyTheme(btn.getAttribute("data-theme-choice"));
      closeTimer=setTimeout(closeThemeModal,350);
    });
  });
  themeModal.addEventListener("mousedown",e=>{ if(e.target===themeModal) closeThemeModal(); });
  themeModal.addEventListener("keydown",e=>{
    if(e.key==="Escape") { e.preventDefault(); closeThemeModal(); return; }
    if(e.key!=="Tab") return;
    const items=modalFocusables();
    if(!items.length) return;
    const first=items[0],last=items[items.length-1];
    if(e.shiftKey && document.activeElement===first) { e.preventDefault(); last.focus(); }
    else if(!e.shiftKey && document.activeElement===last) { e.preventDefault(); first.focus(); }
  });
}

/* ---------- Socials popup ---------- */
const DISCORD_USER="kui1._";
const socialModal=document.getElementById("socialModal");
const discordSub=document.getElementById("discordSub");
let lastSocialFocus=null;
let discordTimer=null;
function openSocialModal() {
  lastSocialFocus=document.activeElement;
  socialModal.classList.add("open");
  socialModal.setAttribute("aria-hidden","false");
  document.body.classList.add("modal-open");
  setTimeout(()=>document.getElementById("socialClose").focus(),60);
}
function closeSocialModal() {
  socialModal.classList.remove("open");
  socialModal.setAttribute("aria-hidden","true");
  document.body.classList.remove("modal-open");
  if(lastSocialFocus && lastSocialFocus.focus) lastSocialFocus.focus();
}
async function copyText(text) {
  try {
    if(navigator.clipboard && window.isSecureContext) { await navigator.clipboard.writeText(text); return true; }
  } catch (_) {}
  try {
    const box=document.createElement("textarea");
    box.value=text; box.setAttribute("readonly",""); box.style.position="fixed"; box.style.opacity="0";
    document.body.appendChild(box); box.select();
    const ok=document.execCommand("copy");
    document.body.removeChild(box);
    return ok;
  } catch (_) { return false; }
}
function initSocials() {
  document.getElementById("socialToggle").addEventListener("click",openSocialModal);
  document.getElementById("socialClose").addEventListener("click",closeSocialModal);
  socialModal.addEventListener("mousedown",e=>{ if(e.target===socialModal) closeSocialModal(); });
  socialModal.addEventListener("keydown",e=>{
    if(e.key==="Escape") { e.preventDefault(); closeSocialModal(); return; }
    if(e.key!=="Tab") return;
    const items=Array.prototype.slice.call(socialModal.querySelectorAll("a,button"));
    const first=items[0],last=items[items.length-1];
    if(e.shiftKey && document.activeElement===first) { e.preventDefault(); last.focus(); }
    else if(!e.shiftKey && document.activeElement===last) { e.preventDefault(); first.focus(); }
  });
  document.getElementById("discordCopy").addEventListener("click",async()=>{
    const ok=await copyText(DISCORD_USER);
    discordSub.textContent=ok?"Copied "+DISCORD_USER+" \u2713":DISCORD_USER+" (copy it manually)";
    clearTimeout(discordTimer);
    discordTimer=setTimeout(()=>{ discordSub.textContent=DISCORD_USER+" \u00b7 tap to copy"; },2200);
  });
}

/* ---------- Formatting helpers ---------- */
function getNumber(value) {
  const n=Number(value);
  return Number.isFinite(n)?n:0;
}
function formatNumber(value) { return getNumber(value).toLocaleString(); }
function formatStreak(value) {
  const n=getNumber(value);
  return n>0?"+"+n:String(n);
}
function rankName(tier) {
  const t=Number(tier);
  return Number.isInteger(t)&&t>=0&&t<rankNames.length?rankNames[t]:"Unknown rank";
}
function rankBadgeURL(tier) {
  const t=Number(tier);
  return Number.isInteger(t)&&t>=0&&t<rankBadgeFiles.length
    ?"/badges/"+rankBadgeFiles[t]:"/badges/unranked.png";
}
function createElement(tag,className,text) {
  const node=document.createElement(tag);
  if(className) node.className=className;
  if(text!==undefined) node.textContent=String(text);
  return node;
}
function rankBadgeImage(tier,className) {
  const img=document.createElement("img");
  img.className=className||"";
  img.alt=rankName(tier)+" rank badge";
  img.src=rankBadgeURL(tier);
  img.loading="lazy";
  img.decoding="async";
  img.onerror=function() {
    this.onerror=null;
    this.style.display="none";
    this.parentNode.appendChild(createElement("span","badge-fallback","Badge unavailable"));
  };
  return img;
}
function divisionName(skill) {
  const tier=Number(skill.Tier),division=Number(skill.Division);
  if(tier===0||tier===22) return "";
  return Number.isInteger(division)&&division>=0&&division<4
    ?"Division "+["I","II","III","IV"][division]:"";
}
function peakDivisionName(peak) {
  const tier=Number(peak.tier),division=Number(peak.division);
  if(tier===0||tier===22) return "";
  return Number.isInteger(division)&&division>=0&&division<4
    ?"Division "+["I","II","III","IV"][division]:"";
}
function displayMMR(skill) {
  const mmr=Number(skill.MMR);
  return Number.isFinite(mmr)?Math.round(mmr*20+100).toLocaleString():DASH;
}
function displayPeakMMR(peak) {
  const mmr=Number(peak.peak_mmr);
  return Number.isFinite(mmr)?Math.round(mmr).toLocaleString():DASH;
}
function playlistName(id) { return playlistNames[Number(id)]||"Competitive mode"; }
function makeStat(label,value) {
  const wrapper=createElement("div");
  wrapper.appendChild(createElement("div","stat-label",label));
  wrapper.appendChild(createElement("div","stat-value",value));
  return wrapper;
}
function getRankScore(skill) {
  return getNumber(skill.Tier)*1000000+getNumber(skill.Division)*10000+getNumber(skill.MMR);
}
function getPeakScore(peak) {
  return getNumber(peak.tier)*1000000+getNumber(peak.division)*10000+getNumber(peak.peak_mmr);
}
/* Cards get a staggered entrance; re-rendered cards after the reveal skip it. */
function prepareCard(card,index) {
  card.classList.add("reveal-item");
  card.style.setProperty("--i",String(5+index));
  if(document.body.classList.contains("revealed")) card.classList.add("no-enter");
}
function makeModeCard(skill,index) {
  const card=createElement("article","card mode-card");
  prepareCard(card,index);
  const top=createElement("div","mode-top");
  const icon=createElement("div","mode-emblem");
  icon.appendChild(rankBadgeImage(Number(skill.Tier)));
  const details=createElement("div");
  details.appendChild(createElement("div","mode-name",playlistName(skill.Playlist)));
  details.appendChild(createElement("div","mode-rank",rankName(skill.Tier)));
  const division=divisionName(skill);
  if(division) details.appendChild(createElement("div","mode-division",division));
  top.appendChild(icon); top.appendChild(details); card.appendChild(top);

  const mmr=createElement("div","mode-mmr");
  mmr.appendChild(document.createTextNode(displayMMR(skill)+" "));
  mmr.appendChild(createElement("small","","MMR"));
  card.appendChild(mmr);

  const stats=createElement("div","mode-stats");
  stats.appendChild(makeStat("Matches played",formatNumber(skill.MatchesPlayed)));
  stats.appendChild(makeStat("Win streak",formatStreak(skill.WinStreak)));
  card.appendChild(stats);
  return card;
}
function makeUnavailableCard(name,index) {
  const card=createElement("article","card mode-card");
  prepareCard(card,index);
  const top=createElement("div","mode-top");
  const emblem=createElement("div","mode-emblem");
  emblem.appendChild(rankBadgeImage(0));
  const details=createElement("div");
  details.appendChild(createElement("div","mode-name",name));
  details.appendChild(createElement("div","mode-rank","Unavailable"));
  details.appendChild(createElement("div","mode-division","No playlist data returned"));
  top.appendChild(emblem); top.appendChild(details); card.appendChild(top);
  card.appendChild(createElement("div","unavailable","Try refreshing the statistics."));
  return card;
}
function formatRecordedDate(value) {
  if(!value) return "Date unavailable";
  const date=new Date(value);
  return Number.isNaN(date.getTime())?"Date unavailable":date.toLocaleDateString(undefined,{
    year:"numeric",month:"long",day:"numeric"
  });
}
function updateFeatured(peak,currentSkill) {
  document.getElementById("peakMode").textContent=playlistName(peak.playlist_id);
  document.getElementById("peakRank").textContent=rankName(peak.tier);
  document.getElementById("peakDivision").textContent=peakDivisionName(peak);
  document.getElementById("peakMMR").textContent=displayPeakMMR(peak);
  document.getElementById("peakRecord").textContent=
    (peak.season||"Season unknown")+" \u00b7 First recorded "+formatRecordedDate(peak.first_recorded_at);
  document.getElementById("peakMatches").textContent=currentSkill?formatNumber(currentSkill.MatchesPlayed):DASH;
  document.getElementById("peakStreak").textContent=currentSkill?formatStreak(currentSkill.WinStreak):DASH;
  document.getElementById("peakEmblem").replaceChildren(rankBadgeImage(Number(peak.tier)));
}
function updateFeaturedFallback(skills) {
  const ranked=skills.filter(s=>Number(s.Tier)>0).sort((a,b)=>getRankScore(b)-getRankScore(a));
  const skill=ranked[0]||skills[0];
  if(!skill) {
    document.getElementById("peakMode").textContent="No rank data";
    document.getElementById("peakRank").textContent="Unavailable";
    document.getElementById("peakDivision").textContent="";
    document.getElementById("peakMMR").textContent=DASH;
    document.getElementById("peakRecord").textContent="No historical record is available yet.";
    document.getElementById("peakMatches").textContent=DASH;
    document.getElementById("peakStreak").textContent=DASH;
    document.getElementById("peakEmblem").replaceChildren(rankBadgeImage(0));
    return;
  }
  document.getElementById("peakMode").textContent=playlistName(skill.Playlist);
  document.getElementById("peakRank").textContent=rankName(skill.Tier);
  document.getElementById("peakDivision").textContent=divisionName(skill);
  document.getElementById("peakMMR").textContent=displayMMR(skill);
  document.getElementById("peakRecord").textContent="Historical record not available. Showing current rank.";
  document.getElementById("peakMatches").textContent=formatNumber(skill.MatchesPlayed);
  document.getElementById("peakStreak").textContent=formatStreak(skill.WinStreak);
  document.getElementById("peakEmblem").replaceChildren(rankBadgeImage(Number(skill.Tier)));
}
function updateRewards(data) {
  const levels=data&&data.RewardLevels;
  document.getElementById("rewardLevel").textContent=
    levels&&levels.SeasonLevel!==undefined?formatNumber(levels.SeasonLevel):DASH;
  document.getElementById("rewardWins").textContent=
    levels&&levels.SeasonLevelWins!==undefined?formatNumber(levels.SeasonLevelWins):DASH;
}
function renderSkills(skills,data) {
  const mainModes=document.getElementById("mainModes");
  mainModes.replaceChildren();

  const sorted=skills.slice().sort((a,b)=>Number(a.Playlist)-Number(b.Playlist));
  const byPlaylist=new Map();
  sorted.forEach(skill=>byPlaylist.set(Number(skill.Playlist),skill));

  mainPlaylistIDs.forEach((id,index)=>{
    const skill=byPlaylist.get(id);
    mainModes.appendChild(skill?makeModeCard(skill,index):makeUnavailableCard(playlistName(id),index));
  });

  const peaks=Array.isArray(data.HistoricalPeaks)?data.HistoricalPeaks:[];
  const validPeaks=peaks.filter(peak=>
    [10,11,13].includes(Number(peak.playlist_id))&&Number(peak.tier)>0
  );
  if(validPeaks.length) {
    validPeaks.sort((a,b)=>getPeakScore(b)-getPeakScore(a));
    const best=validPeaks[0];
    updateFeatured(best,byPlaylist.get(Number(best.playlist_id)));
  } else {
    updateFeaturedFallback(sorted);
  }
  updateRewards(data);
}

/* ---------- Loading: the dashboard is revealed only when BOTH the Katana
   animation has reached the top AND the first stats request has finished. ---------- */
const katanaFinished=new Promise(resolve=>{
  const mover=document.getElementById("katanaMover");
  if(!mover) { resolve(); return; }
  if(reduceMotion) { setTimeout(resolve,700); return; }
  let done=false;
  const finish=()=>{ if(!done) { done=true; resolve(); } };
  mover.addEventListener("animationend",e=>{ if(e.animationName==="katanaRise") finish(); });
  setTimeout(finish,KATANA_MS+1200); /* safety net */
});
let initialLoadFinished=false;
async function finishInitialLoading() {
  if(initialLoadFinished) return;
  initialLoadFinished=true;
  await katanaFinished;
  const loader=document.getElementById("loadingScreen");
  document.body.classList.add("revealed");
  if(loader) {
    loader.classList.add("loader-hidden");
    loader.setAttribute("aria-hidden","true");
  }
}
async function loadStats(initial=false) {
  const button=document.getElementById("refresh");
  const status=document.getElementById("status");
  const error=document.getElementById("error");
  button.disabled=true;
  status.textContent="Fetching player statistics...";
  error.replaceChildren();

  try {
    const response=await fetch("/get-skills?playerId="+encodeURIComponent(PLAYER_ID),{cache:"no-store"});
    if(!response.ok) {
      let message="API returned HTTP "+response.status;
      try { const body=await response.json(); if(body.error) message=body.error; } catch (_) {}
      throw new Error(message);
    }
    const data=await response.json();
    if(!Array.isArray(data.Skills)) throw new Error("The API response did not contain a Skills list.");
    renderSkills(data.Skills,data);
    status.textContent="Updated "+new Date().toLocaleTimeString()+" \u00b7 "+data.Skills.length+" playlists loaded";
  } catch(err) {
    error.appendChild(createElement("div","error","Could not load statistics: "+err.message));
    status.textContent="Statistics unavailable. Try refreshing.";
  } finally {
    button.disabled=false;
    if(initial) await finishInitialLoading();
  }
}

async function loadProfile() {
  try {
    const response=await fetch("/player-profile",{cache:"default"});
    if(!response.ok) return;
    const info=await response.json();
    if(info.name) document.getElementById("playerName").textContent=info.name;
    if(info.avatar) {
      const img=document.getElementById("avatarImg");
      img.style.display="";
      img.src=info.avatar;
    }
  } catch (_) { /* keep the built-in name and avatar */ }
}

initAppearance();
initSocials();
loadProfile();
document.getElementById("refresh").addEventListener("click",()=>loadStats(false));
loadStats(true);
</script>
</body>
</html>`

func main() {
	app := &App{
		egs:       rlapi.NewEGS(),
		authState: "not_authenticated",
	}
	app.restoreAuth()

	limiter := newUnlockLimiter()
	mux := http.NewServeMux()

	dashboardHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, dashboardHTML)
	}

	mux.HandleFunc("GET /", dashboardHandler)
	mux.HandleFunc("GET /stats", dashboardHandler)
	mux.HandleFunc("GET /player-profile", playerProfileHandler)

	mux.Handle("GET /badges/", http.StripPrefix(
		"/badges/",
		http.FileServer(http.Dir("./badge")),
	))

	// Theme artwork (katana, backgrounds, peak-card decorations).
	mux.Handle("GET /assets/", assetsHandler())

	// Secret-key check for the Kaoruko theme (key lives in THEME_SECRET_CODE).
	mux.HandleFunc("POST /unlock-theme", themeUnlockHandler(limiter))

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		connected := app.rpc != nil && app.rpc.IsConnected()
		app.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]bool{
			"online": true, "authenticated": connected,
		})
	})

	mux.HandleFunc("GET /auth/start", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		device, err := app.egs.AuthenticateWithDevice()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		app.mu.Lock()
		app.device = device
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
		if device == nil || app.authState != "awaiting_authorization" {
			app.mu.Unlock()
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Start authentication first"})
			return
		}
		app.authState = "processing"
		app.mu.Unlock()

		go func() {
			token, err := app.egs.WaitForDeviceAuthorization(device)
			if err == nil {
				err = app.acceptToken(token)
			}
			app.mu.Lock()
			defer app.mu.Unlock()
			app.device = nil
			if err != nil {
				app.authState = "failed"
				app.authError = err.Error()
				return
			}
			app.authState = "authenticated"
			app.authError = ""
		}()
		writeJSON(w, http.StatusOK, map[string]string{"status": "processing"})
	}))

	mux.HandleFunc("GET /auth/status", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		defer app.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{
			"status": app.authState, "error": app.authError,
		})
	}))

	mux.HandleFunc("GET /get-skills", func(w http.ResponseWriter, r *http.Request) {
		playerID := strings.TrimSpace(r.URL.Query().Get("playerId"))
		if playerID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "No player ID specified"})
			return
		}
		if _, _, err := rlapi.ParsePlayerID(playerID); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid player ID"})
			return
		}

		app.mu.Lock()
		if err := app.ensureAuthLocked(); err != nil {
			app.mu.Unlock()
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		result, err := app.rpc.GetPlayerSkill(ctx, rlapi.PlayerID(playerID))
		cancel()
		app.mu.Unlock()

		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}

		peaks := recordAndLoadPeaks(playerID, result.Skills)
		raw, err := json.Marshal(result)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not encode player statistics"})
			return
		}
		var response map[string]json.RawMessage
		if err := json.Unmarshal(raw, &response); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not prepare player statistics"})
			return
		}
		peaksJSON, err := json.Marshal(peaks)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not encode historical peaks"})
			return
		}
		response["HistoricalPeaks"] = peaksJSON
		writeJSON(w, http.StatusOK, response)
	})

	mux.HandleFunc("GET /get-rank", func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		defer app.mu.Unlock()
		if err := app.ensureAuthLocked(); err != nil {
			writeText(w, http.StatusServiceUnavailable, "Rank unavailable: authentication error")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		result, err := app.rpc.GetPlayerSkill(ctx, rlapi.PlayerID(rankPlayerID))
		if err != nil {
			writeText(w, http.StatusBadGateway, "Rank unavailable: Rocket League API error")
			return
		}

		var ones, twos rlapi.Skill
		foundOnes, foundTwos := false, false
		for _, skill := range result.Skills {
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
		writeText(w, http.StatusOK, fmt.Sprintf("1s: %s | 2s: %s", onesText, twosText))
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf("Rocket League API listening on port %s", port)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}
