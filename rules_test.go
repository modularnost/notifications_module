package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEventDiscovery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/internal/events/types" || r.Header.Get("X-Panel-Token") != "token" || r.Header.Get("X-Panel-Module") != "notifications" {
			t.Error("wrong discovery request")
		}
		fmt.Fprint(w, `{"items":[{"source":"core","type":"done","title":"Deploy"},{"source":"module:x","type":"done","title":"Backup"}]}`)
	}))
	defer server.Close()
	types, err := newSettingsStore(server.URL, "notifications").eventTypes(t.Context(), "token")
	if err != nil || len(types) != 2 || types[0].Source != "core" || types[1].Title != "Backup" {
		t.Fatal(types, err)
	}
}

func TestMatchingRules(t *testing.T) {
	var e Event
	if err := json.Unmarshal([]byte(`{"source":"module:removed","type":"done","schema_version":2,"data":{"jobs":[{"duration":10}],"status":"failed","empty":null}}`), &e); err != nil {
		t.Fatal(err)
	}
	all := Rule{ID: "first", Enabled: true, Source: e.Source, Type: e.Type, SchemaVersion: 2, Match: "all", Conditions: []Condition{
		{"data.status", "matches", "^fail"},
		{"data.jobs.0.duration", "gte", json.Number("10")},
		{"data.empty", "exists", nil},
		{"data.unknown", "missing", nil},
	}}
	second := all
	second.ID = "second"
	second.Match = "any"
	second.Priority = 10
	second.Conditions = []Condition{{"data.missing", "ne", "ok"}, {"data.status", "eq", "failed"}}
	other, disabled, version, wrongType := all, all, all, all
	other.Source = "core"
	disabled.Enabled = false
	version.SchemaVersion = 1
	wrongType.Type = "other"
	s := Settings{Rules: []Rule{other, all, disabled, second, version, wrongType}}
	got := s.matchingRules(e)
	if len(got) != 2 || got[0].ID != "second" || got[1].ID != "first" {
		t.Fatal(got)
	}
	for _, c := range []Condition{
		{"data.missing", "ne", "ok"}, {"data.jobs.1", "exists", nil}, {"data.empty", "missing", nil}, {"data.status", "matches", "["}, {"data.status", "gt", 1}, {"data.jobs.0.duration", "lt", 10},
	} {
		if c.matches(e) {
			t.Fatal(c)
		}
	}
	for _, op := range []string{"gt", "gte", "ne"} {
		if !(Condition{"data.jobs.0.duration", op, 9}).matches(e) {
			t.Fatal(op)
		}
	}
	for _, c := range []Condition{{"data.status", "matches", "["}, {"secret", "eq", "x"}, {"data.x", "bad", nil}} {
		if c.valid() {
			t.Fatal(c)
		}
	}
}

func TestPreview(t *testing.T) {
	e := Event{ID: 5, Data: map[string]any{"value": "<b>*@everyone*", "raw": "\"},\"injected\":true,\n{{id}}"}}
	for _, tc := range []struct{ kind, want string }{
		{"telegram", "5 &lt;b&gt;*@everyone*"},
		{"discord", "5 \\<b\\>\\*@\u200beveryone\\*"},
		{"smtp", "5 <b>*@everyone*"},
	} {
		got, err := (Template{Body: "{{id}} {{ data.value }}"}).preview(e, tc.kind)
		if err != nil || got != tc.want {
			t.Fatalf("%s %q %v", tc.kind, got, err)
		}
	}
	body, err := (Template{Body: `{"nested":{"text":"{{data.raw}}"}}`}).preview(e, "webhook")
	var doc map[string]map[string]string
	if err != nil || json.Unmarshal([]byte(body), &doc) != nil || len(doc) != 1 || doc["nested"]["text"] != e.Data["raw"] {
		t.Fatal(body, err)
	}
	for _, bad := range []string{"{{data.missing}}", "{{secret}}", "{{data.value", strings.Repeat("x", 2001)} {
		if got, err := (Template{Body: bad}).preview(e, "discord"); err == nil || got != "" {
			t.Fatal("unsafe preview")
		}
	}
	if _, err := (Template{Body: `{"value":{{data.raw}}}`}).preview(e, "webhook"); err == nil {
		t.Fatal("raw JSON injection")
	}
}
