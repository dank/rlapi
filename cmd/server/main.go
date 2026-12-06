package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dank/rlapi"
)

const rankPlayerID = "Epic|db7d4a06fec3433bb3d2248a5c28ba10|0"

var rankNames = []string{
	"Unranked",
	"Bronze I",
	"Bronze II",
	"Bronze III",
	"Silver I",
	"Silver II",
	"Silver III",
	"Gold I",
	"Gold II",
	"Gold III",
	"Platinum I",
	"Platinum II",
	"Platinum III",
	"Diamond I",
	"Diamond II",
	"Diamond III",
	"Champion I",
	"Champion II",
	"Champion III",
	"Grand Champion I",
	"Grand Champion II",
	"Grand Champion III",
	"Supersonic Legend",
}

var shortRankNames = []string{
	"U",
	"B I",
	"B II",
	"B III",
	"S I",
	"S II",
	"S III",
	"G I",
	"G II",
	"G III",
	"P I",
	"P II",
	"P III",
	"D I",
	"D II",
	"D III",
	"C I",
	"C II",
	"C III",
	"GC I",
	"GC II",
	"GC III",
	"SSL",
}

var divisionNames = []string{"I", "II", "III", "IV"}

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

var bridgeClient = &http.Client{Timeout: 20 * time.Second}

func bridge(method, token string) ([]byte, error) {
	url := os.Getenv("AUTH_BRIDGE_URL")
	secret := os.Getenv("AUTH_BRIDGE_SECRET")

	if url == "" || secret == "" {
		return nil, fmt.Errorf("authentication bridge is not configured")
	}

	var body io.Reader

	if method == http.MethodPost {
		data, _ := json.Marshal(map[string]string{
			"refresh_token": token,
		})
		body = strings.NewReader(string(data))
	}

	req, err := http.NewRequest(method, url, body)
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
			return fmt.Errorf(
				"RL_GAME_VERSION, RL_FEATURE_SET and RL_BUILD_SECRET must all be configured together",
			)
		}

		psynet.SetVersion(version, feature)
		psynet.SetBuildSecret(secret)
	}

	rpc, err := psynet.AuthPlayer(
		a.accessToken,
		a.accountID,
		"",
	)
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

	a.expiresAt = time.Now().Add(
		time.Duration(token.ExpiresIn) * time.Second,
	)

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

		a.expiresAt = time.Now().Add(
			time.Duration(token.ExpiresIn) * time.Second,
		)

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
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeText(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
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

	return fmt.Sprintf(
		"%s Div %s | %d MMR | WS: %+d",
		rank,
		divisionNames[skill.Division],
		mmr,
		skill.WinStreak,
	)
}

const dashboardHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="theme-color" content="#10131d">
<title>Rocket League Stats</title>
<style>
:root {
  color-scheme: dark;
  --bg: #10131d;
  --panel: #191e2b;
  --panel2: #202738;
  --border: #30394d;
  --text: #f3f5fa;
  --muted: #9ba8bd;
  --accent: #58a6ff;
}
* { box-sizing: border-box; }
body {
  margin: 0;
  background: var(--bg);
  color: var(--text);
  font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
}
main {
  width: min(1100px, 100%);
  margin: auto;
  padding: 28px 18px 50px;
}
header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 16px;
  flex-wrap: wrap;
  margin-bottom: 25px;
}
h1 { margin: 0; font-size: clamp(25px, 5vw, 36px); }
.subtitle { color: var(--muted); margin-top: 7px; font-size: 14px; }
button {
  background: var(--accent);
  color: #081321;
  border: 0;
  border-radius: 10px;
  padding: 12px 17px;
  font-weight: 750;
  font-size: 14px;
  cursor: pointer;
  min-height: 44px;
}
button:disabled { opacity: .55; cursor: wait; }
.status {
  color: var(--muted);
  font-size: 13px;
  margin: 12px 0 20px;
}
.reward {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
  margin-bottom: 26px;
}
.reward-box, .card {
  background: var(--panel);
  border: 1px solid var(--border);
  border-radius: 15px;
}
.reward-box { padding: 17px; }
.label {
  color: var(--muted);
  font-size: 12px;
  text-transform: uppercase;
  letter-spacing: .08em;
}
.value { font-size: 25px; font-weight: 800; margin-top: 8px; }
h2 { font-size: 19px; margin: 28px 0 13px; }
.grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 13px;
}
.card { padding: 17px; min-width: 0; }
.card-top {
  display: flex;
  justify-content: space-between;
  gap: 10px;
  align-items: flex-start;
}
.playlist { font-size: 12px; color: var(--muted); }
.rank { font-size: 20px; font-weight: 800; margin-top: 6px; }
.mmr { font-size: 26px; font-weight: 850; margin-top: 15px; }
.mmr small { color: var(--muted); font-size: 12px; font-weight: 500; }
.stats {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
  border-top: 1px solid var(--border);
  margin-top: 15px;
  padding-top: 13px;
}
.stat-value { font-weight: 700; margin-top: 5px; overflow-wrap: anywhere; }
.stat-label { color: var(--muted); font-size: 11px; }
.error {
  background: #48252b;
  border: 1px solid #a34b58;
  color: #ffdce0;
  padding: 14px;
  border-radius: 10px;
  margin: 15px 0;
}
footer {
  color: var(--muted);
  font-size: 12px;
  text-align: center;
  margin-top: 35px;
}
@media (max-width: 560px) {
  main { padding: 22px 13px 40px; }
  .grid { grid-template-columns: 1fr; }
  .reward { grid-template-columns: 1fr 1fr; }
}
</style>
</head>
<body>
<main>
<header>
  <div>
    <h1>Rocket League Stats</h1>
    <div class="subtitle">Player statistics and competitive playlists</div>
  </div>
  <button id="refresh" type="button">Refresh stats</button>
