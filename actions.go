package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
)

type adminInput struct {
	ID, Name, Password, Host, Username, From, Subject, Authorization, Method      string
	Key1, Key2, Key3, Value1, Value2, Value3                                      string
	Port                                                                          uint16
	StartTLS, Enabled                                                             bool
	Channel, Target, Body, Source, Event, Match, Filters, Stack, Template, Policy string
	Topic                                                                         int64
	Priority, Version, Retries, CooldownSeconds                                   int
	Destinations                                                                  []string
}

func formatConditions(conditions []Condition) string {
	var lines []string
	for _, c := range conditions {
		line := c.Path + " " + c.Op
		if c.Op != "exists" && c.Op != "missing" {
			raw, _ := json.Marshal(c.Value)
			line += " " + string(raw)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
func parseConditions(text string) ([]Condition, error) {
	var out []Condition
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, " ", 3)
		if len(parts) < 2 {
			return nil, errInvalid
		}
		c := Condition{Path: parts[0], Op: parts[1]}
		if c.Op == "exists" || c.Op == "missing" {
			if len(parts) != 2 {
				return nil, errInvalid
			}
		} else {
			if len(parts) != 3 {
				return nil, errInvalid
			}
			value := strings.TrimSpace(parts[2])
			if json.Valid([]byte(value)) {
				dec := json.NewDecoder(strings.NewReader(value))
				dec.UseNumber()
				if dec.Decode(&c.Value) != nil {
					return nil, errInvalid
				}
			} else {
				c.Value = value
			}
		}
		if !c.valid() {
			return nil, errInvalid
		}
		out = append(out, c)
	}
	return out, nil
}

func (in adminInput) connection(kind string) (string, error) {
	if in.Password == "" {
		if in.Host+in.Username+in.Authorization+in.Key1+in.Key2+in.Key3+in.Value1+in.Value2+in.Value3 != "" {
			return "", errInvalid
		}
		return "", nil
	}
	switch kind {
	case "telegram":
		if !botToken.MatchString(in.Password) {
			return "", errInvalid
		}
	case "discord":
		if !webhookURL.MatchString(in.Password) {
			return "", errInvalid
		}
	case "smtp":
		if in.Port == 0 || in.Host == "" || in.Username == "" || strings.ContainsAny(in.Host+in.Username+in.Password, "\r\n\x00") {
			return "", errInvalid
		}
		data, err := json.Marshal(smtpSecret{Host: in.Host, Port: in.Port, StartTLS: in.StartTLS, Username: in.Username, Password: in.Password})
		return string(data), err
	case "webhook":
		h := map[string]string{}
		if in.Authorization != "" {
			h["Authorization"] = in.Authorization
		}
		for _, pair := range [][2]string{{in.Key1, in.Value1}, {in.Key2, in.Value2}, {in.Key3, in.Value3}} {
			if pair[0] == "" && pair[1] == "" {
				continue
			}
			if pair[0] == "" || pair[1] == "" || h[pair[0]] != "" {
				return "", errInvalid
			}
			h[pair[0]] = pair[1]
		}
		secret := webhookSecret{URL: in.Password, Headers: h}
		if _, err := secret.request(context.Background(), in.Method, "{}"); err != nil {
			return "", errInvalid
		}
		data, err := json.Marshal(secret)
		return string(data), err
	}
	return in.Password, nil
}

func removeID[T any](items *[]T, id string, key func(T) string) bool {
	for i, v := range *items {
		if key(v) == id {
			*items = slices.Delete(*items, i, i+1)
			return true
		}
	}
	return false
}
func (s *Settings) remove(section, id string) bool {
	switch section {
	case "channels":
		return removeID(&s.Channels, id, func(v Channel) string { return v.ID })
	case "destinations":
		return removeID(&s.Destinations, id, func(v Destination) string { return v.ID })
	case "rules":
		return removeID(&s.Rules, id, func(v Rule) string { return v.ID })
	case "templates":
		return removeID(&s.Templates, id, func(v Template) string { return v.ID })
	case "policies":
		return removeID(&s.Policies, id, func(v Policy) string { return v.ID })
	}
	return false
}
func put[T any](items *[]T, edit bool, value T, match func(T) bool) error {
	i := slices.IndexFunc(*items, match)
	if edit != (i >= 0) {
		return errInvalid
	}
	if edit {
		(*items)[i] = value
	} else {
		*items = append(*items, value)
	}
	return nil
}

func (s *Settings) apply(kind string, edit bool, in adminInput, secrets map[string]string) error {
	id := in.ID
	if !validID.MatchString(id) {
		return errInvalid
	}
	switch kind {
	case "telegram", "discord", "smtp", "webhook":
		prior := byID(s.Channels, id, func(c Channel) string { return c.ID })
		if edit && prior.Kind != kind || kind == "smtp" && !mailbox(in.From) {
			return errInvalid
		}
		value, err := in.connection(kind)
		if err != nil || value == "" && prior.Secret == "" {
			return errInvalid
		}
		if value != "" {
			secrets[id] = value
		}
		c := Channel{ID: id, Kind: kind, Name: in.Name, Method: in.Method, From: in.From, Subject: in.Subject}
		return put(&s.Channels, edit, c, func(c Channel) bool { return c.ID == id })
	case "destinations":
		c := byID(s.Channels, in.Channel, func(c Channel) string { return c.ID })
		if (c.Kind == "telegram" || c.Kind == "smtp") && in.Target == "" || c.Kind != "telegram" && in.Topic != 0 {
			return errInvalid
		}
		d := Destination{ID: id, Channel: in.Channel, Target: in.Target, Topic: in.Topic}
		return put(&s.Destinations, edit, d, func(d Destination) bool { return d.ID == id })
	case "templates":
		if strings.TrimSpace(in.Body) == "" {
			return errInvalid
		}
		return put(&s.Templates, edit, Template{ID: id, Body: in.Body}, func(v Template) bool { return v.ID == id })
	case "policies":
		v := byID(s.Policies, id, func(v Policy) string { return v.ID })
		v.ID = id
		v.Retries = in.Retries
		v.CooldownSeconds = in.CooldownSeconds
		if in.CooldownSeconds > 9223372036 {
			return errInvalid
		}
		return put(&s.Policies, edit, v, func(v Policy) bool { return v.ID == id })
	case "deployment", "rules":
		r := Rule{ID: id, Enabled: in.Enabled, Destinations: in.Destinations, Template: in.Template, Policy: in.Policy, Priority: in.Priority, Source: in.Source, Type: in.Event, SchemaVersion: in.Version, Match: in.Match}
		if kind == "deployment" {
			if edit || strings.TrimSpace(in.Stack) == "" {
				return errInvalid
			}
			r.Source = "core"
			r.Type = "deploy.finished"
			r.SchemaVersion = 1
			r.Match = "all"
			r.Conditions = []Condition{{"data.stack", "eq", in.Stack}, {"data.status", "eq", "failed"}}
		} else {
			conditions, err := parseConditions(in.Filters)
			if err != nil {
				return err
			}
			r.Conditions = conditions
		}
		return put(&s.Rules, edit, r, func(v Rule) bool { return v.ID == id })
	}
	return errInvalid
}

func (p *poller) change(w http.ResponseWriter, r *http.Request) {
	token, ok := signedAdmin(r, p.store.module)
	if !ok {
		http.Error(w, "Forbidden", 403)
		return
	}
	if _, err := p.store.self(r.Context(), token); err != nil {
		http.Error(w, "Forbidden", 403)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	invalid := func(msg string) {
		w.WriteHeader(422)
		json.NewEncoder(w).Encode(block{"error": block{"message": msg, "fields": block{}}})
	}
	var in adminInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*maxWrite))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF {
		invalid("Check the fields and enter whole numbers.")
		return
	}
	p.edit.Lock()
	defer p.edit.Unlock()
	s, err := p.store.load(r.Context(), token)
	if err != nil {
		http.Error(w, "Settings unavailable", 503)
		return
	}
	kind := r.PathValue("kind")
	secrets := map[string]string{}
	if strings.HasPrefix(r.URL.Path, "/action/delete/") {
		if !s.remove(kind, in.ID) {
			invalid("Item not found.")
			return
		}
	} else {
		id := r.PathValue("id")
		if id != "" {
			in.ID = id
		}
		err = s.apply(kind, id != "", in, secrets)
		if err != nil {
			invalid(fmt.Sprintf("Check %s fields, credentials and unique ID.", kind))
			return
		}
	}
	if err = p.store.save(r.Context(), token, s, secrets); err != nil {
		if err == errInvalid {
			invalid("Check field values and references. Remove dependencies before deleting.")
		} else if err == errSize {
			invalid("Settings or credential exceeds 64 KiB.")
		} else {
			http.Error(w, "Could not save settings", 503)
		}
		return
	}
	io.WriteString(w, `{"message":"Saved","navigate":{"path":"/"}}`)
}
