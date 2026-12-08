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

const dashboardHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="theme-color" content="#050505">
<title>Rocket League Stats</title>
<script>
window.cakeFallback=function(img){
  var list=["/assets/loader-cake.webp","/assets/loader-cake.jpeg","/assets/loader-cake.jpg","/assets/loader-cake.JPG","/assets/loader-cake.JPEG"];
  var n=+(img.dataset.n||0);
  if(n<list.length){ img.dataset.n=n+1; img.src=list[n]; if(n>=1) img.classList.add("photo"); }
  else { img.onerror=null; img.style.display="none"; var f=img.parentNode.querySelector(".cake-fallback"); if(f) f.style.display="block"; }
};
</script>
<script>
/* Apply the saved theme before first paint so there is no flash. */
(function(){
  var t="bw";
  try{
    var list=(sessionStorage.getItem("rlUnlockedThemes")||"").split(",");
    if(sessionStorage.getItem("rlThemeUnlocked")==="1") list.push("kaoruko");
    var want=sessionStorage.getItem("rlTheme");
    if((want==="kaoruko"||want==="naruto") && list.indexOf(want)>=0) t=want;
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
  --bg:#e6d0d6; --panel:rgba(240,222,228,.60); --panel2:rgba(231,206,215,.66);
  --border:#cfa9b5; --border-hover:#b97d92; --feature-border:#bf8a9b;
  --text:#3b2530; --muted:#7a5a66; --accent:#a8455f; --accent-dark:#fff7f9;
  --glow:#e0bac5; --feature-glow:rgba(200,120,146,.28); --avatar-start:#e9c9d2;
  --shadow:rgba(120,60,80,.18); --shadow-strong:rgba(120,60,80,.34);
  --error-bg:#f6d7dd; --error-border:#d58b9b; --error-text:#6f2535;
  --ok-bg:#f0dde3; --ok-border:#b97d92; --ok-text:#3b2530;
}
/* Theme 3: hidden dark theme with moving background */
:root[data-theme="naruto"] {
  color-scheme:dark;
  --bg:#030303; --panel:rgba(10,10,10,.55); --panel2:rgba(22,22,22,.60);
  --border:#2a2a2a; --border-hover:#8a8a8a; --feature-border:#666666;
  --text:#f6f6f6; --muted:#a0a0a0; --accent:#ffffff; --accent-dark:#080808;
  --glow:#1d0b06; --feature-glow:rgba(255,120,40,.12); --avatar-start:#2b2b2b;
  --shadow:rgba(0,0,0,.5); --shadow-strong:rgba(0,0,0,.82);
  --error-bg:#2b1416; --error-border:#7a3a40; --error-text:#ffd9dc;
  --ok-bg:#1d1d1d; --ok-border:#6e6e6e; --ok-text:#f4f4f4;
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
  background-image:linear-gradient(rgba(70,36,50,.20),rgba(70,36,50,.20)),url("/assets/bg-kaoruko.jpg");
  background-size:auto,cover; background-position:0 0,15% 100%;
}
@media(max-aspect-ratio:1/1) {
  .bg-bw { background-size:auto,cover; background-position:0 0,center bottom; }
}
.bg-naruto {
  inset:-4%;
  background-image:linear-gradient(rgba(0,0,0,.12),rgba(0,0,0,.12)),url("/assets/bg-blackwhite.jpg");
  background-size:auto,auto 100%; background-position:0 0,right bottom;
}
.bg-naruto::after {
  content:""; position:absolute; inset:0; mix-blend-mode:screen;
  background:radial-gradient(ellipse at 72% 105%,rgba(255,110,30,.28),transparent 58%),
    radial-gradient(ellipse at 18% 110%,rgba(255,70,20,.14),transparent 55%);
}
@media(max-aspect-ratio:1/1) {
  .bg-naruto { background-size:auto,cover; background-position:0 0,center bottom; }
}
:root[data-theme="bw"] .bg-bw { opacity:1; }
:root[data-theme="kaoruko"] .bg-kaoruko { opacity:1; }
:root[data-theme="naruto"] .bg-naruto { opacity:1; animation:narutoDrift 28s ease-in-out infinite alternate; }
:root[data-theme="naruto"] .bg-naruto::after { animation:flameGlow 3.4s ease-in-out infinite alternate; }
@keyframes narutoDrift { from { transform:scale(1) translate(0,0); } to { transform:scale(1.07) translate(-1.5%,-1%); } }
@keyframes flameGlow { 0% { opacity:.55; } 35% { opacity:1; } 60% { opacity:.7; } 100% { opacity:.95; } }
#embers {
  position:fixed; inset:0; width:100%; height:100%; z-index:0; pointer-events:none;
  opacity:0; transition:opacity 800ms ease;
}
#embers.on { opacity:1; }

main { position:relative; z-index:1; width:min(1050px,100%); margin:auto; padding:35px 20px 60px; }
header { text-align:center; margin-bottom:18px; position:relative; }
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
  display:inline-flex; align-items:center; justify-content:center;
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
.header-top { display:flex; flex-wrap:wrap; align-items:center; justify-content:space-between; gap:8px; margin-bottom:22px; }
.header-left { display:flex; gap:8px; }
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
:root[data-theme="bw"] .peak-art-bw { opacity:.14; mix-blend-mode:screen; }
:root[data-theme="kaoruko"] .peak-art-kaoruko { opacity:.15; mix-blend-mode:multiply; }
:root[data-theme="naruto"] .peak-art-naruto { opacity:.16; mix-blend-mode:screen; }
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
.swatch-kaoruko { background:linear-gradient(135deg,#e6d0d6 50%,#b97d92 50%); }
.swatch-naruto { background:linear-gradient(135deg,#050505 50%,#c8121b 50%); }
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
.brand-icon {
  display:block; width:24px; height:24px; flex-shrink:0; background:currentColor;
  -webkit-mask:var(--icon) center/contain no-repeat; mask:var(--icon) center/contain no-repeat;
}
.social-text { display:flex; flex-direction:column; gap:2px; min-width:0; }
.social-text small { color:var(--muted); font-size:12px; font-weight:600; overflow-wrap:anywhere; }

/* Theme-switch effects: a full-screen canvas (one big cartoon fire / pink ribbon) */
#fxCanvas { position:fixed; inset:0; width:100%; height:100%; z-index:10001; pointer-events:none; display:none; }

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
.loader-title { color:var(--lt,#f4f4f4); font-size:16px; font-weight:850; letter-spacing:.2em; }
.loader-subtitle { color:var(--ls,#8d8d8d); font-size:12px; margin-top:9px; }
/* Loading-screen variants follow the active theme */
.loader-variant { position:absolute; inset:0; display:none; }
:root[data-theme="bw"] .v-bw,
:root[data-theme="kaoruko"] .v-kaoruko,
:root[data-theme="naruto"] .v-naruto { display:block; }
:root[data-theme="kaoruko"] #loadingScreen {
  background:radial-gradient(ellipse at 50% 48%,#f0dde2 0%,#d8b6c1 75%); --lt:#5a3342; --ls:#85606d;
}
:root[data-theme="naruto"] #loadingScreen { background:#000; --lt:#f4f4f4; --ls:#8a8a8a; }
.loader-clock {
  position:absolute; width:0; height:0; overflow:hidden; visibility:hidden;
  animation:loaderClock 2.8s linear forwards;
}
@keyframes loaderClock { from { opacity:0; } to { opacity:.01; } }
/* cake */
.cake-stage { position:absolute; left:50%; top:44%; width:min(64vw,300px); aspect-ratio:1; transform:translate(-50%,-50%); }
.cake-ring { position:absolute; left:-9px; top:-9px; width:calc(100% + 18px); height:calc(100% + 18px); }
.ring-bg { fill:none; stroke:rgba(168,69,95,.22); stroke-width:1.6; }
.ring-fg {
  fill:none; stroke:#a8455f; stroke-width:2; stroke-linecap:round;
  stroke-dasharray:296; stroke-dashoffset:296; animation:ringFill 2.8s linear forwards;
}
.cake-img {
  position:absolute; inset:10%; width:80%; height:80%; object-fit:contain;
  filter:drop-shadow(0 14px 14px rgba(110,55,75,.35));
  animation:cakeIn .9s cubic-bezier(.2,.8,.2,1) both,cakeFloat 3.2s ease-in-out .9s infinite;
}
/* only used if the old photo (with background) has to be loaded instead of the cut-out */
.cake-img.photo { inset:0; width:100%; height:100%; border-radius:50%; object-fit:cover; filter:none; box-shadow:0 14px 34px rgba(110,55,75,.32); }
/* drawn cake, shown only if no cake image could be loaded */
.cake-fallback {
  position:absolute; inset:0; width:100%; height:100%; display:none; border-radius:50%;
  box-shadow:0 14px 34px rgba(110,55,75,.32);
  animation:cakeIn .9s cubic-bezier(.2,.8,.2,1) both,cakeFloat 3.2s ease-in-out .9s infinite;
}
.sparkle { position:absolute; color:#a8455f; font-size:18px; opacity:0; animation:twinkle 1.8s ease-in-out infinite; }
.sp1 { left:-14%; top:12%; } .sp2 { right:-10%; top:4%; animation-delay:.5s; font-size:14px; }
.sp3 { right:-16%; bottom:18%; animation-delay:1s; } .sp4 { left:-8%; bottom:6%; animation-delay:.3s; font-size:13px; }
.sp5 { left:46%; top:-16%; animation-delay:.8s; font-size:15px; }
@keyframes ringFill { to { stroke-dashoffset:0; } }
@keyframes cakeIn { from { opacity:0; transform:scale(.6); } to { opacity:1; transform:scale(1); } }
@keyframes cakeFloat {
  0%,100% { transform:translateY(0) rotate(-1.5deg); }
  50% { transform:translateY(-8px) rotate(1.5deg); }
}
@keyframes twinkle { 0%,100% { opacity:0; transform:scale(.5); } 50% { opacity:1; transform:scale(1.2); } }
/* Naruto loader: Substitution Jutsu */
#loadingScreen.jutsu-covered { background:transparent !important; }
#loadingScreen.jutsu-burst .loader-text { opacity:0; transition:opacity .25s ease; }
.jutsu-stage { position:absolute; inset:0; overflow:hidden; }
.jutsu-center { position:absolute; left:0; right:0; top:0; bottom:8vh; display:grid; place-items:center; }
.jutsu-center > * { grid-area:1/1; }
.jutsu-spot {
  width:min(130vmin,980px); aspect-ratio:1; opacity:0; pointer-events:none;
  background:radial-gradient(closest-side,rgba(255,255,255,.10),rgba(255,255,255,.035) 55%,transparent 100%);
}
.jutsu-halo {
  width:min(80vmin,560px); aspect-ratio:1; opacity:0; pointer-events:none;
  background:radial-gradient(closest-side,rgba(196,18,30,.30),rgba(120,8,16,.10) 55%,transparent 100%);
}
.jutsu-canvas { position:absolute; inset:0; width:100%; height:100%; display:block; pointer-events:none; }
.jutsu-log {
  display:block; height:min(56vh,470px); width:auto; aspect-ratio:200/480; overflow:visible;
  opacity:0; will-change:transform,opacity;
}
@supports (height:1dvh) { .jutsu-log { height:min(56dvh,470px); } }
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

@media(max-width:700px) {
  main { padding:27px 13px 45px; }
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
  .art-smoke,.cake-img,.cake-fallback,.sparkle,.loader-clock { animation:none; }
  .ring-fg { animation:none; stroke-dashoffset:0; }
  .jutsu-log { opacity:1; }
  .jutsu-spot { opacity:.7; }
  .jutsu-canvas { display:none; }
  .sparkle { opacity:.8; }
  :root[data-theme="naruto"] .bg-naruto,:root[data-theme="naruto"] .bg-naruto::after { animation:none; }
  .revealed .reveal-item,.revealed .featured.reveal-item,.revealed .featured::before,.shake { animation:none; }
  .card,.reward-box { transition:none; }
  .card:hover,.reward-box:hover { transform:none; }
}
</style>
<noscript><style>.reveal-item{opacity:1 !important}#loadingScreen{display:none}</style></noscript>
</head>
<body>
<div id="loadingScreen" role="status" aria-live="polite">
  <div class="loader-clock" id="loaderClock" aria-hidden="true"></div>
  <div class="loader-variant v-bw">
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
  </div>
  <div class="loader-variant v-kaoruko" aria-hidden="true">
    <div class="cake-stage">
      <svg class="cake-ring" viewBox="0 0 100 100"><circle class="ring-bg" cx="50" cy="50" r="47"/><circle class="ring-fg" cx="50" cy="50" r="47" transform="rotate(-90 50 50)"/></svg>
      <!-- Uses the cut-out loader-cake.png; falls back to webp / jpeg / jpg photo, then to the drawn cake below. -->
      <img class="cake-img" src="/assets/loader-cake.png" alt="" decoding="async" onerror="cakeFallback(this)">
      <svg class="cake-fallback" viewBox="0 0 100 100" aria-hidden="true">
        <circle cx="50" cy="50" r="50" fill="#f6dbe3"/>
        <ellipse cx="50" cy="80" rx="35" ry="5" fill="#d9a3b3"/>
        <rect x="22" y="56" width="56" height="23" rx="5" fill="#fff4f7" stroke="#a8455f" stroke-width="1.6"/>
        <rect x="23" y="65" width="54" height="5" fill="#f4a9bd"/>
        <rect x="32" y="40" width="36" height="17" rx="4" fill="#fff4f7" stroke="#a8455f" stroke-width="1.6"/>
        <path d="M32 44H68V46q-4 8-9 0q-4 8-9 0q-4 8-9 0q-4 8-9 0z" fill="#f4a9bd"/>
        <circle cx="41" cy="39" r="4" fill="#e0405f" stroke="#a8455f" stroke-width="1"/>
        <circle cx="59" cy="39" r="4" fill="#e0405f" stroke="#a8455f" stroke-width="1"/>
        <rect x="48" y="27" width="4" height="12" rx="1" fill="#a8455f"/>
        <ellipse cx="50" cy="23" rx="3" ry="4.5" fill="#ffc233"/>
      </svg>
      <span class="sparkle sp1">&#10022;</span><span class="sparkle sp2">&#10022;</span><span class="sparkle sp3">&#10022;</span><span class="sparkle sp4">&#10022;</span><span class="sparkle sp5">&#10022;</span>
    </div>
  </div>
  <div class="loader-variant v-naruto" aria-hidden="true">
    <div class="jutsu-stage" id="jutsuStage">
      <div class="jutsu-center"><div class="jutsu-spot" id="jutsuSpot"></div><div class="jutsu-halo" id="jutsuHalo"></div></div>
      <canvas class="jutsu-canvas" id="jutsuBack"></canvas>
      <div class="jutsu-center">
        <svg class="jutsu-log" id="jutsuLog" viewBox="0 0 200 480" xmlns="http://www.w3.org/2000/svg" focusable="false">
          <defs>
            <path id="jlBody" d="M29 72 C26 140 34 210 30 280 C27 340 33 390 31 424 C52 448 148 448 169 424 C172 380 166 330 170 270 C173 200 166 130 171 72 Z"/>
            <clipPath id="jlClip"><use href="#jlBody"/></clipPath>
            <linearGradient id="jlBase" x1="0" x2="1" y1="0" y2="0">
              <stop offset="0" stop-color="#2e1f10"/><stop offset=".15" stop-color="#6b4a2c"/>
              <stop offset=".38" stop-color="#a07a4e"/><stop offset=".62" stop-color="#7a5532"/>
              <stop offset=".85" stop-color="#4a3119"/><stop offset="1" stop-color="#24170b"/>
            </linearGradient>
            <linearGradient id="jlShade" x1="0" x2="1" y1="0" y2="0">
              <stop offset="0" stop-color="#000" stop-opacity=".65"/><stop offset=".22" stop-color="#000" stop-opacity=".05"/>
              <stop offset=".4" stop-color="#fff" stop-opacity=".10"/><stop offset=".62" stop-color="#000" stop-opacity=".18"/>
              <stop offset=".85" stop-color="#000" stop-opacity=".55"/><stop offset="1" stop-color="#000" stop-opacity=".8"/>
            </linearGradient>
            <linearGradient id="jlTopAO" x1="0" x2="0" y1="0" y2="1">
              <stop offset="0" stop-color="#000" stop-opacity=".6"/><stop offset="1" stop-color="#000" stop-opacity="0"/>
            </linearGradient>
            <linearGradient id="jlBotAO" x1="0" x2="0" y1="0" y2="1">
              <stop offset="0" stop-color="#000" stop-opacity="0"/><stop offset="1" stop-color="#000" stop-opacity=".6"/>
            </linearGradient>
            <radialGradient id="jlTop" cx=".5" cy=".5" r=".6">
              <stop offset="0" stop-color="#e6c48e"/><stop offset=".7" stop-color="#c79b60"/><stop offset="1" stop-color="#9a6e3c"/>
            </radialGradient>
            <linearGradient id="jlRim" x1="0" x2="1" y1="0" y2="1">
              <stop offset="0" stop-color="#5a3f23"/><stop offset="1" stop-color="#1e130a"/>
            </linearGradient>
            <linearGradient id="jlTopLight" x1="0" x2="1" y1="0" y2="1">
              <stop offset="0" stop-color="#fff" stop-opacity=".16"/><stop offset=".6" stop-color="#fff" stop-opacity="0"/>
            </linearGradient>
            <radialGradient id="jlGlow" cx=".5" cy=".5" r=".5">
              <stop offset="0" stop-color="#c4121e" stop-opacity=".45"/><stop offset="1" stop-color="#c4121e" stop-opacity="0"/>
            </radialGradient>
            <filter id="jlBark" x="0" y="0" width="100%" height="100%" color-interpolation-filters="sRGB">
              <feTurbulence type="fractalNoise" baseFrequency="0.07 0.014" numOctaves="5" seed="11" result="t"/>
              <feColorMatrix in="t" type="matrix" values="0 0 0 0 0  0 0 0 0 0  0 0 0 0 0  1.8 0 0 0 -0.35" result="bump"/>
              <feDiffuseLighting in="bump" surfaceScale="4" diffuseConstant="1.15" lighting-color="#ffe9cc" result="lit">
                <feDistantLight azimuth="200" elevation="50"/>
              </feDiffuseLighting>
              <feBlend in="lit" in2="SourceGraphic" mode="multiply" result="m"/>
              <feTurbulence type="fractalNoise" baseFrequency="0.03 0.02" numOctaves="3" seed="3" result="t2"/>
              <feColorMatrix in="t2" type="matrix" values="0 0 0 0 0.12  0 0 0 0 0.07  0 0 0 0 0.03  0 0 0 .9 -.25" result="stain"/>
              <feMerge><feMergeNode in="m"/><feMergeNode in="stain"/></feMerge>
            </filter>
            <filter id="jlWarp" x="-5%" y="-20%" width="110%" height="140%">
              <feTurbulence type="fractalNoise" baseFrequency="0.05" numOctaves="2" seed="5" result="w"/>
              <feDisplacementMap in="SourceGraphic" in2="w" scale="5" xChannelSelector="R" yChannelSelector="G"/>
            </filter>
            <g id="jlCracks" fill="none" stroke-linecap="round">
              <path d="M52 96 C49 140 56 175 51 222 C48 262 55 300 50 352"/>
              <path d="M74 100 C77 150 71 190 76 240 C79 280 72 330 76 398"/>
              <path d="M98 104 C95 160 101 200 97 262 C94 320 100 370 97 430"/>
              <path d="M122 102 C126 150 119 205 124 250 C128 300 121 350 125 420"/>
              <path d="M146 98 C143 140 150 190 146 240 C143 290 149 340 146 410"/>
              <path d="M64 150 C62 170 66 185 63 205"/>
              <path d="M110 300 C113 320 108 338 112 362"/>
              <path d="M136 170 C134 190 138 204 135 226"/>
              <path d="M86 340 C88 356 84 370 87 388"/>
            </g>
          </defs>
          <ellipse cx="100" cy="440" rx="92" ry="13" fill="url(#jlGlow)"/>
          <g clip-path="url(#jlClip)">
            <rect x="20" y="60" width="160" height="400" fill="url(#jlBase)" filter="url(#jlBark)"/>
            <use href="#jlCracks" stroke="#c89a64" stroke-width="1" opacity=".22" transform="translate(2 0)"/>
            <use href="#jlCracks" stroke="#0f0803" stroke-width="2.2" opacity=".7"/>
            <g transform="translate(78 238)">
              <ellipse rx="14" ry="20" fill="#2a1b0d"/>
              <ellipse rx="10.5" ry="15" fill="none" stroke="#6e4c2b" stroke-width="1.2"/>
              <ellipse rx="6.5" ry="10" fill="none" stroke="#8a6238" stroke-width="1"/>
              <ellipse rx="2.5" ry="4" fill="#120a04"/>
              <path d="M-12 -10 C-8 -18 4 -19 10 -15" fill="none" stroke="#b58a58" stroke-width="1" opacity=".35"/>
            </g>
            <rect x="20" y="60" width="160" height="400" fill="url(#jlShade)"/>
            <rect x="20" y="78" width="160" height="60" fill="url(#jlTopAO)"/>
            <rect x="20" y="380" width="160" height="70" fill="url(#jlBotAO)"/>
          </g>
          <use href="#jlBody" fill="none" stroke="#140c05" stroke-width="1.6" stroke-linejoin="round"/>
          <ellipse cx="100" cy="72" rx="71" ry="23" fill="url(#jlRim)" stroke="#140c05" stroke-width="1.4"/>
          <ellipse cx="101" cy="72" rx="65" ry="20" fill="url(#jlTop)"/>
          <g fill="none" stroke="#7a5430" filter="url(#jlWarp)">
            <ellipse cx="102" cy="71.5" rx="60" ry="18.4" stroke-width="1.3" opacity=".55"/>
            <ellipse cx="102" cy="71.5" rx="53" ry="16.3" stroke-width=".9" opacity=".5"/>
            <ellipse cx="102" cy="71.5" rx="47" ry="14.4" stroke-width="1.2" opacity=".55"/>
            <ellipse cx="102" cy="71.5" rx="41" ry="12.6" stroke-width=".8" opacity=".5"/>
            <ellipse cx="102" cy="71.5" rx="35" ry="10.7" stroke-width="1.1" opacity=".55"/>
            <ellipse cx="102" cy="71.5" rx="29" ry="8.9" stroke-width=".8" opacity=".5"/>
            <ellipse cx="102" cy="71.5" rx="23" ry="7.1" stroke-width="1" opacity=".55"/>
            <ellipse cx="102" cy="71.5" rx="17" ry="5.2" stroke-width=".8" opacity=".5"/>
            <ellipse cx="102" cy="71.5" rx="11" ry="3.4" stroke-width=".9" opacity=".55"/>
          </g>
          <g fill="none" stroke="#3a2410" stroke-width=".9" opacity=".55" stroke-linecap="round">
            <path d="M102 72 L160 66"/><path d="M102 72 L48 78"/><path d="M102 72 L120 90"/>
          </g>
          <ellipse cx="102" cy="71.5" rx="3" ry="1.2" fill="#4b2f17"/>
          <ellipse cx="101" cy="72" rx="65" ry="20" fill="url(#jlTopLight)"/>
        </svg>
      </div>
      <canvas class="jutsu-canvas" id="jutsuFront"></canvas>
    </div>
  </div>
  <div class="loader-text">
    <div class="loader-title">ROCKET LEAGUE STATS</div>
    <div class="loader-subtitle">Loading your competitive profile...</div>
  </div>
</div>

<div class="bg-layer bg-bw" aria-hidden="true"></div>
<div class="bg-layer bg-kaoruko" aria-hidden="true"></div>
<div class="bg-layer bg-naruto" aria-hidden="true"></div>
<canvas id="embers" aria-hidden="true"></canvas>

<main>
<header>
  <div class="header-top">
  <div class="header-left">
    <button class="theme-toggle" id="themeToggle" type="button" aria-haspopup="dialog">Change Theme</button>
    <button class="social-toggle" id="socialToggle" type="button" aria-haspopup="dialog">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="6" cy="12" r="2.6"/><circle cx="18" cy="6" r="2.6"/><circle cx="18" cy="18" r="2.6"/><path d="M8.3 10.8l7.4-3.6M8.3 13.2l7.4 3.6"/></svg>
      Socials
    </button>
  </div>
  <a class="tracker-link" href="https://rocketleague.tracker.network/rocket-league/profile/epic/db7d4a06fec3433bb3d2248a5c28ba10/overview" target="_blank" rel="noopener noreferrer">
    Tracker.gg Stats <span aria-hidden="true">&#8599;</span>
  </a>
  </div>
  <h1 class="reveal-item" style="--i:0">ROCKET LEAGUE STATS</h1>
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
  <img class="peak-art peak-art-naruto" src="/assets/sharingan.svg" alt="" aria-hidden="true" decoding="async" onerror="this.style.display='none'">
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
        <span class="brand-icon" style="--icon:url(https://cdn.jsdelivr.net/npm/simple-icons@13/icons/twitch.svg)" aria-hidden="true"></span>
        <span class="social-text"><span>Twitch</span><small>il3mrr</small></span>
      </a>
      <a class="social-row" href="https://steamcommunity.com/profiles/76561198841328944" target="_blank" rel="noopener noreferrer">
        <span class="brand-icon" style="--icon:url(https://cdn.jsdelivr.net/npm/simple-icons@13/icons/steam.svg)" aria-hidden="true"></span>
        <span class="social-text"><span>Steam</span><small>SQQP JR.</small></span>
      </a>
      <button class="social-row" id="discordCopy" type="button">
        <span class="brand-icon" style="--icon:url(https://cdn.jsdelivr.net/npm/simple-icons@13/icons/discord.svg)" aria-hidden="true"></span>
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
        <button class="theme-option" type="button" data-theme-choice="kaoruko" aria-pressed="false" hidden><span class="swatch swatch-kaoruko"></span>Secret Theme 1</button>
        <button class="theme-option" type="button" data-theme-choice="naruto" aria-pressed="false" hidden><span class="swatch swatch-naruto"></span>Secret Theme 2</button>
      </div>
      <div class="modal-actions"><button class="secondary-btn" id="pickMore" type="button">Enter a key</button><button class="secondary-btn" id="pickClose" type="button">Close</button></div>
    </div>
  </div>
</div>

<canvas id="fxCanvas" aria-hidden="true"></canvas>

<script>
const PLAYER_ID = "Epic|db7d4a06fec3433bb3d2248a5c28ba10|0";
const DASH = "\u2014";
const LOADER_MS = 2800; /* keep in sync with the 2.8s loader animations in the CSS */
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

/* ---------- Themes: Black & White (bw) plus two hidden themes ---------- */
const SESSION_UNLOCK_KEY = "rlUnlockedThemes";
const SESSION_THEME_KEY = "rlTheme";
const SECRET_THEMES = ["kaoruko","naruto"];
const THEME_COLORS = {bw:"#050505", kaoruko:"#e6d0d6", naruto:"#030303"};

function sessionGet(key) { try { return sessionStorage.getItem(key); } catch (_) { return null; } }
function sessionSet(key,value) { try { sessionStorage.setItem(key,value); } catch (_) {} }
function unlockedThemes() {
  const raw=sessionGet(SESSION_UNLOCK_KEY);
  const list=raw?raw.split(","):[];
  if(sessionGet("rlThemeUnlocked")==="1" && list.indexOf("kaoruko")<0) list.push("kaoruko");
  return list.filter(t=>SECRET_THEMES.indexOf(t)>=0);
}
function unlockTheme(name) {
  const list=unlockedThemes();
  if(list.indexOf(name)<0) list.push(name);
  sessionSet(SESSION_UNLOCK_KEY,list.join(","));
}
function isUnlocked(name) {
  const list=unlockedThemes();
  return name?list.indexOf(name)>=0:list.length>0;
}
function allUnlocked() { return unlockedThemes().length===SECRET_THEMES.length; }
function currentTheme() { return document.documentElement.getAttribute("data-theme")||"bw"; }

function updatePicker() {
  const current=currentTheme();
  document.querySelectorAll("[data-theme-choice]").forEach(btn=>{
    const name=btn.getAttribute("data-theme-choice");
    btn.hidden=name!=="bw" && !isUnlocked(name);
    btn.setAttribute("aria-pressed",name===current?"true":"false");
  });
  const more=document.getElementById("pickMore");
  if(more) more.hidden=allUnlocked();
}
function applyTheme(name) {
  const next=SECRET_THEMES.indexOf(name)>=0 && isUnlocked(name) ? name : "bw";
  document.documentElement.setAttribute("data-theme",next);
  sessionSet(SESSION_THEME_KEY,next);
  const meta=document.querySelector('meta[name="theme-color"]');
  if(meta) meta.setAttribute("content",THEME_COLORS[next]);
  updatePicker();
  syncEmbers();
}

/* ---------- Floating embers (hidden dark theme only) ---------- */
const embersCanvas=document.getElementById("embers");
const embersCtx=embersCanvas.getContext("2d");
let embers=[],embersRAF=0,embersLast=0,embersStop=null,ew=0,eh=0;
function sizeEmbers() {
  const dpr=Math.min(window.devicePixelRatio||1,1.5);
  ew=window.innerWidth; eh=window.innerHeight;
  embersCanvas.width=Math.round(ew*dpr); embersCanvas.height=Math.round(eh*dpr);
  embersCtx.setTransform(dpr,0,0,dpr,0,0);
}
function newEmber(initial) {
  return {x:Math.random()*ew,y:initial?Math.random()*eh:eh+10,vy:18+Math.random()*50,
    r:.8+Math.random()*2.2,ph:Math.random()*6.28,a:.25+Math.random()*.55};
}
function emberFrame(ts) {
  const dt=Math.min(.05,(ts-embersLast)/1000)||.016;
  embersLast=ts;
  embersCtx.clearRect(0,0,ew,eh);
  for(let i=0;i<embers.length;i++) {
    const e=embers[i];
    e.ph+=dt*1.4;
    e.y-=e.vy*dt;
    e.x+=Math.sin(e.ph)*18*dt;
    if(e.y<-10) { embers[i]=newEmber(false); continue; }
    const fade=Math.max(0,Math.min(1,e.y/(eh*.35)));
    embersCtx.fillStyle="rgba(255,"+Math.round(150+e.a*80)+",110,"+(e.a*fade).toFixed(2)+")";
    embersCtx.beginPath();
    embersCtx.arc(e.x,e.y,e.r,0,6.2832);
    embersCtx.fill();
  }
  embersRAF=requestAnimationFrame(emberFrame);
}
function syncEmbers() {
  const on=currentTheme()==="naruto" && !reduceMotion && !document.hidden;
  clearTimeout(embersStop);
  if(on) {
    embersCanvas.classList.add("on");
    if(!embersRAF) {
      sizeEmbers();
      embers=[];
      const count=Math.round(Math.min(60,Math.max(28,ew/22)));
      for(let i=0;i<count;i++) embers.push(newEmber(true));
      embersLast=performance.now();
      embersRAF=requestAnimationFrame(emberFrame);
    }
  } else if(embersRAF) {
    embersCanvas.classList.remove("on");
    embersStop=setTimeout(()=>{ cancelAnimationFrame(embersRAF); embersRAF=0; },900);
  }
}
document.addEventListener("visibilitychange",syncEmbers);
window.addEventListener("resize",()=>{ if(embersRAF) sizeEmbers(); });

/* ---------- Theme-switch effects: one big cartoon fire / pink ribbon ---------- */
function fxSetup() {
  const canvas=document.getElementById("fxCanvas");
  const ctx=canvas.getContext("2d");
  const dpr=Math.min(window.devicePixelRatio||1,1.5);
  const w=window.innerWidth,h=window.innerHeight;
  canvas.width=Math.round(w*dpr); canvas.height=Math.round(h*dpr);
  canvas.style.display="block";
  ctx.setTransform(dpr,0,0,dpr,0,0);
  ctx.lineJoin="round"; ctx.lineCap="round";
  return {canvas,ctx,w,h};
}
const clamp01=v=>Math.max(0,Math.min(1,v));
const easeOut=(u,p)=>1-Math.pow(1-clamp01(u),p||3);
const easeIn=(u,p)=>Math.pow(clamp01(u),p||3);
const easeInOut=u=>{u=clamp01(u);return u<.5?4*u*u*u:1-Math.pow(-2*u+2,3)/2;};

/* Generic runner: calls render(ctx,w,h,t,state) every frame, fires onPeak at SWAP ms. */
function runFx(render,SWAP,DUR,onPeak) {
  return new Promise(resolve=>{
    const {canvas,ctx,w,h}=fxSetup();
    const state={};
    let start=null,fired=false,finished=false;
    const finish=()=>{
      if(finished) return;
      finished=true;
      if(!fired) { fired=true; onPeak(); }
      canvas.style.display="none";
      ctx.clearRect(0,0,w,h);
      resolve();
    };
    setTimeout(finish,DUR+1500);
    function frame(ts) {
      if(finished) return;
      if(start===null) start=ts;
      const t=ts-start;
      ctx.clearRect(0,0,w,h);
      render(ctx,w,h,Math.min(t,DUR),state);
      if(!fired&&t>=SWAP) { fired=true; onPeak(); }
      if(t<DUR) requestAnimationFrame(frame); else finish();
    }
    requestAnimationFrame(frame);
  });
}

/* ===== Naruto: ONE big hand-drawn flame ===== */
const FIRE_RISE=1500,FIRE_HOLD=2100,FIRE_DUR=3200;
/* Every tongue is drawn back-to-front with 5 cel-shaded layers (dark red > red > orange > yellow > hot core). */
const FIRE_LAYERS=[
  {c:"#650803",kw:1,   kh:1},
  {c:"#c9240a",kw:.88, kh:.93},
  {c:"#ff7d12",kw:.72, kh:.83},
  {c:"#ffc62e",kw:.54, kh:.70},
  {c:"#fff0a6",kw:.34, kh:.52}
];
const FIRE_TONGUES=[ /* x = centre, bw = base width (both fractions of screen width), hh = height (fraction of screen height), ln = lean */
  /* back row: darker, taller, fills the sky */
  {x:.08, bw:.30,hh:.84,ln:-.22,ph:1.7,sp:.0030,back:1},
  {x:.34, bw:.30,hh:.98,ln:.16, ph:4.4,sp:.0027,back:1},
  {x:.66, bw:.30,hh:1.02,ln:-.14,ph:.3, sp:.0029,back:1},
  {x:.92, bw:.30,hh:.88,ln:.24, ph:2.9,sp:.0031,back:1},
  /* front row */
  {x:-.02,bw:.34,hh:.52,ln:-.36,ph:.5, sp:.0042},
  {x:1.02,bw:.34,hh:.56,ln:.38, ph:5.2,sp:.0044},
  {x:.15, bw:.34,hh:.70,ln:-.32,ph:2.1,sp:.0036},
  {x:.85, bw:.34,hh:.74,ln:.34, ph:3.3,sp:.0038},
  {x:.30, bw:.38,hh:.88,ln:-.26,ph:4.0,sp:.0031},
  {x:.70, bw:.38,hh:.92,ln:.28, ph:1.2,sp:.0033},
  {x:.41, bw:.32,hh:.78,ln:.24, ph:.9, sp:.0047},
  {x:.59, bw:.32,hh:.82,ln:-.22,ph:2.7,sp:.0045},
  {x:.50, bw:.48,hh:1.06,ln:.10,ph:3.9,sp:.0028}
];
/* one flame tongue: convex left edge, S-curved right edge, hooked tip. Drawn in a mirrored frame when it leans left. */
function tonguePath(ctx,cx,bw,hh,tx,BY) {
  const lean=Math.abs(tx-cx),ty=BY-hh;
  ctx.beginPath();
  ctx.moveTo(-bw/2,BY+6);
  ctx.bezierCurveTo(-bw*.74,BY-hh*.30, -bw*.26+lean*.22,BY-hh*.68, lean,ty);
  ctx.bezierCurveTo(lean+bw*.02,BY-hh*.70, bw*.06+lean*.34,BY-hh*.36, bw*.52,BY+6);
  ctx.closePath();
}
function renderFire(ctx,w,h,t,st) {
  if(!st.embers) {
    st.embers=[];
    for(let i=0;i<14;i++) st.embers.push({x:Math.random(),off:Math.random(),sp:.10+Math.random()*.2,
      r:1.6+Math.random()*2.4,ph:Math.random()*6.28});
  }
  const BY=h+10;
  const wide=Math.min(1.9,Math.max(1,(h/w)*.8));   /* fatter tongues on tall phone screens */
  const up=easeOut(t/FIRE_RISE,2.4),down=easeIn((t-FIRE_HOLD)/(FIRE_DUR-FIRE_HOLD),2.2);
  const G=up*(1-down);
  if(G<=0.003) return;

  ctx.fillStyle="rgba(40,4,0,"+(G*.6).toFixed(3)+")";
  ctx.fillRect(0,0,w,h);
  const glow=ctx.createLinearGradient(0,h,0,h-h*1.0*G);
  glow.addColorStop(0,"rgba(255,110,20,"+(.8*G).toFixed(3)+")");
  glow.addColorStop(1,"rgba(255,70,10,0)");
  ctx.fillStyle=glow; ctx.fillRect(0,0,w,h);

  const lw=Math.max(4,Math.min(8,w*.005));
  ctx.fillStyle=FIRE_LAYERS[0].c;
  ctx.fillRect(0,BY-h*.14*G,w,h*.14*G+20);

  for(const f of FIRE_TONGUES) {
    const cx=f.x*w,bw=f.bw*w*wide,dir=f.ln<0?-1:1;
    for(let L=0;L<FIRE_LAYERS.length;L++) {
      if(f.back&&L>2) continue;            /* back row stays dark red / orange */
      const ly=FIRE_LAYERS[L],tt=t-L*80;
      const hh=f.hh*h*G*ly.kh*(1+.03*Math.sin(tt*f.sp*1.7+f.ph*1.3));
      const sway=Math.sin(tt*f.sp+f.ph)*bw*.12;
      const lean=(Math.abs(f.ln)*bw+dir*sway)*(.55+.45*ly.kw);
      ctx.save();
      ctx.translate(cx,0); ctx.scale(dir,1);
      tonguePath(ctx,0,bw*ly.kw,hh,Math.max(0,lean),BY);
      ctx.fillStyle=ly.c;
      if(L===0) { ctx.lineWidth=lw; ctx.strokeStyle="#240401"; ctx.stroke(); ctx.fill(); }
      else {
        ctx.fill();
        if(L<=2) { ctx.lineWidth=2; ctx.strokeStyle="rgba(50,6,1,.34)"; ctx.stroke(); }
      }
      ctx.restore();
    }
  }

  ctx.fillStyle="#ffe27a";
  for(const e of st.embers) {
    const y=BY-((t*e.sp+e.off*h*1.2)%(h*1.15));
    const x=e.x*w+Math.sin(t*.002+e.ph)*26;
    ctx.globalAlpha=G*clamp01(y/(h*.3))*.85;
    ctx.beginPath(); ctx.arc(x,y,e.r,0,6.2832); ctx.fill();
  }
  ctx.globalAlpha=1;
}
function playFire(onPeak) { return runFx(renderFire,FIRE_RISE,FIRE_DUR,onPeak); }

/* ===== Kaoruko: pink ribbon circles the cake, then wipes into the site ===== */
const fxCake=new Image();
fxCake.src="/assets/loader-cake.png";
const RB_HEAD=1600,RB_RETRACT=2050,RB_EXPAND=2700,RB_DUR=3500,RB_SPLIT=.6;
function ribbonGeom(w,h) {
  const m=Math.min(w,h);
  return {cx:w/2,cy:h/2,R:m*.25,R0:Math.hypot(w,h)*.64,W:Math.max(18,Math.min(42,m*.05)),A:m*.07,th0:Math.PI,
    maxR:Math.hypot(w,h)/2+60};
}
function ribbonPoint(g,s,t,scale) {
  const th=g.th0+s*5*Math.PI;
  let r=g.R;
  if(s<RB_SPLIT) {
    const u=1-s/RB_SPLIT;
    r=g.R+(g.R0-g.R)*Math.pow(u,1.8)+g.A*Math.pow(u,1.1)*Math.sin(s*30-t*.005);
  }
  r*=scale;
  return [g.cx+Math.cos(th)*r,g.cy+Math.sin(th)*r];
}
function drawRibbon(ctx,g,sa,sb,t,scale,taperHead,taperTail) {
  if(sb-sa<.004) return;
  const N=Math.max(8,Math.ceil(300*(sb-sa))),pts=[];
  for(let i=0;i<=N;i++) {
    const s=sa+(sb-sa)*i/N,e=.002;
    const p=ribbonPoint(g,s,t,scale);
    const p1=ribbonPoint(g,Math.max(0,s-e),t,scale),p2=ribbonPoint(g,Math.min(1,s+e),t,scale);
    let nx=-(p2[1]-p1[1]),ny=p2[0]-p1[0];
    const nl=Math.hypot(nx,ny)||1; nx/=nl; ny/=nl;
    const tw=s*5*Math.PI+t*.0035,cs=Math.cos(tw);
    let k=.38+.62*Math.abs(cs);
    if(taperHead) k*=clamp01((sb-s)/.05);
    if(taperTail) k*=clamp01((s-sa)/.05);
    const hw=g.W/2*k;
    pts.push({x:p[0],y:p[1],lx:p[0]+nx*hw,ly:p[1]+ny*hw,rx:p[0]-nx*hw,ry:p[1]-ny*hw,front:cs>0,f:Math.abs(cs)});
  }
  for(let i=0;i<N;i++) {
    const a=pts[i],b=pts[i+1],f=(a.f+b.f)/2;
    const col=a.front?"rgb(255,"+Math.round(150+f*62)+","+Math.round(186+f*46)+")"
                     :"rgb(212,"+Math.round(80+f*34)+","+Math.round(118+f*26)+")";
    ctx.beginPath();
    ctx.moveTo(a.lx,a.ly); ctx.lineTo(b.lx,b.ly); ctx.lineTo(b.rx,b.ry); ctx.lineTo(a.rx,a.ry); ctx.closePath();
    ctx.fillStyle=col; ctx.fill();
    ctx.lineWidth=1; ctx.strokeStyle=col; ctx.stroke();
  }
  ctx.lineWidth=1.4; ctx.strokeStyle="rgba(150,50,80,.75)";
  for(const side of ["l","r"]) {
    ctx.beginPath();
    pts.forEach((p,i)=>{ const x=p[side+"x"],y=p[side+"y"]; if(i) ctx.lineTo(x,y); else ctx.moveTo(x,y); });
    ctx.stroke();
  }
}
function drawCakeIcon(ctx,g,t,a,scale) {
  if(a<=0) return;
  const r=g.R-g.W*.55;
  ctx.save(); ctx.globalAlpha=a;
  ctx.translate(g.cx,g.cy+Math.sin(t*.003)*4); ctx.scale(scale,scale);
  const bg=ctx.createRadialGradient(0,-r*.2,r*.1,0,0,r);
  bg.addColorStop(0,"#fff1f5"); bg.addColorStop(1,"#f6c9d7");
  ctx.fillStyle=bg; ctx.beginPath(); ctx.arc(0,0,r,0,6.2832); ctx.fill();
  if(fxCake.complete&&fxCake.naturalWidth) {
    const iw=r*1.45,ih=iw*fxCake.naturalHeight/fxCake.naturalWidth;
    ctx.drawImage(fxCake,-iw/2,-ih/2,iw,ih);
  }
  ctx.restore();
}
function renderRibbon(ctx,w,h,t,st) {
  const g=ribbonGeom(w,h);
  const head=easeOut(t/RB_HEAD,2.2);
  const tail=RB_SPLIT*easeInOut((t-RB_HEAD)/(RB_RETRACT-RB_HEAD));
  const exp=t<RB_EXPAND?easeIn((t-RB_RETRACT)/(RB_EXPAND-RB_RETRACT),2.6):1;
  const rev=easeInOut((t-RB_EXPAND)/(RB_DUR-RB_EXPAND));
  const ringR=g.R+(g.maxR-g.R)*exp;
  const wash=.5*easeOut(t/900,2)*(1-easeIn((t-RB_RETRACT)/300,1));

  if(t<RB_EXPAND) {
    ctx.fillStyle="rgba(44,14,26,"+Math.max(0,wash).toFixed(3)+")";
    ctx.fillRect(0,0,w,h);
  }
  const cakeA=clamp01((head-.35)/.3)*(1-clamp01((t-RB_EXPAND+120)/260));
  if(t>=RB_RETRACT&&t<RB_EXPAND) {
    /* the ring becomes a pink disc that swallows the screen */
    const grd=ctx.createRadialGradient(g.cx,g.cy,0,g.cx,g.cy,ringR);
    grd.addColorStop(0,"#fde6ed"); grd.addColorStop(1,"#f2bccd");
    ctx.fillStyle=grd; ctx.beginPath(); ctx.arc(g.cx,g.cy,ringR,0,6.2832); ctx.fill();
  }
  if(t>=RB_EXPAND) {
    /* full pink screen with a growing hole that reveals the new theme */
    const hole=g.R*.2+(g.maxR-g.R*.2)*rev;
    ctx.fillStyle="#f2bccd"; ctx.fillRect(0,0,w,h);
    ctx.globalCompositeOperation="destination-out";
    ctx.beginPath(); ctx.arc(g.cx,g.cy,hole,0,6.2832); ctx.fill();
    ctx.globalCompositeOperation="source-over";
    if(rev<.98) drawRibbon(ctx,g,RB_SPLIT,1,t,hole/g.R,false,false);
    return;
  }
  const iconScale=t<RB_RETRACT?.82+.18*easeOut((head-.35)/.4,3):1+.04*exp;
  drawCakeIcon(ctx,g,t,cakeA,iconScale);
  if(t<RB_RETRACT) drawRibbon(ctx,g,tail,head,t,1,head<.999,tail>.002);
  else drawRibbon(ctx,g,RB_SPLIT,1,t,ringR/g.R,false,false);
}
function playRibbon(onPeak) { return runFx(renderRibbon,RB_EXPAND,RB_DUR,onPeak); }
let fxBusy=false;
function switchTheme(name) {
  if(name===currentTheme()||fxBusy) return;
  if(reduceMotion || SECRET_THEMES.indexOf(name)<0) { applyTheme(name); return; }
  fxBusy=true;
  const effect=name==="naruto"?playFire:playRibbon;
  effect(()=>applyTheme(name)).then(()=>{ fxBusy=false; });
}

/* ---------- Theme popup ---------- */
const themeModal=document.getElementById("themeModal");
const unlockView=document.getElementById("unlockView");
const pickView=document.getElementById("pickView");
const unlockForm=document.getElementById("unlockForm");
const secretKey=document.getElementById("secretKey");
const unlockMessage=document.getElementById("unlockMessage");
const unlockSubmit=document.getElementById("unlockSubmit");
let lastFocus=null;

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
function showThemeView(view) {
  unlockView.hidden=view!=="unlock";
  pickView.hidden=view!=="pick";
  unlockMessage.hidden=true;
  secretKey.value="";
  if(view==="pick") updatePicker();
  setTimeout(()=>{
    const target=view==="pick"?pickView.querySelector("[data-theme-choice]:not([hidden])"):secretKey;
    if(target) target.focus();
  },60);
}
function openThemeModal() {
  lastFocus=document.activeElement;
  themeModal.classList.add("open");
  themeModal.setAttribute("aria-hidden","false");
  document.body.classList.add("modal-open");
  showThemeView(isUnlocked()?"pick":"unlock");
}
function closeThemeModal() {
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
      let data={};
      try { data=await response.json(); } catch (_) {}
      const theme=SECRET_THEMES.indexOf(data.theme)>=0?data.theme:"kaoruko";
      unlockTheme(theme);
      closeThemeModal();
      switchTheme(theme);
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
  const view=unlockView.hidden?pickView:unlockView;
  return Array.prototype.slice.call(view.querySelectorAll("button,input")).filter(el=>!el.disabled&&el.offsetParent!==null);
}
function initAppearance() {
  try { localStorage.removeItem("rlStatsAppearance"); } catch (_) {}
  applyTheme(currentTheme());

  document.getElementById("themeToggle").addEventListener("click",openThemeModal);
  document.getElementById("unlockCancel").addEventListener("click",()=>{
    if(isUnlocked()) showThemeView("pick"); else closeThemeModal();
  });
  document.getElementById("pickMore").addEventListener("click",()=>showThemeView("unlock"));
  document.getElementById("pickClose").addEventListener("click",closeThemeModal);
  unlockForm.addEventListener("submit",submitSecret);
  document.querySelectorAll("[data-theme-choice]").forEach(btn=>{
    btn.addEventListener("click",()=>{
      const name=btn.getAttribute("data-theme-choice");
      closeThemeModal();
      switchTheme(name);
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

/* ---------- Naruto loader: Substitution Jutsu (replaces the old Sharingan loader) ---------- */
const substitutionLoader=(function(){
  const api={active:false,finish:function(cb){ if(cb) cb(); return Promise.resolve(); }};
  const loader=document.getElementById("loadingScreen");
  const cvBack=document.getElementById("jutsuBack");
  const cvFront=document.getElementById("jutsuFront");
  const logEl=document.getElementById("jutsuLog");
  const spotEl=document.getElementById("jutsuSpot");
  const haloEl=document.getElementById("jutsuHalo");
  const stageEl=document.getElementById("jutsuStage");
  if(!loader||!cvBack||!cvFront||!logEl||reduceMotion||currentTheme()!=="naruto") return api;

  let bctx,fctx;
  try { bctx=cvBack.getContext("2d"); fctx=cvFront.getContext("2d"); } catch(_) { return api; }
  if(!bctx||!fctx) return api;

  /* timeline (ms) */
  const T_LOG=450,T_LOG_IN=1100,T_SMOKE=1200,T_MIN=3300,CHARGE=520,COVER=950,CLEAR=2300;
  const S=.6; /* smoke is soft, so it is drawn at 60% resolution */
  let W=0,H=0,cx=0,cy=0,lw=0,lh=0,diag=0;

  function mulberry(a){return function(){a|=0;a=a+0x6D2B79F5|0;let t=Math.imul(a^a>>>15,1|a);t=t+Math.imul(t^t>>>7,61|t)^t;return((t^t>>>14)>>>0)/4294967296;};}
  function makePuff(size,seed){
    const rnd=mulberry(seed),G=32,lat=new Float32Array(G*G);
    for(let i=0;i<lat.length;i++) lat[i]=rnd();
    const sm=f=>f*f*(3-2*f);
    function vn(x,y){
      const ix=Math.floor(x),iy=Math.floor(y),fx=sm(x-ix),fy=sm(y-iy);
      const x0=ix&31,x1=(ix+1)&31,y0=(iy&31)*32,y1=((iy+1)&31)*32;
      const a=lat[y0+x0],b=lat[y0+x1],c=lat[y1+x0],d=lat[y1+x1];
      return a+(b-a)*fx+(c-a+(a-b-c+d)*fx)*fy;
    }
    function fbm(x,y){let s=0,a=.5,f=1;for(let o=0;o<5;o++){s+=a*vn(x*f,y*f);f*=2.03;a*=.5;}return s;}
    const c=document.createElement("canvas");c.width=c.height=size;
    const x=c.getContext("2d"),img=x.createImageData(size,size),d=img.data;
    for(let j=0;j<size;j++) for(let i=0;i<size;i++) {
      const u=i/size*2-1,v=j/size*2-1,r=Math.sqrt(u*u+v*v);
      const n=fbm(u*1.6+5,v*1.6+5),n2=fbm(u*1.6+4.88,v*1.6+4.88);
      let a=(1-r+(n-.5)*.95)/.62; a=a<0?0:a>1?1:a; a=a*a*(3-2*a);
      let lit=.5+(n-n2)*3.5-v*.16+(n-.5)*.5-r*r*.25;
      lit=lit<0?0:lit>1?1:lit;
      const col=Math.round(115+135*lit),k=(j*size+i)*4;
      d[k]=d[k+1]=d[k+2]=col; d[k+3]=Math.round(a*255*.9);
    }
    x.putImageData(img,0,0);
    return c;
  }

  let sprites=[];
  function measure(){
    W=Math.max(2,Math.round(window.innerWidth*S)); H=Math.max(2,Math.round(window.innerHeight*S));
    cvBack.width=cvFront.width=W; cvBack.height=cvFront.height=H;
    const r=logEl.getBoundingClientRect();
    lw=r.width*S; lh=r.height*S; cx=(r.left+r.width/2)*S; cy=(r.top+r.height/2)*S;
    diag=Math.hypot(W,H);
  }

  let parts=[],t0=null,last=0,phase=0,tCharge=0,tBurst=0,tCover=0,spawnAcc=0;
  let wantFinish=false,coverCb=null,doneCb=null,covered=false,raf=0;

  function spawnWisp(inten){
    const inFront=Math.random()<.55,side=Math.random()<.5?-1:1;
    const x=inFront?cx+(Math.random()-.5)*lw*1.5:cx+side*(lw*.3+Math.random()*lw*.75);
    const y=cy+lh*(Math.random()*.85-.3);
    parts.push({kind:0,x:x,y:y,vx:(x-cx)*.10+(Math.random()-.5)*6*S,vy:-(5+Math.random()*12)*S,
      r:lw*(.32+Math.random()*.4),g:lw*(.14+Math.random()*.2),rot:Math.random()*6.283,vr:(Math.random()-.5)*.5,
      a:(.32+Math.random()*.3)*(.45+.55*inten),age:0,life:2.2+Math.random()*1.8,s:(Math.random()*3)|0,
      inFront:inFront,ph:Math.random()*6.28});
  }
  function startBurst(){
    loader.classList.add("jutsu-burst");
    const N=Math.max(60,Math.min(110,Math.round(diag/9)));
    for(let i=0;i<N;i++) {
      const ang=(i/N)*6.2832+(Math.random()-.5)*.5,near=Math.random()<.3;
      const sp=near?diag*(.1+Math.random()*.25):diag*(.55+Math.random()*.9);
      const dx=Math.cos(ang),dy=Math.sin(ang),d0=Math.random()*diag*.05;
      parts.push({kind:1,x:cx+dx*d0,y:cy+dy*d0*.85,vx:dx*sp,vy:dy*sp*.85,
        r:diag*.06,r0:diag*(.05+Math.random()*.06),r1:diag*(.26+Math.random()*.2),
        rot:Math.random()*6.283,vr:(Math.random()-.5)*.6,a:.9+Math.random()*.1,age:0,
        cd:Math.random()*.6,cl:.9+Math.random()*.7,s:(Math.random()*3)|0,inFront:true});
    }
  }
  function alphaOf(p,t){
    if(p.kind===0) {
      let a=p.a*clamp01(p.age/.9)*clamp01((p.life-p.age)/.9);
      if(phase>=2) a*=1-clamp01((t-tBurst)/300);
      return a;
    }
    let a=p.a*clamp01(p.age/.16);
    if(phase===3) a*=1-easeInOut(clamp01(((t-tCover)/1000-p.cd)/p.cl));
    return a;
  }
  function endAll(){
    cancelAnimationFrame(raf);
    bctx.clearRect(0,0,W,H); fctx.clearRect(0,0,W,H);
    if(stageEl) stageEl.style.display="none";
    parts=[];
    if(doneCb) doneCb();
  }
  function frame(ts){
    if(t0===null){t0=ts;last=ts;}
    const t=ts-t0,dt=Math.min(.05,(ts-last)/1000);last=ts;

    if(phase===0&&wantFinish&&t>=T_MIN){phase=1;tCharge=t;}
    if(phase===1&&t-tCharge>=CHARGE){phase=2;tBurst=t;startBurst();}
    if(phase===2&&t-tBurst>=COVER) {
      phase=3;tCover=t;
      if(!covered){covered=true;loader.classList.add("jutsu-covered");if(coverCb) coverCb();}
    }

    /* log, spotlight and red backlight */
    const li=easeOut((t-T_LOG)/T_LOG_IN,2.5);
    let lo=li,tx=0,ty=(1-li)*10,sc=.985+.015*li,ha=li*.55,sa=li;
    if(phase===1) {
      const k=(t-tCharge)/CHARGE,amp=1+3*k;
      tx=Math.sin(t*.11)*amp; ty+=Math.cos(t*.13)*amp*.6; ha=.55+.45*k;
    }
    if(phase>=2) {
      const b=t-tBurst;
      lo=1-clamp01((b-180)/120); ha=clamp01(1-b/700); sa=1-clamp01(b/500);
      sc=1+.02*clamp01(b/200);
    }
    logEl.style.opacity=lo.toFixed(3);
    logEl.style.transform="translate("+tx.toFixed(2)+"px,"+ty.toFixed(2)+"px) scale("+sc.toFixed(4)+")";
    if(haloEl) haloEl.style.opacity=ha.toFixed(3);
    if(spotEl) spotEl.style.opacity=sa.toFixed(3);

    /* build-up wisps */
    if(phase<2&&t>T_SMOKE) {
      const inten=clamp01((t-T_SMOKE)/(T_MIN-T_SMOKE));
      spawnAcc+=(2+26*Math.pow(inten,1.4))*(phase===1?1.8:1)*dt;
      while(spawnAcc>=1) { spawnAcc-=1; if(parts.length<170) spawnWisp(inten); }
    }

    /* update */
    for(let i=parts.length-1;i>=0;i--) {
      const p=parts[i];
      p.age+=dt;
      if(p.kind===0) {
        if(p.age>=p.life||(phase>=2&&t-tBurst>320)) { parts.splice(i,1); continue; }
        p.x+=(p.vx+Math.sin(p.age*1.4+p.ph)*6*S)*dt; p.y+=p.vy*dt; p.r+=p.g*dt; p.rot+=p.vr*dt;
      } else {
        if(phase===3&&(t-tCover)/1000-p.cd>=p.cl) { parts.splice(i,1); continue; }
        const k=Math.pow(.07,dt);
        p.vx*=k; p.vy*=k; p.x+=p.vx*dt; p.y+=p.vy*dt;
        p.r=p.r0+(p.r1-p.r0)*easeOut(p.age/1.1,2.2);
        if(phase===3) { p.y-=diag*.03*dt; p.r+=diag*.02*dt; }
        p.rot+=p.vr*dt;
      }
    }

    /* draw */
    bctx.setTransform(1,0,0,1,0,0); bctx.globalAlpha=1; bctx.clearRect(0,0,W,H);
    fctx.setTransform(1,0,0,1,0,0); fctx.globalAlpha=1; fctx.clearRect(0,0,W,H);
    if(phase>=2) {
      const b=t-tBurst;
      if(b<420) { /* white flash with a faint red ring at the moment of the burst */
        const f=1-b/420;
        let g=fctx.createRadialGradient(cx,cy,0,cx,cy,diag*.5);
        g.addColorStop(0,"rgba(255,255,255,"+(.5*f).toFixed(3)+")"); g.addColorStop(1,"rgba(255,255,255,0)");
        fctx.fillStyle=g; fctx.fillRect(0,0,W,H);
        g=fctx.createRadialGradient(cx,cy,diag*.08,cx,cy,diag*.34);
        g.addColorStop(0,"rgba(210,20,30,0)"); g.addColorStop(.5,"rgba(210,20,30,"+(.28*f).toFixed(3)+")"); g.addColorStop(1,"rgba(210,20,30,0)");
        fctx.fillStyle=g; fctx.fillRect(0,0,W,H);
      }
      const R=diag*.8*easeOut(b/COVER,2.2)+1;
      const veilA=phase===3?1-easeInOut(clamp01(((t-tCover)/1000-.05)/.95)):1;
      const vg=fctx.createRadialGradient(cx,cy,0,cx,cy,R);
      vg.addColorStop(0,"rgb(206,206,206)"); vg.addColorStop(.82,"rgb(196,196,196)"); vg.addColorStop(1,"rgba(190,190,190,0)");
      fctx.globalAlpha=veilA*.96; fctx.fillStyle=vg; fctx.fillRect(0,0,W,H);
    }
    for(let i=0;i<parts.length;i++) {
      const p=parts[i],al=alphaOf(p,t);
      if(al<.01||p.r<1) continue;
      const ctx=p.inFront?fctx:bctx,c=Math.cos(p.rot),s=Math.sin(p.rot);
      ctx.globalAlpha=al>1?1:al;
      ctx.setTransform(c,s,-s,c,p.x,p.y);
      ctx.drawImage(sprites[p.s],-p.r,-p.r,p.r*2,p.r*2);
    }
    bctx.setTransform(1,0,0,1,0,0); fctx.setTransform(1,0,0,1,0,0);

    if(phase===3&&t-tCover>=CLEAR) { endAll(); return; }
    raf=requestAnimationFrame(frame);
  }

  try {
    sprites=[makePuff(144,17),makePuff(144,53),makePuff(144,91)];
    measure();
    window.addEventListener("resize",measure);
    api.active=true;
    api.finish=function(cb){ wantFinish=true; coverCb=cb; return new Promise(function(r){ doneCb=r; }); };
    raf=requestAnimationFrame(frame);
  } catch(_) { api.active=false; }
  return api;
})();

/* ---------- Loading: the dashboard is revealed only when BOTH the Katana
   animation has reached the top AND the first stats request has finished. ---------- */
const loaderFinished=new Promise(resolve=>{
  const clock=document.getElementById("loaderClock");
  if(!clock) { resolve(); return; }
  if(reduceMotion) { setTimeout(resolve,700); return; }
  let done=false;
  const finish=()=>{ if(!done) { done=true; resolve(); } };
  clock.addEventListener("animationend",e=>{ if(e.animationName==="loaderClock") finish(); });
  setTimeout(finish,LOADER_MS+1200); /* safety net */
});
let initialLoadFinished=false;
async function finishInitialLoading() {
  if(initialLoadFinished) return;
  initialLoadFinished=true;
  const loader=document.getElementById("loadingScreen");
  if(substitutionLoader.active) {
    /* reveals the site only once the burst has fully covered the screen */
    await substitutionLoader.finish(()=>document.body.classList.add("revealed"));
  } else {
    await loaderFinished;
    document.body.classList.add("revealed");
  }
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

	// Secret-key check for the hidden themes (keys live in THEME_SECRET_CODE and THEME_SECRET_CODE_NARUTO).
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
