package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"time"
)

type outcome int

const (
	rejected outcome = iota
	delivered
	temporary
	limited
)

type sendResult struct {
	outcome    outcome
	retryAfter time.Duration
}

// Adapters honor ctx cancellation and return classifications, never provider bodies.
type sender func(ctx context.Context, token string, channel Channel, dest Destination, body string) sendResult

type deliveryPool struct {
	*poller
	adapters map[string]sender
	timeout  time.Duration
}
type job struct {
	id         int64
	rule, dest string
	event      Event
	attempts   int
	manual     bool
}

func migrateDelivery(db *sql.DB) error {
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version == 0 {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		_, err = tx.Exec(`
 ALTER TABLE outbox ADD COLUMN state TEXT NOT NULL DEFAULT 'pending';
 ALTER TABLE outbox ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
 ALTER TABLE outbox ADD COLUMN due INTEGER NOT NULL DEFAULT 0;
 ALTER TABLE outbox ADD COLUMN finished INTEGER NOT NULL DEFAULT 0;
 ALTER TABLE outbox ADD COLUMN reason TEXT NOT NULL DEFAULT '';
 ALTER TABLE outbox ADD COLUMN manual INTEGER NOT NULL DEFAULT 0;
 CREATE INDEX ready ON outbox(state,due);
 CREATE INDEX lane ON outbox(rule_id,destination_id,event_id);
 CREATE TABLE cooldown(rule_id TEXT,destination_id TEXT,until_ms INTEGER,PRIMARY KEY(rule_id,destination_id));
 PRAGMA user_version=1;`)
		if err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
	}
	// Record only actual sends, including interrupted requests, in the same
	// transaction as their result. Resends do not overwrite previous attempts.
	if _, err := db.Exec(`
 CREATE TABLE IF NOT EXISTS attempts(
 at INTEGER NOT NULL,event_id INTEGER NOT NULL,rule_id TEXT NOT NULL,
 destination_id TEXT NOT NULL,attempt INTEGER NOT NULL,state TEXT NOT NULL,reason TEXT NOT NULL);
 CREATE TRIGGER IF NOT EXISTS record_attempt AFTER UPDATE OF state ON outbox
 WHEN OLD.state='sending' AND NEW.state IN ('sent','failed','retry')
 BEGIN
 INSERT INTO attempts VALUES(unixepoch(),NEW.event_id,NEW.rule_id,NEW.destination_id,NEW.attempts,NEW.state,NEW.reason);
 DELETE FROM attempts WHERE rowid <= (SELECT max(rowid) FROM attempts)-1000;
 END;`); err != nil {
		return err
	}
	// Single replica: an interrupted network request may have reached its target.
	_, err := db.Exec(`UPDATE outbox SET state='pending' WHERE state='preparing';
 UPDATE outbox SET state='failed', reason='Delivery interrupted; outcome unknown',finished=? WHERE state='sending'`, time.Now().UnixMilli())
	return err
}

func claim(ctx context.Context, db *sql.DB, now int64) (job, error) {
	var j job
	var raw []byte
	err := db.QueryRowContext(ctx, `UPDATE outbox SET state='preparing'
 WHERE rowid=(SELECT a.rowid FROM outbox a
 WHERE a.state IN ('pending','retry') AND a.due<=?
 AND NOT EXISTS (SELECT 1 FROM outbox b WHERE b.rule_id=a.rule_id AND b.destination_id=a.destination_id
 AND (b.state IN ('preparing','sending') OR (b.state IN ('pending','retry') AND b.event_id<a.event_id)))
 ORDER BY a.due,a.event_id LIMIT 1)
 RETURNING rowid,rule_id,destination_id,event,attempts,manual`, now).Scan(&j.id, &j.rule, &j.dest, &raw, &j.attempts, &j.manual)
	if err == nil && json.Unmarshal(raw, &j.event) != nil {
		err = finishJob(ctx, db, j, "failed", "Invalid queued event", 0, time.Now())
		if err == nil {
			err = sql.ErrNoRows
		}
	}
	return j, err
}

