package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Run provider requests in-process, preserving their original host and path.
type localChat http.HandlerFunc

func (f localChat) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	w := httptest.NewRecorder()
	f(w, r)
	return w.Result(), nil
}

const telegramKey = "channel_AAAAAAAAAAAAAAAAAAAAAAAAAA"
const discordKey = "channel_BBBBBBBBBBBBBBBBBBBBBBBBBB"
const discordSecret = "https://discord.com/api/webhooks/123/private-key"

func chatFixture(t *testing.T, provider localChat) *deliveryPool {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Panel-Token") != "panel-token" || r.Header.Get("X-Panel-Module") != "notifications" {
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/internal/self":
			fmt.Fprint(w, `{"id":"notifications","contract":4,"permissions":{"granted":["event:read"]}}`)
		case "/internal/settings":
			fmt.Fprintf(w, `{"rules":[{"id":"r","enabled":true,"source":"module:test","type":"done","schemaVersion":1,"destinations":["ops","forum"],"template":"alert"}],"templates":[{"id":"alert","body":"Alert {{data.value}}"}],"channels":[{"id":"tg","kind":"telegram","secret":"%s"},{"id":"dc","kind":"discord","secret":"%s"}],"destinations":[{"id":"ops","channel":"tg","target":"-10001","topic":42},{"id":"chat","channel":"tg","target":"@alerts"},{"id":"forum","channel":"dc","target":"1234"},{"id":"general","channel":"dc"}]}`, telegramKey, discordKey)
		case "/internal/secrets/" + telegramKey:
			fmt.Fprint(w, `{"value":"555:private-token"}`)
		case "/internal/secrets/" + discordKey:
			fmt.Fprintf(w, `{"value":"%s"}`, discordSecret)
		case "/internal/secrets/channel_CCCCCCCCCCCCCCCCCCCCCCCCCC":
			fmt.Fprint(w, `{"value":"https://discord.com.evil.example/api/webhooks/1/bad"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	store := newSettingsStore(server.URL, "notifications")
	return &deliveryPool{poller: &poller{store: store}, adapters: chatAdapters(store, provider)}
}

func testAction(p *deliveryPool, role, dest string) *httptest.ResponseRecorder {
	r := signed("panel-token", role, 0)
	r.Method = "POST"
	r.URL.Path = "/action/test"
	r.Body = io.NopCloser(strings.NewReader(fmt.Sprintf(`{"destination":%q}`, dest)))
	w := httptest.NewRecorder()
	p.routes().ServeHTTP(w, r)
	return w
}

func TestChatTestSends(t *testing.T) {
	var calls int
	p := chatFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Scheme != "https" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-Panel-Token") != "" {
			t.Error("wrong request headers")
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		switch calls {
		case 1, 2:
			if r.URL.Host != "api.telegram.org" || r.URL.Path != "/bot555:private-token/sendMessage" || payload["parse_mode"] != "HTML" || payload["text"] != "Test notification from Modularnost" {
				t.Error("bad telegram request")
			}
			if calls == 1 && (payload["chat_id"] != "-10001" || payload["message_thread_id"] != float64(42)) {
				t.Error("wrong topic")
			}
			if calls == 2 && (payload["chat_id"] != "@alerts" || payload["message_thread_id"] != nil) {
				t.Error("wrong chat")
			}
			fmt.Fprint(w, `{"ok":true}`)
		case 3, 4:
			thread := ""
			if calls == 3 {
				thread = "1234"
			}
			mentions, _ := json.Marshal(payload["allowed_mentions"])
			if r.URL.Host != "discord.com" || r.URL.Path != "/api/webhooks/123/private-key" || r.URL.Query().Get("wait") != "true" || r.URL.Query().Get("thread_id") != thread || string(mentions) != `{"parse":[]}` || payload["content"] != "Test notification from Modularnost" {
				t.Error("bad discord request")
			}
			fmt.Fprint(w, `{"id":"1"}`)
		default:
			t.Error("unexpected send")
		}
	})
	if testAction(p, "viewer", "ops").Code != 403 || testAction(p, "admin", "unknown").Code != 400 {
		t.Fatal("invalid action allowed")
	}
	for _, dest := range []string{"ops", "chat", "forum", "general"} {
		if w := testAction(p, "admin", dest); w.Code != 200 {
			t.Fatal(dest, w.Code)
		}
	}
	if calls != 4 {
		t.Fatal(calls)
	}
}

func TestQueuedChatFormatting(t *testing.T) {
	p := chatFixture(t, func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if r.URL.Host == "api.telegram.org" {
			if payload["text"] != "Alert &lt;b&gt;*@everyone*" {
				t.Error("Telegram substitution")
			}
			fmt.Fprint(w, `{"ok":true}`)
		} else {
			if payload["content"] != "Alert \\<b\\>\\*@\u200beveryone\\*" {
				t.Error("Discord substitution")
			}
			fmt.Fprint(w, `{"id":"123"}`)
		}
	})
	db, err := openOutbox(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p.db = db
	p.timeout = time.Second
	cfg, err := p.store.load(t.Context(), "panel-token")
	if err != nil {
		t.Fatal(err)
	}
	e := Event{ID: 1, Source: "module:test", Type: "done", SchemaVersion: 1, Data: map[string]any{"value": "<b>*@everyone*"}}
	if err = commitPage(t.Context(), db, checkpoint{}, eventPage{[]Event{e}, 1}, cfg); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		j, err := claim(t.Context(), db, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err = p.process(t.Context(), j, "panel-token"); err != nil {
			t.Fatal(err)
		}
		status(t, db, j, "sent", 1)
	}
}

func TestChatFailuresAndLimits(t *testing.T) {
	count := 0
	code := 200
	response := `{"ok":true}`
	header := ""
	p := chatFixture(t, func(w http.ResponseWriter, r *http.Request) {
		count++
		w.Header().Set("Retry-After", header)
		w.Header().Set("Location", "https://example.invalid/")
		w.WriteHeader(code)
		fmt.Fprint(w, response)
	})
	cfg, err := p.store.load(t.Context(), "panel-token")
	if err != nil {
		t.Fatal(err)
	}
	send := func(i int, text string) sendResult {
		c := cfg.Channels[i]
		return p.adapters[c.Kind](t.Context(), "panel-token", c, cfg.Destinations[2*i], text)
	}
	for i, n := range []int{4096, 2000} {
		if send(i, strings.Repeat("я", n)).outcome != delivered || send(i, strings.Repeat("я", n+1)).outcome != rejected {
			t.Fatal("length limit", i)
		}
	}
	if count != 2 {
		t.Fatal("oversized message sent")
	}
	code = 429
	response = `{"ok":false,"parameters":{"retry_after":7}}`
	if send(0, "alert") != (sendResult{limited, 7 * time.Second}) {
		t.Fatal("telegram retry")
	}
	response = `{"retry_after":1.25}`
	if send(1, "alert") != (sendResult{limited, 1250 * time.Millisecond}) {
		t.Fatal("discord retry")
	}
	header = "3"
	if send(1, "alert").retryAfter != 3*time.Second {
		t.Fatal("header ignored")
	}
	code = 503
	if send(0, "alert").outcome != temporary {
		t.Fatal("unexpected permanent failure")
	}
	code = 401
	response = "555:private-token " + discordSecret
	for _, dest := range []string{"ops", "forum"} {
		w := testAction(p, "admin", dest)
		if w.Code != 422 || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "discord.com") {
			t.Fatal("unsafe credential error")
		}
	}
	before := count
	code = 307
	if send(1, "alert").outcome != rejected || count != before+1 {
		t.Fatal("followed redirect")
	}
	cfg.Channels[1].Secret = "channel_CCCCCCCCCCCCCCCCCCCCCCCCCC"
	cfg.Channels[0].Secret = ""
	if send(1, "alert").outcome != rejected || send(0, "alert").outcome != rejected || count != before+1 {
		t.Fatal("unsafe credential accepted")
	}
}
