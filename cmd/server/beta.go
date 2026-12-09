package main

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"
)

//go:embed web/beta/index.html web/beta/beta.css web/beta/beta.js web/beta/background.webp
var betaFiles embed.FS

func registerBeta(mux *http.ServeMux) error {
	page, err := betaFiles.ReadFile("web/beta/index.html")
	if err != nil {
		return err
	}
	source := string(page)
	for _, name := range []string{"beta.css", "beta.js", "background.webp"} {
		data, err := betaFiles.ReadFile("web/beta/" + name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		path := "/beta/assets/" + name
		source = strings.ReplaceAll(source, path, fmt.Sprintf("%s?v=%x", path, sum[:12]))
		mime := map[string]string{"beta.css": "text/css; charset=utf-8", "beta.js": "text/javascript; charset=utf-8", "background.webp": "image/webp"}[name]
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", mime)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
		})
	}
	tmpl, err := template.New("beta").Parse(source)
	if err != nil {
		return err
	}
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		var body bytes.Buffer
		err := tmpl.Execute(&body, struct {
			Authorized bool
			Configured bool
			TrackerURL string
		}{debugAuthorized(r), debugConfigured(), trackerURL()})
		if err != nil {
			http.Error(w, "Beta temporarily unavailable", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(body.Bytes())
	}
	mux.HandleFunc("GET /beta", handler)
	mux.HandleFunc("GET /beta/{$}", handler)
	mux.HandleFunc("GET /beta/", http.NotFound)
	return nil
}
