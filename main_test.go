package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func signed(token, role string, offset int64) *http.Request {
	r := httptest.NewRequest("GET", "/ui/overview", nil)
	ts := time.Now().Unix() + offset
	mac := hmac.New(sha256.New, []byte(token))
	fmt.Fprintf(mac, "v1\nalice\n%s\n%d\nnotifications", role, ts)
	for key, value := range map[string]string{
		"Module": "notifications", "User": "alice", "Token": token, "Role": role,
		"Time": fmt.Sprint(ts), "User-Sig": fmt.Sprintf("%x", mac.Sum(nil)),
	} {
		r.Header.Set("X-Panel-"+key, value)
	}
	return r
}

func TestManifest(t *testing.T) {
	w := httptest.NewRecorder()
	(&poller{store: newSettingsStore("", "notifications")}).handler().ServeHTTP(w, httptest.NewRequest("GET", "/manifest", nil))
	var m struct {
		Name, Version string
		Contract      int
		Permissions   struct{ Required, Optional []string }
		Contributions []struct{ Slot, Path, Role string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || m.Contract != 4 || m.Name != "notifications" || m.Version == "" ||
		!slices.Equal(m.Permissions.Required, []string{"event:read"}) ||
		!slices.Equal(m.Permissions.Optional, []string{"service:read"}) || len(m.Contributions) != 1 {
		t.Fatal(w.Body.String())
	}
	if nav := m.Contributions[0]; nav.Slot != "nav" || nav.Path != "/ui" || nav.Role != "admin" {
		t.Fatal(nav)
	}
}

func TestAdminAccess(t *testing.T) {
	var calls atomic.Int32
	var renewed atomic.Bool
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/internal/settings" {
			fmt.Fprint(w, "{}")
			return
		}
		if r.Method != "GET" || r.URL.Path != "/internal/self" || r.Header.Get("X-Panel-Module") != "notifications" {
			t.Error("wrong self request")
		}
		token := r.Header.Get("X-Panel-Token")
		if token == "old-secret" && renewed.Load() {
			w.WriteHeader(401)
			return
		}
		grants, ok := map[string]string{"pending-secret": "[]", "old-secret": "[\"event:read\"]", "new-secret": "[\"event:read\",\"service:read\"]"}[token]
		if !ok {
			w.WriteHeader(403)
			return
		}
		fmt.Fprintf(w, "{\"id\":\"notifications\",\"contract\":4,\"permissions\":{\"granted\":%s}}", grants)
	}))
	defer core.Close()
	h := (&poller{store: newSettingsStore(core.URL, "notifications")}).handler()
	check := func(r *http.Request, status int, want string) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != status || !strings.Contains(body, want) || strings.Contains(body, "-secret") {
			t.Fatalf("got %d %s", w.Code, body)
		}
		if status == 200 && (!json.Valid(w.Body.Bytes()) || !strings.Contains(body, "\"ui\":2")) {
			t.Fatal(body)
		}
	}
	bad := signed("old-secret", "admin", 0)
	bad.Header.Set("X-Panel-User", "bob")
	wrong := signed("old-secret", "admin", 0)
	wrong.Header.Set("X-Panel-Module", "other")
	for _, r := range []*http.Request{httptest.NewRequest("GET", "/ui/overview", nil), bad, wrong, signed("old-secret", "viewer", 0), signed("old-secret", "admin", -120), signed("old-secret", "admin", 120)} {
		check(r, 403, "")
	}
	check(httptest.NewRequest("POST", "/ui/overview", nil), 405, "")
	if calls.Load() != 0 {
		t.Fatal("invalid signatures reached core")
	}
	check(signed("unknown-secret", "admin", 0), 403, "")
	check(signed("pending-secret", "admin", 0), 200, "Approve event:read")
	check(signed("old-secret", "admin", 0), 200, "Not granted")
	renewed.Store(true)
	check(signed("old-secret", "admin", 0), 403, "")
	check(signed("new-secret", "admin", 0), 200, "\"Service access\",\"value\":\"Granted\"")
}
