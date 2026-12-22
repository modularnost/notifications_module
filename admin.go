package main

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
)

type block = map[string]any

func link(label, path string) block {
	return block{"type": "link", "text": label, "href": block{"path": path}}
}
func heading(text string) block { return block{"type": "heading", "level": 2, "text": text} }
func note(text string) block    { return block{"type": "text", "text": text} }
func warning(text string) block { return block{"type": "banner", "tone": "warning", "text": text} }
func field(name, label, kind string, value any) block {
	f := block{"name": name, "label": label, "type": kind}
	if value != nil {
		f["value"] = value
	}
	return f
}
func options(values ...string) []block {
	out := []block{}
	for _, v := range values {
		label := v
		if v == "" {
			label = "Default"
		}
		out = append(out, block{"label": label, "value": v})
	}
	return out
}
func selectField(name, label string, value any, opts []block) block {
	kind := "select"
	if _, ok := value.([]string); ok {
		kind = "multiselect"
	}
	f := field(name, label, kind, value)
	f["options"] = opts
	return f
}
func form(action, label string, fields []block) block {
	return block{"type": "form", "action": action, "submit": label, "fields": fields}
}
func button(action, label, confirm, key, id string) block {
	return block{"type": "button", "label": label, "action": action, "confirm": confirm, "values": block{key: id}}
}

var sections = []string{"overview", "notifications", "integrations", "templates", "history"}

