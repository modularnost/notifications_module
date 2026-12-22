package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

type poller struct {
	edit     sync.Mutex
	db       *sql.DB
	store    *settingsStore
	token    atomic.Pointer[string]
	checking atomic.Bool
}

func (s *settingsStore) self(ctx context.Context, token string) (selfInfo, error) {
	data, err := s.request(ctx, token, "GET", "self", nil)
	var info selfInfo
	if err != nil || json.Unmarshal(data, &info) != nil || info.ID != s.module || info.Contract != 4 {
		return selfInfo{}, errStorage
	}
	return info, nil
}

// Discovery must return before the panel can authenticate the callback.
func (p *poller) discover(r *http.Request) {
	candidate := r.Header.Get("X-Panel-Token")
	current := p.token.Load()
	if candidate == "" || r.Header.Get("X-Panel-Module") != p.store.module || current != nil && *current == candidate || !p.checking.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer p.checking.Store(false)
		if _, err := p.store.self(context.Background(), candidate); err == nil {
			p.token.Store(&candidate)
		}
	}()
}

func (p *poller) run(ctx context.Context) {
	for ctx.Err() == nil {
		token := p.token.Load()
		if token != nil {
			err := p.poll(ctx, *token)
			if err == nil {
				continue
			}
			log.Print("Event polling paused. Retrying in 5 seconds.")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (p *poller) poll(ctx context.Context, token string) error {
	pos, err := position(ctx, p.db)
	if err != nil {
		return err
	}
	path := "/internal/events?wait=25"
	if pos.initial || pos.cursor < 0 {
		path = "/internal/events?wait=0"
	}
	if pos.cursor >= 0 {
		path += "&cursor=" + strconv.FormatInt(pos.cursor, 10)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", p.store.core+path, nil)
	if err != nil {
		return errStorage
	}
	req.Header.Set("X-Panel-Module", p.store.module)
	req.Header.Set("X-Panel-Token", token)
	client := http.Client{Timeout: 35 * time.Second, CheckRedirect: p.store.client.CheckRedirect}
	resp, err := client.Do(req)
	if err != nil {
		return errStorage
	}
	defer resp.Body.Close()
	if resp.StatusCode == 410 && pos.cursor >= 0 {
		_, err = p.db.ExecContext(ctx, "UPDATE checkpoint SET cursor=-1,gap=1")
		return err
	}
	if resp.StatusCode != 200 {
		return errStorage
	}
	const limit = 8 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit {
		return errStorage
	}
	page := eventPage{Cursor: -1}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if dec.Decode(&page) != nil || dec.Decode(new(any)) != io.EOF {
		return errStorage
	}
	var cfg Settings
	if !pos.initial && len(page.Items) > 0 {
		cfg, err = p.store.load(ctx, token)
		if err != nil {
			return err
		}
	}
	// Grants may change while a long poll is outstanding.
	info, err := p.store.self(ctx, token)
	if err != nil || !slices.Contains(info.Permissions.Granted, "event:read") {
		return errStorage
	}
	if !pos.initial && !slices.Contains(info.Permissions.Granted, "service:read") {
		page.Items = slices.DeleteFunc(page.Items, func(e Event) bool { return e.Source == "core" })
	}
	return commitPage(ctx, p.db, pos, page, cfg)
}
