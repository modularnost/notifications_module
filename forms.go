package main

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

func (s Settings) editor(view, id string, q url.Values) ([]block, string, []any) {
	var fields []block
	var extra []any
	add := func(name, label, kind string, v any) { fields = append(fields, field(name, label, kind, v)) }
	choose := func(name, label string, v any, choices ...string) {
		fields = append(fields, selectField(name, label, v, options(choices...)))
	}
	kind := view
	switch view {
	case "channels":
		c := byID(s.Channels, id, func(v Channel) string { return v.ID })
		kind = c.Kind
		if id == "" {
			kinds := []string{"telegram", "discord", "smtp", "webhook"}
			kind = q.Get("kind")
			if !slices.Contains(kinds, kind) {
				kind = "telegram"
			}
			extra = append(extra, block{"type": "choice", "param": "kind", "value": kind, "options": options(kinds...)})
		} else {
			extra = append(extra, note("Leave connection fields blank to keep saved credentials. Replace all connection fields together."))
		}
		add("name", "Display name", "text", c.Name)
		switch kind {
		case "telegram":
			add("password", "Bot token", "password", nil)
		case "discord":
			add("password", "Discord webhook URL", "password", nil)
		case "smtp":
			add("from", "Sender email", "text", c.From)
			add("subject", "Subject", "text", c.Subject)
			add("host", "SMTP host", "text", "")
			add("port", "Port", "number", 587)
			add("starttls", "Require STARTTLS (off for implicit TLS)", "switch", true)
			add("username", "SMTP username", "text", "")
			add("password", "SMTP password", "password", nil)
		case "webhook":
			method := c.Method
			if method == "" {
				method = "POST"
			}
			choose("method", "Method", method, "POST", "PUT", "PATCH", "DELETE")
			add("password", "HTTPS URL", "password", nil)
			add("authorization", "Authorization header, including scheme", "password", nil)
			for i := 1; i <= 3; i++ {
				add(fmt.Sprint("key", i), fmt.Sprint("Header ", i), "text", "")
				add(fmt.Sprint("value", i), fmt.Sprint("Secret value ", i), "password", nil)
			}
		default:
			return nil, "", []any{warning("Unsupported channel type.")}
		}
	case "destinations":
		if len(s.Channels) == 0 {
			return nil, "", []any{link("Create a channel first", "/?view=channels")}
		}
		d := byID(s.Destinations, id, func(v Destination) string { return v.ID })
		var ids []string
		for _, c := range s.Channels {
			ids = append(ids, c.ID)
		}
		if d.Channel == "" {
			d.Channel = ids[0]
		}
		choose("channel", "Channel", d.Channel, ids...)
		add("target", "Telegram chat, Discord thread or email address. Leave blank for webhooks.", "text", d.Target)
		add("topic", "Telegram topic (0 for none)", "number", d.Topic)
	case "templates":
		v := byID(s.Templates, id, func(v Template) string { return v.ID })
		if id == "" {
			v.Body = "Deployment {{data.status}} · {{data.stack}} / {{data.service}}"
		}
		add("body", "Text or webhook JSON · use {{source}}, {{type}} or {{data.field}}", "textarea", v.Body)
	case "policies":
		v := byID(s.Policies, id, func(v Policy) string { return v.ID })
		add("retries", "Retries after initial attempt", "number", v.Retries)
		add("cooldownSeconds", "Cooldown per recipient (seconds)", "number", v.CooldownSeconds)
	case "rules":
		if len(s.Destinations) == 0 {
			return nil, "", []any{link("Create a destination first", "/?view=destinations")}
		}
		r := byID(s.Rules, id, func(v Rule) string { return v.ID })
		if id == "" {
			r.Enabled = true
			r.SchemaVersion = 1
			r.Destinations = []string{}
		}
		add("enabled", "Enabled", "switch", r.Enabled)
		if id == "" && q.Get("preset") == "failed" {
			kind = "deployment"
			extra = append(extra, note("Matches core / deploy.finished v1 when status is failed. Save, then open the rule to preview a sample."))
			add("stack", "Stack", "text", "production")
		} else {
			add("source", "Source", "text", r.Source)
			add("event", "Event type", "text", r.Type)
			add("version", "Schema version", "number", r.SchemaVersion)
			if r.Match == "" {
				r.Match = "all"
			}
			choose("match", "Match conditions", r.Match, "all", "any")
			add("filters", "One per line · data.status eq failed · eq, ne, gt, gte, lt, lte, matches, exists, missing", "textarea", formatConditions(r.Conditions))
		}
		add("priority", "Priority (highest first)", "number", r.Priority)
		var dest []string
		templates, policies := []string{""}, []string{""}
		for _, v := range s.Destinations {
			dest = append(dest, v.ID)
		}
		for _, v := range s.Templates {
			templates = append(templates, v.ID)
		}
		for _, v := range s.Policies {
			policies = append(policies, v.ID)
		}
		choose("destinations", "Recipients", r.Destinations, dest...)
		choose("template", "Template", r.Template, templates...)
		choose("policy", "Policy", r.Policy, policies...)
	}
	return fields, kind, extra
}

func (s Settings) rulePreview(id string) []any {
	r := byID(s.Rules, id, func(v Rule) string { return v.ID })
	e := Event{ID: 1, Source: r.Source, Type: r.Type, SchemaVersion: r.SchemaVersion, Time: "2026-01-01T00:00:00Z", Data: map[string]any{"stack": "production", "service": "api", "status": "failed", "deploy_id": 1}}
	for _, c := range r.Conditions {
		if c.Op == "eq" && strings.Count(c.Path, ".") == 1 {
			e.Data[strings.TrimPrefix(c.Path, "data.")] = c.Value
		}
	}
	blocks := []any{heading("Sample preview · no delivery")}
	seen := map[string]bool{}
	for _, id := range r.Destinations {
		d := byID(s.Destinations, id, func(v Destination) string { return v.ID })
		c := byID(s.Channels, d.Channel, func(v Channel) string { return v.ID })
		if seen[c.Kind] {
			continue
		}
		seen[c.Kind] = true
		body, err := s.render(r, e, c.Kind)
		if err != nil {
			blocks = append(blocks, warning(c.Kind+": template invalid, too long or missing sample fields."))
			continue
		}
		blocks = append(blocks, block{"type": "code", "title": c.Kind, "text": body})
	}
	return blocks
}
