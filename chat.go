package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	botToken   = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)
	chatID     = regexp.MustCompile(`^(-?[1-9][0-9]*|@[A-Za-z0-9_]+)$`)
	webhookURL = regexp.MustCompile(`^https://discord\.com/api/(v[0-9]+/)?webhooks/[0-9]+/[A-Za-z0-9_-]+$`)
	threadID   = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
)

func chatAdapters(store *settingsStore, transport http.RoundTripper) map[string]sender {
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	send := func(ctx context.Context, token string, c Channel, d Destination, body string) sendResult {
		if d.Channel != c.ID || strings.TrimSpace(body) == "" || !utf8.ValidString(body) {
			return sendResult{outcome: rejected}
		}
		secret, err := store.credential(ctx, token, c)
		if err != nil {
			return sendResult{outcome: temporary}
		}
		var endpoint string
		var payload map[string]any
		switch c.Kind {
		case "telegram":
			if !botToken.MatchString(secret) || !chatID.MatchString(d.Target) || d.Topic < 0 || utf8.RuneCountInString(body) > 4096 {
				return sendResult{outcome: rejected}
			}
			endpoint = "https://api.telegram.org/bot" + secret + "/sendMessage"
			payload = map[string]any{"chat_id": d.Target, "text": body, "parse_mode": "HTML"}
			if d.Topic != 0 {
				payload["message_thread_id"] = d.Topic
			}
		case "discord":
			if !webhookURL.MatchString(secret) || d.Topic != 0 || utf8.RuneCountInString(body) > 2000 {
				return sendResult{outcome: rejected}
			}
			endpoint = secret + "?wait=true"
			if d.Target != "" {
				if !threadID.MatchString(d.Target) {
					return sendResult{outcome: rejected}
				}
				endpoint += "&thread_id=" + d.Target
			}
			payload = map[string]any{"content": body, "allowed_mentions": map[string]any{"parse": []string{}}}
		default:
			return sendResult{outcome: rejected}
		}
		data, err := json.Marshal(payload)
		if err != nil {
			return sendResult{outcome: rejected}
		}
		req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(data))
		if err != nil {
			return sendResult{outcome: rejected}
		}
		req.Header.Set("Content-Type", "application/json")
		// URLs contain credentials. Do not propagate transport errors or response text.
		resp, err := client.Do(req)
		if err != nil {
			return sendResult{outcome: temporary}
		}
		defer resp.Body.Close()
		return chatResult(resp, c.Kind)
	}
	return map[string]sender{"telegram": send, "discord": send}
}

func chatResult(resp *http.Response, kind string) sendResult {
	var result struct {
		OK         bool    `json:"ok"`
		Code       int     `json:"error_code"`
		Retry      float64 `json:"retry_after"`
		Parameters struct {
			Retry float64 `json:"retry_after"`
		} `json:"parameters"`
	}
	status := resp.StatusCode
	if kind == "telegram" || status == 429 {
		err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result)
		if kind == "telegram" && status == 200 {
			if err != nil {
				return sendResult{outcome: temporary}
			}
			if !result.OK {
				if result.Code < 400 {
					return sendResult{outcome: rejected}
				}
				status = result.Code
			}
		}
	} else {
		// Drain small confirmations so the transport can reuse the connection.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	}
	switch {
	case status == 429:
		header, _ := strconv.ParseFloat(resp.Header.Get("Retry-After"), 64)
		if math.IsNaN(header) {
			header = 0
		}
		seconds := max(header, result.Retry, result.Parameters.Retry)
		delay := time.Duration(math.Ceil(min(seconds, 1e9)*1000)) * time.Millisecond
		return sendResult{limited, delay}
	case status == 408 || status >= 500:
		return sendResult{outcome: temporary}
	case status == 200 || kind == "discord" && status == 204:
		return sendResult{outcome: delivered}
	default:
		return sendResult{outcome: rejected}
	}
}

func (p *deliveryPool) testSend(w http.ResponseWriter, r *http.Request) {
	token, ok := signedAdmin(r, p.store.module)
	if !ok {
		http.Error(w, "Forbidden", 403)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	info, err := p.store.self(ctx, token)
	if err != nil || !slices.Contains(info.Permissions.Granted, "event:read") {
		http.Error(w, "Forbidden", 403)
		return
	}
	var input struct {
		Destination string `json:"destination"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input) != nil || input.Destination == "" {
		http.Error(w, "Invalid destination", 400)
		return
	}
	cfg, err := p.store.load(ctx, token)
	if err != nil {
		http.Error(w, "Settings unavailable", 503)
		return
	}
	d := byID(cfg.Destinations, input.Destination, func(d Destination) string { return d.ID })
	c := byID(cfg.Channels, d.Channel, func(c Channel) string { return c.ID })
	send := p.adapters[c.Kind]
	if send == nil {
		http.Error(w, "Destination unavailable", 400)
		return
	}
	body := "Test notification from Modularnost"
	if c.Kind == "webhook" {
		body = `{"message":"Test notification from Modularnost"}`
	}
	result := send(ctx, token, c, d, body)
	switch result.outcome {
	case delivered:
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"message":"Test notification sent"}`)
	case limited:
		http.Error(w, "Channel rate limited", 429)
	case rejected:
		http.Error(w, "Channel rejected test", 422)
	default:
		http.Error(w, "Test delivery unavailable", 502)
	}
}
