package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIntegrationLifecycle(t *testing.T) {
	panel := &fakePanel{data: map[string][]byte{"/internal/settings": []byte(legacy)}}
	server := httptest.NewServer(panel)
	defer server.Close()
	store := newSettingsStore(server.URL, "notifications")
	ctx := t.Context()
	cfg, err := store.load(ctx, "token")
	if err != nil {
		t.Fatal(err)
	}
	changes := map[string]string{}
	id := newIntegrationID()
	input := adminInput{ID: id, Name: "Operations", Kind: "telegram", Password: "123:abc", RecipientName: "Alerts", Target: "-12345"}
	if err := cfg.apply("integrations", false, input, changes); err != nil {
		t.Fatal(err)
	}
	if err := store.save(ctx, "token", cfg, changes); err != nil {
		t.Fatal(err)
	}
	cfg, err = store.load(ctx, "token")
	if err != nil {
		t.Fatal(err)
	}
	channel := byID(cfg.Channels, id, func(c Channel) string { return c.ID })
	if channel.Secret == "" || cfg.Destinations[len(cfg.Destinations)-1].Name != "Alerts" {
		t.Fatal("missing integration or recipient")
	}
	doc, _ := panel.snapshot()
	if strings.Contains(doc, "123:abc") {
		t.Fatal("credential leaked")
	}
	input.Password = ""
	input.Name = "Operations renamed"
	changes = map[string]string{}
	if err := cfg.apply("integrations", true, input, changes); err != nil {
		t.Fatal(err)
	}
	if err := store.save(ctx, "token", cfg, changes); err != nil {
		t.Fatal(err)
	}
	cfg, err = store.load(ctx, "token")
	if err != nil {
		t.Fatal(err)
	}
	edited := byID(cfg.Channels, id, func(c Channel) string { return c.ID })
	if edited.Secret != channel.Secret || cfg.Rules[0].Destinations[0] != "ops" {
		t.Fatal("lost credential or references")
	}
	input.RecipientName = "Alerts"
	input.ID = newIntegrationID()
	input.Password = "bad token"
	if cfg.apply("integrations", false, input, map[string]string{}) == nil {
		t.Fatal("accepted invalid token")
	}
	input.Password = "123:abc"
	input.Target = "invalid"
	if cfg.apply("integrations", false, input, map[string]string{}) == nil {
		t.Fatal("accepted invalid chat")
	}
}

func TestProviderCredentialsPreserved(t *testing.T) {
	tests := []adminInput{
		{Name: "Telegram", Kind: "telegram", Password: "123:abc", Target: "-123"},
		{Name: "Discord", Kind: "discord", Password: discordSecret},
		{Name: "Email", Kind: "smtp", Password: "private", Host: "smtp.example.com", Port: 587, StartTLS: true, Username: "user", From: "sender@example.com", Target: "team@example.com"},
		{Name: "Hook", Kind: "webhook", Password: "https://example.com/hook", Method: "POST"},
	}
	for _, input := range tests {
		t.Run(input.Kind, func(t *testing.T) {
			panel := &fakePanel{data: map[string][]byte{"/internal/settings": []byte("{}")}}
			server := httptest.NewServer(panel)
			defer server.Close()
			store := newSettingsStore(server.URL, "notifications")
			ctx := t.Context()
			cfg, err := store.load(ctx, "token")
			if err != nil {
				t.Fatal(err)
			}
			input.ID, input.RecipientName = newIntegrationID(), "Team"
			secrets := map[string]string{}
			if err = cfg.apply("integrations", false, input, secrets); err != nil {
				t.Fatal(err)
			}
			if err = store.save(ctx, "token", cfg, secrets); err != nil {
				t.Fatal(err)
			}
			cfg, err = store.load(ctx, "token")
			if err != nil {
				t.Fatal(err)
			}
			key := cfg.Channels[0].Secret
			input.Password, input.Host, input.Username = "", "", ""
			input.Name = "Renamed"
			if err = cfg.apply("integrations", true, input, map[string]string{}); err != nil {
				t.Fatal(err)
			}
			if err = store.save(ctx, "token", cfg, nil); err != nil {
				t.Fatal(err)
			}
			cfg, err = store.load(ctx, "token")
			if err != nil || key == "" || cfg.Channels[0].Secret != key || cfg.Destinations[0].Channel != input.ID {
				t.Fatal("credential or recipient reference lost", err)
			}
		})
	}
}

func TestIntegrationHTTPAndSavedTest(t *testing.T) {
	panel := &fakePanel{data: map[string][]byte{
		"/internal/settings": []byte("{}"),
		"/internal/self":     []byte(`{"id":"notifications","contract":4,"permissions":{"granted":["event:read"]}}`),
	}}
	server := httptest.NewServer(panel)
	defer server.Close()
	store := newSettingsStore(server.URL, "notifications")
	calls := 0
	pool := &deliveryPool{poller: &poller{store: store}, adapters: map[string]sender{
		"telegram": func(ctx context.Context, token string, c Channel, d Destination, body string) sendResult {
			calls++
			secret, err := store.credential(ctx, token, c)
			if err != nil || secret != "123:abc" || d.Target != "-123" {
				t.Error("incorrect saved connection")
			}
			return sendResult{outcome: delivered}
		},
	}}
	request := func(path, body string) *httptest.ResponseRecorder {
		r := signed("token", "admin", 0)
		r.Method, r.URL.Path, r.Body = "POST", path, io.NopCloser(strings.NewReader(body))
		w := httptest.NewRecorder()
		pool.routes().ServeHTTP(w, r)
		return w
	}
	w := request("/action/create/integrations/telegram", `{"name":"Ops","password":"bad","recipientName":"Team","target":"bad"}`)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "target") || strings.Contains(w.Body.String(), "\"bad\"") {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request("/action/create/integrations/telegram", `{"name":"Ops","password":"123:abc","recipientName":"Team","target":"-123","id":"forged"}`)
	if w.Code != 200 || strings.Contains(w.Body.String(), "123:abc") {
		t.Fatal(w.Code, w.Body.String())
	}
	cfg, err := store.load(context.Background(), "token")
	if err != nil || len(cfg.Destinations) != 1 || cfg.Channels[0].ID == "forged" {
		t.Fatal("creation failed", err)
	}
	body, _ := json.Marshal(map[string]string{"destination": cfg.Destinations[0].ID})
	w = request("/action/test", string(body))
	if w.Code != http.StatusOK || calls != 1 {
		t.Fatal(w.Code, calls)
	}
	panel.Lock()
	panel.data["/internal/self"] = []byte(`{"id":"notifications","contract":4,"permissions":{"granted":[]}}`)
	panel.Unlock()
	w = request("/action/test", string(body))
	if w.Code != http.StatusForbidden || calls != 1 {
		t.Fatal("test sent without event access", w.Code, calls)
	}
	w = request("/action/edit/integrations/"+cfg.Channels[0].ID, `{"name":"Changed"}`)
	if w.Code != http.StatusForbidden {
		t.Fatal("edit allowed without event access", w.Code)
	}
}
