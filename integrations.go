package main

import (
	"net/url"
	"slices"
)

func integrationField(name, label, kind string, value any, description, placeholder string, required bool) block {
	f := field(name, label, kind, value)
	if description != "" {
		f["description"] = description
	}
	if placeholder != "" {
		f["placeholder"] = placeholder
	}
	if required {
		f["required"] = true
	}
	return f
}

func integrationName(kind string) string {
	switch kind {
	case "telegram":
		return "Telegram"
	case "discord":
		return "Discord"
	case "smtp":
		return "Email (SMTP)"
	case "webhook":
		return "Webhook"
	}
	return "Unknown provider"
}

func integrationLink(label string, values url.Values) block {
	return link(label, "/ui/integrations?"+values.Encode())
}

func integrationFields(kind string, c Channel, editing bool) []block {
	f := []block{integrationField("name", "Connection name", "text", c.Name, "A name you will recognize when choosing a connection.", "Operations alerts", true)}
	secret := func(label, description, placeholder string) {
		if editing {
			description += " Leave blank to keep saved credentials."
		}
		f = append(f, integrationField("password", label, "password", nil, description, placeholder, !editing))
	}
	switch kind {
	case "telegram":
		secret("Bot token", "Token issued by BotFather.", "")
	case "discord":
		secret("Discord webhook URL", "Copy the webhook URL from Discord channel settings.", "")
	case "smtp":
		f = append(f, integrationField("from", "Sender email", "text", c.From, "Address shown as the sender.", "alerts@example.com", true),
			integrationField("subject", "Email subject", "text", c.Subject, "Subject for notification emails.", "Service alert", false),
			integrationField("host", "SMTP host", "text", "", "Enter the server hostname when setting or replacing credentials.", "smtp.example.com", !editing),
			integrationField("port", "SMTP port", "number", 587, "Usually 587 for STARTTLS or 465 for implicit TLS.", "", false),
			field("starttls", "Require STARTTLS", "switch", true),
			integrationField("username", "SMTP username", "text", "", "Enter when replacing credentials.", "alerts@example.com", !editing))
		secret("SMTP password", "Password for the SMTP account.", "")
	case "webhook":
		method := c.Method
		if method == "" {
			method = "POST"
		}
		f = append(f, selectField("method", "HTTP method", method, options("POST", "PUT", "PATCH", "DELETE")))
		secret("HTTPS endpoint URL", "The destination receives the notification payload.", "")
		f = append(f, integrationField("authorization", "Authorization header", "password", nil, "Optional. Include the authentication scheme.", "", false))
		for _, n := range []string{"1", "2", "3"} {
			f = append(f, integrationField("key"+n, "Header "+n+" name", "text", "", "Optional custom header name.", "X-Example", false),
				integrationField("value"+n, "Header "+n+" value", "password", nil, "Secret value for the custom header.", "", false))
		}
	}
	return f
}

func recipientFormFields(kind string, d Destination, first bool) []block {
	name := "name"
	if first {
		name = "recipientName"
	}
	f := []block{integrationField(name, "Recipient name", "text", d.Name, "A recognizable name for this recipient.", "On-call team", true)}
	switch kind {
	case "telegram":
		f = append(f, integrationField("target", "Telegram chat ID", "text", d.Target, "Enter the numeric chat ID or @channel username manually. Add the bot to the chat first.", "-1001234567890", true),
			integrationField("topic", "Topic ID", "number", d.Topic, "Optional forum topic ID. Use 0 for the main chat.", "", false))
	case "discord":
		f = append(f, integrationField("target", "Discord thread ID", "text", d.Target, "Optional. Leave blank to deliver to the webhook channel.", "123456789012345678", false))
	case "smtp":
		f = append(f, integrationField("target", "Recipient email", "text", d.Target, "Email address that receives notifications.", "oncall@example.com", true))
	case "webhook":
	}
	return f
}

