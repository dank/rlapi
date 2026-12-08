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
/* Theme 3: hidden dark theme (Akatsuki clouds + chakra particles) */
:root[data-theme="naruto"] {
  color-scheme:dark;
  --bg:#030303; --panel:rgba(10,10,10,.58); --panel2:rgba(22,22,22,.62);
  --border:#2a2a2a; --border-hover:#8a8a8a; --feature-border:#6a2228;
  --text:#f6f6f6; --muted:#a3a3a3; --accent:#ffffff; --accent-dark:#080808;
  --glow:#2a0508; --feature-glow:rgba(190,25,35,.14); --avatar-start:#2b2b2b;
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
  background:
    radial-gradient(ellipse 90% 55% at 50% 118%,rgba(130,8,18,.34),transparent 70%),
    radial-gradient(ellipse 70% 45% at 8% -8%,rgba(90,6,14,.22),transparent 70%),
    radial-gradient(ellipse at 50% 50%,transparent 45%,rgba(0,0,0,.65) 100%);
}
:root[data-theme="bw"] .bg-bw { opacity:1; }
:root[data-theme="kaoruko"] .bg-kaoruko { opacity:1; }
:root[data-theme="naruto"] .bg-naruto { opacity:1; }

/* Akatsuki-style clouds: removed from rendering (display:none) unless the Naruto theme is active. */
.bg-clouds { position:fixed; inset:0; z-index:0; pointer-events:none; overflow:hidden; display:none; }
:root[data-theme="naruto"] .bg-clouds { display:block; }
.cloud {
  position:absolute; left:0; top:var(--y); width:var(--w); opacity:var(--o);
  aspect-ratio:240/140; filter:blur(var(--b,0px)); will-change:transform;
  transform:translate3d(-100vw,0,0);
  animation:cloudDrift var(--d) linear var(--dl) infinite;
}
.cloud svg { display:block; width:100%; height:100%; }
@keyframes cloudDrift {
  from { transform:translate3d(-100vw,0,0); }
  to { transform:translate3d(105vw,0,0); }
}
@media(max-width:700px) {
  .cloud { width:calc(var(--w) * 1.6); }
  .cloud:nth-child(n+6) { display:none; }
}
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

/* Theme-switch effects: a full-screen canvas (pink ribbon for Kaoruko) */
#fxCanvas { position:fixed; inset:0; width:100%; height:100%; z-index:10001; pointer-events:none; display:none; }

