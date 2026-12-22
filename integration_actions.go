package main

import (
	"crypto/rand"
	"strings"
)

func newIntegrationID() string { return "n_" + strings.ToLower(rand.Text()) }

func integrationFieldErrors(kind string, in adminInput, creating bool) block {
	fields := block{}
	if strings.TrimSpace(in.Name) == "" || len(in.Name) > 100 || strings.ContainsAny(in.Name, "\r\n\x00") {
		fields["name"] = "Enter a name of at most 100 characters."
	}
	if kind == "integrations" {
		if creating && strings.TrimSpace(in.RecipientName) == "" {
			fields["recipientName"] = "Enter a name for the first recipient when creating an integration."
		}
		if in.Kind == "smtp" && !mailbox(in.From) {
			fields["from"] = "Enter a valid sender email address."
		}
		if _, err := in.connection(in.Kind); err != nil || creating && in.Password == "" {
			fields["password"] = "Check the connection details and credentials."
		}
	}
	if (kind == "destinations" || creating && kind == "integrations") && in.Kind != "" && !recipientFields(in.Kind, in.Target, in.Topic) {
		fields["target"] = "Check the recipient address or chat ID for this provider."
	}
	return fields
}

func recipientFields(kind, target string, topic int64) bool {
	if topic < 0 || kind != "telegram" && topic != 0 {
		return false
	}
	switch kind {
	case "telegram":
		return chatID.MatchString(target)
	case "discord":
		return target == "" || threadID.MatchString(target)
	case "smtp":
		return mailbox(target)
	case "webhook":
		return target == ""
	}
	return false
}

func (s *Settings) applyIntegration(edit bool, in adminInput, secrets map[string]string) error {
	prior := byID(s.Channels, in.ID, func(c Channel) string { return c.ID })
	if strings.TrimSpace(in.Name) == "" || len(in.Name) > 100 || strings.ContainsAny(in.Name, "\r\n\x00") {
		return errInvalid
	}
	if edit && (prior.ID == "" || prior.Kind != in.Kind) {
		return errInvalid
	}
	if in.Kind != "telegram" && in.Kind != "discord" && in.Kind != "smtp" && in.Kind != "webhook" {
		return errInvalid
	}
	if in.Kind == "smtp" && (!mailbox(in.From) || strings.ContainsAny(in.Subject, "\r\n\x00") || len(in.Subject) > 250) {
		return errInvalid
	}
	if in.Kind == "webhook" && !hookMethod(in.Method) {
		return errInvalid
	}
	value, err := in.connection(in.Kind)
	if err != nil || value == "" && (!edit || prior.Secret == "") {
		return errInvalid
	}
	if !edit && (strings.TrimSpace(in.RecipientName) == "" || len(in.RecipientName) > 100 || strings.ContainsAny(in.RecipientName, "\r\n\x00") || !recipientFields(in.Kind, in.Target, in.Topic)) {
		return errInvalid
	}
	c := Channel{ID: in.ID, Kind: in.Kind, Name: in.Name, Method: in.Method, From: in.From, Subject: in.Subject}
	if err := put(&s.Channels, edit, c, func(c Channel) bool { return c.ID == in.ID }); err != nil {
		return err
	}
	if value != "" {
		secrets[in.ID] = value
	}
	if !edit {
		s.Destinations = append(s.Destinations, Destination{ID: newIntegrationID(), Name: in.RecipientName, Channel: in.ID, Target: in.Target, Topic: in.Topic})
	}
	return nil
}
