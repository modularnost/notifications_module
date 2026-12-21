package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

type smtpSecret struct {
	Host     string `json:"host"`
	Port     uint16 `json:"port"`
	StartTLS bool   `json:"starttls"`
	Username string `json:"username"`
	Password string `json:"password"`
}

type limitedConn struct {
	net.Conn
	reader io.Reader
}

func (c *limitedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }

func mailbox(value string) bool {
	if len(value) > 254 || strings.ContainsAny(value, "\r\n\x00<>") {
		return false
	}
	a, err := mail.ParseAddress(value)
	return err == nil && a.Address == value
}

func (n outbound) smtpSender(store *settingsStore) sender {
	return func(ctx context.Context, token string, c Channel, d Destination, body string) sendResult {
		if d.Channel != c.ID || !mailbox(c.From) || !mailbox(d.Target) || strings.ContainsAny(c.Subject, "\r\n\x00") || len(c.Subject) > 250 || len(body) > 16<<10 {
			return sendResult{outcome: rejected}
		}
		value, err := store.credential(ctx, token, c)
		if err != nil {
			return sendResult{outcome: temporary}
		}
		var secret smtpSecret
		if json.Unmarshal([]byte(value), &secret) != nil || secret.Port == 0 || secret.Host == "" || secret.Username == "" || secret.Password == "" || strings.ContainsAny(secret.Host+secret.Username+secret.Password, "\r\n\x00") {
			return sendResult{outcome: rejected}
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		err = n.sendMail(ctx, secret, c.From, d.Target, c.Subject, body)
		if err == nil {
			return sendResult{outcome: delivered}
		}
		var reply *textproto.Error
		if errors.As(err, &reply) && reply.Code >= 500 {
			return sendResult{outcome: rejected}
		}
		return networkFailure(err)
	}
}

func (n outbound) sendMail(ctx context.Context, s smtpSecret, from, to, subject, body string) error {
	raw, err := n.dial(ctx, "tcp", net.JoinHostPort(s.Host, strconv.Itoa(int(s.Port))))
	if err != nil {
		return err
	}
	defer raw.Close()
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err = raw.SetDeadline(deadline); err != nil {
		return err
	}
	var conn net.Conn = &limitedConn{raw, io.LimitReader(raw, 128<<10)}
	config := n.tlsConfig(s.Host)
	if !s.StartTLS {
		conn = tls.Client(conn, config)
	}
	client, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		return err
	}
	defer client.Close()
	if s.StartTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errUnsafe
		}
		if err = client.StartTLS(config); err != nil {
			return err
		}
	}
	if ok, _ := client.Extension("AUTH"); !ok {
		return errUnsafe
	}
	if err = client.Auth(smtp.PlainAuth("", s.Username, s.Password, s.Host)); err != nil {
		return err
	}
	if err = client.Mail(from); err != nil {
		return err
	}
	if err = client.Rcpt(to); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if subject == "" {
		subject = "Modularnost notification"
	}
	_, err = fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nDate: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n", from, to, time.Now().Format(time.RFC1123Z), mime.QEncoding.Encode("utf-8", subject))
	if err != nil {
		return err
	}
	encoded := quotedprintable.NewWriter(w)
	if _, err = io.WriteString(encoded, body); err != nil {
		return err
	}
	if err = encoded.Close(); err != nil {
		return err
	}
	// DATA acceptance is final. A failed QUIT must not trigger a duplicate.
	return w.Close()
}
