package rlapi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	egsUserAgent    = "UELauncher/11.0.1-14907503+++Portal+Release-Live Windows/10.0.19041.1.256.64bit"
	egsClientID     = "34a02cf8f4414e29b15921876da36f9a"
	egsClientSecret = "daafbccc737745039dffe53d94fc76cf"
	egsOAuthURL     = "account-public-service-prod03.ol.epicgames.com"

	eosDeploymentID = "da32ae9c12ae40e8a112c52e1f17f3ba"
	eosClientID     = "xyza7891p5D7s9R6Gm6moTHWGloerp7B"
	eosSecret       = "Knh18du4NVlFs+3uQ+ZPpDCVto0WYf4yXP8+OcwVt1o"
)

type TokenResponse struct {
	AccessToken    string `json:"access_token"`
	RefreshToken   string `json:"refresh_token"`
	ExpiresIn      int    `json:"expires_in"`
	ExpiresAt      string `json:"expires_at"`
	TokenType      string `json:"token_type"`
	ClientID       string `json:"client_id"`
	InternalClient bool   `json:"internal_client"`
	ClientService  string `json:"client_service"`
	AccountID      string `json:"account_id"`
	DisplayName    string `json:"displayName"`
	App            string `json:"app"`
	InAppID        string `json:"in_app_id"`
	DeviceID       string `json:"device_id"`
}

type EOSTokenResponse struct {
	AccessToken       string   `json:"access_token"`
	RefreshToken      string   `json:"refresh_token"`
	IDToken           string   `json:"id_token"`
	ExpiresIn         int      `json:"expires_in"`
	ExpiresAt         string   `json:"expires_at"`
	RefreshExpiresIn  int      `json:"refresh_expires_in"`
	RefreshExpiresAt  string   `json:"refresh_expires_at"`
	TokenType         string   `json:"token_type"`
	Scope             string   `json:"scope"`
	ClientID          string   `json:"client_id"`
	ApplicationID     string   `json:"application_id"`
	AccountID         string   `json:"account_id"`
	SelectedAccountID string   `json:"selected_account_id"`
	MergedAccounts    []string `json:"merged_accounts"`
	ACR               string   `json:"acr"`
	AuthTime          string   `json:"auth_time"`
}

type DeviceAuthResponse struct {
	UserCode        string `json:"user_code"`
	DeviceCode      string `json:"device_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// Persistent Epic Account Device Auth credentials.
type EpicDeviceAuth struct {
	AccountID   string `json:"account_id"`
	DeviceID    string `json:"device_id"`
	DeviceSecret string `json:"device_secret"`
}

// EGS provides Epic Games authentication.
type EGS struct {
	client *http.Client
}

func NewEGS() *EGS {
	return &EGS{
		client: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

// ==========================================
// EGS AUTHENTICATION
// ==========================================

func (e *EGS) GetAuthURL() string {
	loginURL := "https://www.epicgames.com/id/login?redirectUrl="
	redirectURL := fmt.Sprintf(
		"https://www.epicgames.com/id/api/redirect?clientId=%s&responseType=code",
		egsClientID,
	)

	return loginURL + url.QueryEscape(redirectURL)
}

func (e *EGS) AuthenticateWithCode(authCode string) (*TokenResponse, error) {
	return e.requestToken(map[string]string{
		"grant_type": "authorization_code",
		"code":       authCode,
		"token_type": "eg1",
	})
}

func (e *EGS) AuthenticateWithRefreshToken(refreshToken string) (*TokenResponse, error) {
	return e.requestToken(map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": refreshToken,
		"token_type":    "eg1",
	})
}

// ==========================================
// CREATE PERSISTENT DEVICE AUTH
// ==========================================

// CreateDeviceAuth creates persistent credentials
// using an already authenticated Epic account.
func (e *EGS) CreateDeviceAuth(
	accessToken string,
	accountID string,
) (*EpicDeviceAuth, error) {

	if accessToken == "" || accountID == "" {
		return nil, fmt.Errorf("missing access token or account ID")
	}

	endpoint := fmt.Sprintf(
		"https://%s/account/api/public/account/%s/deviceAuth",
		egsOAuthURL,
		url.PathEscape(accountID),
	)

	req, err := http.NewRequest(
		http.MethodPost,
		endpoint,
		strings.NewReader("{}"),
	)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", egsUserAgent)

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("device auth request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf(
			"device auth creation failed: %s: %s",
			resp.Status,
			string(body),
		)
	}

	var result struct {
		AccountID string `json:"accountId"`
		DeviceID  string `json:"deviceId"`
		Secret    string `json:"secret"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}

	if result.DeviceID == "" || result.Secret == "" {
		return nil, fmt.Errorf("Epic returned incomplete device credentials")
	}

	return &EpicDeviceAuth{
		AccountID:    accountID,
		DeviceID:     result.DeviceID,
		DeviceSecret: result.Secret,
	}, nil
}

// ==========================================
// LOGIN USING PERSISTENT DEVICE AUTH
// ==========================================