</header>

<div class="status" id="status">Loading player statistics...</div>
<div id="error"></div>

<section id="rewards" class="reward" hidden></section>

<h2>Competitive playlists</h2>
<section id="playlists" class="grid"></section>

<footer>
  Data provided by the Rocket League API.
  <br>Refresh to retrieve the latest available statistics.
</footer>
</main>

<script>
const rankNames = [
  "Unranked",
  "Bronze I", "Bronze II", "Bronze III",
  "Silver I", "Silver II", "Silver III",
  "Gold I", "Gold II", "Gold III",
  "Platinum I", "Platinum II", "Platinum III",
  "Diamond I", "Diamond II", "Diamond III",
  "Champion I", "Champion II", "Champion III",
  "Grand Champion I", "Grand Champion II", "Grand Champion III",
  "Supersonic Legend"
];

const playlistNames = {
  10: "1v1 Duel",
  11: "2v2 Doubles",
  13: "3v3 Standard"
};

function number(value, decimals) {
  const n = Number(value);
  if (!Number.isFinite(n)) return "—";
  return n.toFixed(decimals === undefined ? 0 : decimals);
}

function rankName(tier) {
  const t = Number(tier);
  return Number.isInteger(t) && t >= 0 && t < rankNames.length
    ? rankNames[t]
    : "Unknown rank";
}

function divisionName(division) {
  const names = ["I", "II", "III", "IV"];
  const d = Number(division);
  return Number.isInteger(d) && d >= 0 && d < 4
    ? "Div " + names[d]
    : "";
}

function displayMMR(skill) {
  const internal = Number(skill.MMR);
  if (!Number.isFinite(internal)) return "—";
  return String(Math.round(internal * 20 + 100));
}

function playlistName(id) {
  return playlistNames[id] || ("Playlist " + id);
}

function element(tag, className, content) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (content !== undefined) node.textContent = content;
  return node;
}

function makeStat(label, value) {
  const wrapper = element("div");
  wrapper.appendChild(element("div", "stat-label", label));
  wrapper.appendChild(element("div", "stat-value", value));
  return wrapper;
}

function makeCard(skill) {
  const card = element("article", "card");
  const top = element("div", "card-top");
  const left = element("div");

  left.appendChild(element("div", "playlist", playlistName(skill.Playlist)));
  left.appendChild(element("div", "rank", rankName(skill.Tier)));

  const division = Number(skill.Tier) === 0 || Number(skill.Tier) === 22
    ? ""
    : divisionName(skill.Division);

  if (division) {
    left.appendChild(element("div", "playlist", division));
  }

  top.appendChild(left);
  card.appendChild(top);

  const mmr = element("div", "mmr");
  mmr.appendChild(document.createTextNode(displayMMR(skill) + " "));
  mmr.appendChild(element("small", "", "MMR"));
  card.appendChild(mmr);

  const stats = element("div", "stats");

  stats.appendChild(makeStat("Win streak", number(skill.WinStreak)));
  stats.appendChild(makeStat("Matches played", number(skill.MatchesPlayed)));
  stats.appendChild(makeStat("Placement matches", number(skill.PlacementMatchesPlayed)));
  stats.appendChild(makeStat("Mu", number(skill.Mu, 2)));
  stats.appendChild(makeStat("Sigma", number(skill.Sigma, 3)));

  card.appendChild(stats);
  return card;
}

function showRewards(level, wins) {
  const rewards = document.getElementById("rewards");
  rewards.replaceChildren();

  rewards.appendChild(makeRewardBox("Season reward level", level));
  rewards.appendChild(makeRewardBox("Season level wins", wins));
  rewards.hidden = false;
}

function makeRewardBox(label, value) {
  const box = element("div", "reward-box");
  box.appendChild(element("div", "label", label));
  box.appendChild(element("div", "value", number(value)));
  return box;
}

