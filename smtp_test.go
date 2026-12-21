package main

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

func TestSMTP(t *testing.T) {
	tlsServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsServer.Close()
	for _, mode := range []string{"implicit", "starttls", "untrusted", "no-upgrade", "bad-password"} {
		t.Run(mode, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			n := localOutbound(t, listener.Addr().String(), tlsServer.Certificate())
			if mode == "untrusted" {
				n.roots = x509.NewCertPool()
			}
			upgrade := mode == "starttls" || mode == "no-upgrade"
			store := secretStore(t, smtpSecret{Host: "example.com", Port: 465, StartTLS: upgrade, Username: "agent", Password: "private"})
			done := make(chan struct{})
			go func() {
				defer close(done)
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(4 * time.Second))
				config := &tls.Config{Certificates: tlsServer.TLS.Certificates}
				if !upgrade {
					conn = tls.Server(conn, config)
				}
				reader := textproto.NewReader(bufio.NewReader(conn))
				write := func(s string) { fmt.Fprint(conn, s+"\r\n") }
				expect := func(prefix string) {
					line, err := reader.ReadLine()
					if err != nil || !strings.HasPrefix(line, prefix) {
						t.Error("unexpected SMTP command")
						return
					}
				}
				write("220 example.com ready")
				if mode == "untrusted" {
					return
				}
				expect("EHLO ")
				if upgrade {
					if mode == "no-upgrade" {
						write("250 AUTH PLAIN")
						if _, err := reader.ReadLine(); err == nil {
							t.Error("sent plaintext credentials")
						}
						return
					}
					write("250-example.com\r\n250 STARTTLS")
					expect("STARTTLS")
					write("220 ready")
					conn = tls.Server(conn, config)
					reader = textproto.NewReader(bufio.NewReader(conn))
					expect("EHLO ")
				}
				write("250-example.com\r\n250 AUTH PLAIN")
				expect("AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00agent\x00private")))
				if mode == "bad-password" {
					write("535 Authentication failed")
					return
				}
				write("235 Authenticated")
				expect("MAIL FROM:<alerts@example.com>")
				write("250 ok")
				expect("RCPT TO:<ops@example.com>")
				write("250 ok")
				expect("DATA")
				write("354 continue")
				data, err := reader.ReadDotBytes()
				if err != nil || !strings.Contains(string(data), "Subject: Alert") || !strings.Contains(string(data), "event=3D1") {
					t.Error("invalid mail body")
				}
				write("250 accepted")
			}()
			got := n.smtpSender(store)(t.Context(), "panel-token", Channel{ID: "m", Kind: "smtp", Secret: telegramKey, From: "alerts@example.com", Subject: "Alert"}, Destination{Channel: "m", Target: "ops@example.com"}, "event=1")
			listener.Close()
			<-done
			want := rejected
			if mode == "implicit" || mode == "starttls" {
				want = delivered
			}
			if got.outcome != want {
				t.Fatal(got)
			}
		})
	}
}