func sectionTitle(s string) string {
	switch s {
	case "overview":
		return "Overview"
	case "notifications":
		return "Notifications"
	case "integrations":
		return "Integrations"
	case "templates":
		return "Templates"
	case "history":
		return "History"
	}
	return ""
}
func sectionNav(section string) []any {
	out := []any{}
	for _, s := range sections {
		if s != section {
			out = append(out, link(sectionTitle(s), "/ui/"+s))
		}
	}
	return out
}
func (p *poller) adminPage(ctx context.Context, token, path string, q url.Values, grants []string) ([]any, error) {
	section := path[len("/ui"):]
	if len(section) > 0 && section[0] == '/' {
		section = section[1:]
	}
	if section == "" {
		section = "overview"
	}
	if !slices.Contains(sections, section) {
		return []any{warning("Page not found."), link("Overview", "/ui/overview")}, nil
	}
	b := []any{block{"type": "heading", "level": 1, "text": sectionTitle(section)}}
	b = append(b, block{"type": "row", "children": sectionNav(section)})
	if !slices.Contains(grants, "service:read") {
		b = append(b, warning("Approve service:read in Modules for deployment alerts."))
	}
	if section == "history" {
		page, _ := strconv.Atoi(q.Get("page"))
		if page < 0 || page > 10000 {
			page = 0
		}
		settings, _ := p.store.load(ctx, token)
		labels := historyLabels(settings)
		if q.Get("log") == "attempts" {
			rows, err := p.attemptPage(ctx, page, labels)
			return append(b, rows...), err
		}
		b = append(b, link("Individual attempts", "/ui/history?log=attempts"))
		rows, err := p.historyPage(ctx, page, labels)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			b = append(b, note("No deliveries on this page."))
		}
		b = append(b, rows...)
		if page > 0 {
			b = append(b, link("Newer", "/ui/history?page="+strconv.Itoa(page-1)))
		}
		return b, nil
	}
	s, err := p.store.load(ctx, token)
	if err != nil {
		return append(b, warning("Settings unavailable. Try again before making changes.")), nil
	}
	switch section {
	case "overview":
		if p.db != nil {
			pos, err := position(ctx, p.db)
			if err != nil {
				return nil, err
			}
			if pos.gap {
				b = append(b, warning("Event history gap. Some events expired before processing."))
			}
		}
		b = append(b, block{"type": "facts", "items": []block{{"label": "Event access", "value": "Granted"}, {"label": "Service access", "value": map[bool]string{true: "Granted", false: "Not granted"}[slices.Contains(grants, "service:read")]}, {"label": "Rules", "value": len(s.Rules)}, {"label": "Integrations", "value": len(s.Channels)}}})
		if slices.Contains(grants, "service:read") {
			b = append(b, link("Set up a failed deployment alert", "/ui/notifications?kind=rules&preset=failed"))
		}
		if p.db != nil {
			recent, err := p.historyPage(ctx, 0, historyLabels(s))
			if err != nil {
				return nil, err
			}
			if len(recent) > 0 {
				b = append(b, recent...)
			} else {
				b = append(b, note("No recent deliveries."))
			}
			b = append(b, link("Delivery history", "/ui/history"))
		}
	case "integrations":
		b = append(b, integrationPage(s, q, grants)...)
	case "notifications":
		kind := q.Get("kind")
		if kind != "policies" {
			kind = "rules"
		}
		b = append(b, link("Rules", "/ui/notifications?kind=rules"), link("Policies", "/ui/notifications?kind=policies"))
		b = append(b, s.configurationPage(kind, q)...)
		if kind == "rules" && q.Get("id") == "" {
			if slices.Contains(grants, "service:read") {
				b = append(b, link("Failed deployment preset", "/ui/notifications?kind=rules&preset=failed"))
			}
			if types, err := p.store.eventTypes(ctx, token); err == nil && len(types) > 0 {
				list := []block{}
				for _, t := range types {
					list = append(list, block{"source": t.Source, "event": t.Type, "name": t.Title})
				}
				b = append(b, heading("Available events"), block{"type": "table", "columns": []block{{"key": "source", "title": "Source"}, {"key": "event", "title": "Type"}, {"key": "name", "title": "Title"}}, "rows": list})
			}
		}
	case "templates":
		b = append(b, s.configurationPage("templates", q)...)
	}
	return b, nil
}
func configPath(kind, id string) string {
	path := "/ui/notifications?kind=" + kind
	if kind == "templates" {
		path = "/ui/templates"
	}
	if id != "" {
		if kind == "templates" {
			path += "?id=" + url.QueryEscape(id)
		} else {
			path += "&id=" + url.QueryEscape(id)
		}
	}
	return path
}
func (s Settings) configurationPage(kind string, q url.Values) []any {
	b := []any{heading(map[string]string{"rules": "Rules", "policies": "Policies", "templates": "Templates"}[kind])}
	id := q.Get("id")
	rows := []block{}
	found := id == ""
	add := func(key, detail string) {
		if key == id {
			found = true
		}
		rows = append(rows, block{"id": block{"text": key, "href": block{"path": configPath(kind, key)}}, "detail": detail})
	}
	switch kind {
	case "rules":
		for _, r := range s.Rules {
			state := "Disabled"
			if r.Enabled {
				state = "Enabled"
			}
			add(r.ID, state+" - "+r.Source+" / "+r.Type)
		}
	case "policies":
		for _, p := range s.Policies {
			add(p.ID, fmt.Sprintf("%d retries - %ds cooldown", p.Retries, p.CooldownSeconds))
		}
	case "templates":
		for _, t := range s.Templates {
			add(t.ID, fmt.Sprintf("%d bytes", len(t.Body)))
		}
	}
	if !found {
		return append(b, warning("Item not found."), link("Back", configPath(kind, "")))
	}
	if id != "" {
		b = append(b, link("Back", configPath(kind, "")))
	} else if len(rows) > 0 {
		b = append(b, block{"type": "table", "columns": []block{{"key": "id", "title": "Edit"}, {"key": "detail", "title": "Details"}}, "rows": rows})
	}
	fields, action, extra := s.editor(kind, id, q)
	b = append(b, extra...)
	if len(fields) == 0 {
		return b
	}
	if id == "" {
		fields = append([]block{field("id", "ID", "text", "")}, fields...)
		b = append(b, heading("New "+kind))
	} else {
		action = "/action/edit/" + kind + "/" + id
		b = append(b, heading("Edit "+id))
	}
	b = append(b, form(action, "Save", fields))
	if id != "" {
		if kind == "rules" {
			b = append(b, s.rulePreview(id)...)
		}
		b = append(b, button("/action/delete/"+kind, "Delete", "Delete "+id+"?", "id", id))
	}
	return b
}