async function loadStats() {
  const button = document.getElementById("refresh");
  const status = document.getElementById("status");
  const error = document.getElementById("error");
  const playlists = document.getElementById("playlists");

  button.disabled = true;
  status.textContent = "Fetching player statistics...";
  error.replaceChildren();

  try {
    const response = await fetch(
      "/get-skills?playerId=" +
      encodeURIComponent("Epic|db7d4a06fec3433bb3d2248a5c28ba10|0"),
      { cache: "no-store" }
    );

    if (!response.ok) {
      throw new Error("API returned HTTP " + response.status);
    }

    const data = await response.json();

    if (!Array.isArray(data.Skills)) {
      throw new Error("The API response did not contain a Skills list.");
    }

    playlists.replaceChildren();

    const skills = data.Skills.slice().sort(
      (a, b) => Number(a.Playlist) - Number(b.Playlist)
    );

    skills.forEach(skill => playlists.appendChild(makeCard(skill)));

    if (data.RewardLevels) {
      showRewards(
        data.RewardLevels.SeasonLevel,
        data.RewardLevels.SeasonLevelWins
      );
    }

    status.textContent =
      "Loaded " + skills.length + " playlists · Updated " +
      new Date().toLocaleTimeString();
  } catch (err) {
    error.appendChild(
      element("div", "error", "Could not load statistics: " + err.message)
    );
    status.textContent = "Statistics unavailable. Try refreshing.";
  } finally {
    button.disabled = false;
  }
}

document.getElementById("refresh").addEventListener("click", loadStats);
loadStats();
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

	// Visual dashboard.
	dashboardHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, dashboardHTML)
	}

	mux.HandleFunc("GET /", dashboardHandler)
	mux.HandleFunc("GET /stats", dashboardHandler)

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		connected := app.rpc != nil && app.rpc.IsConnected()
		app.mu.Unlock()

		writeJSON(w, 200, map[string]bool{
			"online":        true,
			"authenticated": connected,
		})
	})

	mux.HandleFunc("GET /auth/start", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		device, err := app.egs.AuthenticateWithDevice()
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}

		app.mu.Lock()
		app.device = device
		app.authState = "awaiting_authorization"
		app.authError = ""
		app.mu.Unlock()

		writeJSON(w, 200, map[string]interface{}{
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
			writeJSON(w, 400, map[string]string{"error": "Start authentication first"})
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

		writeJSON(w, 200, map[string]string{"status": "processing"})
	}))

	mux.HandleFunc("GET /auth/status", adminOnly(func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		defer app.mu.Unlock()

		writeJSON(w, 200, map[string]string{
			"status": app.authState,
			"error":  app.authError,
		})
	}))

	// Full data endpoint: unchanged.
	mux.HandleFunc("GET /get-skills", func(w http.ResponseWriter, r *http.Request) {
		playerID := strings.TrimSpace(r.URL.Query().Get("playerId"))

		if playerID == "" {
			writeJSON(w, 400, map[string]string{"error": "No player ID specified"})
			return
		}

		_, _, err := rlapi.ParsePlayerID(playerID)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "Invalid player ID"})
			return
		}

		app.mu.Lock()
		defer app.mu.Unlock()

		if err := app.ensureAuthLocked(); err != nil {
			writeJSON(w, 503, map[string]string{"error": err.Error()})
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()

		result, err := app.rpc.GetPlayerSkill(ctx, rlapi.PlayerID(playerID))
		if err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}

		writeJSON(w, 200, result)
	})

	// Nightbot endpoint: abbreviated ranks, 1s and 2s only.
	mux.HandleFunc("GET /get-rank", func(w http.ResponseWriter, r *http.Request) {
		app.mu.Lock()
		defer app.mu.Unlock()

		if err := app.ensureAuthLocked(); err != nil {
			writeText(w, 503, "Rank unavailable: authentication error")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()

		result, err := app.rpc.GetPlayerSkill(ctx, rlapi.PlayerID(rankPlayerID))
		if err != nil {
			writeText(w, 502, "Rank unavailable: Rocket League API error")
			return
		}

		var ones, twos rlapi.Skill
		foundOnes := false
		foundTwos := false

		for _, skill := range result.Skills {
			switch skill.Playlist {
			case 10:
				ones = skill
				foundOnes = true
			case 11:
				twos = skill
				foundTwos = true
			}
		}

		onesText := "Unavailable"
		twosText := "Unavailable"

		if foundOnes {
			onesText = formatRank(ones)
		}

		if foundTwos {
			twosText = formatRank(twos)
		}

		writeText(
			w,
			http.StatusOK,
			fmt.Sprintf("1s: %s | 2s: %s", onesText, twosText),
		)
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	log.Printf("Rocket League API listening on port %s", port)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}
