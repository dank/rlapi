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
	"strings"
	"sync"
	"time"

	"github.com/dank/rlapi"
)

const rankPlayerID = "Epic|db7d4a06fec3433bb3d2248a5c28ba10|0"

var rankNames = []string{
	"Unranked",
	"Bronze I", "Bronze II", "Bronze III",
	"Silver I", "Silver II", "Silver III",
	"Gold I", "Gold II", "Gold III",
	"Platinum I", "Platinum II", "Platinum III",
	"Diamond I", "Diamond II", "Diamond III",
	"Champion I", "Champion II", "Champion III",
	"Grand Champion I", "Grand Champion II", "Grand Champion III",
	"Supersonic Legend",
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
<meta name="theme-color" content="#161318">
<title>Rocket League Stats</title>

<style>
:root {
  color-scheme: dark;
  --bg: #161318;
  --panel: #211C24;
  --panel2: #29212B;
  --border: #4A3842;
  --text: #F7F1EE;
  --muted: #9D8D99;
  --accent: #E5B2BD;
  --accent-dark: #161318;
}

* {
  box-sizing: border-box;
}

body {
  margin: 0;
  background:
    radial-gradient(ellipse at 50% -20%, #49313f 0%, transparent 55%),
    var(--bg);
  color: var(--text);
  font-family: Inter, "Plus Jakarta Sans",
    -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
}

main {
  width: min(1050px, 100%);
  margin: auto;
  padding: 35px 20px 60px;
}

header {
  text-align: center;
  margin-bottom: 28px;
  position: relative;
}

h1 {
  font-size: clamp(24px, 5vw, 36px);
  letter-spacing: .13em;
  margin: 0;
  font-weight: 850;
}

.subtitle {
  color: var(--muted);
  font-size: 13px;
  margin-top: 9px;
}

.header-actions {
  display: flex;
  justify-content: center;
  gap: 10px;
  margin-top: 20px;
}

button {
  border: 0;
  border-radius: 10px;
  padding: 12px 18px;
  min-height: 44px;
  font-weight: 750;
  cursor: pointer;
  font-size: 13px;
  transition: opacity .2s, transform .2s;
}

button:active {
  transform: scale(.97);
}

button:disabled {
  opacity: .55;
  cursor: wait;
}

.primary-btn {
  background: var(--accent);
  color: var(--accent-dark);
}

.secondary-btn {
  background: var(--panel2);
  border: 1px solid var(--border);
  color: var(--text);
}

.status {
  text-align: center;
  color: var(--muted);
  font-size: 12px;
  margin: 15px 0 22px;
}

.error {
  background: #48252b;
  border: 1px solid #a34b58;
  color: #ffdce0;
  padding: 14px;
  border-radius: 10px;
  margin-bottom: 18px;
  font-size: 13px;
}

.section-heading {
  display: flex;
  align-items: center;
  gap: 10px;
  margin: 28px 0 13px;
}

.section-heading h2 {
  font-size: 15px;
  letter-spacing: .09em;
  text-transform: uppercase;
  margin: 0;
}

.section-heading span {
  height: 1px;
  flex: 1;
  background: var(--border);
}

.card {
  background: linear-gradient(145deg, #29212B, #211C24);
  border: 1px solid var(--border);
  border-radius: 17px;
  padding: 20px;
  min-width: 0;
}

.featured {
  position: relative;
  overflow: hidden;
  padding: 25px;
  border-color: #765461;
  background:
    radial-gradient(ellipse at 100% 0%, #69445355, transparent 55%),
    linear-gradient(135deg, #30232E, #211C24 75%);
}

.featured::after {
  content: "✿";
  position: absolute;
  right: 20px;
  top: 10px;
  font-size: 100px;
  color: #E5B2BD;
  opacity: .07;
  pointer-events: none;
}

.featured-label {
  color: var(--accent);
  font-size: 11px;
  font-weight: 800;
  letter-spacing: .15em;
  text-transform: uppercase;
}

.featured-content {
  display: flex;
  align-items: center;
  gap: 22px;
  margin-top: 18px;
  position: relative;
  z-index: 1;
}

.rank-emblem {
  width: 82px;
  height: 82px;
  border-radius: 20px;
  flex-shrink: 0;
  background: #392C37;
  border: 1px solid #765461;
  display: grid;
  place-items: center;
  font-size: 29px;
}

.featured-mode {
  color: var(--muted);
  font-size: 13px;
  margin-bottom: 6px;
}

.featured-rank {
  font-size: clamp(23px, 5vw, 33px);
  font-weight: 900;
  line-height: 1.2;
}

.featured-division {
  color: var(--muted);
  font-size: 13px;
  margin-top: 5px;
}

.featured-mmr {
  font-size: 28px;
  font-weight: 900;
  margin-top: 17px;
  font-variant-numeric: tabular-nums;
}

.featured-mmr small {
  font-size: 11px;
  color: var(--muted);
  font-weight: 600;
}

.featured-stats {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 12px;
  border-top: 1px solid var(--border);
  margin-top: 22px;
  padding-top: 17px;
  position: relative;
  z-index: 1;
}

.stat-label {
  color: var(--muted);
  font-size: 10px;
  text-transform: uppercase;
  letter-spacing: .07em;
}

.stat-value {
  font-size: 16px;
  font-weight: 800;
  margin-top: 6px;
  overflow-wrap: anywhere;
  font-variant-numeric: tabular-nums;
}

.mode-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 13px;
}

.mode-card {
  padding: 18px;
}

.mode-top {
  display: flex;
  align-items: center;
  gap: 13px;
}

.mode-emblem {
  width: 53px;
  height: 53px;
  border-radius: 13px;
  flex-shrink: 0;
  display: grid;
  place-items: center;
  background: #392C37;
  border: 1px solid var(--border);
  font-size: 21px;
}

.mode-name {
  color: var(--muted);
  font-size: 12px;
  margin-bottom: 5px;
}

.mode-rank {
  font-size: 18px;
  font-weight: 850;
}

.mode-division {
  color: var(--muted);
  font-size: 11px;
  margin-top: 3px;
}

.mode-mmr {
  font-size: 25px;
  font-weight: 900;
  margin-top: 17px;
  font-variant-numeric: tabular-nums;
}

.mode-mmr small {
  font-size: 11px;
  color: var(--muted);
  font-weight: 600;
}

.mode-stats {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 13px;
  border-top: 1px solid var(--border);
  margin-top: 15px;
  padding-top: 14px;
}

.mode-stats .stat-value {
  font-size: 14px;
}

.additional-area {
  text-align: center;
  margin-top: 18px;
}

.additional-grid {
  margin-top: 15px;
  text-align: left;
}

.additional-grid[hidden] {
  display: none;
}

.reward-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
  margin-top: 25px;
}

.reward-box {
  background: var(--panel);
  border: 1px solid var(--border);
  border-radius: 13px;
  padding: 15px;
}

.reward-box .stat-value {
  font-size: 23px;
}

footer {
  text-align: center;
  color: var(--muted);
  font-size: 11px;
  margin-top: 38px;
  line-height: 1.8;
}

@media(max-width: 600px) {
  main {
    padding: 27px 13px 45px;
  }

  .mode-grid {
    grid-template-columns: 1fr;
  }

  .featured {
    padding: 20px;
  }

  .featured-content {
    gap: 14px;
  }

  .rank-emblem {
    width: 68px;
    height: 68px;
  }

  .featured-stats {
    gap: 7px;
  }

  .stat-value {
    font-size: 14px;
  }
}

@media(prefers-reduced-motion: no-preference) {
  .card {
    animation: appear .45s ease both;
  }

  @keyframes appear {
    from {
      opacity: 0;
      transform: translateY(8px);
    }
    to {
      opacity: 1;
      transform: translateY(0);
    }
  }
}
</style>
</head>

<body>
<main>

<header>
  <h1>ROCKET LEAGUE STATS</h1>
  <div class="subtitle">Competitive profile · Midnight Sakura</div>

  <div class="header-actions">
    <button class="primary-btn" id="refresh" type="button">
      ↻ Refresh stats
    </button>
  </div>
</header>

<div class="status" id="status">Loading player statistics...</div>
<div id="error"></div>

<div class="section-heading">
  <h2>Current highest rank</h2>
  <span></span>
</div>

<section class="card featured" id="featured">
  <div class="featured-label">Highest currently detected rank</div>

  <div class="featured-content">
    <div class="rank-emblem" id="peakEmblem">✦</div>

    <div>
      <div class="featured-mode" id="peakMode">Loading...</div>
      <div class="featured-rank" id="peakRank">—</div>
      <div class="featured-division" id="peakDivision"></div>
      <div class="featured-mmr">
        <span id="peakMMR">—</span>
        <small>MMR</small>
      </div>
    </div>
  </div>

  <div class="featured-stats">
    <div>
      <div class="stat-label">Matches played</div>
      <div class="stat-value" id="peakMatches">—</div>
    </div>
    <div>
      <div class="stat-label">Win streak</div>
      <div class="stat-value" id="peakStreak">—</div>
    </div>
    <div>
      <div class="stat-label">Playlist ID</div>
      <div class="stat-value" id="peakPlaylist">—</div>
    </div>
  </div>
</section>

<div class="section-heading">
  <h2>Main competitive modes</h2>
  <span></span>
</div>

<section class="mode-grid" id="mainModes"></section>

<div class="additional-area">
  <button class="secondary-btn" id="additionalButton" type="button">
    ＋ Additional game modes
  </button>

  <section class="mode-grid additional-grid" id="additionalModes" hidden></section>
</div>

<section class="reward-grid" id="rewards" hidden></section>

<footer>
  Live competitive statistics from Rocket League.<br>
  Historical peak tracking will be added separately.
</footer>

</main>

<script>
const PLAYER_ID =
  "Epic|db7d4a06fec3433bb3d2248a5c28ba10|0";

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

const mainPlaylistIDs = [10, 11, 13];

const modeIcons = {
  10: "⚔",
  11: "✦",
  13: "♛"
};

function getNumber(value) {
  const n = Number(value);
  return Number.isFinite(n) ? n : 0;
}

function formatNumber(value) {
  return getNumber(value).toLocaleString();
}

function rankName(tier) {
  const t = Number(tier);

  if (!Number.isInteger(t) || t < 0 || t >= rankNames.length) {
    return "Unknown rank";
  }

  return rankNames[t];
}

function divisionName(skill) {
  const tier = Number(skill.Tier);
  const division = Number(skill.Division);

  if (tier === 0 || tier === 22) return "";

  const names = ["I", "II", "III", "IV"];

  if (!Number.isInteger(division) || division < 0 || division > 3) {
    return "";
  }

  return "Division " + names[division];
}

function displayMMR(skill) {
  const mmr = Number(skill.MMR);

  if (!Number.isFinite(mmr)) return "—";

  return Math.round(mmr * 20 + 100).toLocaleString();
}

function playlistName(id) {
  return playlistNames[id] || ("Playlist " + id);
}

function createElement(tag, className, text) {
  const node = document.createElement(tag);

  if (className) node.className = className;

  if (text !== undefined) {
    node.textContent = String(text);
  }

  return node;
}

function makeStat(label, value) {
  const wrapper = createElement("div");
  wrapper.appendChild(createElement("div", "stat-label", label));
  wrapper.appendChild(createElement("div", "stat-value", value));
  return wrapper;
}

function getRankScore(skill) {
  return (
    getNumber(skill.Tier) * 1000000 +
    getNumber(skill.Division) * 10000 +
    getNumber(skill.MMR)
  );
}

function makeModeCard(skill) {
  const card = createElement("article", "card mode-card");
  const top = createElement("div", "mode-top");

  const icon = createElement(
    "div",
    "mode-emblem",
    modeIcons[skill.Playlist] || "✦"
  );

  const details = createElement("div");

  details.appendChild(
    createElement("div", "mode-name", playlistName(skill.Playlist))
  );

  details.appendChild(
    createElement("div", "mode-rank", rankName(skill.Tier))
  );

  const division = divisionName(skill);

  if (division) {
    details.appendChild(
      createElement("div", "mode-division", division)
    );
  }

  top.appendChild(icon);
  top.appendChild(details);
  card.appendChild(top);

  const mmr = createElement("div", "mode-mmr");
  mmr.appendChild(document.createTextNode(displayMMR(skill) + " "));
  mmr.appendChild(createElement("small", "", "MMR"));

  card.appendChild(mmr);

  const stats = createElement("div", "mode-stats");

  stats.appendChild(
    makeStat("Matches played", formatNumber(skill.MatchesPlayed))
  );

  stats.appendChild(
    makeStat("Win streak", formatNumber(skill.WinStreak))
  );

  card.appendChild(stats);

  return card;
}

function updateFeatured(skill) {
  document.getElementById("peakMode").textContent =
    playlistName(skill.Playlist);

  document.getElementById("peakRank").textContent =
    rankName(skill.Tier);

  document.getElementById("peakDivision").textContent =
    divisionName(skill);

  document.getElementById("peakMMR").textContent =
    displayMMR(skill);

  document.getElementById("peakMatches").textContent =
    formatNumber(skill.MatchesPlayed);

  document.getElementById("peakStreak").textContent =
    formatNumber(skill.WinStreak);

  document.getElementById("peakPlaylist").textContent =
    skill.Playlist;
}

function updateRewards(data) {
  const rewards = document.getElementById("rewards");

  if (!data || !data.RewardLevels) {
    rewards.hidden = true;
    return;
  }

  rewards.replaceChildren();

  const level = data.RewardLevels.SeasonLevel;
  const wins = data.RewardLevels.SeasonLevelWins;

  const levelBox = createElement("div", "reward-box");
  levelBox.appendChild(
    createElement("div", "stat-label", "Season reward level")
  );
  levelBox.appendChild(
    createElement("div", "stat-value", formatNumber(level))
  );

  const winsBox = createElement("div", "reward-box");
  winsBox.appendChild(
    createElement("div", "stat-label", "Season level wins")
  );
  winsBox.appendChild(
    createElement("div", "stat-value", formatNumber(wins))
  );

  rewards.appendChild(levelBox);
  rewards.appendChild(winsBox);
  rewards.hidden = false;
}

function renderSkills(skills, data) {
  const mainModes = document.getElementById("mainModes");
  const additionalModes = document.getElementById("additionalModes");

  mainModes.replaceChildren();
  additionalModes.replaceChildren();

  const sorted = skills.slice().sort(
    (a, b) => Number(a.Playlist) - Number(b.Playlist)
  );

  const mainSkills = [];
  const additionalSkills = [];

  sorted.forEach(skill => {
    if (mainPlaylistIDs.includes(Number(skill.Playlist))) {
      mainSkills.push(skill);
    } else {
      additionalSkills.push(skill);
    }
  });

  const ranked = sorted
    .filter(skill => Number(skill.Tier) > 0)
    .sort((a, b) => getRankScore(b) - getRankScore(a));

  if (ranked.length > 0) {
    updateFeatured(ranked[0]);
  } else if (sorted.length > 0) {
    updateFeatured(sorted[0]);
  }

  mainSkills.forEach(skill => {
    mainModes.appendChild(makeModeCard(skill));
  });

  additionalSkills.forEach(skill => {
    additionalModes.appendChild(makeModeCard(skill));
  });

  const additionalButton = document.getElementById("additionalButton");

  if (additionalSkills.length === 0) {
    additionalButton.hidden = true;
  } else {
    additionalButton.hidden = false;
    additionalButton.textContent =
      "＋ Additional game modes (" + additionalSkills.length + ")";
  }

  updateRewards(data);
}

async function loadStats() {
  const button = document.getElementById("refresh");
  const status = document.getElementById("status");
  const error = document.getElementById("error");

  button.disabled = true;
  status.textContent = "Fetching player statistics...";
  error.replaceChildren();

  try {
    const response = await fetch(
      "/get-skills?playerId=" + encodeURIComponent(PLAYER_ID),
      { cache: "no-store" }
    );

    if (!response.ok) {
      let message = "API returned HTTP " + response.status;

      try {
        const body = await response.json();
        if (body.error) message = body.error;
      } catch (_) {}

      throw new Error(message);
    }

    const data = await response.json();

    if (!Array.isArray(data.Skills)) {
      throw new Error("The API response did not contain a Skills list.");
    }

    renderSkills(data.Skills, data);

    status.textContent =
      "Updated " + new Date().toLocaleTimeString() +
      " · " + data.Skills.length + " playlists loaded";

  } catch (err) {
    error.appendChild(
      createElement(
        "div",
        "error",
        "Could not load statistics: " + err.message
      )
    );

    status.textContent = "Statistics unavailable. Try refreshing.";
  } finally {
    button.disabled = false;
  }
}

document.getElementById("refresh").addEventListener("click", loadStats);

document.getElementById("additionalButton").addEventListener("click", () => {
  const section = document.getElementById("additionalModes");
  const button = document.getElementById("additionalButton");

  const opening = section.hidden;

  section.hidden = !opening;

  button.textContent = opening
    ? "− Hide additional game modes"
    : "＋ Additional game modes";
});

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
