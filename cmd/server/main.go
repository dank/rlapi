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
	// Convert the SDK's internal rating to the displayed Rocket League rating.
	mmr := int(math.Round(skill.MMR*20 + 100))

	if skill.Tier < 0 || skill.Tier >= len(rankNames) {
		return fmt.Sprintf("Unknown | %d MMR | WS: %+d", mmr, skill.WinStreak)
	}

	rank := rankNames[skill.Tier]

	if skill.Tier == 0 {
		return fmt.Sprintf("Unranked | %d MMR | WS: %+d", mmr, skill.WinStreak)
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

func main() {
	app := &App{
		egs:       rlapi.NewEGS(),
		authState: "not_authenticated",
	}

	app.restoreAuth()

	mux := http.NewServeMux()

	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{
			"service": "Rocket League MMR API",
			"status":  "online",
		})
	})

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

	// Full data endpoint: preserves all playlists and all returned fields.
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

	// Nightbot endpoint: only 1s and 2s, with rank, division, MMR and win streak.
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
