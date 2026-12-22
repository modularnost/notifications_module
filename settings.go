package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
)

const settingsVersion = 1
const maxWrite = 64 << 10

type Settings struct {
	Version      int           `json:"version,omitempty"`
	Channels     []Channel     `json:"channels,omitempty"`
	Destinations []Destination `json:"destinations,omitempty"`
	Rules        []Rule        `json:"rules,omitempty"`
	Templates    []Template    `json:"templates,omitempty"`
	Policies     []Policy      `json:"policies,omitempty"`
}

// Secret is a panel key. Passwords and webhook URLs never belong in Settings.
type Channel struct {
	ID      string `json:"id,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Name    string `json:"name,omitempty"`
	Secret  string `json:"secret,omitempty"`
	Method  string `json:"method,omitempty"`
	From    string `json:"from,omitempty"`
	Subject string `json:"subject,omitempty"`
}
type Destination struct {
	ID      string `json:"id,omitempty"`
	Name    string `json:"name,omitempty"`
	Channel string `json:"channel,omitempty"`
	Target  string `json:"target,omitempty"`
	Topic   int64  `json:"topic,omitempty"`
}
type Rule struct {
	ID            string      `json:"id,omitempty"`
	Enabled       bool        `json:"enabled,omitempty"`
	Source        string      `json:"source,omitempty"`
	Type          string      `json:"type,omitempty"`
	SchemaVersion int         `json:"schemaVersion,omitempty"`
	Match         string      `json:"match,omitempty"`
	Conditions    []Condition `json:"conditions,omitempty"`
	Priority      int         `json:"priority,omitempty"`
	Destinations  []string    `json:"destinations,omitempty"`
	Template      string      `json:"template,omitempty"`
	Policy        string      `json:"policy,omitempty"`
}
type Condition struct {
	Path  string `json:"path,omitempty"`
	Op    string `json:"op,omitempty"`
	Value any    `json:"value,omitempty"`
}
type Template struct {
	ID   string `json:"id,omitempty"`
	Body string `json:"body,omitempty"`
}
type Policy struct {
	ID              string `json:"id,omitempty"`
	Retries         int    `json:"retries,omitempty"`
	CooldownSeconds int    `json:"cooldownSeconds,omitempty"`
	Fallback        string `json:"fallback,omitempty"`
}

var validID = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$")
var validSecret = regexp.MustCompile("^channel_[A-Z2-7]{26}$")
var errInvalid = errors.New("invalid notification settings")
var errSize = errors.New("panel write exceeds 64 KiB")

func decodeSettings(data []byte) (Settings, error) {
	var s Settings
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) || dec.Decode(&s) != nil || dec.Decode(new(any)) != io.EOF {
		return Settings{}, errInvalid
	}
	// The panel starts with {}. Upgrade unversioned documents on the next save.
	if s.Version == 0 {
		s.Version = settingsVersion
	}
	if err := s.validate(); err != nil {
		return Settings{}, err
	}
	return s, nil
}

func indexIDs[T any](items []T, id func(T) string) map[string]bool {
	ids := make(map[string]bool, len(items))
	for _, item := range items {
		k := id(item)
		if !validID.MatchString(k) || ids[k] {
			return nil
		}
		ids[k] = true
	}
	return ids
}

func (s Settings) validate() error {
	channels := indexIDs(s.Channels, func(c Channel) string { return c.ID })
	destinations := indexIDs(s.Destinations, func(d Destination) string { return d.ID })
	templates := indexIDs(s.Templates, func(t Template) string { return t.ID })
	policies := indexIDs(s.Policies, func(p Policy) string { return p.ID })
	rules := indexIDs(s.Rules, func(r Rule) string { return r.ID })
	if s.Version != settingsVersion || channels == nil || destinations == nil || templates == nil || policies == nil || rules == nil {
		return errInvalid
	}
	seen := map[string]bool{}
	kinds := make(map[string]string, len(s.Channels))
	for _, c := range s.Channels {
		kinds[c.ID] = c.Kind
		if c.Kind == "webhook" && !hookMethod(c.Method) {
			return errInvalid
		}
		if c.Kind == "smtp" && (c.From != "" && !mailbox(c.From) || strings.ContainsAny(c.Subject, "\r\n\x00") || len(c.Subject) > 250) {
			return errInvalid
		}
		if c.Kind == "" {
			return errInvalid
		}
		if c.Secret != "" {
			if !validSecret.MatchString(c.Secret) || seen[c.Secret] {
				return errInvalid
			}
			seen[c.Secret] = true
		}
	}
	for _, d := range s.Destinations {
		if !channels[d.Channel] {
			return errInvalid
		}
		switch kinds[d.Channel] {
		case "smtp":
			if d.Target != "" && !mailbox(d.Target) {
				return errInvalid
			}
		case "webhook":
			if d.Target != "" {
				return errInvalid
			}
		case "telegram":
			if d.Topic < 0 || d.Target != "" && !chatID.MatchString(d.Target) {
				return errInvalid
			}
		case "discord":
			if d.Topic != 0 || d.Target != "" && !threadID.MatchString(d.Target) {
				return errInvalid
			}
		}
	}
	for _, p := range s.Policies {
		if p.Retries < 0 || p.CooldownSeconds < 0 || p.Fallback != "" && !destinations[p.Fallback] {
			return errInvalid
		}
	}
	for _, r := range s.Rules {
		if r.Enabled && (r.Source == "" || r.Type == "" || r.SchemaVersion < 1 || r.SchemaVersion > 2147483647) {
			return errInvalid
		}
		if r.Match != "" && r.Match != "all" && r.Match != "any" {
			return errInvalid
		}
		for _, condition := range r.Conditions {
			if !condition.valid() {
				return errInvalid
			}
		}
		if len(r.Destinations) == 0 || r.Template != "" && !templates[r.Template] || r.Policy != "" && !policies[r.Policy] {
			return errInvalid
		}
		seen := map[string]bool{}
		for _, id := range r.Destinations {
			if !destinations[id] || seen[id] {
				return errInvalid
			}
			seen[id] = true
		}
	}
	return nil
}
