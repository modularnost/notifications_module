package main

import (
	"cmp"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type EventType struct {
	Source string `json:"source"`
	Type   string `json:"type"`
	Title  string `json:"title"`
}

func (s *settingsStore) eventTypes(ctx context.Context, token string) ([]EventType, error) {
	data, err := s.request(ctx, token, "GET", "events/types", nil)
	if err != nil {
		return nil, err
	}
	var page struct {
		Items []EventType `json:"items"`
	}
	if json.Unmarshal(data, &page) != nil || page.Items == nil {
		return nil, errStorage
	}
	return page.Items, nil
}

type Event struct {
	ID            int64          `json:"id"`
	Time          string         `json:"time"`
	Source        string         `json:"source"`
	Type          string         `json:"type"`
	SchemaVersion int            `json:"schema_version"`
	Data          map[string]any `json:"data"`
}

func (e Event) field(path string) (any, bool) {
	switch path {
	case "id":
		return e.ID, true
	case "time":
		return e.Time, true
	case "source":
		return e.Source, true
	case "type":
		return e.Type, true
	case "schema_version":
		return e.SchemaVersion, true
	case "data":
		return e.Data, true
	}
	if !strings.HasPrefix(path, "data.") {
		return nil, false
	}
	var value any = e.Data
	for _, part := range strings.Split(path[5:], ".") {
		switch v := value.(type) {
		case map[string]any:
			var ok bool
			value, ok = v[part]
			if !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(v) {
				return nil, false
			}
			value = v[i]
		default:
			return nil, false
		}
	}
	return value, true
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func (c Condition) valid() bool {
	if !strings.HasPrefix(c.Path, "data.") || len(c.Path) == 5 {
		return false
	}
	switch c.Op {
	case "exists", "missing":
		return true
	case "eq", "ne":
		switch c.Value.(type) {
		case string, bool, nil:
			return true
		}
		fallthrough
	case "lt", "lte", "gt", "gte":
		_, ok := number(c.Value)
		return ok
	case "matches":
		pattern, ok := c.Value.(string)
		if !ok || len(pattern) > 512 {
			return false
		}
		_, err := regexp.Compile(pattern)
		return err == nil
	}
	return false
}

func (c Condition) matches(e Event) bool {
	v, found := e.field(c.Path)
	if c.Op == "missing" {
		return !found
	}
	if !found {
		return false
	}
	if c.Op == "exists" {
		return true
	}
	if c.Op == "matches" {
		text, ok := v.(string)
		pattern, valid := c.Value.(string)
		if !ok || !valid || len(pattern) > 512 {
			return false
		}
		matched, _ := regexp.MatchString(pattern, text)
		return matched
	}
	left, numeric := number(v)
	right, other := number(c.Value)
	if numeric && other {
		switch c.Op {
		case "eq":
			return left == right
		case "ne":
			return left != right
		case "lt":
			return left < right
		case "lte":
			return left <= right
		case "gt":
			return left > right
		case "gte":
			return left >= right
		}
	}
	switch c.Value.(type) {
	case nil, bool, string:
		return c.Op == "eq" && v == c.Value || c.Op == "ne" && v != c.Value
	}
	return false
}

func (r Rule) matches(e Event) bool {
	if !r.Enabled || r.Source != e.Source || r.Type != e.Type || r.SchemaVersion != e.SchemaVersion {
		return false
	}
	if len(r.Conditions) == 0 {
		return true
	}
	if r.Match == "any" {
		return slices.ContainsFunc(r.Conditions, func(c Condition) bool { return c.matches(e) })
	}
	for _, c := range r.Conditions {
		if !c.matches(e) {
			return false
		}
	}
	return true
}

// Discovery is advisory. Retained events from removed publishers still match.
func (s Settings) matchingRules(e Event) []Rule {
	var rules []Rule
	for _, r := range s.Rules {
		if r.matches(e) {
			rules = append(rules, r)
		}
	}
	slices.SortStableFunc(rules, func(a, b Rule) int { return cmp.Compare(b.Priority, a.Priority) })
	return rules
}
