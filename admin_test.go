package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminWorkflow(t *testing.T) {
	core := &fakePanel{data: map[string][]byte{
		"/internal/settings":     []byte("{}"),
		"/internal/self":         []byte(`{"id":"notifications","contract":4,"permissions":{"granted":["event:read","service:read"]}}`),
		"/internal/events/types": []byte(`{"items":[{"source":"core","type":"deploy.finished","title":"Deployment"}]}`),
	}}
	server := httptest.NewServer(core)
	defer server.Close()
	db, err := openOutbox(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pool := deliveryPool{poller: &poller{db: db, store: newSettingsStore(server.URL, "notifications")}}
	h := pool.routes()
	request := func(role, path, body string, status int) string {
		t.Helper()
		r := signed("token", role, 0)
		r.URL.Path, r.URL.RawQuery, _ = strings.Cut(path, "?")
		if body != "" {
			r.Method = http.MethodPost
			r.Body = io.NopCloser(strings.NewReader(body))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		result := w.Body.String()
		if w.Code != status || strings.Contains(result, "private-token") || strings.Contains(result, "channel_") {
			t.Fatalf("%s HTTP %d", path, w.Code)
		}
		return result
	}
	page := func(query string, want ...string) {
		t.Helper()
		result := request("admin", "/?"+query, "", 200)
		if !json.Valid([]byte(result)) {
			t.Fatal("invalid UI document")
		}
		for _, s := range want {
			if !strings.Contains(result, s) {
				t.Fatalf("%s missing %s", query, s)
			}
		}
	}
	save := func(path, body string) { t.Helper(); request("admin", "/action/save/"+path, body, 200) }
	for _, path := range []string{"save/telegram", "save/rules/alert", "delete/channels", "test", "resend"} {
		request("operator", "/action/"+path, "{}", 403)
	}
	request("viewer", "/?view=channels", "", 403)
	page("view=channels", "/action/save/telegram")
	save("telegram", `{"id":"ops","name":"Operations","password":"123:private-token"}`)
	page("view=channels&channels=ops", "/action/save/telegram/ops")
	save("telegram/ops", `{"name":"Renamed"}`)
	save("destinations", `{"id":"team","channel":"ops","target":"-100","topic":42}`)
	page("view=destinations&destinations=team", "/action/test")
	save("policies", `{"id":"retry","retries":2,"cooldownSeconds":30}`)
	page("view=rules&preset=failed", "production", "multiselect", "/action/save/deployment")
	save("deployment", `{"id":"alert","stack":"production","enabled":true,"destinations":["team"],"policy":"retry"}`)
	page("view=rules&rules=alert", "Deployment failed", "production / api", "/action/save/rules/alert")
	page("view=rules", "Available events", "deploy.finished")
	cfg, err := pool.store.load(t.Context(), "token")
	if err != nil {
		t.Fatal(err)
	}
	if value, err := pool.store.credential(t.Context(), "token", cfg.Channels[0]); err != nil || value != "123:private-token" {
		t.Fatal("lost credential")
	}
	e := Event{Source: "core", Type: "deploy.finished", SchemaVersion: 1, Data: map[string]any{"stack": "production", "status": "failed"}}
	if len(cfg.matchingRules(e)) != 1 {
		t.Fatal("production failure missed")
	}
	e.Data["status"] = "success"
	if len(cfg.matchingRules(e)) != 0 {
		t.Fatal("success matched")
	}
	request("admin", "/action/delete/channels", `{"id":"ops"}`, 422)
	save("templates", `{"id":"custom","body":"Failed {{data.service}}"}`)
	save("rules/alert", `{"enabled":true,"source":"core","event":"deploy.finished","version":1,"filters":"data.status eq failed","destinations":["team"],"template":"custom"}`)
	page("view=rules&rules=alert", "Failed api")
	request("admin", "/action/delete/rules", `{"id":"alert"}`, 200)
	request("admin", "/action/delete/templates", `{"id":"custom"}`, 200)
	page("view=history", "No deliveries")
	core.Lock()
	core.data["/internal/self"] = []byte(`{"id":"notifications","contract":4,"permissions":{"granted":[]}}`)
	core.Unlock()
	page("view=rules", "Approve event:read", "Approve service:read")
}

func TestConnectionForms(t *testing.T) {
	for _, tc := range []struct {
		kind  string
		input adminInput
		want  string
	}{
		{"smtp", adminInput{Host: "smtp.example.com", Port: 587, Username: "mailer", Password: "private", StartTLS: true}, `"starttls":true`},
		{"webhook", adminInput{Password: "https://example.com/hook", Method: "PATCH", Authorization: "Bearer private", Key1: "X-Team", Value1: "ops"}, `"X-Team":"ops"`},
		{"discord", adminInput{Password: "https://discord.com/api/webhooks/123/private"}, "/123/private"},
	} {
		secret, err := tc.input.connection(tc.kind)
		if err != nil || !strings.Contains(secret, tc.want) {
			t.Fatal(tc.kind)
		}
	}
	if _, err := (adminInput{Authorization: "Bearer private"}).connection("webhook"); err == nil {
		t.Fatal("partial replacement")
	}
}
