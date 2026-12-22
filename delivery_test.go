package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func deliveryFixture(t *testing.T, send sender) (*deliveryPool, string) {
	path := filepath.Join(t.TempDir(), "jobs.db")
	db, err := openOutbox(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/self":
			fmt.Fprint(w, `{"id":"notifications","contract":4,"permissions":{"granted":["event:read"]}}`)
		case "/internal/settings":
			fmt.Fprint(w, `{"channels":[{"id":"mail","kind":"smtp"}],"destinations":[{"id":"a","channel":"mail"},{"id":"b","channel":"mail"},{"id":"c","channel":"mail"},{"id":"d","channel":"mail"},{"id":"e","channel":"mail"},{"id":"f","channel":"mail"}],"rules":[{"id":"r","enabled":true,"source":"module:test","type":"done","schemaVersion":1,"destinations":["a","b","c","d","e","f"],"policy":"p"}],"policies":[{"id":"p","retries":1,"cooldownSeconds":60}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	p := &deliveryPool{poller: &poller{db: db, store: newSettingsStore(srv.URL, "notifications")}, adapters: map[string]sender{"smtp": send}, timeout: time.Second}
	token := "token"
	p.token.Store(&token)
	t.Cleanup(func() { srv.Close(); p.db.Close() })
	return p, path
}

func enqueue(t *testing.T, db *sql.DB, id int, dest string) {
	event := fmt.Sprintf(`{"id":%d,"source":"module:test","type":"done","schema_version":1,"data":{"private":"must-not-leak"}}`, id)
	if _, err := db.Exec("INSERT INTO outbox(event_id,rule_id,destination_id,event) VALUES(?,'r',?,?)", id, dest, []byte(event)); err != nil {
		t.Fatal(err)
	}
}

func step(t *testing.T, p *deliveryPool, now int64) job {
	t.Helper()
	j, err := claim(t.Context(), p.db, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.process(t.Context(), j, "token"); err != nil {
		t.Fatal(err)
	}
	return j
}

func status(t *testing.T, db *sql.DB, j job, want string, n int) int64 {
	t.Helper()
	var state string
	var attempts int
	var due int64
	err := db.QueryRow("SELECT state,attempts,due FROM outbox WHERE rowid=?", j.id).Scan(&state, &attempts, &due)
	if err != nil || state != want || attempts != n {
		t.Fatalf("%v %s %d", err, state, attempts)
	}
	return due
}

func TestDeliveryDeadlinesAndCooldown(t *testing.T) {
	calls := 0
	p, _ := deliveryFixture(t, func(ctx context.Context, token string, c Channel, d Destination, body string) sendResult {
		calls++
		if d.ID == "b" {
			return sendResult{outcome: rejected}
		}
		if calls == 1 {
			return sendResult{limited, time.Minute}
		}
		return sendResult{outcome: delivered}
	})
	enqueue(t, p.db, 1, "a")
	enqueue(t, p.db, 2, "a")
	enqueue(t, p.db, 3, "b")
	now := time.Now().UnixMilli()
	first := step(t, p, now)
	due := status(t, p.db, first, "retry", 1)
	if due < now+60000 {
		t.Fatal("ignored retry-after")
	}
	other := step(t, p, now)
	if other.dest != "b" {
		t.Fatal("blocked independent recipient")
	}
	status(t, p.db, other, "failed", 1)
	if _, err := claim(t.Context(), p.db, due-1); err != sql.ErrNoRows {
		t.Fatal("early retry", err)
	}
	step(t, p, due)
	status(t, p.db, first, "sent", 2)
	skipped := step(t, p, due)
	status(t, p.db, skipped, "skipped", 0)
	if calls != 3 {
		t.Fatal(calls)
	}
}

func TestTimeoutAndExplicitResend(t *testing.T) {
	p, _ := deliveryFixture(t, func(ctx context.Context, _ string, _ Channel, _ Destination, _ string) sendResult {
		<-ctx.Done()
		return sendResult{outcome: temporary}
	})
	p.timeout = time.Millisecond
	enqueue(t, p.db, 1, "a")
	j := step(t, p, 0)
	due := status(t, p.db, j, "retry", 1)
	step(t, p, due)
	status(t, p.db, j, "failed", 2)
	h := p.handler()
	w := httptest.NewRecorder()
	r := signed("token", "admin", 0)
	r.URL.Path = "/ui/history"
	h.ServeHTTP(w, r)
	if strings.Contains(w.Body.String(), "must-not-leak") || !strings.Contains(w.Body.String(), "Timed out") {
		t.Fatal(w.Body.String())
	}
	var page struct {
		Blocks []struct{ Values json.RawMessage }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	var values string
	for _, b := range page.Blocks {
		if b.Values != nil {
			values = string(b.Values)
		}
	}
	for _, tc := range []struct {
		role string
		code int
	}{{"viewer", 403}, {"admin", 200}, {"admin", 409}} {
		r := signed("token", tc.role, 0)
		r.Method = "POST"
		r.URL.Path = "/action/resend"
		r.Body = io.NopCloser(strings.NewReader(values))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	status(t, p.db, j, "pending", 0)
	attempts := signed("token", "admin", 0)
	attempts.URL.Path = "/ui/history"
	attempts.URL.RawQuery = "log=attempts"
	log := httptest.NewRecorder()
	h.ServeHTTP(log, attempts)
	if strings.Count(log.Body.String(), "Timed out") != 2 || strings.Contains(log.Body.String(), "must-not-leak") {
		t.Fatal("resend lost or exposed attempt details")
	}
}

func TestInterruptedDelivery(t *testing.T) {
	p, path := deliveryFixture(t, nil)
	enqueue(t, p.db, 1, "a")
	enqueue(t, p.db, 2, "b")
	j, err := claim(t.Context(), p.db, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.db.Exec("UPDATE outbox SET state='sending',attempts=1 WHERE rowid=?", j.id); err != nil {
		t.Fatal(err)
	}
	other, err := claim(t.Context(), p.db, 0)
	if err != nil {
		t.Fatal(err)
	}
	p.db.Close()
	db, err := openOutbox(path)
	if err != nil {
		t.Fatal(err)
	}
	p.db = db
	status(t, db, j, "failed", 1)
	status(t, db, other, "pending", 0)
}

func TestHistoryBound(t *testing.T) {
	p, _ := deliveryFixture(t, nil)
	_, err := p.db.Exec(`WITH RECURSIVE seq(id) AS (SELECT 1 UNION ALL SELECT id+1 FROM seq WHERE id<1000)
 INSERT INTO outbox(event_id,rule_id,destination_id,event,state,finished)
 SELECT id,'r','a','{}','sent',id FROM seq`)
	if err != nil {
		t.Fatal(err)
	}
	enqueue(t, p.db, 1001, "b")
	enqueue(t, p.db, 1002, "a")
	j, err := claim(t.Context(), p.db, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = finishJob(t.Context(), p.db, j, "failed", "Rejected by channel", 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	var count, oldest, pending int
	err = p.db.QueryRow("SELECT count(*),min(event_id),sum(state='pending') FROM outbox").Scan(&count, &oldest, &pending)
	if err != nil || count != 1001 || oldest != 2 || pending != 1 {
		t.Fatal(count, oldest, pending, err)
	}
}

func TestBoundedWorkers(t *testing.T) {
	var active, peak atomic.Int32
	gate := make(chan struct{})
	p, _ := deliveryFixture(t, func(ctx context.Context, _ string, _ Channel, _ Destination, _ string) sendResult {
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); n > old; old = peak.Load() {
			if peak.CompareAndSwap(old, n) {
				break
			}
		}
		select {
		case <-ctx.Done():
		case <-gate:
		}
		return sendResult{outcome: delivered}
	})
	for i, dest := range []string{"a", "b", "c", "d", "e", "f"} {
		enqueue(t, p.db, i+1, dest)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p.run(ctx)
	deadline := time.Now().Add(3 * time.Second)
	for peak.Load() < 4 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	close(gate)
	if peak.Load() != 4 {
		t.Fatal("recipients did not run concurrently")
	}
	for time.Now().Before(deadline) {
		var sent int
		if err := p.db.QueryRow("SELECT count(*) FROM outbox WHERE state='sent'").Scan(&sent); err != nil {
			t.Fatal(err)
		}
		if sent == 6 {
			if peak.Load() > 4 {
				t.Fatal("worker limit exceeded")
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("deliveries did not complete")
}
