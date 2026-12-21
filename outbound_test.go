package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func secretStore(t *testing.T, secret any) *settingsStore {
	data, err := json.Marshal(secret)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/secrets/"+telegramKey || r.Header.Get("X-Panel-Token") != "panel-token" {
			http.Error(w, "Forbidden", 403)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"value": string(data)})
	}))
	t.Cleanup(srv.Close)
	return newSettingsStore(srv.URL, "notifications")
}

func localOutbound(t *testing.T, addr string, cert *x509.Certificate) outbound {
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	return outbound{roots: roots, lookup: func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host != "example.com" {
			t.Error("wrong hostname")
		}
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}, connect: func(ctx context.Context, network, target string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(target)
		if host != "93.184.216.34" {
			t.Error("unchecked connection")
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
}

func TestUnsafeDestinations(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "169.254.169.254", "::1", "fc00::1", "fe80::1", "::ffff:192.168.1.1", "100.64.0.1", "0.1.2.3", "64:ff9b::a00:1", "2002:7f00:1::", "168.63.129.16"} {
		if publicAddress(netip.MustParseAddr(s)) {
			t.Error(s)
		}
	}
	n := outbound{lookup: func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("127.0.0.1")}, nil
	}, connect: func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("mixed DNS accepted")
		return nil, nil
	}}
	if _, err := n.dial(t.Context(), "tcp", "example.com:443"); err != errUnsafe {
		t.Fatal(err)
	}
	for _, url := range []string{"http://example.com", "https://user:pass@example.com", "https://example.com/#fragment"} {
		if _, err := (webhookSecret{URL: url}).request(t.Context(), "POST", "{}"); err == nil {
			t.Fatal("unsafe URL")
		}
	}
	for k, v := range map[string]string{"Host": "other", "X-Value": "a\r\nAuthorization: bad", "Bad Name": "x", "Transfer-Encoding": "chunked"} {
		if _, err := (webhookSecret{URL: "https://example.com", Headers: map[string]string{k: v}}).request(t.Context(), "POST", "{}"); err == nil {
			t.Fatal(k)
		}
	}
	if mailbox("a@example.com\r\nBcc: other@example.com") {
		t.Fatal("injected address")
	}
	if (Settings{Version: 1, Channels: []Channel{{ID: "mail", Kind: "smtp", Subject: "a\nCc: b"}}}).validate() == nil {
		t.Fatal("injected subject")
	}
}

func TestWebhookHTTPS(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if r.Method != "PATCH" || r.URL.Path != "/notify" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("X-Team") != "ops" || r.Header.Get("X-Panel-Token") != "" || string(data) != `{"event":1}` {
			t.Error("unexpected webhook request")
		}
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, strings.Repeat("x", 128<<10))
		case 2:
			w.Header().Set("Location", "https://example.com/elsewhere")
			w.WriteHeader(307)
		case 3:
			w.Header().Set("Retry-After", "12")
			w.WriteHeader(429)
		case 4:
			<-r.Context().Done()
		default:
			t.Error("unexpected request")
		}
	}))
	defer srv.Close()
	n := localOutbound(t, srv.Listener.Addr().String(), srv.Certificate())
	store := secretStore(t, webhookSecret{URL: "https://example.com/notify", Headers: map[string]string{"Authorization": "Bearer test", "X-Team": "ops"}})
	c := Channel{ID: "h", Kind: "webhook", Method: "PATCH", Secret: telegramKey}
	d := Destination{Channel: "h"}
	invoke := func(ctx context.Context, send sender) sendResult {
		return send(ctx, "panel-token", c, d, `{"event":1}`)
	}
	send := n.webhookSender(store)
	for _, want := range []sendResult{{outcome: delivered}, {outcome: rejected}, {limited, 12 * time.Second}} {
		if got := invoke(t.Context(), send); got != want {
			t.Fatal(got, want)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if got := invoke(ctx, send); got.outcome != temporary || ctx.Err() == nil {
		t.Fatal("deadline", got)
	}
	mismatch := n
	mismatch.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	wrongHost := secretStore(t, webhookSecret{URL: "https://wrong.invalid/notify"})
	if got := invoke(t.Context(), mismatch.webhookSender(wrongHost)); got.outcome != rejected {
		t.Fatal("wrong TLS name accepted")
	}
	n.roots = x509.NewCertPool()
	if got := invoke(t.Context(), n.webhookSender(store)); got.outcome != rejected {
		t.Fatal("untrusted certificate accepted")
	}
	if calls.Load() != 4 {
		t.Fatal(calls.Load())
	}
}
