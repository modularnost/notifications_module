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
		if w.Code != status || strings.Contains(result, "private-token") || strings.Contains(result, "channel_") && strings.HasPrefix(path, "/ui/notifications") {
			t.Fatalf("%s HTTP %d: %s", path, w.Code, result)
		}
		return result
	}
	page := func(path string, want ...string) {
		t.Helper()
		result := request("admin", path, "", 200)
		if !json.Valid([]byte(result)) {
			t.Fatal("invalid UI document")
		}
		for _, s := range want {
			if !strings.Contains(result, s) {
				t.Fatalf("%s missing %s: %s", path, s, result)
			}
		}
	}
	for _, path := range []string{"create/integrations/telegram", "edit/rules/alert", "delete/integrations", "test", "resend"} {
		request("operator", "/action/"+path, "{}", 403)
	}
	request("viewer", "/ui/integrations", "", 403)
	page("/ui/overview", "Event access", "Integrations")
	page("/ui/integrations?new=connection", "Telegram")
	request("admin", "/action/create/integrations/telegram", `{"name":"Operations","password":"123:private-token","recipientName":"Team","target":"-100","topic":42}`, 200)
	cfg, err := pool.store.load(t.Context(), "token")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Channels) != 1 || len(cfg.Destinations) != 1 {
		t.Fatal(cfg)
	}
	dest := cfg.Destinations[0].ID
	if value, err := pool.store.credential(t.Context(), "token", cfg.Channels[0]); err != nil || value != "123:private-token" {
		t.Fatal("lost credential")
	}
	request("admin", "/action/create/policies", `{"id":"retry","retries":2,"cooldownSeconds":30}`, 200)
	page("/ui/notifications?kind=rules&preset=failed", "production", "multiselect", "/action/create/deployment")
	body := `{"id":"alert","stack":"production","enabled":true,"destinations":["` + dest + `"],"policy":"retry"}`
	request("admin", "/action/create/deployment", body, 200)
	page("/ui/notifications?kind=rules&id=alert", "Sample preview", "/action/edit/rules/alert")
	page("/ui/notifications?kind=rules", "Available events", "deploy.finished")
	cfg, err = pool.store.load(t.Context(), "token")
	if err != nil {
		t.Fatal(err)
	}
	e := Event{Source: "core", Type: "deploy.finished", SchemaVersion: 1, Data: map[string]any{"stack": "production", "status": "failed"}}
	if len(cfg.matchingRules(e)) != 1 {
		t.Fatal("production failure missed")
	}
	e.Data["status"] = "success"
	if len(cfg.matchingRules(e)) != 0 {
		t.Fatal("success matched")
	}
	request("admin", "/action/edit/rules/alert", `{"enabled":false,"source":"core","event":"deploy.finished","version":1,"filters":"data.status eq failed","destinations":["`+dest+`"],"policy":"retry"}`, 200)
	cfg, err = pool.store.load(t.Context(), "token")
	if err != nil {
		t.Fatal(err)
	}
	e.Data["status"] = "failed"
	if len(cfg.matchingRules(e)) != 0 {
		t.Fatal("disabled rule matched")
	}
	request("admin", "/action/delete/integrations", `{"id":"`+cfg.Channels[0].ID+`"}`, 422)
	request("admin", "/action/create/templates", `{"id":"custom","body":"Failed {{data.service}}"}`, 200)
	request("admin", "/action/delete/rules", `{"id":"alert"}`, 200)
	request("admin", "/action/delete/templates", `{"id":"custom"}`, 200)
	page("/ui/history", "No deliveries")
	core.Lock()
	core.data["/internal/self"] = []byte(`{"id":"notifications","contract":4,"permissions":{"granted":[]}}`)
	core.Unlock()
	page("/ui/notifications", "Approve event:read")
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

func TestHistoryRecipientLabels(t *testing.T) {
	s := Settings{Channels: []Channel{{ID: "channel-id", Name: "Operations", Kind: "telegram"}}, Destinations: []Destination{{ID: "n_generated", Name: "On call", Channel: "channel-id"}}}
	labels := historyLabels(s)
	if got := historyRecipient(labels, "n_generated"); got != "On call / Operations" {
		t.Fatal(got)
	}
	if got := historyRecipient(labels, "n_deleted"); got != "Recipient deleted or unavailable" {
		t.Fatal(got)
	}
}
