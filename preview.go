package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"regexp"
	"strings"
	"unicode/utf8"
)

var errPreview = errors.New("invalid or oversized notification preview")
var discordMarkup = regexp.MustCompile(`([\\*_~|\x60#<>\[\]()])`)

func escapeField(kind, value string) string {
	switch kind {
	case "telegram":
		return html.EscapeString(value)
	case "discord":
		return discordMarkup.ReplaceAllString(value, `\$1`)
	case "webhook":
		encoded, _ := json.Marshal(value)
		return string(encoded[1 : len(encoded)-1])
	}
	return value
}

// Preview and delivery share this pure renderer. Only the event is in scope.
func (t Template) preview(e Event, kind string) (string, error) {
	body := t.Body
	limit := 16 << 10
	switch kind {
	case "telegram":
		limit = 4096
	case "discord":
		limit = 2000
	case "smtp":
	case "webhook":
		if !json.Valid([]byte(body)) {
			return "", errPreview
		}
	default:
		return "", errPreview
	}
	var out strings.Builder
	for {
		literal, rest, found := strings.Cut(body, "{{")
		if strings.Contains(literal, "}}") && kind != "webhook" {
			return "", errPreview
		}
		out.WriteString(literal)
		if !found {
			break
		}
		path, tail, closed := strings.Cut(rest, "}}")
		if !closed {
			return "", errPreview
		}
		field, ok := e.field(strings.TrimSpace(path))
		if !ok {
			return "", errPreview
		}
		switch field.(type) {
		case map[string]any, []any, nil:
			return "", errPreview
		}
		out.WriteString(escapeField(kind, fmt.Sprint(field)))
		if out.Len() > 4*limit {
			return "", errPreview
		}
		body = tail
	}
	result := out.String()
	if kind == "discord" {
		result = strings.ReplaceAll(result, "@", "@\u200b")
	}
	size := len(result)
	if kind == "telegram" || kind == "discord" {
		size = utf8.RuneCountInString(result)
	}
	if size > limit || !utf8.ValidString(result) || kind == "webhook" && !json.Valid([]byte(result)) {
		return "", errPreview
	}
	return result, nil
}
