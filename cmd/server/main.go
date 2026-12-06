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
  margin-bottom: 18px;
  position: relative;
  padding: 0 150px;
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

.profile-row {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 11px;
  margin-top: 17px;
}

.avatar {
  width: 43px;
  height: 43px;
  border-radius: 50%;
  display: grid;
  place-items: center;
  overflow: hidden;
  background: linear-gradient(145deg, #48333f, #29212B);
  border: 1px solid #765461;
  color: var(--accent);
  flex-shrink: 0;
}

.avatar svg {
  width: 25px;
  height: 25px;
}

.player-name {
  font-size: 15px;
  font-weight: 800;
}

.player-caption {
  color: var(--muted);
  font-size: 10px;
  margin-top: 3px;
  text-align: left;
}

.tracker-link {
  position: absolute;
  right: 0;
  top: 0;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 7px;
  min-height: 42px;
  padding: 0 13px;
  border: 1px solid var(--border);
  border-radius: 10px;
  background: var(--panel2);
  color: var(--text);
  text-decoration: none;
  font-size: 11px;
  font-weight: 800;
  transition: .2s;
}

.tracker-link:hover {
  border-color: var(--accent);
  color: var(--accent);
  transform: translateY(-1px);
}

.header-actions {
  display: flex;
  justify-content: center;
  gap: 10px;
  margin-top: 17px;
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
  margin: 13px 0 22px;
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

.reward-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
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

.reward-note {
  color: var(--muted);
  font-size: 11px;
  line-height: 1.6;
  margin-top: 10px;
  grid-column: 1 / -1;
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
  width: 100px;
  height: 100px;
  flex-shrink: 0;
  display: grid;
  place-items: center;
}

.rank-emblem svg {
  width: 100%;
  height: 100%;
  overflow: visible;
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
  grid-template-columns: repeat(2, minmax(0, 1fr));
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
  width: 65px;
  height: 65px;
  flex-shrink: 0;
}

.mode-emblem svg {
  width: 100%;
  height: 100%;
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

.unavailable {
  color: var(--muted);
  font-size: 13px;
  margin-top: 15px;
}

.additional-area {
  text-align: center;
  margin-top: 18px;
}

.additional-grid {
  margin-top: 15px;
  text-align: left;
}

.additional-grid[hidden],
[hidden] {
  display: none !important;
}

footer {
  text-align: center;
  color: var(--muted);
  font-size: 11px;
  margin-top: 38px;
  line-height: 1.8;
}

@media(max-width: 700px) {
  main {
    padding: 27px 13px 45px;
  }

  header {
    padding: 0;
  }

  .tracker-link {
    position: static;
    margin-top: 15px;
  }

  .header-actions {
    margin-top: 13px;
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
    width: 78px;
    height: 78px;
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

  <div class="profile-row">
    <div class="avatar" aria-label="Player avatar placeholder">
      <svg viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <circle cx="12" cy="8" r="4" fill="currentColor" opacity=".9"/>
        <path d="M4 21c0-4.2 3.4-7 8-7s8 2.8 8 7" fill="currentColor" opacity=".65"/>
      </svg>
    </div>

    <div>
      <div class="player-name">Unknown</div>
      <div class="player-caption">Epic Games player</div>
    </div>
  </div>

  <div class="subtitle">Competitive profile · Midnight Sakura</div>

  <a
    class="tracker-link"
    href="https://rocketleague.tracker.network/rocket-league/profile/epic/db7d4a06-fec3-433b-b3d2-248a5c28ba10/overview"
    target="_blank"
    rel="noopener noreferrer"
  >
    Tracker.gg Stats <span aria-hidden="true">↗</span>
  </a>

  <div class="header-actions">
    <button class="primary-btn" id="refresh" type="button">
      ↻ Refresh stats
    </button>
  </div>
</header>

<div class="section-heading">
  <h2>Season rewards</h2>
  <span></span>
</div>

<section class="reward-grid" id="rewards">
  <div class="reward-box">
    <div class="stat-label">Season reward level</div>
    <div class="stat-value" id="rewardLevel">—</div>
  </div>

  <div class="reward-box">
    <div class="stat-label">Reward-level wins</div>
    <div class="stat-value" id="rewardWins">—</div>
  </div>

  <div class="reward-note">
    Reward-level wins are a separate API field, not your total match wins.
  </div>
</section>

<div class="status" id="status">Loading player statistics...</div>
<div id="error"></div>

<div class="section-heading">
  <h2>Current highest rank</h2>
  <span></span>
</div>

<section class="card featured" id="featured">
  <div class="featured-label">Highest currently detected rank</div>

  <div class="featured-content">
    <div class="rank-emblem" id="peakEmblem"></div>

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
  </div>
</section>

<div class="section-heading">
  <h2>Main competitive modes</h2>
  <span></span>
</div>

<section class="mode-grid" id="mainModes"></section>

<div class="additional-area">
  <button class="secondary-btn" id="additionalButton" type="button" hidden>
    ＋ Additional game modes
  </button>

  <section class="mode-grid additional-grid" id="additionalModes" hidden></section>
</div>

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

const rankColors = [
  ["#858B96", "#D7DCE5"],
  ["#92552F", "#D18B5B"],
  ["#87929D", "#DCE4EB"],
  ["#A77B25", "#F3D37B"],
  ["#348E91", "#9BE5E2"],
  ["#286DA8", "#8DCEFF"],
  ["#7541A9", "#C49AF4"],
  ["#A53E3E", "#F29A8C"],
  ["#A9AEBB", "#F8F5FF"]
];

function getNumber(value) {
  const n = Number(value);
  return Number.isFinite(n) ? n : 0;
}

function formatNumber(value) {
  return getNumber(value).toLocaleString();
}

function formatStreak(value) {
  const n = getNumber(value);
  return n > 0 ? "+" + n : String(n);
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
  return playlistNames[Number(id)] || "Additional mode";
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

function rankGroup(tier) {
  if (tier === 0) return 0;
  if (tier >= 1 && tier <= 3) return 1;
  if (tier >= 4 && tier <= 6) return 2;
  if (tier >= 7 && tier <= 9) return 3;
  if (tier >= 10 && tier <= 12) return 4;
  if (tier >= 13 && tier <= 15) return 5;
  if (tier >= 16 && tier <= 18) return 6;
  if (tier >= 19 && tier <= 21) return 7;
  if (tier === 22) return 8;
  return 0;
}

function rankBadgeSVG(tier) {
  const safeTier = Math.max(0, Math.min(22, Number(tier) || 0));
  const colors = rankColors(safeTier);
  const primary = colors[0];
  const highlight = colors[1];

  const level = safeTier === 0
    ? "U"
    : safeTier === 22
      ? "SSL"
      : String(((safeTier - 1) % 3) + 1);

  const stars = safeTier === 0 ? 1 :
    safeTier === 22 ? 5 :
    ((safeTier - 1) % 3) + 1;

  let starMarkup = "";

  for (let i = 0; i < stars; i++) {
    const x = 50 + (i - (stars - 1) / 2) * 17;

    starMarkup +=
      '<path d="M' + x + ' 14 l3 6 6 1-4.5 4.5 1 6.5-5.5-3-5.5 3 1-6.5-4.5-4.5 6-1z" fill="' +
      highlight + '"/>';
  }

  return '<svg viewBox="0 0 100 100" xmlns="http://www.w3.org/2000/svg" role="img" aria-label="' +
    rankName(safeTier) +
    ' rank badge">' +

    '<defs>' +
      '<linearGradient id="rankGrad' + safeTier + '" x1="0" y1="0" x2="1" y2="1">' +
        '<stop offset="0%" stop-color="' + highlight + '"/>' +
        '<stop offset="100%" stop-color="' + primary + '"/>' +
      '</linearGradient>' +
    '</defs>' +

    '<path d="M50 4 L88 23 L82 69 L50 96 L18 69 L12 23 Z" fill="#17131A" stroke="' +
      primary + '" stroke-width="3"/>' +

    '<path d="M50 10 L81 26 L76 65 L50 87 L24 65 L19 26 Z" fill="url(#rankGrad' +
      safeTier + ')" opacity=".22" stroke="' + highlight + '" stroke-width="1.5"/>' +

    '<path d="M50 19 L73 31 L69 61 L50 77 L31 61 L27 31 Z" fill="#211C24" stroke="' +
      primary + '" stroke-width="2"/>' +

    starMarkup +

    '<path d="M35 39 L50 32 L65 39 L62 60 L50 69 L38 60 Z" fill="' +
      primary + '" opacity=".28" stroke="' + highlight + '" stroke-width="1.5"/>' +

    '<text x="50" y="54" text-anchor="middle" font-size="' +
      (safeTier === 22 ? 10 : 17) +
      '" font-weight="900" fill="' + highlight + '">' +
      level +
    '</text>' +

    '<path d="M24 76 L50 89 L76 76" fill="none" stroke="' +
      highlight + '" stroke-width="2" opacity=".8"/>' +

  '</svg>';
}

  return `
  <svg viewBox="0 0 100 100" xmlns="http://www.w3.org/2000/svg"
       role="img" aria-label="${rankName(safeTier)} rank badge">
    <defs>
      <linearGradient id="rankGrad${safeTier}" x1="0" y1="0" x2="1" y2="1">
        <stop offset="0%" stop-color="${highlight}"/>
        <stop offset="100%" stop-color="${primary}"/>
      </linearGradient>
    </defs>
    <path d="M50 4 L88 23 L82 69 L50 96 L18 69 L12 23 Z"
          fill="#17131A" stroke="${primary}" stroke-width="3"/>
    <path d="M50 10 L81 26 L76 65 L50 87 L24 65 L19 26 Z"
          fill="url(#rankGrad${safeTier})" opacity=".22"
          stroke="${highlight}" stroke-width="1.5"/>
    <path d="M50 19 L73 31 L69 61 L50 77 L31 61 L27 31 Z"
          fill="#211C24" stroke="${primary}" stroke-width="2"/>
    ${starMarkup}
    <path d="M35 39 L50 32 L65 39 L62 60 L50 69 L38 60 Z"
          fill="${primary}" opacity=".28" stroke="${highlight}" stroke-width="1.5"/>
    <text x="50" y="54" text-anchor="middle"
          font-size="${safeTier === 22 ? 10 : 17}"
          font-weight="900" fill="${highlight}">${level}</text>
    <path d="M24 76 L50 89 L76 76" fill="none"
          stroke="${highlight}" stroke-width="2" opacity=".8"/>
  </svg>`;
}

function getRankScore(skill) {
  const tier = getNumber(skill.Tier);
  const division = getNumber(skill.Division);
  const mmr = getNumber(skill.MMR);

  return tier * 1000000 + division * 10000 + mmr;
}

function makeModeCard(skill) {
  const card = createElement("article", "card mode-card");
  const top = createElement("div", "mode-top");

  const icon = createElement("div", "mode-emblem");
  icon.innerHTML = rankBadgeSVG(Number(skill.Tier));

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
    makeStat("Win streak", formatStreak(skill.WinStreak))
  );

  card.appendChild(stats);

  return card;
}

function makeUnavailableCard(name) {
  const card = createElement("article", "card mode-card");
  const top = createElement("div", "mode-top");

  const emblem = createElement("div", "mode-emblem");
  emblem.innerHTML = rankBadgeSVG(0);

  const details = createElement("div");
  details.appendChild(createElement("div", "mode-name", name));
  details.appendChild(createElement("div", "mode-rank", "Unavailable"));
  details.appendChild(
    createElement("div", "mode-division", "No playlist data returned")
  );

  top.appendChild(emblem);
  top.appendChild(details);
  card.appendChild(top);

  card.appendChild(
    createElement("div", "unavailable", "Try refreshing the statistics.")
  );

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
    formatStreak(skill.WinStreak);

  document.getElementById("peakEmblem").innerHTML =
    rankBadgeSVG(Number(skill.Tier));
}

function updateRewards(data) {
  const levels = data && data.RewardLevels;

  document.getElementById("rewardLevel").textContent =
    levels && levels.SeasonLevel !== undefined
      ? formatNumber(levels.SeasonLevel)
      : "—";

  document.getElementById("rewardWins").textContent =
    levels && levels.SeasonLevelWins !== undefined
      ? formatNumber(levels.SeasonLevelWins)
      : "—";
}

function renderSkills(skills, data) {
  const mainModes = document.getElementById("mainModes");
  const additionalModes = document.getElementById("additionalModes");

  mainModes.replaceChildren();
  additionalModes.replaceChildren();

  const sorted = skills.slice().sort(
    (a, b) => Number(a.Playlist) - Number(b.Playlist)
  );

  const byPlaylist = new Map();

  sorted.forEach(skill => {
    byPlaylist.set(Number(skill.Playlist), skill);
  });

  mainPlaylistIDs.forEach(id => {
    const skill = byPlaylist.get(id);

    if (skill) {
      mainModes.appendChild(makeModeCard(skill));
    } else {
      mainModes.appendChild(
        makeUnavailableCard(playlistName(id))
      );
    }
  });

  const additionalSkills = sorted.filter(
    skill => !mainPlaylistIDs.includes(Number(skill.Playlist))
  );

  additionalSkills.forEach(skill => {
    additionalModes.appendChild(makeModeCard(skill));
  });

  const button = document.getElementById("additionalButton");

  if (additionalSkills.length === 0) {
    button.hidden = true;
    additionalModes.hidden = true;
  } else {
    button.hidden = false;
    button.textContent =
      "＋ Additional game modes (" + additionalSkills.length + ")";
  }

  const ranked = sorted
    .filter(skill => Number(skill.Tier) > 0)
    .sort((a, b) => getRankScore(b) - getRankScore(a));

  if (ranked.length > 0) {
    updateFeatured(ranked[0]);
  } else if (sorted.length > 0) {
    updateFeatured(sorted[0]);
  } else {
    document.getElementById("peakMode").textContent = "No rank data";
    document.getElementById("peakRank").textContent = "Unavailable";
    document.getElementById("peakDivision").textContent = "";
    document.getElementById("peakMMR").textContent = "—";
    document.getElementById("peakMatches").textContent = "—";
    document.getElementById("peakStreak").textContent = "—";
    document.getElementById("peakEmblem").innerHTML = rankBadgeSVG(0);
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
