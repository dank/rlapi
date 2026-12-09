package main

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBetaPageRequiresOwnerSession(t *testing.T) {
	t.Setenv("DEBUG_USERNAME", "fixture-user")
	t.Setenv("DEBUG_PASSWORD", "fixture-password")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("original")) })
	if err := registerBeta(mux); err != nil {
		t.Fatal(err)
	}

	token := "beta-test-session"
	key := sha256.Sum256([]byte(token))
	debugSessions.Lock()
	debugSessions.tokens[key] = time.Now().Add(time.Hour)
	debugSessions.Unlock()
	t.Cleanup(func() {
		debugSessions.Lock()
		delete(debugSessions.tokens, key)
		debugSessions.Unlock()
	})

	for _, path := range []string{"/beta", "/beta/"} {
		for _, cookie := range []string{"", "invalid-session", token} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			if cookie != "" {
				req.AddCookie(&http.Cookie{Name: "__Host-rl_debug", Value: cookie})
			}
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, req)
			body := res.Body.String()
			if res.Code != http.StatusOK || !strings.Contains(res.Header().Get("Cache-Control"), "no-store") {
				t.Fatalf("%s returned status %d with cache header %q", path, res.Code, res.Header().Get("Cache-Control"))
			}
			authorized := cookie == token
			if strings.Contains(body, `id="dashboard"`) != authorized || strings.Contains(body, `id="beta-login"`) == authorized {
				t.Errorf("%s returned the wrong template for authorized=%v", path, authorized)
			}
		}
	}

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/", nil))
	if res.Body.String() != "original" {
		t.Fatal("Beta registration replaced the original root handler")
	}
}

func TestBetaAssetsAreServedIndependently(t *testing.T) {
	mux := http.NewServeMux()
	if err := registerBeta(mux); err != nil {
		t.Fatal(err)
	}
	for name, mime := range map[string]string{
		"beta.css": "text/css", "beta.js": "text/javascript", "background.webp": "image/webp",
	} {
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/beta/assets/"+name, nil))
		if res.Code != http.StatusOK || !strings.HasPrefix(res.Header().Get("Content-Type"), mime) || res.Body.Len() == 0 {
			t.Errorf("Asset %s returned %d, %q, %d bytes", name, res.Code, res.Header().Get("Content-Type"), res.Body.Len())
		}
	}
}
