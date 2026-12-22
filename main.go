package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const manifest = `{"contract":4,"name":"notifications","version":"0.1.0","permissions":{"required":["event:read"],"optional":["service:read"]},"contributions":[{"slot":"nav","title":"Notifications","path":"/","role":"admin"}]}`

type selfInfo struct {
	ID          string `json:"id"`
	Contract    int    `json:"contract"`
	Permissions struct {
		Granted []string `json:"granted"`
	} `json:"permissions"`
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func main() {
	db, err := openOutbox("/data/notifications.db")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	worker := &poller{db: db, store: newSettingsStore(envOr("PANEL_CORE_URL", "http://panel:8080"), envOr("PANEL_MODULE_NAME", "notifications"))}
	go worker.run(context.Background())
	pool := deliveryPool{poller: worker, adapters: adapters(worker.store), timeout: 15 * time.Second}
	pool.run(context.Background())
	port := envOr("PORT", "8080")
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           pool.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    32768,
	}
	log.Fatal(srv.ListenAndServe())
}

func (pool *deliveryPool) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /action/test", pool.testSend)
	mux.Handle("/", pool.handler())
	return mux
}

func (p *poller) handler() http.Handler {
	moduleName := p.store.module
	mux := http.NewServeMux()
	mux.HandleFunc("GET /manifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p.discover(r)
		io.WriteString(w, manifest)
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	mux.HandleFunc("POST /action/resend", p.resend)
	mux.HandleFunc("POST /action/save/{kind}", p.change)
	mux.HandleFunc("POST /action/save/{kind}/{id}", p.change)
	mux.HandleFunc("POST /action/delete/{kind}", p.change)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		token, ok := signedAdmin(r, moduleName)
		if !ok {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		// Validate every request against the configured core so rotation and revocation take effect immediately.
		self, err := p.store.self(r.Context(), token)
		if err != nil {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		events := slices.Contains(self.Permissions.Granted, "event:read")
		eventStatus := "Awaiting approval"
		if events {
			eventStatus = "Granted"
		}
		serviceStatus := "Not granted"
		if slices.Contains(self.Permissions.Granted, "service:read") {
			serviceStatus = "Granted"
		}
		blocks := []any{
			map[string]any{"type": "heading", "level": 1, "text": "Notifications"},
			map[string]any{"type": "facts", "items": []map[string]string{{"label": "Event access", "value": eventStatus}, {"label": "Service access", "value": serviceStatus}}},
		}
		if !events {
			blocks = append(blocks, warning("Approve event:read in Modules to enable notifications."))
		}
		if serviceStatus != "Granted" {
			blocks = append(blocks, warning("Approve service:read in Modules for deployment alerts."))
		}
		if p.db != nil {
			pos, err := position(r.Context(), p.db)
			if err != nil {
				http.Error(w, "Storage unavailable", 503)
				return
			}
			if pos.gap {
				blocks = append(blocks, map[string]any{"type": "banner", "tone": "warning", "text": "Event history gap. Some events expired before processing. Resuming from retained history."})
			}
			page, err := p.adminPage(r.Context(), token, r.URL.Query(), self.Permissions.Granted)
			if err != nil {
				http.Error(w, "Storage unavailable", 503)
				return
			}
			blocks = append(blocks, page...)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(map[string]any{"ui": 2, "blocks": blocks})
	})
	return mux
}

func signedAdmin(r *http.Request, name string) (string, bool) {
	h := r.Header
	token, user, role, stamp := h.Get("X-Panel-Token"), h.Get("X-Panel-User"), h.Get("X-Panel-Role"), h.Get("X-Panel-Time")
	ts, err := strconv.ParseInt(stamp, 10, 64)
	now := time.Now().Unix()
	if err != nil || ts < now-60 || ts > now+60 || token == "" || user == "" || strings.ContainsAny(user, "\r\n") || role != "admin" || h.Get("X-Panel-Module") != name {
		return "", false
	}
	mac := hmac.New(sha256.New, []byte(token))
	fmt.Fprintf(mac, "v1\n%s\n%s\n%s\n%s", user, role, stamp, name)
	sig, err := hex.DecodeString(h.Get("X-Panel-User-Sig"))
	if err != nil || !hmac.Equal(mac.Sum(nil), sig) {
		return "", false
	}
	return token, true
}
