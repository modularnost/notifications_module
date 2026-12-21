package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func checkState(t *testing.T, db *sql.DB, want checkpoint, jobs int) {
	t.Helper()
	got, err := position(t.Context(), db)
	if err != nil || got != want {
		t.Fatalf("checkpoint %+v want %+v (%v)", got, want, err)
	}
	var count int
	if err = db.QueryRow("SELECT count(*) FROM outbox").Scan(&count); err != nil || count != jobs {
		t.Fatalf("jobs %d want %d (%v)", count, jobs, err)
	}
}

func TestOutboxRestartAndReplay(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "queue.db")
	db, err := openOutbox(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { db.Close() }()
	e := Event{ID: 1, Source: "module:test", Type: "finished", SchemaVersion: 1, Data: map[string]any{}}
	r := Rule{ID: "first", Enabled: true, Source: e.Source, Type: e.Type, SchemaVersion: 1, Destinations: []string{"one", "two"}}
	second := r
	second.ID = "second"
	cfg := Settings{Rules: []Rule{r, second}}
	apply := func(page eventPage) error {
		p, err := position(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		return commitPage(ctx, db, p, page, cfg)
	}
	var history []Event
	for i := 1; i <= 64; i++ {
		e.ID = int64(i)
		history = append(history, e)
	}
	if err = apply(eventPage{history, 64}); err != nil {
		t.Fatal(err)
	}
	checkState(t, db, checkpoint{64, true, false}, 0)
	e.ID = 65
	if err = apply(eventPage{[]Event{e}, 65}); err != nil {
		t.Fatal(err)
	}
	checkState(t, db, checkpoint{cursor: 65}, 0)
	if err = apply(eventPage{[]Event{}, 70}); err != nil {
		t.Fatal(err)
	}
	checkState(t, db, checkpoint{cursor: 70}, 0)
	e.ID = 71
	page := eventPage{[]Event{e}, 71}
	// Hold a read lock so SQLite can insert rows but cannot commit.
	reader, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	rows, err := reader.Query("SELECT * FROM checkpoint")
	if err != nil || !rows.Next() {
		t.Fatal("missing read lock", err)
	}
	err = apply(page)
	rows.Close()
	if err == nil || !strings.Contains(err.Error(), "SQLITE_BUSY") {
		t.Fatal("expected blocked commit", err)
	}
	checkState(t, db, checkpoint{cursor: 70}, 0)
	if err = apply(page); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = openOutbox(path)
	if err != nil {
		t.Fatal(err)
	}
	checkState(t, db, checkpoint{cursor: 71}, 4)
	if _, err = db.Exec("UPDATE checkpoint SET cursor=70"); err != nil {
		t.Fatal(err)
	}
	if err = apply(page); err != nil {
		t.Fatal(err)
	}
	checkState(t, db, checkpoint{cursor: 71}, 4)
}

func TestPollPermissionsAndGap(t *testing.T) {
	db, err := openOutbox(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var access atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Panel-Token") != "token" || r.Header.Get("X-Panel-Module") != "notifications" {
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/internal/self":
			grants := []string{}
			if access.Load() > 0 {
				grants = append(grants, "event:read")
			}
			if access.Load() > 1 {
				grants = append(grants, "service:read")
			}
			data, _ := json.Marshal(grants)
			fmt.Fprintf(w, `{"id":"notifications","contract":4,"permissions":{"granted":%s}}`, data)
		case "/internal/settings":
			fmt.Fprint(w, `{"channels":[{"id":"c","kind":"smtp"}],"destinations":[{"id":"d","channel":"c"}],"rules":[{"id":"r","enabled":true,"source":"core","type":"deploy.finished","schemaVersion":1,"destinations":["d"]}]}`)
		case "/internal/events":
			q := r.URL.Query()
			if q.Get("cursor") == "2" {
				w.WriteHeader(410)
				return
			}
			id := 3
			if !q.Has("cursor") {
				if q.Get("wait") != "0" {
					t.Error("expected nonblocking resync")
				}
				id = 9
			} else if q.Get("wait") != "25" {
				t.Error("expected long poll")
			}
			fmt.Fprintf(w, `{"cursor":%d,"items":[{"id":%d,"source":"core","type":"deploy.finished","schema_version":1,"data":{}}]}`, id, id)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer server.Close()
	p := &poller{db: db, store: newSettingsStore(server.URL, "notifications")}
	h := p.handler()
	req := httptest.NewRequest("GET", "/manifest", nil)
	req.Header.Set("X-Panel-Module", "notifications")
	req.Header.Set("X-Panel-Token", "token")
	h.ServeHTTP(httptest.NewRecorder(), req)
	deadline := time.Now().Add(2 * time.Second)
	for p.token.Load() == nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if p.token.Load() == nil {
		t.Fatal("no verified token")
	}
	poll := func() error { return p.poll(t.Context(), *p.token.Load()) }
	if _, err = db.Exec("UPDATE checkpoint SET cursor=1, initial=0"); err != nil {
		t.Fatal(err)
	}
	if poll() == nil {
		t.Fatal("event:read revoked")
	}
	checkState(t, db, checkpoint{cursor: 1}, 0)
	access.Store(1)
	if err = poll(); err != nil {
		t.Fatal(err)
	}
	checkState(t, db, checkpoint{cursor: 3}, 0)
	if _, err = db.Exec("UPDATE checkpoint SET cursor=2"); err != nil {
		t.Fatal(err)
	}
	access.Store(2)
	if err = poll(); err != nil {
		t.Fatal(err)
	}
	checkState(t, db, checkpoint{-1, false, true}, 0)
	if err = poll(); err != nil {
		t.Fatal(err)
	}
	checkState(t, db, checkpoint{9, false, true}, 1)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, signed("token", "admin", 0))
	if !strings.Contains(w.Body.String(), "history gap") {
		t.Fatal(w.Body.String())
	}
}