func (p *deliveryPool) run(ctx context.Context) {
	if len(p.adapters) == 0 {
		return
	}
	for range 4 {
		go func() {
			for ctx.Err() == nil {
				token := p.token.Load()
				if token != nil {
					j, err := claim(ctx, p.db, time.Now().UnixMilli())
					if err == nil {
						err = p.process(ctx, j, *token)
						if err == nil {
							continue
						}
					}
					if err != sql.ErrNoRows && ctx.Err() == nil {
						log.Print("Delivery storage unavailable. Retrying.")
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
			}
		}()
	}
}

func byID[T any](items []T, id string, key func(T) string) T {
	for _, v := range items {
		if key(v) == id {
			return v
		}
	}
	var zero T
	return zero
}

func (p *deliveryPool) process(ctx context.Context, j job, token string) error {
	finish := func(state, reason string, delay time.Duration) error {
		// Retry persistence without repeating a network request.
		now := time.Now()
		for {
			if err := finishJob(ctx, p.db, j, state, reason, delay, now); err == nil {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
	}
	info, err := p.store.self(ctx, token)
	if err != nil || !slices.Contains(info.Permissions.Granted, "event:read") {
		return finish("retry", "Waiting for panel access", 10*time.Second)
	}
	if j.event.Source == "core" && !slices.Contains(info.Permissions.Granted, "service:read") {
		return finish("skipped", "Service access revoked", 0)
	}
	cfg, err := p.store.load(ctx, token)
	if err != nil {
		return finish("retry", "Settings unavailable", 10*time.Second)
	}
	r := byID(cfg.Rules, j.rule, func(r Rule) string { return r.ID })
	d := byID(cfg.Destinations, j.dest, func(d Destination) string { return d.ID })
	if !r.Enabled || !slices.Contains(r.Destinations, j.dest) || !r.matches(j.event) {
		return finish("skipped", "Rule disabled or changed", 0)
	}
	c := byID(cfg.Channels, d.Channel, func(c Channel) string { return c.ID })
	send := p.adapters[c.Kind]
	if send == nil {
		return finish("retry", "Waiting for channel adapter", time.Minute)
	}
	policy := byID(cfg.Policies, r.Policy, func(v Policy) string { return v.ID })
	if !j.manual {
		var until int64
		err = p.db.QueryRowContext(ctx, "SELECT until_ms FROM cooldown WHERE rule_id=? AND destination_id=?", j.rule, j.dest).Scan(&until)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return finish("retry", "Cooldown unavailable", time.Second)
		}
		if until > time.Now().UnixMilli() {
			return finish("skipped", "Cooldown active", 0)
		}
	}
	body, err := cfg.render(r, j.event, c.Kind)
	if err != nil {
		return finish("failed", "Template rejected", 0)
	}
	j.attempts++
	if _, err = p.db.ExecContext(ctx, "UPDATE outbox SET state='sending',attempts=? WHERE rowid=?", j.attempts, j.id); err != nil {
		return finish("retry", "Storage unavailable", time.Second)
	}
	sendCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	result := send(sendCtx, token, c, d, body)
	if result.outcome == delivered {
		return finish("sent", "Delivered", time.Duration(policy.CooldownSeconds)*time.Second)
	}
	reason := "Temporary failure"
	switch {
	case sendCtx.Err() != nil:
		reason = "Timed out; outcome unknown"
	case result.outcome == limited:
		reason = "Rate limited"
	case result.outcome != temporary:
		return finish("failed", "Rejected by channel", 0)
	}
	if j.attempts > policy.Retries {
		return finish("failed", reason, 0)
	}
	delay := time.Second << min(j.attempts-1, 8)
	return finish("retry", reason, max(delay, result.retryAfter))
}

func finishJob(ctx context.Context, db *sql.DB, j job, state, reason string, delay time.Duration, now time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var due, finished int64
	if state == "retry" {
		due = now.Add(delay).UnixMilli()
	} else {
		finished = now.UnixMilli()
	}
	if state == "sent" && delay > 0 {
		if _, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO cooldown VALUES(?,?,?)`, j.rule, j.dest, now.Add(delay).UnixMilli()); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE outbox SET state=?,reason=?,due=?,finished=? WHERE rowid=?`, state, reason, due, finished, j.id); err != nil {
		return err
	}
	if finished > 0 {
		if _, err = tx.ExecContext(ctx, `DELETE FROM cooldown WHERE until_ms<=?`, finished); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM outbox WHERE rowid IN (SELECT rowid FROM outbox WHERE finished>0 ORDER BY finished DESC,rowid DESC LIMIT -1 OFFSET 1000)`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s Settings) render(r Rule, e Event, kind string) (string, error) {
	tmpl := byID(s.Templates, r.Template, func(t Template) string { return t.ID })
	if r.Template == "" {
		tmpl.Body = "{{source}} / {{type}}"
		if r.Source == "core" && r.Type == "deploy.finished" {
			tmpl.Body = "Deployment {{data.status}} · {{data.stack}} / {{data.service}}"
			if kind == "webhook" {
				tmpl.Body = `{"stack":"{{data.stack}}","service":"{{data.service}}","status":"{{data.status}}"}`
			}
		} else if kind == "webhook" {
			tmpl.Body = `{"source":"{{source}}","type":"{{type}}"}`
		}
	}
	return tmpl.preview(e, kind)
}
