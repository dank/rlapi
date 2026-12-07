package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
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
	deviceID     string
	deviceSecret string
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

type AuthBridgeData struct {
	RefreshToken    string `json:"refresh_token"`
	AccountID       string `json:"account_id"`
	DeviceID        string `json:"device_id"`
	DeviceSecret    string `json:"device_secret"`
	EpicRefreshToken string `json:"epic_refresh_token"`
	EOSRefreshToken  string `json:"eos_refresh_token"`
}

func getAuthFromBridge() (*AuthBridgeData, error) {
	data, err := bridge(http.MethodGet, "")
	if err != nil {
		return nil, err
	}

	var authData AuthBridgeData
	if err := json.Unmarshal(data, &authData); err != nil {
		return nil, fmt.Errorf("could not parse saved authentication: %w", err)
	}

	// Support the EOS-specific field if refresh_token is empty.
	if authData.RefreshToken == "" {
		authData.RefreshToken = authData.EOSRefreshToken
	}

	return &authData, nil
}

func saveToken(token string) error {
	_, err := bridge(http.MethodPost, token)
	return err
}

func saveDeviceCredentials(accountID, deviceID, deviceSecret, epicRefreshToken string) error {
	endpoint := os.Getenv("AUTH_BRIDGE_URL")
	secret := os.Getenv("AUTH_BRIDGE_SECRET")

	if endpoint == "" || secret == "" {
		return fmt.Errorf("authentication bridge is not configured")
	}

	payload := map[string]string{
		"account_id":         accountID,
		"device_id":          deviceID,
		"device_secret":      deviceSecret,
		"epic_refresh_token": epicRefreshToken,
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	req, err := http.NewRequest(
		http.MethodPost,
		endpoint,
		strings.NewReader(string(data)),
	)
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")

	resp, err := bridgeClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("could not save Device Auth: HTTP %d: %s", resp.StatusCode, string(body))
	}

	return nil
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

	log.Printf("EOS refresh token expires in: %d seconds", token.RefreshExpiresIn)
    log.Printf("EOS refresh token expires at: %s", token.RefreshExpiresAt)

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
// restoreDeviceAuth restores Epic authentication using saved device credentials.
func (a *App) restoreDeviceAuth(accountID, deviceID, deviceSecret string) error {
	if accountID == "" || deviceID == "" || deviceSecret == "" {
		return fmt.Errorf("incomplete Epic Device Auth credentials")
	}

	device := &rlapi.EpicDeviceAuth{
		AccountID:    accountID,
		DeviceID:    deviceID,
		DeviceSecret: deviceSecret,
	}

	epicToken, err := a.egs.AuthenticateWithDeviceAuth(device)
	if err != nil {
		return fmt.Errorf("Epic Device Auth failed: %w", err)
	}

	if epicToken.AccessToken == "" {
		return fmt.Errorf("Epic returned an empty access token")
	}

	exchangeCode, err := a.egs.GetExchangeCode(epicToken.AccessToken)
	if err != nil {
		return fmt.Errorf("failed to get EOS exchange code: %w", err)
	}

	eosToken, err := a.egs.ExchangeEOSToken(exchangeCode)
	if err != nil {
		return fmt.Errorf("failed to exchange EOS token: %w", err)
	}

	if err := a.acceptToken(eosToken); err != nil {
		return fmt.Errorf("failed to connect to Rocket League: %w", err)
	}

	a.mu.Lock()
	a.accountID = accountID
	a.deviceID = deviceID
	a.deviceSecret = deviceSecret
	a.mu.Unlock()

	return nil
}

// setAuthFailure records an authentication failure.
func setAuthFailure(app *App, err error) {
	app.mu.Lock()
	app.authState = "failed"

	if err != nil {
		app.authError = err.Error()
	} else {
		app.authError = "Unknown authentication error"
	}

	app.mu.Unlock()

	if err != nil {
		log.Printf("Epic authentication failed: %v", err)
	}
}

func refreshEOSFromBridge() (*rlapi.EOSTokenResponse, error) {
	endpoint := os.Getenv("AUTH_BRIDGE_URL")
	secret := os.Getenv("AUTH_BRIDGE_SECRET")

	if endpoint == "" {
		return nil, fmt.Errorf("AUTH_BRIDGE_URL is not configured")
	}

	if secret == "" {
		return nil, fmt.Errorf("AUTH_BRIDGE_SECRET is not configured")
	}

	endpoint = strings.TrimSuffix(
		strings.TrimRight(endpoint, "/"),
		"/internal/auth",
	)

	endpoint += "/internal/refresh"

	req, err := http.NewRequest(
		http.MethodPost,
		endpoint,
		strings.NewReader("{}"),
	)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{
		Timeout: 35 * time.Second,
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Cloudflare refresh request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf(
			"Cloudflare refresh failed (HTTP %d): %s",
			resp.StatusCode,
			string(body),
		)
	}

	var result struct {
		Success bool                   `json:"success"`
		Token   rlapi.EOSTokenResponse `json:"token"`
		Error   string                 `json:"error"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("invalid Cloudflare response: %w", err)
	}

	if !result.Success {
		return nil, fmt.Errorf("Cloudflare refresh failed: %s", result.Error)
	}

	if result.Token.AccessToken == "" ||
		result.Token.RefreshToken == "" {
		return nil, fmt.Errorf("Cloudflare returned incomplete EOS tokens")
	}

	return &result.Token, nil
}

func (a *App) restoreAuth() {
	authData, err := getAuthFromBridge()

	if err == nil && authData != nil {

		// First, try restoring persistent Epic Device Auth credentials.
		if authData.AccountID != "" &&
			authData.DeviceID != "" &&
			authData.DeviceSecret != "" {

			if err := a.restoreDeviceAuth(
				authData.AccountID,
				authData.DeviceID,
				authData.DeviceSecret,
			); err == nil {
				log.Println("Epic authentication restored using Device Auth")
				return
			} else {
				log.Printf("Device Auth restoration failed: %v", err)
			}
		}

		// Restore using Cloudflare's centralized EOS refresh.
		if authData.RefreshToken != "" {
			token, err := refreshEOSFromBridge()

			if err == nil {
				if err := a.acceptToken(token); err == nil {
					log.Println("Epic authentication restored using Cloudflare EOS refresh")
					return
				} else {
					log.Printf("Failed to accept EOS token: %v", err)
				}
			} else {
				log.Printf("Cloudflare EOS restoration failed: %v", err)
			}
		}

	} else if err != nil {
		log.Printf("Could not retrieve saved authentication: %v", err)
	}

	log.Println("No valid saved authentication found")
}

func (a *App) ensureAuthLocked() error {

	// Refresh through Cloudflare when the access token
	// expires in less than five minutes.
	if time.Until(a.expiresAt) < 5*time.Minute {

		token, err := refreshEOSFromBridge()
		if err != nil {
			return err
		}

		a.refreshToken = token.RefreshToken
		a.accessToken = token.AccessToken
		a.accountID = token.AccountID

		a.expiresAt = time.Now().Add(
			time.Duration(token.ExpiresIn) * time.Second,
		)

		if token.ExpiresAt != "" {
			if parsed, err := time.Parse(
				time.RFC3339,
				token.ExpiresAt,
			); err == nil {
				a.expiresAt = parsed
			}
		}

		if err := a.connectLocked(); err != nil {
			return err
		}
	}

	// Reconnect if Rocket League RPC is disconnected.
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

const dashboardHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="theme-color" content="#080D18">
<title>Rocket League Stats</title>
<style>
:root {
  color-scheme: dark;
  --bg:#080D18; --panel:#111B2B; --panel2:#17263A; --border:#294563;
  --text:#EDF5FF; --muted:#91A9C4; --accent:#58A9FF; --accent-dark:#07111F;
  --glow:#102D50; --feature-glow:#2476C755; --avatar-start:#1C4168;
  --loader-bg:#080D18; --loader-accent:#58A9FF; --loader-muted:#91A9C4;
  --loader-ring:#294563;
}
* { box-sizing:border-box; }
body {
  margin:0;
  background:radial-gradient(ellipse at 50% -20%,var(--glow) 0%,transparent 55%),var(--bg);
  color:var(--text);
  font-family:Inter,"Plus Jakarta Sans",-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;
}
main { width:min(1050px,100%); margin:auto; padding:35px 20px 60px; }
header { text-align:center; margin-bottom:18px; position:relative; padding:0 150px; }
h1 { font-size:clamp(24px,5vw,36px); letter-spacing:.13em; margin:0; font-weight:850; }
.subtitle { color:var(--muted); font-size:13px; margin-top:9px; }
.profile-row { display:flex; align-items:center; justify-content:center; gap:11px; margin-top:17px; }
.avatar {
  width:43px; height:43px; border-radius:50%; display:grid; place-items:center; overflow:hidden;
  background:linear-gradient(145deg,var(--avatar-start),var(--panel2));
  border:1px solid var(--accent); color:var(--accent); flex-shrink:0;
}
.avatar svg { width:25px; height:25px; }
.player-name { font-size:15px; font-weight:800; }
.tracker-link {
  position:absolute; right:0; top:0; display:inline-flex; align-items:center; justify-content:center;
  gap:7px; min-height:42px; padding:0 13px; border:1px solid var(--border); border-radius:10px;
  background:var(--panel2); color:var(--text); text-decoration:none; font-size:11px; font-weight:800;
  transition:.2s;
}
.tracker-link:hover { border-color:var(--accent); color:var(--accent); transform:translateY(-1px); }
.header-actions { display:flex; justify-content:center; gap:10px; margin-top:17px; }
button {
  border:0; border-radius:10px; padding:12px 18px; min-height:44px; font-weight:750;
  cursor:pointer; font-size:13px; transition:opacity .2s,transform .2s;
}
button:active { transform:scale(.97); }
button:disabled { opacity:.55; cursor:wait; }
.primary-btn { background:var(--accent); color:var(--accent-dark); }
.secondary-btn { background:var(--panel2); border:1px solid var(--border); color:var(--text); }
.status { text-align:center; color:var(--muted); font-size:12px; margin:13px 0 22px; }
.error {
  background:#48252b; border:1px solid #a34b58; color:#ffdce0; padding:14px;
  border-radius:10px; margin-bottom:18px; font-size:13px;
}
.section-heading { display:flex; align-items:center; gap:10px; margin:28px 0 13px; }
.section-heading h2 { font-size:15px; letter-spacing:.09em; text-transform:uppercase; margin:0; }
.section-heading span { height:1px; flex:1; background:var(--border); }
.card {
  background:linear-gradient(145deg,var(--panel2),var(--panel));
  border:1px solid var(--border); border-radius:17px; padding:20px; min-width:0;
}
.reward-grid { display:grid; grid-template-columns:repeat(2,minmax(0,1fr)); gap:12px; }
.reward-box { background:var(--panel); border:1px solid var(--border); border-radius:13px; padding:15px; }
.reward-box .stat-value { font-size:23px; }
.reward-note { color:var(--muted); font-size:11px; line-height:1.6; margin-top:10px; grid-column:1/-1; }
.featured {
  position:relative; overflow:hidden; padding:25px; border-color:var(--accent);
  background:radial-gradient(ellipse at 100% 0%,var(--feature-glow),transparent 55%),
    linear-gradient(135deg,var(--panel2),var(--panel) 75%);
}
.featured::after {
  content:var(--featured-mark,""); position:absolute; right:20px; top:10px; font-size:100px;
  color:var(--accent); opacity:.07; pointer-events:none;
}
.featured-label { color:var(--accent); font-size:11px; font-weight:800; letter-spacing:.15em; text-transform:uppercase; }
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
.mode-name { color:var(--muted); font-size:12px; margin-bottom:5px; }
.mode-rank { font-size:18px; font-weight:850; }
.mode-division { color:var(--muted); font-size:11px; margin-top:3px; }
.mode-mmr { font-size:25px; font-weight:900; margin-top:17px; font-variant-numeric:tabular-nums; }
.mode-stats { display:grid; grid-template-columns:repeat(2,minmax(0,1fr)); gap:13px; border-top:1px solid var(--border); margin-top:15px; padding-top:14px; }
.mode-stats .stat-value { font-size:14px; }
.unavailable { color:var(--muted); font-size:13px; margin-top:15px; }
.theme-toggle {
  position:absolute; left:0; top:0; min-height:42px; padding:0 15px;
  border:1px solid var(--border); border-radius:9px; background:var(--panel2);
  color:var(--text); font-size:11px; font-weight:850; letter-spacing:.06em;
}
.theme-toggle:hover { border-color:var(--accent); color:var(--accent); }
footer { text-align:center; color:var(--muted); font-size:11px; margin-top:38px; line-height:1.8; }

/* Independently configurable initial loading screen. */
#loadingScreen {
  position:fixed; inset:0; z-index:9999; display:flex; align-items:center; justify-content:center;
  flex-direction:column; background:radial-gradient(ellipse at 50% 40%,var(--loader-glow,#49313f) 0%,transparent 55%),var(--loader-bg);
  transition:opacity .45s ease,visibility .45s ease;
}
#loadingScreen.loader-hidden { opacity:0; visibility:hidden; pointer-events:none; }
.loader-flower { color:var(--loader-accent); font-size:46px; animation:flowerPulse 1.2s ease-in-out infinite; }
.loader-spinner { width:38px; height:38px; border:3px solid var(--loader-ring); border-top-color:var(--loader-accent); border-radius:50%; margin-top:20px; animation:spin .9s linear infinite; }
.loader-title { margin-top:23px; color:var(--loader-accent); font-size:16px; font-weight:850; letter-spacing:.15em; text-align:center; }
.loader-subtitle { color:var(--loader-muted); font-size:12px; margin-top:9px; text-align:center; padding:0 18px; }
.loader-pulse,.loader-orbit { display:none; width:54px; height:54px; position:relative; margin-top:15px; }
.loader-pulse span { position:absolute; inset:0; border:2px solid var(--loader-accent); border-radius:50%; animation:pulseRing 1.5s ease-out infinite; }
.loader-pulse span:nth-child(2) { animation-delay:.5s; }
.loader-pulse span:nth-child(3) { animation-delay:1s; }
.loader-orbit::before,.loader-orbit::after { content:""; position:absolute; inset:4px; border:2px solid var(--loader-ring); border-radius:50%; }
.loader-orbit::after { inset:4px 4px 4px 4px; border-color:transparent var(--loader-accent) transparent transparent; animation:spin 1.1s linear infinite; }
#loadingScreen[data-loader-theme="minimal"] .loader-flower { display:none; }
#loadingScreen[data-loader-theme="minimal"] .loader-spinner { margin-top:0; }
#loadingScreen[data-loader-theme="pulse"] .loader-flower,
#loadingScreen[data-loader-theme="pulse"] .loader-spinner,
#loadingScreen[data-loader-theme="orbit"] .loader-flower,
#loadingScreen[data-loader-theme="orbit"] .loader-spinner { display:none; }
#loadingScreen[data-loader-theme="pulse"] .loader-pulse,
#loadingScreen[data-loader-theme="orbit"] .loader-orbit { display:block; }
#loadingScreen[data-loader-theme="pulse"] .loader-title,
#loadingScreen[data-loader-theme="orbit"] .loader-title { margin-top:22px; }
@keyframes spin { to { transform:rotate(360deg); } }
@keyframes flowerPulse { 50% { transform:scale(1.16); opacity:.65; } }
@keyframes pulseRing { 0% { transform:scale(.35); opacity:0; } 35% { opacity:.8; } 100% { transform:scale(1); opacity:0; } }
@media(max-width:700px) {
  main { padding:27px 13px 45px; }
  header { padding:54px 0 0; }
  .theme-toggle { top:0; left:0; }
  .tracker-link { position:static; margin-top:15px; }
  .header-actions { margin-top:13px; }
  .mode-grid { grid-template-columns:1fr; }
  .featured { padding:20px; }
  .featured-content { gap:14px; }
  .rank-emblem { width:78px; height:78px; }
  .featured-stats { gap:7px; }
  .stat-value { font-size:14px; }
}
@media(prefers-reduced-motion:reduce) {
  #loadingScreen,.loader-flower,.loader-spinner,.loader-pulse span,.loader-orbit::after { animation:none !important; transition:none !important; }
}
@media(prefers-reduced-motion:no-preference) {
  .card { animation:appear .45s ease both; }
  @keyframes appear { from { opacity:0; transform:translateY(8px); } to { opacity:1; transform:translateY(0); } }
}
</style>
</head>
<body>
<div id="loadingScreen" role="status" aria-live="polite" data-loader-theme="blue">
  <div class="loader-flower" aria-hidden="true">&#10022;</div>
  <div class="loader-spinner" aria-hidden="true"></div>
  <div class="loader-pulse" aria-hidden="true"><span></span><span></span><span></span></div>
  <div class="loader-orbit" aria-hidden="true"></div>
  <div class="loader-title">ROCKET LEAGUE STATS</div>
  <div class="loader-subtitle">Loading your competitive profile...</div>
</div>

<main>
<header>
  <h1>ROCKET LEAGUE STATS</h1>
  <button class="theme-toggle" id="themeToggle" type="button" aria-label="Switch to blue theme">SAKURA THEME</button>
  <div class="profile-row">
    <div class="avatar" aria-label="Player avatar placeholder">
      <svg viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <circle cx="12" cy="8" r="4" fill="currentColor" opacity=".9"/>
        <path d="M4 21c0-4.2 3.4-7 8-7s8 2.8 8 7" fill="currentColor" opacity=".65"/>
      </svg>
    </div>
    <div><div class="player-name">Unknown</div></div>
  </div>
  <div class="subtitle">Competitive profile</div>
  <a class="tracker-link" href="https://rocketleague.tracker.network/rocket-league/profile/epic/db7d4a06fec3433bb3d2248a5c28ba10/overview" target="_blank" rel="noopener noreferrer">
    Tracker.gg Stats <span aria-hidden="true">&#8599;</span>
  </a>
  <div class="header-actions">
    <button class="primary-btn" id="refresh" type="button">&#8635; Refresh stats</button>
  </div>

</header>

<div class="section-heading"><h2>Season rewards</h2><span></span></div>
<section class="reward-grid" id="rewards">
  <div class="reward-box"><div class="stat-label">Season reward level</div><div class="stat-value" id="rewardLevel">&#8212;</div></div>
  <div class="reward-box"><div class="stat-label">Reward-level wins</div><div class="stat-value" id="rewardWins">&#8212;</div></div>
  <div class="reward-note">Reward-level wins are a separate API field, not your total match wins.</div>
</section>

<div class="status" id="status">Loading player statistics...</div>
<div id="error"></div>

<div class="section-heading"><h2>Historical highest rank</h2><span></span></div>
<section class="card featured" id="featured">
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

<script>
const PLAYER_ID = "Epic|db7d4a06fec3433bb3d2248a5c28ba10|0";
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

const THEMES = {
  sakura: {
    bg:"#161318",panel:"#211C24",panel2:"#29212B",border:"#4A3842",
    text:"#F7F1EE",muted:"#9D8D99",accent:"#E5B2BD",accentDark:"#161318",
    glow:"#49313f",featureGlow:"#69445355",avatarStart:"#48333f"
  },
  blue: {
    bg:"#080D18",panel:"#111B2B",panel2:"#17263A",border:"#294563",
    text:"#EDF5FF",muted:"#91A9C4",accent:"#58A9FF",accentDark:"#07111F",
    glow:"#102D50",featureGlow:"#2476C755",avatarStart:"#1C4168"
  }
};
const defaultPrefs = {theme:"blue"};
let prefs = {...defaultPrefs};
function readPrefs() {
  try {
    const saved=JSON.parse(localStorage.getItem("rlStatsAppearanceV2")||"null");
    if(saved && (saved.theme==="sakura" || saved.theme==="blue")) prefs.theme=saved.theme;
  } catch (_) {}
}
function savePrefs() {
  try { localStorage.setItem("rlStatsAppearanceV2",JSON.stringify(prefs)); } catch (_) {}
}
function setVars(values) {
  const root=document.documentElement;
  Object.keys(values).forEach(key=>root.style.setProperty(key,values[key]));
}
function applyTheme(name) {
  const selected=name==="blue"?"blue":"sakura";
  prefs.theme=selected;
  const t=THEMES[selected];
  setVars({
    "--bg":t.bg,"--panel":t.panel,"--panel2":t.panel2,"--border":t.border,
    "--text":t.text,"--muted":t.muted,"--accent":t.accent,"--accent-dark":t.accentDark,
    "--glow":t.glow,"--feature-glow":t.featureGlow,"--avatar-start":t.avatarStart,
    "--loader-bg":t.bg,"--loader-accent":t.accent,"--loader-muted":t.muted,
    "--loader-ring":t.border,"--loader-glow":t.glow,
    "--featured-mark":selected==="sakura"?"'\\\\273F'":"''"
  });
  const flower=document.querySelector(".loader-flower");
  if(flower) flower.textContent=selected==="blue"?"\u2726":"\u273F";
  const button=document.getElementById("themeToggle");
  if(button) {
    button.textContent=selected==="sakura"?"SAKURA THEME":"BLUE THEME";
    button.setAttribute("aria-label",selected==="sakura"?"Switch to blue theme":"Switch to sakura theme");
  }
  const loading=document.getElementById("loadingScreen");
  if(loading) loading.dataset.loaderTheme=selected;
  savePrefs();
}
function initAppearance() {
  readPrefs();
  applyTheme(prefs.theme);
  document.getElementById("themeToggle").addEventListener("click",()=>{
    applyTheme(prefs.theme==="sakura"?"blue":"sakura");
  });
}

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
  return Number.isFinite(mmr)?Math.round(mmr*20+100).toLocaleString():"&#8212;";
}
function displayPeakMMR(peak) {
  const mmr=Number(peak.peak_mmr);
  return Number.isFinite(mmr)?Math.round(mmr).toLocaleString():"&#8212;";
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
function makeModeCard(skill) {
  const card=createElement("article","card mode-card");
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
function makeUnavailableCard(name) {
  const card=createElement("article","card mode-card");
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
  document.getElementById("peakMatches").textContent=currentSkill?formatNumber(currentSkill.MatchesPlayed):"&#8212;";
  document.getElementById("peakStreak").textContent=currentSkill?formatStreak(currentSkill.WinStreak):"&#8212;";
  document.getElementById("peakEmblem").replaceChildren(rankBadgeImage(Number(peak.tier)));
}
function updateFeaturedFallback(skills) {
  const ranked=skills.filter(s=>Number(s.Tier)>0).sort((a,b)=>getRankScore(b)-getRankScore(a));
  const skill=ranked[0]||skills[0];
  if(!skill) {
    document.getElementById("peakMode").textContent="No rank data";
    document.getElementById("peakRank").textContent="Unavailable";
    document.getElementById("peakDivision").textContent="";
    document.getElementById("peakMMR").textContent="&#8212;";
    document.getElementById("peakRecord").textContent="No historical record is available yet.";
    document.getElementById("peakMatches").textContent="&#8212;";
    document.getElementById("peakStreak").textContent="&#8212;";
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
    levels&&levels.SeasonLevel!==undefined?formatNumber(levels.SeasonLevel):"&#8212;";
  document.getElementById("rewardWins").textContent=
    levels&&levels.SeasonLevelWins!==undefined?formatNumber(levels.SeasonLevelWins):"&#8212;";
}
function renderSkills(skills,data) {
  const mainModes=document.getElementById("mainModes");
  mainModes.replaceChildren();

  const sorted=skills.slice().sort((a,b)=>Number(a.Playlist)-Number(b.Playlist));
  const byPlaylist=new Map();
  sorted.forEach(skill=>byPlaylist.set(Number(skill.Playlist),skill));

  mainPlaylistIDs.forEach(id=>{
    const skill=byPlaylist.get(id);
    mainModes.appendChild(skill?makeModeCard(skill):makeUnavailableCard(playlistName(id)));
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

const loadingStartedAt=performance.now();
let initialLoadFinished=false;
async function finishInitialLoading() {
  if(initialLoadFinished) return;
  initialLoadFinished=true;
  const remaining=Math.max(0,2500-(performance.now()-loadingStartedAt));
  if(remaining>0) await new Promise(resolve=>setTimeout(resolve,remaining));
  const loader=document.getElementById("loadingScreen");
  if(loader) loader.classList.add("loader-hidden");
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

initAppearance();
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

	mux := http.NewServeMux()

	dashboardHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, dashboardHTML)
	}

	mux.HandleFunc("GET /", dashboardHandler)
	mux.HandleFunc("GET /stats", dashboardHandler)

	mux.Handle("GET /badges/", http.StripPrefix(
		"/badges/",
		http.FileServer(http.Dir("./badge")),
	))

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		connected := app.rpc != nil && app.rpc.IsConnected()
		app.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]bool{
			"online": true, "authenticated": connected,
		})
	})
// ==========================================
// PERSISTENT EPIC DEVICE AUTH
// ==========================================

mux.HandleFunc("GET /auth/epic/start", adminOnly(func(w http.ResponseWriter, r *http.Request) {
	app.mu.Lock()

	if app.authState == "starting" ||
    app.authState == "processing" {
		app.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "Another authentication process is running",
		})
		return
	}

	app.authState = "starting"
	app.authError = ""
	app.mu.Unlock()

	authURL := app.egs.GetAuthURL()

	if authURL == "" {
		app.mu.Lock()
		app.authState = "failed"
		app.authError = "Could not generate Epic login URL"
		app.mu.Unlock()

		writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "Could not generate Epic login URL",
		})
		return
	}

	app.mu.Lock()
	app.authState = "awaiting_authorization"
	app.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]string{
		"auth_url": authURL,
		"instructions": "Open auth_url, log in to Epic, and obtain the authorizationCode from the response.",
	})
}))

mux.HandleFunc("POST /auth/epic/complete", adminOnly(func(w http.ResponseWriter, r *http.Request) {
	var request struct {
		AuthorizationCode string `json:"authorization_code"`
	}

	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)

	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "Invalid JSON request",
		})
		return
	}

	code := strings.TrimSpace(request.AuthorizationCode)
	if code == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "Missing authorization_code",
		})
		return
	}

	app.mu.Lock()

	if app.authState == "processing" {
		app.mu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "Authentication is already processing",
		})
		return
	}

	app.authState = "processing"
	app.authError = ""
	app.mu.Unlock()

	// Exchange the authorization code for an Epic access token.
	epicToken, err := app.egs.AuthenticateWithCode(code)
	if err != nil {
		setAuthFailure(app, err)
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": "Epic authorization-code exchange failed",
		})
		return
	}

	// Create persistent Device Auth credentials.
	device, err := app.egs.CreateDeviceAuth(
		epicToken.AccessToken,
		epicToken.AccountID,
	)
	if err != nil {
		setAuthFailure(app, err)
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": "Could not create Epic Device Auth credentials",
		})
		return
	}

	// Save the persistent credentials in Cloudflare D1.
	if err := saveDeviceCredentials(
		epicToken.AccountID,
		device.DeviceID,
		device.DeviceSecret,
		epicToken.RefreshToken,
	); err != nil {
		setAuthFailure(app, err)
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": "Could not save Device Auth credentials",
		})
		return
	}

	// Exchange the Epic access token for the EOS token Rocket League needs.
	exchangeCode, err := app.egs.GetExchangeCode(epicToken.AccessToken)
	if err != nil {
		setAuthFailure(app, err)
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": "Could not obtain EOS exchange code",
		})
		return
	}

	eosToken, err := app.egs.ExchangeEOSToken(exchangeCode)
	if err != nil {
		setAuthFailure(app, err)
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": "Could not exchange EOS token",
		})
		return
	}

	if err := app.acceptToken(eosToken); err != nil {
		setAuthFailure(app, err)
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": "Could not connect to Rocket League",
		})
		return
	}

	app.mu.Lock()
	app.accountID = epicToken.AccountID
	app.deviceID = device.DeviceID
	app.deviceSecret = device.DeviceSecret
	app.authState = "authenticated"
	app.authError = ""
	app.mu.Unlock()

	log.Println("Persistent Epic Device Auth successfully configured")

	writeJSON(w, http.StatusOK, map[string]string{
		"success": "true",
		"message": "Epic Device Auth configured and Rocket League connected",
	})
}))
	
mux.HandleFunc("GET /auth/start", adminOnly(func(w http.ResponseWriter, r *http.Request) {
    // Prevent multiple simultaneous Epic authorization sessions.
    app.mu.Lock()

    if app.authState == "starting" ||
        app.authState == "awaiting_authorization" ||
        app.authState == "processing" {

        state := app.authState
        app.mu.Unlock()

        writeJSON(w, http.StatusConflict, map[string]string{
            "error": "Authentication is already in progress",
            "status": state,
        })
        return
    }

    app.authState = "starting"
    app.authError = ""
    app.mu.Unlock()

    device, err := app.egs.AuthenticateWithDevice()
    if err != nil {
        app.mu.Lock()
        app.authState = "failed"
        app.authError = err.Error()
        app.mu.Unlock()

        writeJSON(w, http.StatusInternalServerError, map[string]string{
            "error": err.Error(),
        })
        return
    }

    app.mu.Lock()
    app.device = device
    app.authState = "awaiting_authorization"
    app.mu.Unlock()

    go func() {
        log.Println("Waiting for Epic authorization...")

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
            log.Printf("Epic authorization failed: %v", err)
            return
        }

        app.authState = "authenticated"
        app.authError = ""

        log.Println("Epic authentication successful!")
    }()

    writeJSON(w, http.StatusOK, map[string]interface{}{
        "verification_url": device.VerificationURI,
        "user_code": device.UserCode,
        "expires_in": device.ExpiresIn,
    })
}))

	mux.HandleFunc("POST /auth/complete", adminOnly(func(w http.ResponseWriter, r *http.Request) {
    app.mu.Lock()
    defer app.mu.Unlock()

    writeJSON(w, http.StatusOK, map[string]string{
        "status": app.authState,
        "error":  app.authError,
    })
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
