package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIntegrationUIRoundTrip(t *testing.T) {
	core := &fakePanel{data: map[string][]byte{
		"/internal/settings": []byte("{}"),
		"/internal/self":     []byte(`{"id":"notifications","contract":4,"permissions":{"granted":["event:read"]}}`),
	}}
	server := httptest.NewServer(core)
	defer server.Close()
	pool := deliveryPool{poller: &poller{store: newSettingsStore(server.URL, "notifications")}}
	h := pool.routes()
	request := func(path, body string) string {
		t.Helper()
		r := signed("token", "admin", 0)
		r.URL.Path, r.URL.RawQuery, _ = strings.Cut(path, "?")
		if body != "" {
			r.Method = http.MethodPost
			r.Body = io.NopCloser(strings.NewReader(body))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	for _, kind := range []string{"telegram", "discord", "smtp", "webhook"} {
		page := request("/ui/integrations?kind="+kind, "")
		if !strings.Contains(page, "/action/create/integrations/"+kind) || !json.Valid([]byte(page)) {
			t.Fatal(kind, page)
		}
	}
	request("/action/create/integrations/telegram", `{"name":"Ops","password":"123:secret","recipientName":"On call","target":"-100","topic":42}`)
	cfg, err := pool.store.load(t.Context(), "token")
	if err != nil || len(cfg.Channels) != 1 || len(cfg.Destinations) != 1 {
		t.Fatal(cfg, err)
	}
	c, d := cfg.Channels[0], cfg.Destinations[0]
	page := request("/ui/integrations?channel="+c.ID+"&recipient="+d.ID, "")
	if !strings.Contains(page, "On call") || !strings.Contains(page, "/action/test") || strings.Contains(page, "123:secret") {
		t.Fatal(page)
	}
	request("/action/edit/integrations/"+c.ID, `{"name":"Operations"}`)
	request("/action/create/destinations/"+c.ID, `{"name":"Escalation","target":"-101","topic":0}`)
	request("/action/edit/destinations/"+d.ID, `{"name":"Primary","target":"-100","topic":42}`)
	request("/action/delete/destinations", `{"id":"`+d.ID+`"}`)
	cfg, err = pool.store.load(t.Context(), "token")
	if err != nil || len(cfg.Destinations) != 1 {
		t.Fatal(cfg, err)
	}
	request("/action/delete/destinations", `{"id":"`+cfg.Destinations[0].ID+`"}`)
	request("/action/delete/integrations", `{"id":"`+c.ID+`"}`)
}
