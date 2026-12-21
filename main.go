package main

import (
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
	port := envOr("PORT", "8080")
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           newServer(envOr("PANEL_CORE_URL", "http://panel:8080"), envOr("PANEL_MODULE_NAME", "notifications")),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    32768,
	}
	log.Fatal(srv.ListenAndServe())
}

func newServer(coreURL, moduleName string) http.Handler {
	coreURL = strings.TrimRight(coreURL, "/")
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /manifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, manifest)
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		token, ok := signedAdmin(r, moduleName)
		if !ok {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		// Validate every request against the configured core so rotation and revocation take effect immediately.
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, coreURL+"/internal/self", nil)
		if err != nil {
			http.Error(w, "Core unavailable", http.StatusBadGateway)
			return
		}
		req.Header.Set("X-Panel-Module", moduleName)
		req.Header.Set("X-Panel-Token", token)
		resp, err := client.Do(req)
		if err != nil {
			http.Error(w, "Core unavailable", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		var self selfInfo
		data, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
		if resp.StatusCode != http.StatusOK || err != nil || len(data) > 65536 || json.Unmarshal(data, &self) != nil || self.ID != moduleName || self.Contract != 4 {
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
			blocks = append(blocks, map[string]any{"type": "banner", "tone": "warning", "text": "Approve event:read in Modules to enable notifications."})
		} else {
			blocks = append(blocks, map[string]any{"type": "text", "tone": "muted", "text": "Event access is ready. Notification delivery is not configured yet."})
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
