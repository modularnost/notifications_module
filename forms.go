package main

import (
	"net/url"
	"strings"
)

func (s Settings) recipientLabel(d Destination) string {
	c := byID(s.Channels, d.Channel, func(c Channel) string { return c.ID })
	connection := c.Name
	if connection == "" {
		connection = integrationName(c.Kind)
	}
	name := d.Name
	if name == "" {
		name = d.Target
	}
	if name == "" {
		name = "Default recipient"
	}
	return name + " / " + connection
}

func (s Settings) editor(view, id string, q url.Values) ([]block, string, []any) {
	var fields []block
	var extra []any
	add := func(name, label, kind string, v any) { fields = append(fields, field(name, label, kind, v)) }
	choose := func(name, label string, v any, choices ...string) {
		fields = append(fields, selectField(name, label, v, options(choices...)))
	}
	action := "/action/create/" + view
	switch view {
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
		opts := []block{{"label": "None", "value": ""}}
		for _, d := range s.Destinations {
			opts = append(opts, block{"label": s.recipientLabel(d), "value": d.ID})
		}
		fields = append(fields, selectField("fallback", "Fallback recipient", v.Fallback, opts))
	case "rules":
		if len(s.Destinations) == 0 {
			return nil, "", []any{link("Create an integration and recipient first", "/ui/integrations")}
		}
		r := byID(s.Rules, id, func(v Rule) string { return v.ID })
		if id == "" {
			r.Enabled = true
			r.SchemaVersion = 1
			r.Destinations = []string{}
		}
		add("enabled", "Enabled", "switch", r.Enabled)
		if id == "" && q.Get("preset") == "failed" {
			action = "/action/create/deployment"
			extra = append(extra, note("Matches core / deploy.finished v1 when status is failed."))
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
		opts := []block{}
		for _, d := range s.Destinations {
			opts = append(opts, block{"label": s.recipientLabel(d), "value": d.ID})
		}
		fields = append(fields, selectField("destinations", "Recipients", r.Destinations, opts))
		templates := []block{{"label": "Default", "value": ""}}
		policies := []block{{"label": "Default", "value": ""}}
		for _, v := range s.Templates {
			templates = append(templates, block{"label": v.ID, "value": v.ID})
		}
		for _, v := range s.Policies {
			policies = append(policies, block{"label": v.ID, "value": v.ID})
		}
		fields = append(fields, selectField("template", "Template", r.Template, templates), selectField("policy", "Policy", r.Policy, policies))
	}
	return fields, action, extra
}

func (s Settings) rulePreview(id string) []any {
	r := byID(s.Rules, id, func(v Rule) string { return v.ID })
	e := Event{ID: 1, Source: r.Source, Type: r.Type, SchemaVersion: r.SchemaVersion, Time: "2026-01-01T00:00:00Z", Data: map[string]any{"stack": "production", "service": "api", "status": "failed", "deploy_id": 1}}
	for _, c := range r.Conditions {
		if c.Op == "eq" && strings.Count(c.Path, ".") == 1 {
			e.Data[strings.TrimPrefix(c.Path, "data.")] = c.Value
		}
	}
	b := []any{heading("Sample preview · no delivery")}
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
			b = append(b, warning("Template invalid, too long or missing sample fields."))
			continue
		}
		b = append(b, block{"type": "code", "title": c.Kind, "text": body})
	}
	return b
}