/* Naruto ninja-scroll theme transition (separate from the loading screen) */
#scrollFx {
  position:fixed; inset:0; z-index:10001; display:none; opacity:0;
  align-items:center; justify-content:center; overflow:hidden;
  background:radial-gradient(ellipse at 50% 50%,#140708 0%,#000 66%);
}
.scroll {
  --sh:min(76vh,140vw);
  --rod:calc(var(--sh) * .04); --roll:calc(var(--sh) * .032); --A:calc(var(--rod) + var(--roll));
  position:relative; height:var(--sh); width:calc(var(--sh) * .5); opacity:0;
}
@supports (height:1dvh) { .scroll { --sh:min(76dvh,140vw); } }
.scroll-glow {
  position:absolute; inset:-6% -60%; pointer-events:none; opacity:.2;
  background:radial-gradient(ellipse at center,rgba(140,10,20,.28),transparent 62%);
}
.scroll-paper {
  position:absolute; left:0; right:0; top:var(--A); bottom:var(--A);
  clip-path:inset(50% 0 50% 0);
  box-shadow:0 0 30px rgba(0,0,0,.6);
}
.scroll-paper svg { display:block; width:100%; height:100%; }
.scroll-paper text { font-family:'Yu Mincho','Hiragino Mincho ProN','Noto Serif CJK JP','Noto Serif JP','Source Han Serif','MS Mincho',serif; font-weight:700; }
.scroll-end { position:absolute; left:0; right:0; height:var(--A); will-change:transform; }
.end-top { top:0; }
.end-bot { top:calc(var(--sh) - var(--A)); }
.end-top .scroll-rod { top:0; }
.end-top .scroll-roll { top:var(--rod); }
.end-bot .scroll-roll { top:0; }
.end-bot .scroll-rod { top:var(--roll); }
.scroll-roll {
  position:absolute; left:0; right:0; height:var(--roll);
  background:linear-gradient(to bottom,#8c8270 0%,#d6cdb8 22%,#f0eadb 48%,#cdc4ae 78%,#857b68 100%);
}
.scroll-rod {
  position:absolute; left:-7%; width:114%; height:var(--rod); border-radius:calc(var(--rod) * .3);
  background:
    linear-gradient(90deg,transparent 9%,#4a3d63 9% 11.5%,transparent 11.5% 88.5%,#4a3d63 88.5% 91%,transparent 91%),
    repeating-linear-gradient(90deg,rgba(0,0,0,.14) 0 1px,transparent 1px 7px),
    linear-gradient(to bottom,#150b07 0%,#5b3a25 20%,#92633f 40%,#55341f 68%,#170d08 100%);
  box-shadow:0 3px 8px rgba(0,0,0,.65);
}
.scroll-rod::before,.scroll-rod::after {
  content:""; position:absolute; top:-20%; height:140%; width:calc(var(--rod) * 1.1); border-radius:3px;
  background:linear-gradient(to bottom,#0c0606 0%,#3a1214 25%,#8a1019 48%,#34100f 72%,#080404 100%);
  box-shadow:0 1px 4px rgba(0,0,0,.7);
}
.scroll-rod::before { left:0; }
.scroll-rod::after { right:0; }

/* Loading screen (always dark, independent of the website theme). */
#loadingScreen {
  position:fixed; inset:0; z-index:9999; overflow:hidden;
  background:radial-gradient(ellipse at 50% 55%,#1a1a1a 0%,#000 62%);
  transition:opacity .6s ease,visibility .6s ease;
}
#loadingScreen.loader-hidden { opacity:0; visibility:hidden; pointer-events:none; }

/* ---- Katana awakening loader (Black & White theme) ----
   Layers, bottom to top: two black halves (they part along the cut line to reveal the site),
   smoke canvas, violet glow, katana SVG, effects canvas (slash trail + particles).
   The katana is positioned by JavaScript: its pivot is the hand grip, so the whole sword
   (and the sheath, which has its own transform inside the SVG) can tilt, draw and swing.
   Everything is driven by one JavaScript timeline (see "Katana awakening loader"). */
:root[data-theme="bw"] #loadingScreen { background:transparent; }
.v-bw { --kh:min(70vh,700px); }
@supports (height:1dvh) { .v-bw { --kh:min(70dvh,700px); } }
.k-half { position:absolute; left:0; right:0; z-index:0; background:#000; will-change:transform; }
.k-top { top:0; height:50.2%; }
.k-bot { bottom:0; height:50.2%; }
#kSmoke,#kFx { position:absolute; inset:0; width:100%; height:100%; display:block; pointer-events:none; }
#kSmoke { z-index:1; }
#kFx { z-index:4; }
.k-glow {
  position:absolute; left:0; top:0; z-index:1; width:calc(var(--kh) * 1.1); height:calc(var(--kh) * 1.3);
  margin:calc(var(--kh) * -.65) 0 0 calc(var(--kh) * -.55); opacity:0; pointer-events:none; will-change:transform,opacity;
  background:radial-gradient(ellipse at center,rgba(112,82,168,.22),rgba(112,82,168,0) 64%);
}
.k-wrap {
  position:absolute; left:0; top:0; z-index:3; height:var(--kh); width:calc(var(--kh) * .115);
  transform-origin:50% 80.46%; transform:translate3d(-9999px,0,0); opacity:0; will-change:transform,opacity;
}
.k-wrap svg { display:block; width:100%; height:100%; overflow:visible; }
:root[data-theme="bw"] .loader-text { opacity:0; }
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
:root[data-theme="naruto"] #loadingScreen {
  background:radial-gradient(ellipse at 50% 52%,#2b0b0b 0%,#050000 66%); --lt:#f4f4f4; --ls:#a08a8a;
}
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
/* sharingan */
.sg-stage { position:absolute; left:50%; top:44%; width:min(60vw,280px); aspect-ratio:1; transform:translate(-50%,-50%); }
.sg-ring {
  position:absolute; inset:0; border:2px solid rgba(225,30,40,.55); border-radius:50%; opacity:0;
  animation:sgPulse 2s ease-out infinite;
}
.sg-ring.r2 { animation-delay:1s; }
.sg-open { position:absolute; inset:0; animation:sgOpen .9s cubic-bezier(.2,.8,.2,1) both; }
.sg-eye,.sg-spin { position:absolute; inset:0; width:100%; height:100%; display:block; }
.sg-eye { filter:drop-shadow(0 0 16px rgba(225,25,35,.6)); animation:sgGlow 1.5s ease-in-out .9s infinite alternate; }
.sg-spin { animation:sgSpin 2.8s cubic-bezier(.25,.1,.15,1) forwards; }
/* small "Loading . . ." under the sharingan */
.sg-loading {
  position:absolute; left:50%; top:calc(100% + 56px); transform:translateX(-50%);
  width:max-content; white-space:nowrap; z-index:3;
  color:#f4f4f4; font-size:clamp(15px,4vw,19px); font-weight:800;
  letter-spacing:.3em; text-indent:.3em; /* indent balances the trailing letter-spacing */
  text-transform:uppercase; text-shadow:0 0 14px rgba(225,25,35,.7);
}
.sg-loading i { font-style:normal; opacity:.2; animation:dotBlink 1.2s ease-in-out infinite; }
.sg-loading i:nth-child(2) { animation-delay:.2s; }
.sg-loading i:nth-child(3) { animation-delay:.4s; }

/* letter-spacing also adds space after the LAST letter, which pushes the visible text left of centre.
   The negative margin cancels that trailing space, and the blinking dots hang off the right edge
   (absolutely positioned) so they never shift the word itself away from the Sharingan's centre line. */
.sg-word { position:relative; display:inline-block; margin-right:-.28em; }
.sg-dots { position:absolute; left:100%; top:0; white-space:nowrap; }
.sg-loading i { font-style:normal; margin-left:.35em; opacity:.2; animation:dotBlink 1.2s ease-in-out infinite; }
.sg-loading i:nth-child(2) { animation-delay:.2s; }
.sg-loading i:nth-child(3) { animation-delay:.4s; }
@keyframes dotBlink { 0%,80%,100% { opacity:.2; } 40% { opacity:1; } }
@keyframes sgOpen { from { opacity:0; transform:scale(.15); } to { opacity:1; transform:scale(1); } }
@keyframes sgSpin { from { transform:rotate(-900deg); } to { transform:rotate(0deg); } }
@keyframes sgGlow {
  from { filter:drop-shadow(0 0 10px rgba(225,25,35,.45)); }
  to { filter:drop-shadow(0 0 26px rgba(255,40,50,.85)); }
}
@keyframes sgPulse { 0% { transform:scale(.7); opacity:.6; } 100% { transform:scale(1.3); opacity:0; } }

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
  .sg-open,.sg-spin,.sg-eye,.sg-ring,.cake-img,.cake-fallback,.sparkle,.loader-clock { animation:none; }
  .sg-loading i { animation:none; opacity:1; }
  .ring-fg { animation:none; stroke-dashoffset:0; }
  .sg-ring { display:none; }
  .sparkle { opacity:.8; }
  .cloud { animation:none; transform:translate3d(var(--x,10vw),0,0); }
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
  <div class="loader-variant v-bw" aria-hidden="true">
    <div class="k-half k-top" id="kTop"></div>
    <div class="k-half k-bot" id="kBot"></div>
    <canvas id="kSmoke"></canvas>
    <div class="k-glow" id="kGlow"></div>
    <div class="k-wrap" id="kWrap">
      <svg viewBox="0 0 100 870" preserveAspectRatio="xMidYMid meet" focusable="false">
        <defs>
          <linearGradient id="kBladeG" x1="0" x2="1" y1="0" y2="0">
            <stop offset="0" stop-color="#8d949b"/><stop offset=".22" stop-color="#f4f6f8"/><stop offset=".48" stop-color="#7b8188"/>
            <stop offset=".52" stop-color="#dde1e5"/><stop offset=".78" stop-color="#9aa0a6"/><stop offset="1" stop-color="#4a4e53"/>
          </linearGradient>
          <linearGradient id="kLacquer" x1="0" x2="1" y1="0" y2="0">
            <stop offset="0" stop-color="#020202"/><stop offset=".28" stop-color="#26262a"/><stop offset=".5" stop-color="#0b0b0c"/>
            <stop offset=".8" stop-color="#151517"/><stop offset="1" stop-color="#000"/>
          </linearGradient>
          <linearGradient id="kMetal" x1="0" x2="1" y1="0" y2="0">
            <stop offset="0" stop-color="#151618"/><stop offset=".3" stop-color="#7a7f85"/><stop offset=".55" stop-color="#2a2c2f"/>
            <stop offset=".78" stop-color="#8d9399"/><stop offset="1" stop-color="#101113"/>
          </linearGradient>
          <linearGradient id="kGloss" x1="0" x2="0" y1="0" y2="1">
            <stop offset="0" stop-color="#fff" stop-opacity="0"/><stop offset=".5" stop-color="#fff" stop-opacity=".6"/><stop offset="1" stop-color="#fff" stop-opacity="0"/>
          </linearGradient>
          <linearGradient id="kEnergyG" x1="0" x2="0" y1="0" y2="1">
            <stop offset="0" stop-color="#8f76c4" stop-opacity="0"/><stop offset=".3" stop-color="#8f76c4" stop-opacity=".8"/>
            <stop offset=".5" stop-color="#8f76c4" stop-opacity=".4"/><stop offset="1" stop-color="#8f76c4" stop-opacity="0"/>
          </linearGradient>
          <linearGradient id="kShineG" x1="0" x2="0" y1="0" y2="1">
            <stop offset="0" stop-color="#fff" stop-opacity="0"/><stop offset=".5" stop-color="#fff" stop-opacity=".85"/><stop offset="1" stop-color="#fff" stop-opacity="0"/>
          </linearGradient>
          <pattern id="kIto" width="16" height="20" patternUnits="userSpaceOnUse">
            <rect width="16" height="20" fill="#0c0c0d"/>
            <path d="M0 0L8 10L16 0M0 20L8 10L16 20" fill="none" stroke="#3b3b3f" stroke-width="1.1"/>
            <circle cx="8" cy="10" r=".9" fill="#4a3d63"/>
          </pattern>
          <clipPath id="kClipBlade"><path d="M41 582V130Q41 70 56 20L59 34V582Z"/></clipPath>
          <clipPath id="kClipSheath"><rect x="38" y="34" width="24" height="558" rx="7"/></clipPath>
          <clipPath id="kClipHilt">
            <rect x="40" y="578" width="20" height="16"/><rect x="21" y="594" width="58" height="14" rx="7"/>
            <rect x="41" y="606" width="18" height="12"/><rect x="42" y="608" width="16" height="232" rx="3"/>
            <rect x="40" y="838" width="20" height="16" rx="5"/>
          </clipPath>
        </defs>
        <!-- Blade + handle: one rigid body. The wrapper pivots around the hand grip at (50,700). -->
        <g id="kBody">
          <path d="M41 582V130Q41 70 56 20L59 34V582Z" fill="url(#kBladeG)"/>
          <g clip-path="url(#kClipBlade)">
            <path d="M50 582V70" fill="none" stroke="#fff" stroke-opacity=".22" stroke-width=".8"/>
            <path d="M45 578q3 -10 0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20t0 -20" fill="none" stroke="#fff" stroke-opacity=".5" stroke-width="1"/>
            <rect id="kLitB" x="20" y="900" width="60" height="0" fill="#5a4388" opacity="0"/>
            <rect id="kEnB" x="20" y="900" width="60" height="150" fill="url(#kEnergyG)" opacity="0"/>
            <rect id="kShine" x="20" y="700" width="60" height="160" fill="url(#kShineG)" opacity="0"/>
            <rect id="kGlint" x="20" y="900" width="60" height="70" fill="url(#kShineG)" opacity="0"/>
          </g>
          <g id="kEdge" opacity="0">
            <path d="M41 582V130Q41 70 56 20" fill="none" stroke="#7a62b8" stroke-opacity=".10" stroke-width="9" stroke-linecap="round"/>
            <path d="M41 582V130Q41 70 56 20" fill="none" stroke="#7a62b8" stroke-opacity=".18" stroke-width="5.5" stroke-linecap="round"/>
            <path d="M41 582V130Q41 70 56 20" fill="none" stroke="#7a62b8" stroke-opacity=".32" stroke-width="3.2" stroke-linecap="round"/>
            <path d="M41 582V130Q41 70 56 20" fill="none" stroke="#b6a6e2" stroke-width="1.1" stroke-linecap="round"/>
            <path d="M59.5 36V582" fill="none" stroke="#8f76c4" stroke-opacity=".22" stroke-width="3.5" stroke-linecap="round"/>
          </g>
          <path id="kTip" d="M57 6L58.4 20.6L73 22L58.4 23.4L57 38L55.6 23.4L41 22L55.6 20.6Z" fill="#fff" opacity="0"/>
          <rect x="40" y="578" width="20" height="16" fill="url(#kMetal)"/>
          <rect x="21" y="594" width="58" height="14" rx="7" fill="url(#kMetal)" stroke="#4a3d63" stroke-width=".8"/>
          <rect x="41" y="606" width="18" height="12" fill="url(#kMetal)"/>
          <rect x="42" y="608" width="16" height="232" rx="3" fill="url(#kIto)" stroke="#fff" stroke-opacity=".08"/>
          <rect x="40" y="838" width="20" height="16" rx="5" fill="url(#kMetal)"/>
          <g clip-path="url(#kClipHilt)">
            <rect id="kLitH" x="20" y="900" width="60" height="0" fill="#5a4388" opacity="0"/>
            <rect id="kEnH" x="20" y="900" width="60" height="150" fill="url(#kEnergyG)" opacity="0"/>
          </g>
        </g>
        <!-- Sheath: its own group, slides (and drops away) independently of the blade. -->
        <g id="kSaya">
          <rect x="38" y="34" width="24" height="558" rx="7" fill="url(#kLacquer)"/>
          <rect x="42.5" y="60" width="2" height="500" rx="1" fill="url(#kGloss)" opacity=".5"/>
          <rect x="58.2" y="60" width=".8" height="500" fill="#4a3d63" opacity=".7"/>
          <rect x="37" y="28" width="26" height="18" rx="7" fill="url(#kMetal)"/>
          <rect x="36.5" y="566" width="27" height="28" rx="3" fill="url(#kMetal)"/>
          <rect x="61" y="500" width="7" height="30" rx="3" fill="#0d0d0e" stroke="#4a3d63" stroke-width=".8"/>
          <g clip-path="url(#kClipSheath)">
            <rect id="kLitS" x="20" y="900" width="60" height="0" fill="#5a4388" opacity="0"/>
            <rect id="kEnS" x="20" y="900" width="60" height="150" fill="url(#kEnergyG)" opacity="0"/>
          </g>
        </g>
      </svg>
    </div>
    <canvas id="kFx"></canvas>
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
    <div class="sg-stage">
      <span class="sg-ring"></span><span class="sg-ring r2"></span>
      <div class="sg-open">
        <svg class="sg-eye" viewBox="-100 -100 200 200">
          <defs><radialGradient id="sgg" gradientUnits="userSpaceOnUse" cx="0" cy="0" r="96"><stop offset="0" stop-color="#e5161e"/><stop offset=".65" stop-color="#b30b13"/><stop offset="1" stop-color="#6a0409"/></radialGradient></defs>
          <circle r="96" fill="url(#sgg)" stroke="#000" stroke-width="5"/>
          <circle r="64" fill="none" stroke="#000" stroke-width="3"/>
        </svg>
        <svg class="sg-spin" viewBox="-100 -100 200 200">
          <defs><g id="sgt"><circle cx="0" cy="-40" r="11" fill="#000"/><path d="M-9.5 -45C-14 -60 -2 -71 15 -66C6 -63 2 -55 8 -47Z" fill="#000"/></g></defs>
          <use href="#sgt"/><use href="#sgt" transform="rotate(120)"/><use href="#sgt" transform="rotate(240)"/>
          <circle r="15" fill="#000"/>
        </svg>
      </div>
      <div class="sg-loading">Loading<i>.</i><i>.</i><i>.</i></div>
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
<div class="bg-clouds" aria-hidden="true">
  <svg width="0" height="0" style="position:absolute" focusable="false">
    <defs>
      <symbol id="akCloud" viewBox="0 0 240 140">
        <path d="M30 100C10 100 6 70 30 66C28 40 60 30 76 46C86 20 126 18 138 42C158 26 196 36 192 64C220 60 232 96 208 102C214 124 180 130 168 116C152 134 118 134 108 118C90 134 56 128 56 112C44 120 28 114 30 100Z" fill="#7a0a12" stroke="#efe6e6" stroke-width="4" stroke-linejoin="round"/>
        <path d="M70 82c10-15 30-6 23 9M128 70c13-17 34-3 25 11M164 96c9-10 23-3 17 7" fill="none" stroke="#efe6e6" stroke-width="3.5" stroke-linecap="round"/>
      </symbol>
    </defs>
  </svg>
  <div class="cloud" style="--w:46vw;--y:4%;--o:.12;--d:150s;--dl:-35s;--b:1px;--x:8vw"><svg viewBox="0 0 240 140"><use href="#akCloud"/></svg></div>
  <div class="cloud" style="--w:28vw;--y:26%;--o:.10;--d:115s;--dl:-85s;--b:2px;--x:55vw"><svg viewBox="0 0 240 140"><use href="#akCloud"/></svg></div>
  <div class="cloud" style="--w:58vw;--y:44%;--o:.13;--d:180s;--dl:-120s;--b:1.5px;--x:30vw"><svg viewBox="0 0 240 140"><use href="#akCloud"/></svg></div>
  <div class="cloud" style="--w:24vw;--y:68%;--o:.15;--d:100s;--dl:-18s;--b:0px;--x:70vw"><svg viewBox="0 0 240 140"><use href="#akCloud"/></svg></div>
  <div class="cloud" style="--w:38vw;--y:82%;--o:.11;--d:135s;--dl:-65s;--b:1px;--x:20vw"><svg viewBox="0 0 240 140"><use href="#akCloud"/></svg></div>
  <div class="cloud" style="--w:20vw;--y:15%;--o:.14;--d:90s;--dl:-50s;--b:0px;--x:85vw"><svg viewBox="0 0 240 140"><use href="#akCloud"/></svg></div>
</div>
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
  <a class="tracker-link" href="{{TRACKER_URL}}" target="_blank" rel="noopener noreferrer">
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

<div id="scrollFx" aria-hidden="true">
  <div class="scroll">
    <div class="scroll-glow"></div>
    <div class="scroll-paper"></div>
    <div class="scroll-end end-top"><div class="scroll-rod"></div><div class="scroll-roll"></div></div>
    <div class="scroll-end end-bot"><div class="scroll-roll"></div><div class="scroll-rod"></div></div>
  </div>
</div>

<script>
const DASH = "\u2014";
const LOADER_MS = 2800; /* keep in sync with the 2.8s loader animations in the CSS (cake / Sharingan loaders) */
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

/* ---------- Chakra particles (hidden dark theme only) ---------- */
const embersCanvas=document.getElementById("embers");
const embersCtx=embersCanvas.getContext("2d");
let chakra=[],embersRAF=0,embersLast=0,embersStop=null,ew=0,eh=0;
const chakraSprites={};
/* Glow is pre-rendered once per colour, so no per-frame shadowBlur. */
function chakraSprite(rgb) {
  if(chakraSprites[rgb]) return chakraSprites[rgb];
  const s=64,c=document.createElement("canvas");
  c.width=s; c.height=s;
  const x=c.getContext("2d"),g=x.createRadialGradient(s/2,s/2,0,s/2,s/2,s/2);
  g.addColorStop(0,"rgba("+rgb+",1)");
  g.addColorStop(.18,"rgba("+rgb+",.85)");
  g.addColorStop(.45,"rgba("+rgb+",.28)");
  g.addColorStop(1,"rgba("+rgb+",0)");
  x.fillStyle=g; x.fillRect(0,0,s,s);
  chakraSprites[rgb]=c;
  return c;
}
function sizeEmbers() {
  const dpr=Math.min(window.devicePixelRatio||1,1.5);
  ew=window.innerWidth; eh=window.innerHeight;
  embersCanvas.width=Math.round(ew*dpr); embersCanvas.height=Math.round(eh*dpr);
  embersCtx.setTransform(dpr,0,0,dpr,0,0);
}
/* Picks a new drift direction; the particle eases toward it, so turns are gentle. */
function chakraHeading(p) {
  const a=Math.random()*6.2832;
  p.tvx=Math.cos(a)*p.speed;
  p.tvy=Math.sin(a)*p.speed-p.speed*.35; /* slight upward bias */
  p.turn=2.5+Math.random()*5;
}
function newChakra() {
  const size=1.6+Math.random()*4.2; /* bigger = closer = faster */
  const p={x:Math.random()*ew,y:Math.random()*eh,vx:0,vy:0,size:size,speed:5+size*4,
    white:Math.random()<.32,life:Math.random()*8,span:7+Math.random()*9,turn:0,tvx:0,tvy:0};
  chakraHeading(p);
  p.vx=p.tvx; p.vy=p.tvy;
  return p;
}
function emberFrame(ts) {
  const dt=Math.min(.05,(ts-embersLast)/1000)||.016;
  embersLast=ts;
  embersCtx.clearRect(0,0,ew,eh);
  const red=chakraSprite("225,28,40"),white=chakraSprite("255,238,238");
  for(let i=0;i<chakra.length;i++) {
    const p=chakra[i];
    p.life+=dt; p.turn-=dt;
    if(p.life>=p.span) { chakra[i]=newChakra(); chakra[i].life=0; continue; }
    if(p.turn<=0) chakraHeading(p);
    const k=Math.min(1,dt*.7);
    p.vx+=(p.tvx-p.vx)*k; p.vy+=(p.tvy-p.vy)*k;
    p.x+=p.vx*dt; p.y+=p.vy*dt;
    if(p.x<-20) p.x=ew+20; else if(p.x>ew+20) p.x=-20;
    if(p.y<-20) p.y=eh+20; else if(p.y>eh+20) p.y=-20;
    embersCtx.globalAlpha=Math.sin(Math.PI*p.life/p.span)*(p.white?.55:.8); /* fade in, then out */
    const d=p.size*6;
    embersCtx.drawImage(p.white?white:red,p.x-d/2,p.y-d/2,d,d);
  }
  embersCtx.globalAlpha=1;
  embersRAF=requestAnimationFrame(emberFrame);
}
function syncEmbers() {
  const on=currentTheme()==="naruto" && !reduceMotion && !document.hidden;
  clearTimeout(embersStop);
  if(on) {
    embersCanvas.classList.add("on");
    if(!embersRAF) {
      sizeEmbers();
      chakra=[];
      const count=Math.round(Math.min(44,Math.max(22,ew/32)));
      for(let i=0;i<count;i++) chakra.push(newChakra());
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

/* ---------- Theme-switch effects: ninja scroll (Naruto) / pink ribbon (Kaoruko) ---------- */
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

/* ===== Naruto: ninja-scroll transition =====
   Order: black fades in > scroll appears > unrolls (ink appears) > theme is applied while the
   scroll is fully open > wait until every theme transition has finished > scroll rolls up >
   black fades away. The theme is never changed after the scroll has gone. */
const SC_FADE_IN=350,SC_APPEAR=550,SC_UNROLL=2800,SC_HOLD=1500,SC_ROLLUP=1900,SC_FADE_OUT=500;
const SC_CY=345; /* vertical centre of the 400x690 parchment artwork */
const SC_INK="#0c0b0b",SC_RED="#9d1019";

function scrollArtMarkup() {
  let s="";
  const txt=(ch,x,y,size,fill,extra)=>'<text class="ink-fade" data-y="'+y+'" x="'+x+'" y="'+y+'" font-size="'+size+'" text-anchor="middle" fill="'+fill+'"'+(extra||"")+'>'+ch+'</text>';
  const brush=(d,w,color,y)=>'<path class="ink-stroke" data-y="'+y+'" pathLength="1" d="'+d+'" fill="none" stroke="'+color+'" stroke-width="'+w+'" stroke-linecap="round" stroke-linejoin="round"/>';
  const ring=(r,w,color)=>'<circle class="ink-stroke" data-y="345" pathLength="1" cx="200" cy="345" r="'+r+'" fill="none" stroke="'+color+'" stroke-width="'+w+'"/>';
  const star=(x,y)=>'<path class="ink-fade" data-y="'+y+'" transform="translate('+x+' '+y+') scale(.38)" fill="'+SC_INK+'" fill-rule="evenodd" d="M0 -40L9 -9L40 0L9 9L0 40L-9 9L-40 0L-9 -9ZM5 0A5 5 0 1 0 -5 0A5 5 0 1 0 5 0Z"/>';

  /* parchment: base, stains, grain, aged edges, shade where the paper meets the rollers */
  s+='<defs>'+
    '<linearGradient id="scBase" x1="0" x2="1" y1="0" y2="0"><stop offset="0" stop-color="#a99e88"/><stop offset=".07" stop-color="#d8d0bc"/><stop offset=".5" stop-color="#ebe5d5"/><stop offset=".93" stop-color="#d3cbb6"/><stop offset="1" stop-color="#a0957f"/></linearGradient>'+
    '<linearGradient id="scShade" x1="0" x2="0" y1="0" y2="1"><stop offset="0" stop-color="#000" stop-opacity=".42"/><stop offset=".07" stop-color="#000" stop-opacity=".1"/><stop offset=".12" stop-color="#000" stop-opacity="0"/><stop offset=".88" stop-color="#000" stop-opacity="0"/><stop offset=".93" stop-color="#000" stop-opacity=".1"/><stop offset="1" stop-color="#000" stop-opacity=".42"/></linearGradient>'+
    '<radialGradient id="scAge" cx=".5" cy=".5" r=".75"><stop offset=".55" stop-color="#3a2210" stop-opacity="0"/><stop offset="1" stop-color="#3a2210" stop-opacity=".38"/></radialGradient>'+
    '<filter id="scGrain" x="0" y="0" width="100%" height="100%" color-interpolation-filters="sRGB"><feTurbulence type="fractalNoise" baseFrequency=".85" numOctaves="3" seed="7"/><feColorMatrix values="0 0 0 0 .28  0 0 0 0 .22  0 0 0 0 .15  1.1 0 0 0 -.38"/></filter>'+
    '<filter id="scStain" x="0" y="0" width="100%" height="100%" color-interpolation-filters="sRGB"><feTurbulence type="fractalNoise" baseFrequency=".007 .012" numOctaves="3" seed="23"/><feColorMatrix values="0 0 0 0 .36  0 0 0 0 .25  0 0 0 0 .14  1.5 0 0 0 -.62"/></filter>'+
    '</defs>';
  s+='<rect width="400" height="690" fill="url(#scBase)"/>';
  s+='<rect width="400" height="690" filter="url(#scStain)" opacity=".55"/>';
  s+='<rect width="400" height="690" filter="url(#scGrain)" opacity=".7"/>';
  s+='<rect width="400" height="690" fill="url(#scAge)"/>';
  s+='<rect width="400" height="690" fill="url(#scShade)"/>';

  /* header: brush lines, red enso, shinobi */
  s+=brush("M62 40C140 33 262 46 338 38",5,SC_INK,40);
  s+=brush("M90 50C160 46 250 54 312 49",2,SC_INK,50);
  s+=brush("M243 71A58 58 0 1 0 256 99",5,SC_RED,112);
  s+=txt("\u5FCD",200,138,86,SC_INK);

  /* side columns: Rasengan (left), Hidden Leaf Village (right) */
  const left="\u87BA\u65CB\u4E38",right="\u6728\u30CE\u8449\u9690\u308C\u306E\u91CC";
  for(let i=0;i<left.length;i++) s+=txt(left.charAt(i),50,185+i*36,28,SC_INK);
  for(let i=0;i<right.length;i++) s+=txt(right.charAt(i),350,172+i*31,24,i===right.length-1?SC_RED:SC_INK);

  /* seal circle with the twelve zodiac characters and a leaf spiral */
  s+=ring(112,2.6,SC_INK)+ring(106,1.4,SC_RED)+ring(76,2,SC_INK)+ring(70,1.2,SC_RED);
  const zodiac="\u5B50\u4E11\u5BC5\u536F\u8FB0\u5DF3\u5348\u672A\u7533\u9149\u620C\u4EA5";
  for(let i=0;i<12;i++) {
    const a=i*Math.PI/6,x=200+91*Math.sin(a),y=345-91*Math.cos(a);
    s+=txt(zodiac.charAt(i),x.toFixed(1),y.toFixed(1),17,SC_INK,' dy=".35em" transform="rotate('+(i*30)+' '+x.toFixed(1)+' '+y.toFixed(1)+')"');
  }
  let d="";
  for(let t=0;t<=14.45;t+=.15) {
    const r=4+t*2.8;
    d+=(d?"L":"M")+(200+r*Math.cos(t)).toFixed(1)+" "+(345+r*Math.sin(t)).toFixed(1);
  }
  s+=brush(d,6,SC_INK,345);

  /* red hanko stamp (animated separately once the scroll is fully open) */
  s+='<g id="scHanko" style="transform-box:fill-box;transform-origin:center" opacity="0">'+
     '<rect x="168" y="508" width="64" height="64" rx="5" fill="'+SC_RED+'"/>'+
     '<rect x="173" y="513" width="54" height="54" rx="3" fill="none" stroke="#f3e7e1" stroke-width="1.6"/>'+
     '<text x="200" y="540" font-size="24" text-anchor="middle" fill="#f3e7e1">\u706B</text>'+
     '<text x="200" y="563" font-size="24" text-anchor="middle" fill="#f3e7e1">\u5F71</text></g>';

  /* footer: brush strokes, Shadow Clone Jutsu, shuriken, ink splatter */
  s+=brush("M58 600C130 588 270 612 342 596",6,SC_INK,600);
  s+=brush("M80 610C160 602 250 618 320 608",2,SC_INK,610);
  s+=txt("\u5F71\u5206\u8EAB\u306E\u8853",200,652,24,SC_INK,' letter-spacing="7"');
  s+=star(62,652)+star(338,652);
  const dots=[[132,96,2.2],[300,150,1.6],[96,300,1.8],[318,418,2.4],[150,488,1.5],[255,584,2],[48,420,1.6],[352,500,2]];
  for(let i=0;i<dots.length;i++) s+='<circle class="ink-fade" data-y="'+dots[i][1]+'" cx="'+dots[i][0]+'" cy="'+dots[i][1]+'" r="'+dots[i][2]+'" fill="'+SC_INK+'"/>';
  return s;
}

let scrollFx=null;
function buildScrollFx() {
  if(scrollFx) return scrollFx;
  const root=document.getElementById("scrollFx");
  const paper=root.querySelector(".scroll-paper");
  paper.innerHTML='<svg viewBox="0 0 400 690" xmlns="http://www.w3.org/2000/svg" focusable="false">'+scrollArtMarkup()+'</svg>';
  const marks=[];
  paper.querySelectorAll("[data-y]").forEach(el=>{
    /* d = how far from the scroll centre the mark sits (0..1); it inks in when the paper reaches it */
    const d=Math.min(.86,Math.abs(Number(el.getAttribute("data-y"))-SC_CY)/SC_CY);
    const stroke=el.classList.contains("ink-stroke");
    if(stroke) { el.style.strokeDasharray="1"; el.style.strokeDashoffset="1"; }
    el.style.opacity="0";
    marks.push({el:el,d:d,stroke:stroke,r:-1});
  });
  scrollFx={root:root,scroll:root.querySelector(".scroll"),paper:paper,glow:root.querySelector(".scroll-glow"),
    top:root.querySelector(".end-top"),bot:root.querySelector(".end-bot"),
    hanko:paper.querySelector("#scHanko"),marks:marks,paperH:0,stampT:null};
  return scrollFx;
}

/* p = 0 closed, 1 fully open. The scroll opens outward from the centre; the ink stays put on the paper. */
function renderScroll(fx,p,now) {
  const half=((1-p)*50).toFixed(3)+"%";
  fx.paper.style.clipPath="inset("+half+" 0 "+half+" 0)";
  const off=(1-p)*fx.paperH/2;
  fx.top.style.transform="translate3d(0,"+off.toFixed(2)+"px,0)";
  fx.bot.style.transform="translate3d(0,"+(-off).toFixed(2)+"px,0)";
  fx.glow.style.opacity=(.2+.8*p).toFixed(3);
  for(let i=0;i<fx.marks.length;i++) {
    const m=fx.marks[i],r=Math.round(clamp01((p-m.d)/.14)*200)/200;
    if(r===m.r) continue;
    m.r=r;
    if(m.stroke) { m.el.style.strokeDashoffset=String(1-r); m.el.style.opacity=String(Math.min(1,r*4)); }
    else m.el.style.opacity=String(r);
  }
  const s=fx.stampT===null?0:clamp01((now-fx.stampT)/380);
  fx.hanko.style.opacity=String(s);
  fx.hanko.style.transform="scale("+(1.3-.3*easeOut(s,3)).toFixed(3)+")";
}
function tween(ms,fn) {
  return new Promise(resolve=>{
    let start=null;
    function step(ts) {
      if(start===null) start=ts;
      const u=clamp01((ts-start)/ms);
      fn(u,ts);
      if(u<1) requestAnimationFrame(step); else resolve();
    }
    requestAnimationFrame(step);
  });
}
/* Resolves once the freshly applied theme has really finished: two frames, all CSS transitions
   (the palette animates for 800 ms), artwork decoded, fonts ready. 3 s safety cap. */
function themeSettled() {
  return new Promise(resolve=>{
    let done=false;
    const fin=()=>{ if(!done) { done=true; resolve(); } };
    setTimeout(fin,3000);
    requestAnimationFrame(()=>requestAnimationFrame(async()=>{
      try {
        const waits=[];
        document.querySelectorAll(".peak-art-naruto").forEach(img=>{ if(img.decode) waits.push(img.decode().catch(()=>{})); });
        if(document.getAnimations && typeof CSSTransition!=="undefined") {
          document.getAnimations().forEach(a=>{ if(a instanceof CSSTransition) waits.push(a.finished.catch(()=>{})); });
        }
        if(document.fonts && document.fonts.ready) waits.push(document.fonts.ready);
        await Promise.all(waits);
      } catch (_) {}
      setTimeout(fin,120);
    }));
  });
}
async function playScroll(onPeak) {
  const fx=buildScrollFx();
  let applied=false;
  const apply=()=>{ if(!applied) { applied=true; onPeak(); } };
  try {
    fx.stampT=null;
    fx.root.style.display="flex";
    fx.root.style.opacity="0";
    fx.scroll.style.opacity="0";
    fx.paperH=fx.paper.offsetHeight;
    renderScroll(fx,0,performance.now());
    await tween(SC_FADE_IN,u=>{ fx.root.style.opacity=String(u); });
    await tween(SC_APPEAR,u=>{
      const e=easeOut(u,2);
      fx.scroll.style.opacity=String(e);
      fx.scroll.style.transform="scale("+(.94+.06*e).toFixed(3)+")";
    });
    await tween(SC_UNROLL,(u,ts)=>renderScroll(fx,easeInOut(u),ts));
    fx.stampT=performance.now();
    apply(); /* theme is applied underneath the fully open scroll */
    await Promise.all([tween(SC_HOLD,(u,ts)=>renderScroll(fx,1,ts)),themeSettled()]);
    await tween(SC_ROLLUP,(u,ts)=>renderScroll(fx,1-easeInOut(u),ts));
    await tween(SC_FADE_OUT,u=>{ fx.root.style.opacity=String(1-u); });
  } finally {
    apply(); /* only reached early if something threw */
    fx.root.style.display="none";
    fx.root.style.opacity="0";
    fx.scroll.style.transform="";
  }
}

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
  const effect=name==="naruto"?playScroll:playRibbon;
  effect(()=>applyTheme(name)).then(()=>{ fxBusy=false; },()=>{ fxBusy=false; });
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

/* ===== Katana awakening loader (Black & White theme only) =====
   The sword is one rigid body (blade + handle) that pivots around the hand grip, plus a separate
   sheath group. JavaScript places the grip on screen (x, y), the sword's angle and a zoom factor
   (pose), so the same pose function drives the sword, the slash trail, the motion blur and the aura.
     0.0s  black screen
     0.3s  dark smoke with soft white and purple wisps drifts in
     1.0s  katana (sheathed) fades in at a diagonal tilt (about 30 degrees) in the centre
     1.8s  a violet glow runs from the handle up to the tip
     2.8s  iai draw: the hand pulls the handle back while the sheath slides forward and drops away;
           the blade emerges from the sheath mouth with a travelling glint
     3.5s  metallic shine sweeps along the blade; the aura and sparkles react to the sword's speed
     4.5s  intro finished -> the sword idles (gentle sway) until the page and the first stats request are ready
     then  wind-up (sword chambers back), swing (the whole sword rotates through a wide arc, motion blur
           and a trail that follows the real blade path), the trail dissolves into white / violet
           particles, the smoke is blown apart, the black screen parts along the cut and the site appears.
   Reduced motion: a static, fully drawn katana is shown briefly, then the loader fades out. */
const katana=(function() {
  const none={active:false,introDone:Promise.resolve(),finish:function(cb) { if(cb) cb(); return Promise.resolve(); }};
  if(currentTheme()!=="bw") return none;

  const $=function(id) { return document.getElementById(id); };
  const loader=$("loadingScreen"),wrap=$("kWrap"),glow=$("kGlow"),smokeCv=$("kSmoke"),fxCv=$("kFx"),
    topHalf=$("kTop"),botHalf=$("kBot"),sayaG=$("kSaya"),
    litH=$("kLitH"),enH=$("kEnH"),litS=$("kLitS"),enS=$("kEnS"),litB=$("kLitB"),enB=$("kEnB"),
    shineR=$("kShine"),glintR=$("kGlint"),edge=$("kEdge"),tip=$("kTip");
  const text=loader?loader.querySelector(".loader-text"):null;
  if(!loader||!wrap||!glow||!smokeCv||!fxCv||!topHalf||!botHalf||!sayaG||!litH||!enH||!litS||!enS||!litB||!enB||!shineR||!glintR||!edge||!tip) return none;
  const sx=smokeCv.getContext("2d"),fx=fxCv.getContext("2d");
  if(!sx||!fx) return none;

  /* sword geometry: SVG units, viewBox 100 x 870. The pivot is the hand grip on the handle. */
  const DEG=Math.PI/180,PX=50,PY=700,VBH=870,BLADE=562;
  const FADE_IN=1000,ENERGY=1800,UNSHEATH=2800,SHINE=3500,INTRO_END=4500;
  const TILT=30,DRAW_BACK=150,SHEATH_TRAVEL=620;
  /* slash: wind-up, swing, follow-through (ms after the slash starts) */
  const WIND_MS=380,SWING_MS=230,FOLLOW_MS=170,SW_S=WIND_MS,SW_E=WIND_MS+SWING_MS;
  const OPEN_AT=SW_E-45,OPEN_MS=760,TRAIL_MS=320;
  const BLADE_POLY=[[41,582],[41,130],[44,78],[56,20],[59,34],[59,582]];

  let W=0,H=0,smW=0,smH=0,KH=600,S0=KH/VBH,wrapW=KH*.115;
  let t0=null,last=0,raf=0,stopped=false,failed=false,staticMode=false;
  let introReached=false,slashReq=false,slashT=null,revealed=false,burst=false,burst2=false,sNs=0;
  let onReveal=null,resolveIntro=null,resolveDone=null;
  let puffs=[],parts=[],darkSp=[],whiteSp=[],purpleSp=[],glowSp={},sw=null;
  const api={active:true,
    introDone:new Promise(function(r) { resolveIntro=r; }),
    finish:function(cb) {
      onReveal=cb;
      if(failed||staticMode) { if(!revealed) { revealed=true; if(cb) cb(); } return Promise.resolve(); }
      slashReq=true;
      return new Promise(function(r) { resolveDone=r; });
    }};
  const lerp=function(a,b,u) { return a+(b-a)*u; };

  /* ----- smoke sprites and puffs ----- */
  function puffSprite(rgb,seed) {
    const s=160,c=document.createElement("canvas");
    c.width=s; c.height=s;
    const x=c.getContext("2d");
    let r=seed;
    const rnd=function() { r=(r*16807)%2147483647; return r/2147483647; };
    for(let i=0;i<9;i++) {
      const bx=s/2+(rnd()-.5)*s*.46,by=s/2+(rnd()-.5)*s*.4,br=s*(.16+rnd()*.14);
      const g=x.createRadialGradient(bx,by,0,bx,by,br);
      g.addColorStop(0,"rgba("+rgb+",.42)");
      g.addColorStop(.55,"rgba("+rgb+",.16)");
      g.addColorStop(1,"rgba("+rgb+",0)");
      x.fillStyle=g; x.fillRect(0,0,s,s);
    }
    return c;
  }
  function glowSprite(rgb) {
    if(glowSp[rgb]) return glowSp[rgb];
    const s=48,c=document.createElement("canvas");
    c.width=s; c.height=s;
    const x=c.getContext("2d"),g=x.createRadialGradient(s/2,s/2,0,s/2,s/2,s/2);
    g.addColorStop(0,"rgba("+rgb+",1)");
    g.addColorStop(.2,"rgba("+rgb+",.8)");
    g.addColorStop(.5,"rgba("+rgb+",.22)");
    g.addColorStop(1,"rgba("+rgb+",0)");
    x.fillStyle=g; x.fillRect(0,0,s,s);
    glowSp[rgb]=c;
    return c;
  }
  function newPuff(initial) {
    /* mostly black / dark-grey smoke, with occasional soft white and purple wisps */
    const r=Math.random(),kind=r<.70?0:(r<.85?1:2),m=Math.max(smW,smH),list=kind===0?darkSp:(kind===1?whiteSp:purpleSp);
    return {purple:kind===2,spr:list[(Math.random()*list.length)|0],
      x:(.5+(Math.random()+Math.random()-1)*.62)*smW,
      y:initial?smH*Math.random()*1.1:smH*(.6+Math.random()*.55),
      size:m*(.38+Math.random()*.42),rot:Math.random()*6.28,rv:(Math.random()-.5)*.12,
      vx:(Math.random()-.5)*smW*.035,vy:-smH*(.012+Math.random()*.03),
      age:initial?Math.random()*10:0,life:9+Math.random()*7,ph:Math.random()*6.28,
      a:(kind===0?.2+Math.random()*.1:(kind===1?.05+Math.random()*.04:.08+Math.random()*.05))};
  }
  function initPuffs() {
    puffs=[];
    const n=W<700?16:26;
    for(let i=0;i<n;i++) puffs.push(newPuff(true));
  }
  function sizeCanvases() {
    const dpr=Math.min(window.devicePixelRatio||1,1.5);
    W=window.innerWidth; H=window.innerHeight;
    fxCv.width=Math.round(W*dpr); fxCv.height=Math.round(H*dpr);
    fx.setTransform(dpr,0,0,dpr,0,0);
    smW=Math.max(2,Math.round(W*.5)); smH=Math.max(2,Math.round(H*.5)); /* smoke is soft, so half resolution is plenty */
    smokeCv.width=smW; smokeCv.height=smH;
    KH=wrap.offsetHeight||Math.min(H*.7,700);
    wrapW=wrap.offsetWidth||KH*.115;
    S0=KH/VBH;
  }
  /* push > 0 blows the smoke outward from the centre (used when the sword swings through it) */
  function drawSmoke(dt,inten,purpleBoost,push) {
    sx.globalCompositeOperation="source-over";
    sx.clearRect(0,0,smW,smH);
    if(inten<.003) return;
    sx.globalCompositeOperation="lighter";
    for(let i=0;i<puffs.length;i++) {
      let p=puffs[i];
      p.age+=dt;
      if(p.age>=p.life) { p=puffs[i]=newPuff(false); }
      p.x+=(p.vx+Math.sin(p.age*.5+p.ph)*smW*.012)*dt+(p.x-smW/2)*push*dt;
      p.y+=p.vy*dt+(p.y-smH/2)*push*.6*dt;
      p.rot+=p.rv*dt;
      const k=p.age/p.life,alpha=p.a*Math.sin(Math.PI*k)*inten*(p.purple?purpleBoost:1);
      if(alpha<.003) continue;
      const d=p.size*(.7+k*.6);
      sx.globalAlpha=Math.min(alpha,.5);
      sx.save();
      sx.translate(p.x,p.y);
      sx.rotate(p.rot);
      sx.drawImage(p.spr,-d/2,-d/2,d,d);
      sx.restore();
    }
    sx.globalAlpha=1;
    sx.globalCompositeOperation="source-over";
  }

  /* ----- sword pose: grip position (x,y in CSS px), angle a (radians, clockwise, 0 = tip up), zoom z.
     Everything on screen (sword, trail, blur, particles) is derived from these pure functions of time. ----- */
  function toScreen(lx,ly,p) {
    const s=S0*p.z,dx=(lx-PX)*s,dy=(ly-PY)*s,c=Math.cos(p.a),sn=Math.sin(p.a);
    return [p.x+dx*c-dy*sn,p.y+dx*sn+dy*c];
  }
  /* before the slash: tilted ~30 degrees, centred, with a slow sway; the hand pulls back during the draw */
  function poseIdle(t) {
    const s=S0,ap=easeOut((t-FADE_IN)/900,3),pull=easeInOut((t-UNSHEATH-80)/1050);
    const sway=Math.sin(t*.0017)*easeOut((t-FADE_IN)/1500,2);
    const a=(TILT-4*pull+1.4*sway)*DEG;
    const cx=W/2,cy=H/2+(1-ap)*14+2.5*Math.sin(t*.0023)*ap;
    const off=(PY-437)*s,d=DRAW_BACK*s*pull*.6; /* 437 = middle of the sheathed sword */
    return {x:cx-(off+d)*Math.sin(a),y:cy+(off+d)*Math.cos(a),a:a,z:1};
  }
  function planSlash(p0) {
    const asp=W/Math.max(1,H),wa=(35+35*clamp01((asp-.5)/.7))*DEG; /* narrower screens wind up less */
    const zW=1.1,zM=Math.max(1.5,Math.min(2.3,.62*W/(BLADE*S0)));
    const Rw=BLADE*S0*zW;
    const gxW=Math.min(.72*W,Math.max(.34*W,.06*W+Rw*Math.sin(wa)));
    sw={x0:p0.x,y0:p0.y,a0:p0.a,
      xw:gxW,yw:H*.6,aw:-wa,zw:zW,          /* wind-up: sword chambered back to the left */
      xe:W*.5,ye:H*.5,ae:100*DEG,ze:zM,     /* end of swing: blade horizontal across the centre line */
      xf:W*.56,yf:H*.53,af:118*DEG};        /* follow-through */
  }
  function poseSlash(st) {
    if(st<=0) return {x:sw.x0,y:sw.y0,a:sw.a0,z:1};
    if(st<SW_S) {
      const u=easeInOut(st/WIND_MS);
      return {x:lerp(sw.x0,sw.xw,u),y:lerp(sw.y0,sw.yw,u),a:lerp(sw.a0,sw.aw,u),z:lerp(1,sw.zw,u)};
    }
    if(st<SW_E) {
      const v=(st-SW_S)/SWING_MS,e=easeInOut(v);
      return {x:lerp(sw.xw,sw.xe,e),y:lerp(sw.yw,sw.ye,e),a:lerp(sw.aw,sw.ae,e),z:lerp(sw.zw,sw.ze,easeOut(v,2))};
    }
    const f=easeOut((st-SW_E)/FOLLOW_MS,2);
    return {x:lerp(sw.xe,sw.xf,f),y:lerp(sw.ye,sw.yf,f),a:lerp(sw.ae,sw.af,f),z:sw.ze};
  }
  function poseAt(t) {
    if(slashT!==null&&t>=slashT) return poseSlash(t-slashT);
    return poseIdle(t);
  }
  function speedOf(a,b) {
    const w=Math.abs(a.a-b.a)/16,v=Math.hypot(a.x-b.x,a.y-b.y)/16;
    return clamp01(w/.010+v/2.2);
  }

  /* ----- katana drawing: handle, blade and sheath are separate parts ----- */
  function setLayer(lit,en,p,litA,enA) {
    const hy=880-p*960; /* energy front: from below the handle to above the tip */
    lit.setAttribute("y",hy.toFixed(1));
    lit.setAttribute("height",Math.max(0,900-hy).toFixed(1));
    lit.setAttribute("opacity",litA.toFixed(3));
    en.setAttribute("y",(hy-30).toFixed(1));
    en.setAttribute("opacity",enA.toFixed(3));
  }
  function updateKatana(t,gone,pose,sN) {
    const ap=easeOut((t-FADE_IN)/900,3),vis=ap*(1-gone);
    wrap.style.opacity=vis.toFixed(3);
    wrap.style.transform="translate3d("+(pose.x-wrapW/2).toFixed(1)+"px,"+(pose.y-KH*PY/VBH).toFixed(1)+"px,0) rotate("+(pose.a/DEG).toFixed(2)+"deg) scale("+pose.z.toFixed(3)+")";
    /* soft violet haze follows the sword and swells with its speed */
    const gc=toScreen(50,380,pose);
    glow.style.opacity=Math.min(1,vis*(.62+.5*sN)).toFixed(3);
    glow.style.transform="translate3d("+gc[0].toFixed(1)+"px,"+gc[1].toFixed(1)+"px,0) rotate("+(pose.a/DEG).toFixed(2)+"deg) scale("+(pose.z*(1+.15*sN)).toFixed(3)+")";

    /* pass 1: handle -> tip over the sheathed sword */
    const p1=easeInOut((t-ENERGY)/1100),env1=Math.sqrt(Math.sin(Math.PI*clamp01(p1)));
    const decay=1-.7*clamp01((t-3300)/900);
    setLayer(litH,enH,p1,Math.min(.5,.22*decay+.16*sN),.75*env1);
    setLayer(litS,enS,p1,.22*decay,.75*env1);

    /* iai draw: the sheath slides toward the tip while the hand pulls the handle back (see poseIdle),
       so the blade comes out of the sheath mouth; the sheath then turns, drifts away and fades */
    const sp=easeInOut((t-UNSHEATH)/1200),late=easeIn((t-UNSHEATH-1000)/700,2);
    const sy=-(sp*SHEATH_TRAVEL+late*220);
    sayaG.setAttribute("transform","translate(0 "+sy.toFixed(1)+") rotate("+(-late*9).toFixed(2)+" 50 300)");
    sayaG.setAttribute("opacity",(1-clamp01(late*1.3)).toFixed(3));

    /* pass 2: violet glow follows the blade as it is revealed, then settles to a soft edge glow that
       brightens whenever the sword moves */
    const p2=easeInOut((t-UNSHEATH)/1100),env2=Math.sqrt(Math.sin(Math.PI*clamp01(p2)));
    const restLit=.26-.15*clamp01((t-3900)/800);
    setLayer(litB,enB,p2,Math.min(.55,restLit*(1+1.1*sN)),.7*env2);

    /* a bright glint rides along the sheath mouth while the blade is revealed */
    const mouth=594+sy;
    glintR.setAttribute("y",(mouth-40).toFixed(1));
    glintR.setAttribute("opacity",(.95*Math.sin(Math.PI*clamp01(sp/.96))*(1-clamp01(late*3))).toFixed(3));

    /* metallic reflection: one long sweep after the draw, then a highlight that slides with the blade's angle */
    const shp=easeInOut((t-SHINE)/1000);
    let shY=640-shp*810,shA=.9*Math.sin(Math.PI*clamp01(shp));
    if(t>SHINE+1000) {
      shY=60+440*(.5+.5*Math.sin(pose.a*2.4));
      shA=(.16+.55*sN)*clamp01((t-SHINE-1000)/500);
    }
    shineR.setAttribute("y",shY.toFixed(1));
    shineR.setAttribute("opacity",Math.min(1,shA).toFixed(3));

    const edgeA=.95*clamp01((t-3300)/600)*(1-.3*clamp01((t-4000)/800))*(1+.07*Math.sin(t*.004))*(1+.5*sN);
    edge.setAttribute("opacity",Math.min(1,edgeA).toFixed(3));
    tip.setAttribute("opacity",Math.min(1,.75*Math.sin(Math.PI*clamp01((t-4000)/800))+.55*sN).toFixed(3));
  }

  /* ----- effects canvas (CSS pixel coordinates) ----- */
  function addParticle(x,y,vx,vy,life,size,rgb) {
    if(parts.length>420) return;
    parts.push({x:x,y:y,vx:vx,vy:vy,age:0,life:life,size:size,
      spr:glowSprite(rgb||(Math.random()<.62?"244,244,250":"98,68,142"))});
  }
  /* violet energy sheds from the blade and trails opposite to its motion */
  function emitAura(t,pose,prev,sN,vis) {
    if(t<UNSHEATH+900||vis<.25) return;
    const rate=(W<700?.45:.8)*(.5+7*sN);
    let n=Math.floor(rate);
    if(Math.random()<rate-n) n++;
    for(let i=0;i<n;i++) {
      const ly=50+Math.random()*500,lx=40+Math.random()*5;
      const a=toScreen(lx,ly,pose),b=toScreen(lx,ly,prev);
      addParticle(a[0],a[1],-(a[0]-b[0])/.016*.12+(Math.random()-.5)*26,-(a[1]-b[1])/.016*.12+(Math.random()-.5)*26-6,
        .55+Math.random()*.6,1.3+Math.random()*2.2,"118,84,176");
    }
  }
  function fillBlade(p,widen,style) {
    fx.fillStyle=style;
    fx.beginPath();
    for(let i=0;i<BLADE_POLY.length;i++) {
      const v=BLADE_POLY[i],q=toScreen(v[0]+(v[0]<50?-widen:widen),v[1],p);
      if(i) fx.lineTo(q[0],q[1]); else fx.moveTo(q[0],q[1]);
    }
    fx.closePath();
    fx.fill();
  }
  /* the trail is rebuilt every frame from the sword's real path: it samples poseSlash() over the last
     TRAIL_MS, so it always follows the actual blade (a purple fan from the blade, a white fan near the tip
     and a bright line along the tip's own trajectory) */
  function drawSlash(st,sN) {
    const swEnd=SW_E+FOLLOW_MS;
    /* motion blur: faint copies of the blade between the previous and the current pose */
    if(st>WIND_MS*.45&&st<swEnd+40) {
      const k=clamp01(sN*1.5)*(1-clamp01((st-SW_E-FOLLOW_MS*.6)/(FOLLOW_MS*.5)));
      if(k>.02) {
        for(let i=1;i<=9;i++) {
          const pp=poseSlash(st-i*3.6),f=1-i/10;
          fillBlade(pp,3,"rgba(112,82,170,"+(.13*f*k).toFixed(3)+")");
          fillBlade(pp,0,"rgba(232,235,246,"+(.17*f*k).toFixed(3)+")");
        }
      }
    }
    const tEnd=Math.min(st,SW_E+FOLLOW_MS*.7),tStart=Math.max(SW_S+4,st-TRAIL_MS);
    if(st>SW_S+6&&tEnd>tStart) {
      const pts=[];
      const add=function(tau) {
        const p=poseSlash(tau);
        pts.push({c:toScreen(50,560,p),b:toScreen(50,210,p),t:toScreen(57,20,p),
          k:Math.pow(1-clamp01((st-tau)/TRAIL_MS),1.6)});
      };
      for(let tau=tStart;tau<tEnd;tau+=6) add(tau);
      add(tEnd);
      for(let i=0;i<pts.length-1;i++) {
        const p=pts[i],q=pts[i+1],k=(p.k+q.k)/2;
        fx.fillStyle="rgba(112,82,170,"+(.16*k).toFixed(3)+")";
        fx.beginPath();
        fx.moveTo(p.c[0],p.c[1]); fx.lineTo(p.t[0],p.t[1]); fx.lineTo(q.t[0],q.t[1]); fx.lineTo(q.c[0],q.c[1]);
        fx.closePath(); fx.fill();
        fx.fillStyle="rgba(236,236,248,"+(.24*k).toFixed(3)+")";
        fx.beginPath();
        fx.moveTo(p.b[0],p.b[1]); fx.lineTo(p.t[0],p.t[1]); fx.lineTo(q.t[0],q.t[1]); fx.lineTo(q.b[0],q.b[1]);
        fx.closePath(); fx.fill();
      }
      fx.lineCap="round";
      for(let i=0;i<pts.length-1;i++) {
        const p=pts[i],q=pts[i+1],k=(p.k+q.k)/2;
        fx.strokeStyle="rgba(130,96,190,"+(.3*k).toFixed(3)+")";
        fx.lineWidth=2+7*k;
        fx.beginPath(); fx.moveTo(p.t[0],p.t[1]); fx.lineTo(q.t[0],q.t[1]); fx.stroke();
        fx.strokeStyle="rgba(255,255,255,"+k.toFixed(3)+")";
        fx.lineWidth=.8+2.8*k;
        fx.beginPath(); fx.moveTo(p.t[0],p.t[1]); fx.lineTo(q.t[0],q.t[1]); fx.stroke();
      }
    }
    /* the cut: a hairline of light along the centre line, exactly where the black screen will part */
    const hs=st-(SW_E-25);
    if(hs>0&&hs<520) {
      const a=1-clamp01(hs/520),y=H/2;
      const g=fx.createLinearGradient(0,0,W,0);
      g.addColorStop(0,"rgba(240,236,252,0)");
      g.addColorStop(.12,"rgba(240,236,252,"+(.9*a).toFixed(3)+")");
      g.addColorStop(.88,"rgba(240,236,252,"+(.9*a).toFixed(3)+")");
      g.addColorStop(1,"rgba(240,236,252,0)");
      fx.fillStyle=g;
      fx.fillRect(0,y-.8,W,1.6);
      const g2=fx.createLinearGradient(0,0,W,0);
      g2.addColorStop(0,"rgba(112,82,170,0)");
      g2.addColorStop(.15,"rgba(112,82,170,"+(.22*a).toFixed(3)+")");
      g2.addColorStop(.85,"rgba(112,82,170,"+(.22*a).toFixed(3)+")");
      g2.addColorStop(1,"rgba(112,82,170,0)");
      fx.fillStyle=g2;
      fx.fillRect(0,y-4,W,8);
    }
    /* dissolve: the swept area breaks up into white and violet particles */
    if(!burst&&st>=SW_E-20) {
      burst=true;
      const n=W<700?70:120;
      for(let i=0;i<n;i++) {
        const tau=SW_S+10+Math.random()*(SW_E-SW_S+60),p=poseSlash(tau),p2=poseSlash(tau+8);
        const ly=40+Math.pow(Math.random(),.6)*520,a=toScreen(50,ly,p),b=toScreen(50,ly,p2);
        addParticle(a[0],a[1],(b[0]-a[0])/.008*.022+(Math.random()-.5)*60,(b[1]-a[1])/.008*.022+(Math.random()-.5)*60-10,
          .9+Math.random()*1.0,1.2+Math.random()*2.6);
      }
    }
    if(!burst2&&st>=SW_E+FOLLOW_MS*.55) {
      burst2=true;
      const p=poseSlash(st),n=W<700?35:55;
      for(let i=0;i<n;i++) {
        const a=toScreen(50,30+Math.random()*560,p);
        addParticle(a[0],a[1],(Math.random()-.5)*90,(Math.random()-.5)*90-12,.8+Math.random()*.9,1.2+Math.random()*2.6);
      }
    }
  }
  function drawFx(t,st,dt,pose,prev,sN,vis) {
    fx.clearRect(0,0,W,H);
    fx.globalCompositeOperation="lighter";
    if(st>=0) drawSlash(st,sN);
    emitAura(t,pose,prev,sN,vis);
    const drag=Math.exp(-1.3*dt);
    for(let i=parts.length-1;i>=0;i--) {
      const p=parts[i];
      p.age+=dt;
      if(p.age>=p.life) { parts.splice(i,1); continue; }
      p.vx*=drag; p.vy*=drag;
      p.x+=p.vx*dt; p.y+=p.vy*dt;
      fx.globalAlpha=Math.min(1,p.age*10)*Math.pow(1-p.age/p.life,1.3)*.95;
      const d=p.size*7;
      fx.drawImage(p.spr,p.x-d/2,p.y-d/2,d,d);
    }
    fx.globalAlpha=1;
    fx.globalCompositeOperation="source-over";
  }

  /* ----- timeline ----- */
  function shutDown() {
    stopped=true;
    cancelAnimationFrame(raf);
    window.removeEventListener("resize",onResize);
    smokeCv.style.display="none";
    fxCv.style.display="none";
    topHalf.style.display="none";
    botHalf.style.display="none";
  }
  function fail() {
    if(failed) return;
    failed=true;
    shutDown();
    if(resolveIntro) resolveIntro();
    if(slashReq) {
      if(!revealed) { revealed=true; if(onReveal) onReveal(); }
      if(resolveDone) resolveDone();
    }
  }
  function frame(now) {
    if(stopped) return;
    try {
      if(t0===null) { t0=now; last=now; }
      const t=now-t0,dt=Math.min(.05,Math.max(.001,(now-last)/1000));
      last=now;
      if(!introReached&&t>=INTRO_END) { introReached=true; resolveIntro(); }
      if(slashReq&&slashT===null&&introReached) { slashT=t; planSlash(poseIdle(t)); }
      const st=slashT===null?-1:t-slashT;
      const pose=poseAt(t),prev=poseAt(t-16);
      sNs+=(speedOf(pose,prev)-sNs)*.4;
      const gone=st>=0?easeIn((st-(SW_E+15))/(FOLLOW_MS*.8),1.6):0;
      const vis=easeOut((t-FADE_IN)/900,3)*(1-gone);
      let smokeK=1,push=0;
      if(st>=0) { smokeK=1-clamp01((st-180)/1000); push=.9*easeIn(st/650,2); }
      drawSmoke(dt,easeOut((t-300)/1400,2)*smokeK*1.2,1+.9*Math.sin(Math.PI*clamp01((t-1700)/2400)),push);
      updateKatana(t,gone,pose,sNs);
      if(text) text.style.opacity=(easeOut((t-1300)/700,2)*(1-clamp01(st/300))).toFixed(3);
      if(st>=OPEN_AT) {
        if(!revealed) { revealed=true; if(onReveal) onReveal(); }
        const oh=easeInOut((st-OPEN_AT)/OPEN_MS);
        topHalf.style.transform="translate3d(0,"+(-oh*101).toFixed(3)+"%,0)";
        botHalf.style.transform="translate3d(0,"+(oh*101).toFixed(3)+"%,0)";
        if(st>=OPEN_AT+OPEN_MS) loader.style.pointerEvents="none";
      }
      drawFx(t,st,dt,pose,prev,sNs,vis);
      if(st>=0&&((st>OPEN_AT+OPEN_MS+20&&parts.length===0)||st>3600)) {
        shutDown();
        if(resolveDone) resolveDone();
        return;
      }
      raf=requestAnimationFrame(frame);
    } catch (err) {
      fail();
    }
  }
  function onResize() {
    sizeCanvases();
    initPuffs();
  }

  try {
    sizeCanvases();
    for(let i=0;i<3;i++) darkSp.push(puffSprite("96,96,104",1234+i*977));
    for(let i=0;i<2;i++) whiteSp.push(puffSprite("226,226,234",2468+i*811));
    for(let i=0;i<2;i++) purpleSp.push(puffSprite("104,78,150",4321+i*613));
    if(reduceMotion) {
      /* static, fully drawn katana (sheath removed, blade lit softly) and no canvas work */
      staticMode=true;
      updateKatana(6000,0,poseIdle(6000),0);
      if(text) text.style.opacity="1";
      setTimeout(function() { resolveIntro(); },700);
    } else {
      initPuffs();
      window.addEventListener("resize",onResize);
      raf=requestAnimationFrame(frame);
      setTimeout(function() { if(resolveIntro) resolveIntro(); },INTRO_END+3000); /* safety net */
    }
  } catch (err) {
    fail();
  }
  return api;
})();

/* ---------- Loading: the dashboard is revealed only when BOTH the loader intro has
   finished AND the first stats request has finished. The Black & White loader additionally
   waits for the window "load" event, then plays the slash that reveals the site. ---------- */
const pageReady=new Promise(resolve=>{
  if(document.readyState==="complete") { resolve(); return; }
  window.addEventListener("load",()=>resolve(),{once:true});
  setTimeout(resolve,8000); /* never wait forever for a slow image */
});
const loaderFinished=new Promise(resolve=>{
  if(katana.active) { katana.introDone.then(resolve); return; }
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
  await loaderFinished;
  const loader=document.getElementById("loadingScreen");
  if(katana.active) {
    await pageReady;
    await katana.finish(()=>{ document.body.classList.add("revealed"); });
  } else {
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
    const response=await fetch("/get-skills",{cache:"no-store"});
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
		_, _ = io.WriteString(w, strings.ReplaceAll(dashboardHTML, "{{TRACKER_URL}}", trackerURL()))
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
		playerID := rankPlayerID
		if playerID == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Player ID not configured"})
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
