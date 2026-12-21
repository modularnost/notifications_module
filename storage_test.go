package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type fakePanel struct {
	sync.Mutex
	data   map[string][]byte
	fail   string
	writes int
}

func (p *fakePanel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.Lock()
	defer p.Unlock()
	if r.Header.Get("X-Panel-Token") != "token" || r.Header.Get("X-Panel-Module") != "notifications" {
		w.WriteHeader(403)
		return
	}
	k := r.URL.Path
	if r.Method == "PUT" && k == p.fail {
		http.Error(w, "private-password", 500)
		return
	}
	switch r.Method {
	case "GET":
		w.Write(p.data[k])
	case "PUT":
		data, _ := io.ReadAll(r.Body)
		p.data[k] = data
		p.writes++
		w.WriteHeader(204)
	case "DELETE":
		delete(p.data, k)
		p.writes++
		w.WriteHeader(204)
	}
}
func (p *fakePanel) snapshot() (string, int) {
	p.Lock()
	defer p.Unlock()
	return string(p.data["/internal/settings"]), p.writes
}

const legacy = `{"channels":[{"id":"bot","kind":"telegram"}],"destinations":[{"id":"ops","channel":"bot"}],"rules":[{"id":"deploy","destinations":["ops"],"template":"message","policy":"retry"}],"templates":[{"id":"message","body":"hello"}],"policies":[{"id":"retry","retries":2,"fallback":"ops"}]}`

func TestSettingsLifecycle(t *testing.T) {
	ctx := t.Context()
	panel := &fakePanel{data: map[string][]byte{"/internal/settings": []byte(legacy)}}
	srv := httptest.NewServer(panel)
	defer srv.Close()
	store := newSettingsStore(srv.URL, "notifications")
	load := func() Settings {
		cfg, err := store.load(ctx, "token")
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	save := func(cfg Settings, changes map[string]string) {
		if err := store.save(ctx, "token", cfg, changes); err != nil {
			t.Fatal(err)
		}
	}
	cfg := load()
	if cfg.Version != 1 || cfg.Channels[0].maskedPassword() != "" {
		t.Fatal("migration")
	}
	save(cfg, map[string]string{"bot": "private-password"})
	current := load()
	doc, _ := panel.snapshot()
	if strings.Contains(doc, "private-password") || !strings.Contains(doc, `"version":1`) || current.Channels[0].maskedPassword() != "********" {
		t.Fatal("unsafe settings")
	}
	cfg.Channels[0].Secret = current.Channels[0].Secret
	if !reflect.DeepEqual(cfg, current) {
		t.Fatal("round trip")
	}
	cfg.Channels[0].Secret = ""
	save(cfg, nil)
	if !reflect.DeepEqual(load(), current) {
		t.Fatal("omitted password changed binding")
	}
	before, writes := panel.snapshot()
	for _, mutate := range []func(*Settings){
		func(s *Settings) { s.Version++ },
		func(s *Settings) { s.Channels = append(s.Channels, s.Channels[0]) },
		func(s *Settings) { s.Destinations[0].Channel = "missing" },
		func(s *Settings) { s.Rules[0].Destinations = []string{"missing"} },
		func(s *Settings) { s.Rules[0].Template = "missing" },
		func(s *Settings) { s.Rules[0].Policy = "missing" },
		func(s *Settings) { s.Policies[0].Fallback = "missing" },
		func(s *Settings) { s.Templates[0].Body = strings.Repeat("x", maxWrite) },
	} {
		bad := load()
		mutate(&bad)
		if store.save(ctx, "token", bad, map[string]string{"bot": "changed"}) == nil {
			t.Fatal("accepted invalid config")
		}
	}
	if store.save(ctx, "token", current, map[string]string{"bot": strings.Repeat("<", maxWrite/2)}) != errSize {
		t.Fatal("oversized secret")
	}
	if after, n := panel.snapshot(); before != after || n != writes {
		t.Fatal("invalid update wrote to panel")
	}
	save(cfg, map[string]string{"bot": "rotated"})
	rotated := load().Channels[0]
	if value, err := store.credential(ctx, "token", rotated); err != nil || value != "rotated" {
		t.Fatal("rotation")
	}
	save(cfg, map[string]string{"bot": ""})
	if load().Channels[0].Secret != "" {
		t.Fatal("clear")
	}
	panel.Lock()
	defer panel.Unlock()
	if len(panel.data) != 1 {
		t.Fatal("stale keys")
	}
}

func TestSettingsDecode(t *testing.T) {
	if cfg, err := decodeSettings([]byte("{}")); err != nil || cfg.Version != 1 {
		t.Fatal("empty installation")
	}
	for _, data := range []string{"null", "{}{}", `{"version":2}`, `{"password":"secret"}`, `{"channels":[{"id":"bad","kind":"smtp","secret":"../settings"}]}`} {
		if _, err := decodeSettings([]byte(data)); err == nil {
			t.Fatal("accepted invalid document")
		}
	}
}

func TestFailedCommit(t *testing.T) {
	panel := &fakePanel{data: map[string][]byte{"/internal/settings": []byte(legacy)}}
	srv := httptest.NewServer(panel)
	defer srv.Close()
	store := newSettingsStore(srv.URL, "notifications")
	cfg, _ := decodeSettings([]byte(legacy))
	if err := store.save(t.Context(), "token", cfg, map[string]string{"bot": "original"}); err != nil {
		t.Fatal(err)
	}
	before, _ := panel.snapshot()
	panel.Lock()
	panel.fail = "/internal/settings"
	panel.Unlock()
	err := store.save(t.Context(), "token", cfg, map[string]string{"bot": "private-password"})
	if err != errStorage {
		t.Fatal("expected sanitized storage error")
	}
	if after, _ := panel.snapshot(); after != before {
		t.Fatal("previous settings lost")
	}
	current, err := store.load(t.Context(), "token")
	if err != nil {
		t.Fatal(err)
	}
	if value, err := store.credential(t.Context(), "token", current.Channels[0]); err != nil || value != "original" {
		t.Fatal("previous credential lost")
	}
}
