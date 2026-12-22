package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"
)

func historyRecipient(labels map[string]string, id string) string {
	if name := labels[id]; name != "" {
		return name
	}
	return "Recipient deleted or unavailable"
}

func historyLabels(s Settings) map[string]string {
	labels := make(map[string]string, len(s.Destinations))
	for _, d := range s.Destinations {
		labels[d.ID] = s.recipientLabel(d)
	}
	return labels
}

func (p *poller) attemptPage(ctx context.Context, page int, labels map[string]string) ([]any, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT at,event_id,rule_id,destination_id,attempt,state,reason FROM attempts ORDER BY rowid DESC LIMIT 26 OFFSET ?`, page*25)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []block{}
	b := []any{link("Delivery results", "/ui/history"), heading("Individual attempts")}
	for rows.Next() {
		if len(items) == 25 {
			b = append(b, link("Older", "/ui/history?log=attempts&page="+strconv.Itoa(page+1)))
			break
		}
		var at, event, attempt int64
		var rule, dest, state, reason string
		if err = rows.Scan(&at, &event, &rule, &dest, &attempt, &state, &reason); err != nil {
			return nil, err
		}
		items = append(items, block{"at": at, "event": event, "target": rule + " / " + historyRecipient(labels, dest), "attempt": attempt, "result": state + " · " + reason})
	}
	b = append(b, block{"type": "table", "columns": []block{{"key": "at", "title": "Time", "type": "time"}, {"key": "event", "title": "Event"}, {"key": "target", "title": "Rule / destination"}, {"key": "attempt", "title": "Attempt"}, {"key": "result", "title": "Result"}}, "rows": items, "empty": "No attempts yet."})
	if page > 0 {
		b = append(b, link("Newer", "/ui/history?log=attempts&page="+strconv.Itoa(page-1)))
	}
	return b, rows.Err()
}

// Only expose identifiers, timestamps and controlled outcome labels to UI 2.
func (p *poller) historyPage(ctx context.Context, page int, labels map[string]string) ([]any, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT event_id,rule_id,destination_id,state,attempts,reason,due,finished
 FROM outbox WHERE state IN ('sent','failed','skipped','retry') ORDER BY max(finished,due) DESC,rowid DESC LIMIT 11 OFFSET ?`, page*10)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var blocks []any
	count := 0
	for rows.Next() {
		count++
		if count > 10 {
			blocks = append(blocks, link("Older", "/ui/history?page="+strconv.Itoa(page+1)))
			break
		}
		var event, attempts, due, finished int64
		var rule, dest, state, reason string
		if err = rows.Scan(&event, &rule, &dest, &state, &attempts, &reason, &due, &finished); err != nil {
			return nil, err
		}
		if len(blocks) == 0 {
			blocks = append(blocks, map[string]any{"type": "heading", "level": 2, "text": "Recent deliveries"})
		}
		text := fmt.Sprintf("Event %d · %s / %s · %s · %s · attempts %d", event, rule, historyRecipient(labels, dest), state, reason, attempts)
		if finished > 0 {
			text += " · " + time.UnixMilli(finished).UTC().Format(time.RFC3339)
		}
		if due > 0 {
			text += " · retry " + time.UnixMilli(due).UTC().Format(time.RFC3339)
		}
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
		if finished > 0 {
			blocks = append(blocks, map[string]any{"type": "button", "label": "Resend", "action": "/action/resend", "confirm": "Send again using current settings? This may duplicate a delivery.", "values": map[string]string{
				"event": strconv.FormatInt(event, 10), "rule": rule, "destination": dest, "finished": strconv.FormatInt(finished, 10),
			}})
		}
	}
	return blocks, rows.Err()
}

func (p *poller) resend(w http.ResponseWriter, r *http.Request) {
	token, ok := signedAdmin(r, p.store.module)
	if !ok {
		http.Error(w, "Forbidden", 403)
		return
	}
	info, err := p.store.self(r.Context(), token)
	if err != nil || !slices.Contains(info.Permissions.Granted, "event:read") {
		http.Error(w, "Forbidden", 403)
		return
	}
	var input map[string]string
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input) != nil {
		http.Error(w, "Invalid request", 400)
		return
	}
	result, err := p.db.ExecContext(r.Context(), `UPDATE outbox SET state='pending',manual=1,attempts=0,reason='',due=0,finished=0
 WHERE event_id=? AND rule_id=? AND destination_id=? AND finished=? AND finished>0`, input["event"], input["rule"], input["destination"], input["finished"])
	if err != nil {
		http.Error(w, "Storage unavailable", 503)
		return
	}
	if n, _ := result.RowsAffected(); n != 1 {
		http.Error(w, "Delivery no longer available", 409)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"message":"Queued for resend","refresh":true}`)
}
