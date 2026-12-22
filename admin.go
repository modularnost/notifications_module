package main

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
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

var sections = []string{"overview", "channels", "destinations", "rules", "templates", "policies", "history"}

func title(s string) string { return strings.ToUpper(s[:1]) + s[1:] }
func nav(view string) block {
	opts := options(sections...)
	for i, v := range sections {
		opts[i]["label"] = title(v)
	}
	return block{"type": "choice", "param": "view", "value": view, "options": opts}
}

func (s Settings) entries(view string) []block {
	var rows []block
	add := func(id, detail string) {
		rows = append(rows, block{"id": block{"text": id, "href": block{"path": "/?view=" + view + "&" + view + "=" + id}}, "detail": detail})
	}
	switch view {
	case "channels":
		for _, v := range s.Channels {
			add(v.ID, v.Kind+" · "+v.Name)
		}
	case "destinations":
		for _, v := range s.Destinations {
			add(v.ID, v.Channel+" · "+v.Target)
		}
	case "rules":
		for _, v := range s.Rules {
			state := "Disabled"
			if v.Enabled {
				state = "Enabled"
			}
			add(v.ID, state+" · "+v.Source+" / "+v.Type+" → "+strings.Join(v.Destinations, ", "))
		}
	case "templates":
		for _, v := range s.Templates {
			add(v.ID, fmt.Sprintf("%d bytes", len(v.Body)))
		}
	case "policies":
		for _, v := range s.Policies {
			add(v.ID, fmt.Sprintf("%d retries · %ds cooldown", v.Retries, v.CooldownSeconds))
		}
	}
	return rows
}

func (p *poller) adminPage(ctx context.Context, token string, q url.Values, grants []string) ([]any, error) {
	view := q.Get("view")
	if !slices.Contains(sections, view) {
		view = "overview"
	}
	b := []any{nav(view)}
	if view == "history" {
		if !slices.Contains(grants, "event:read") {
			return b, nil
		}
		page, _ := strconv.Atoi(q.Get("page"))
		if page < 0 || page > 10000 {
			page = 0
		}
		if q.Get("log") == "attempts" {
			rows, err := p.attemptPage(ctx, page)
			return append(b, rows...), err
		}
		b = append(b, link("Individual attempts", "/?view=history&log=attempts"))
		rows, err := p.historyPage(ctx, page)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			b = append(b, note("No deliveries on this page."))
		}
		b = append(b, rows...)
		if page > 0 {
			b = append(b, link("Newer", "/?view=history&page="+strconv.Itoa(page-1)))
		}
		return b, nil
	}
	s, err := p.store.load(ctx, token)
	if err != nil {
		return append(b, warning("Settings unavailable. Try again before making changes.")), nil
	}
	if view == "overview" {
		b = append(b, heading("Configuration"))
		for _, section := range sections[1:6] {
			b = append(b, link(fmt.Sprintf("%s (%d)", title(section), len(s.entries(section))), "/?view="+section))
		}
		b = append(b, link("Set up a failed deployment alert", "/?view=rules&preset=failed"))
		if slices.Contains(grants, "event:read") {
			recent, err := p.historyPage(ctx, 0)
			if err != nil {
				return nil, err
			}
			b = append(b, recent...)
		}
		return b, nil
	}
	id := q.Get(view)
	b = append(b, heading(title(view)))
	rows := s.entries(view)
	if id != "" && !slices.ContainsFunc(rows, func(row block) bool { return row["id"].(block)["text"] == id }) {
		id = ""
	}
	if id != "" {
		b = append(b, link("Back to "+view, "/?view="+view))
	} else if len(rows) > 0 {
		b = append(b, block{"type": "table", "columns": []block{{"key": "id", "title": "Edit"}, {"key": "detail", "title": "Details"}}, "rows": rows})
	}
	if view == "rules" && id == "" {
		if q.Get("preset") == "failed" {
			b = append(b, link("Custom rule", "/?view=rules"))
		} else {
			b = append(b, link("Use failed deployment preset", "/?view=rules&preset=failed"))
		}
	}
	fields, kind, extra := s.editor(view, id, q)
	b = append(b, extra...)
	if len(fields) == 0 {
		return b, nil
	}
	action := "/action/save/" + kind
	if id == "" {
		b = append(b, heading("New "+kind))
		fields = append([]block{field("id", "ID · letters, numbers, dots, underscores or hyphens", "text", "")}, fields...)
	} else {
		action += "/" + id
		b = append(b, heading("Edit "+id))
	}
	b = append(b, form(action, "Save", fields))
	if id != "" {
		if view == "destinations" {
			b = append(b, button("/action/test", "Send test", "Send a real test notification?", "destination", id))
		}
		if view == "rules" {
			b = append(b, s.rulePreview(id)...)
		}
		b = append(b, button("/action/delete/"+view, "Delete", "Delete "+id+"?", "id", id))
	}
	if view == "rules" && id == "" && q.Get("preset") != "failed" {
		if types, err := p.store.eventTypes(ctx, token); err == nil && len(types) > 0 {
			list := []block{}
			for _, t := range types {
				list = append(list, block{"source": t.Source, "event": t.Type, "name": t.Title})
			}
			b = append(b, heading("Available events"), block{"type": "table", "columns": []block{{"key": "source", "title": "Source"}, {"key": "event", "title": "Type"}, {"key": "name", "title": "Title"}}, "rows": list})
		}
	}
	return b, nil
}
