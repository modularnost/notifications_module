package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Share one store per module instance. Each operation uses the current panel token.
type settingsStore struct {
	mu           sync.Mutex
	core, module string
	client       *http.Client
}

func newSettingsStore(core, module string) *settingsStore {
	return &settingsStore{core: strings.TrimRight(core, "/"), module: module, client: &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

var errStorage = errors.New("panel storage unavailable")

func (s *settingsStore) request(ctx context.Context, token, method, path string, body []byte) ([]byte, error) {
	if token == "" {
		return nil, errStorage
	}
	req, err := http.NewRequestWithContext(ctx, method, s.core+"/internal/"+path, bytes.NewReader(body))
	if err != nil {
		return nil, errStorage
	}
	req.Header.Set("X-Panel-Module", s.module)
	req.Header.Set("X-Panel-Token", token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, errStorage
	}
	defer resp.Body.Close()
	if method != "GET" && resp.StatusCode == 204 {
		return nil, nil
	}
	if method != "GET" || resp.StatusCode != 200 {
		return nil, errStorage
	}
	// Panel responses may add whitespace and escape HTML characters.
	data, err := io.ReadAll(io.LimitReader(resp.Body, 6*maxWrite+1))
	if err != nil || len(data) > 6*maxWrite {
		return nil, errStorage
	}
	return data, nil
}

func (s *settingsStore) load(ctx context.Context, token string) (Settings, error) {
	data, err := s.request(ctx, token, "GET", "settings", nil)
	if err != nil {
		return Settings{}, err
	}
	return decodeSettings(data)
}

func (s *settingsStore) credential(ctx context.Context, token string, c Channel) (string, error) {
	if c.Secret == "" {
		return "", nil
	}
	if !validSecret.MatchString(c.Secret) {
		return "", errInvalid
	}
	data, err := s.request(ctx, token, "GET", "secrets/"+c.Secret, nil)
	var secret struct {
		Value *string `json:"value,omitempty"`
	}
	if err != nil || json.Unmarshal(data, &secret) != nil || secret.Value == nil {
		return "", errStorage
	}
	return *secret.Value, nil
}

func (c Channel) maskedPassword() string {
	if c.Secret != "" {
		return "********"
	}
	return ""
}

// save replaces the document. Only explicit password changes keyed by channel ID
// can change secret bindings. An empty value clears the credential.
func (s *settingsStore) save(ctx context.Context, token string, next Settings, passwords map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := s.load(ctx, token)
	if err != nil {
		return err
	}
	previous := map[string]Channel{}
	for _, c := range old.Channels {
		previous[c.ID] = c
	}
	next.Channels = slices.Clone(next.Channels)
	writes := map[string][]byte{}
	retained := map[string]bool{}
	changes := 0
	for i, c := range next.Channels {
		prior := previous[c.ID]
		c.Secret = ""
		if password, ok := passwords[c.ID]; ok {
			changes++
			if password != "" {
				data, err := json.Marshal(map[string]string{"value": password})
				if err != nil || len(data) > maxWrite {
					return errSize
				}
				c.Secret = "channel_" + rand.Text()
				writes[c.Secret] = data
			}
		} else if prior.Kind == c.Kind {
			c.Secret = prior.Secret
			retained[c.Secret] = true
		}
		next.Channels[i] = c
	}
	if changes != len(passwords) {
		return errInvalid
	}
	if err := next.validate(); err != nil {
		return err
	}
	doc, err := json.Marshal(next)
	if err != nil {
		return errInvalid
	}
	if len(doc) > maxWrite {
		return errSize
	}
	// Stage fresh keys so a failed update leaves the live credentials intact.
	for key, value := range writes {
		if _, err := s.request(ctx, token, "PUT", "secrets/"+key, value); err != nil {
			return err
		}
	}
	// A timeout may mean the panel committed. Never delete staged keys on ambiguity.
	if _, err := s.request(ctx, token, "PUT", "settings", doc); err != nil {
		return err
	}
	for _, c := range old.Channels {
		if c.Secret != "" && !retained[c.Secret] {
			_, _ = s.request(ctx, token, "DELETE", "secrets/"+c.Secret, nil)
		}
	}
	return nil
}