func (e *EGS) AuthenticateWithDeviceAuth(
	device *EpicDeviceAuth,
) (*TokenResponse, error) {

	if device == nil ||
		device.AccountID == "" ||
		device.DeviceID == "" ||
		device.DeviceSecret == "" {
		return nil, fmt.Errorf("invalid device auth credentials")
	}

	return e.requestToken(map[string]string{
		"grant_type": "device_auth",
		"account_id": device.AccountID,
		"device_id":  device.DeviceID,
		"secret":     device.DeviceSecret,
		"token_type": "eg1",
	})
}

// ==========================================
// TOKEN REQUEST
// ==========================================

func (e *EGS) requestToken(params map[string]string) (*TokenResponse, error) {
	form := url.Values{}

	for k, v := range params {
		form.Set(k, v)
	}

	req, err := http.NewRequest(
		http.MethodPost,
		fmt.Sprintf("https://%s/account/api/oauth/token", egsOAuthURL),
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", egsUserAgent)

	auth := base64.StdEncoding.EncodeToString(
		[]byte(egsClientID + ":" + egsClientSecret),
	)

	req.Header.Set("Authorization", "Basic "+auth)

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf(
			"authentication failed: %s: %s",
			resp.Status,
			string(body),
		)
	}

	var tokenResp TokenResponse

	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &tokenResp, nil
}

// ==========================================
// EOS AUTHENTICATION
// ==========================================

func (e *EGS) GetExchangeCode(accessToken string) (string, error) {
	req, err := http.NewRequest(
		"GET",
		fmt.Sprintf("https://%s/account/api/oauth/exchange", egsOAuthURL),
		nil,
	)
	if err != nil {
		return "", err
	}

	req.Header.Set("Authorization", "bearer "+accessToken)
	req.Header.Set("User-Agent", egsUserAgent)

	resp, err := e.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf(
			"exchange code request failed: %s",
			string(body),
		)
	}

	var result struct {
		Code string `json:"code"`
	}

	if err := json.Unmarshal(body, &result); err != nil {
		return "", err
	}

	return result.Code, nil
}

func (e *EGS) ExchangeEOSToken(exchangeCode string) (*EOSTokenResponse, error) {
	return e.requestEOSToken(map[string]string{
		"grant_type":    "exchange_code",
		"exchange_code": exchangeCode,
	})
}

func (e *EGS) ExchangeEOSTokenFromSteam(steamTicket string) (*EOSTokenResponse, error) {
	return e.requestEOSToken(map[string]string{
		"grant_type":          "external_auth",
		"external_auth_type":  "steam_session_ticket",
		"external_auth_token": steamTicket,
	})
}

func (e *EGS) RefreshEOSToken(refreshToken string) (*EOSTokenResponse, error) {
	return e.requestEOSToken(map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": refreshToken,
	})
}

func (e *EGS) requestEOSToken(params map[string]string) (*EOSTokenResponse, error) {
	form := url.Values{}

	for k, v := range params {
		form.Set(k, v)
	}

	form.Set("deployment_id", eosDeploymentID)
	form.Set("scope", "basic_profile")

	req, err := http.NewRequest(
		"POST",
		"https://api.epicgames.dev/epic/oauth/v2/token",
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	auth := base64.StdEncoding.EncodeToString(
		[]byte(eosClientID + ":" + eosSecret),
	)

	req.Header.Set("Authorization", "Basic "+auth)
	req.Header.Set("User-Agent", egsUserAgent)

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf(
			"EOS authentication failed: %s: %s",
			resp.Status,
			string(body),
		)
	}

	var tokenResp EOSTokenResponse

	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return nil, err
	}

	return &tokenResp, nil
}

// ==========================================
// EXISTING OAUTH DEVICE LOGIN
// ==========================================

func (e *EGS) AuthenticateWithDevice() (*DeviceAuthResponse, error) {
	req, err := http.NewRequest(
		"POST",
		"https://api.epicgames.dev/epic/oauth/v2/deviceAuthorization",
		strings.NewReader("client_id="+eosClientID),
	)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", egsUserAgent)

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf(
			"device authorization failed: %s",
			string(body),
		)
	}

	var result DeviceAuthResponse

	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}

	return &result, nil
}

func (e *EGS) WaitForDeviceAuthorization(
	device *DeviceAuthResponse,
) (*EOSTokenResponse, error) {

	if device == nil || device.Interval <= 0 {
		return nil, fmt.Errorf("invalid device authorization response")
	}

	attempts := device.ExpiresIn / device.Interval

	for i := 0; i < attempts; i++ {
		token, err := e.requestEOSToken(map[string]string{
			"grant_type":  "device_code",
			"device_code": device.DeviceCode,
		})

		if err == nil {
			return token, nil
		}

		time.Sleep(time.Duration(device.Interval) * time.Second)
	}

	return nil, fmt.Errorf("device authorization timed out")
}

// ==========================================
// TOKEN REVOCATION
// ==========================================

func (e *EGS) RevokeEOSToken(accessToken string) error {
	form := url.Values{}
	form.Set("token", accessToken)

	req, err := http.NewRequest(
		"POST",
		"https://api.epicgames.dev/epic/oauth/v2/revoke",
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", egsUserAgent)

	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("unexpected status code: %s", resp.Status)
	}

	return nil
}
