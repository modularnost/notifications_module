package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type webhookSecret struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

var headerName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func hookMethod(method string) bool {
	switch method {
	case "", "POST", "PUT", "PATCH", "DELETE":
		return true
	}
	return false
}

func (s webhookSecret) request(ctx context.Context, method, body string) (*http.Request, error) {
	u, err := url.Parse(s.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || !hookMethod(method) || len(body) > 16<<10 || !json.Valid([]byte(body)) {
		return nil, errInvalid
	}
	if method == "" {
		method = "POST"
	}
	r, err := http.NewRequestWithContext(ctx, method, s.URL, strings.NewReader(body))
	if err != nil {
		return nil, errInvalid
	}
	r.Header.Set("Content-Type", "application/json")
	for k, v := range s.Headers {
		if !headerName.MatchString(k) || strings.ContainsAny(v, "\r\n\x00") {
			return nil, errInvalid
		}
		key := http.CanonicalHeaderKey(k)
		switch key {
		case "Host", "Content-Length", "Content-Type", "Connection", "Transfer-Encoding", "Upgrade", "Trailer", "Te", "Proxy-Authorization", "Proxy-Connection", "Expect", "Keep-Alive":
			return nil, errInvalid
		}
		if r.Header.Values(key) != nil {
			return nil, errInvalid
		}
		r.Header.Set(key, v)
	}
	return r, nil
}

func (n outbound) webhookSender(store *settingsStore) sender {
	client := http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DialContext: n.dial, TLSClientConfig: n.tlsConfig(""), DisableCompression: true, MaxResponseHeaderBytes: 32 << 10, IdleConnTimeout: 30 * time.Second}}
	return func(ctx context.Context, token string, c Channel, d Destination, body string) sendResult {
		if c.ID != d.Channel || d.Target != "" {
			return sendResult{outcome: rejected}
		}
		value, err := store.credential(ctx, token, c)
		if err != nil {
			return sendResult{outcome: temporary}
		}
		var secret webhookSecret
		if json.Unmarshal([]byte(value), &secret) != nil {
			return sendResult{outcome: rejected}
		}
		req, err := secret.request(ctx, c.Method, body)
		if err != nil {
			return sendResult{outcome: rejected}
		}
		resp, err := client.Do(req)
		if err != nil {
			return networkFailure(err)
		}
		defer resp.Body.Close()
		// Never surface remote response bodies. A confirmed success stays successful.
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		code := resp.StatusCode
		switch {
		case code >= 200 && code < 300:
			return sendResult{outcome: delivered}
		case code == 429 || code == 503:
			v := resp.Header.Get("Retry-After")
			delay := time.Duration(0)
			if seconds, err := strconv.ParseUint(v, 10, 32); err == nil {
				delay = time.Duration(seconds) * time.Second
			} else if date, err := http.ParseTime(v); err == nil {
				delay = max(0, time.Until(date))
			}
			if code == 429 {
				return sendResult{limited, delay}
			}
			return sendResult{temporary, delay}
		case code >= 500 || code == 408:
			return sendResult{outcome: temporary}
		default:
			return sendResult{outcome: rejected}
		}
	}
}