func integrationPage(s Settings, q url.Values, grants []string) []any {
	b := []any{}
	channelID, recipientID := q.Get("channel"), q.Get("recipient")
	if q.Get("new") == "connection" || q.Has("kind") {
		kind := q.Get("kind")
		kinds := []string{"telegram", "discord", "smtp", "webhook"}
		if !slices.Contains(kinds, kind) {
			kind = "telegram"
		}
		opts := []block{}
		for _, k := range kinds {
			opts = append(opts, block{"label": integrationName(k), "value": k})
		}
		b = append(b, link("Back to integrations", "/ui/integrations"), heading("Connect a provider"),
			block{"type": "choice", "param": "kind", "value": kind, "options": opts})
		fields := integrationFields(kind, Channel{}, false)
		action := "/action/create/integrations/" + kind
		return append(b, block{
			"type": "form",
			"children": []block{
				{"type": "group", "children": fields},
				{"type": "group", "children": append([]block{heading("First recipient")}, recipientFormFields(kind, Destination{}, true)...)},
				{"type": "button", "label": "Connect and add recipient", "action": action},
			},
		})
	}
	if channelID != "" {
		c := byID(s.Channels, channelID, func(c Channel) string { return c.ID })
		if c.ID == "" {
			return append(b, warning("Connection not found."), link("Back to integrations", "/ui/integrations"))
		}
		b = append(b, link("Back to integrations", "/ui/integrations"), heading(c.Name), note(integrationName(c.Kind)))
		if recipientID != "" || q.Get("new") == "recipient" {
			d := Destination{Channel: c.ID}
			edit := recipientID != ""
			if edit {
				d = byID(s.Destinations, recipientID, func(d Destination) string { return d.ID })
				if d.ID == "" || d.Channel != c.ID {
					return append(b, warning("Recipient not found."))
				}
			}
			fields := recipientFormFields(c.Kind, d, false)
			action := "/action/create/destinations/" + c.ID
			if edit {
				action = "/action/edit/destinations/" + d.ID
			}
			b = append(b, form(action, "Save recipient", fields))
			if edit {
				b = append(b, button("/action/test", "Send test", "Send a real test notification?", "destination", d.ID),
					button("/action/delete/destinations", "Delete recipient", "Delete this recipient?", "id", d.ID))
			}
			return b
		}
		if q.Get("edit") == "connection" {
			fields := integrationFields(c.Kind, c, true)
			return append(b, form("/action/edit/integrations/"+c.ID, "Save connection", fields))
		}
		b = append(b, integrationLink("Edit connection", url.Values{"channel": {c.ID}, "edit": {"connection"}}),
			heading("Recipients"), integrationLink("Add recipient", url.Values{"channel": {c.ID}, "new": {"recipient"}}))
		rows := []block{}
		for _, d := range s.Destinations {
			if d.Channel != c.ID {
				continue
			}
			label := d.Name
			if label == "" {
				label = d.Target
				if label == "" {
					label = "Default recipient"
				}
			}
			rows = append(rows, block{"recipient": block{"text": label, "href": block{"path": "/ui/integrations?" + url.Values{"channel": {c.ID}, "recipient": {d.ID}}.Encode()}}})
		}
		if len(rows) > 0 {
			b = append(b, block{"type": "table", "columns": []block{{"key": "recipient", "title": "Recipient"}}, "rows": rows})
		}
		return append(b, button("/action/delete/integrations", "Delete connection", "Delete this connection? Remove its recipients first.", "id", c.ID))
	}
	b = append(b, note("Connect a provider and add its first recipient to start delivering notifications."),
		integrationLink("Connect a provider", url.Values{"new": {"connection"}}))
	rows := []block{}
	for _, c := range s.Channels {
		label := c.Name
		if label == "" {
			label = integrationName(c.Kind)
		}
		rows = append(rows, block{"provider": integrationName(c.Kind), "connection": block{"text": label, "href": block{"path": "/ui/integrations?" + url.Values{"channel": {c.ID}}.Encode()}}})
		for _, d := range s.Destinations {
			if d.Channel != c.ID {
				continue
			}
			name := d.Name
			if name == "" {
				name = d.Target
				if name == "" {
					name = "Default recipient"
				}
			}
			rows = append(rows, block{"provider": "", "connection": block{"text": name, "href": block{"path": "/ui/integrations?" + url.Values{"channel": {c.ID}, "recipient": {d.ID}}.Encode()}}})
		}
	}
	if len(rows) > 0 {
		b = append(b, block{"type": "table", "columns": []block{{"key": "provider", "title": "Provider"}, {"key": "connection", "title": "Connections and recipients"}}, "rows": rows})
	}
	return b
}
