package mail

import (
	"bufio"
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
)

func startIMAP(t *testing.T) string {
	t.Helper()
	mem := imapmemserver.New()
	user := imapmemserver.NewUser("engine@test.dev", "secret")
	user.Create("INBOX", nil)
	mem.AddUser(user)
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps:         imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapIMAP4rev2: {}},
		InsecureAuth: true,
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().String()
}

func appendMail(t *testing.T, addr, raw string) {
	t.Helper()
	cl, err := imapclient.DialInsecure(addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if err := cl.Login("engine@test.dev", "secret").Wait(); err != nil {
		t.Fatal(err)
	}
	raw = strings.ReplaceAll(raw, "\n", "\r\n")
	cmd := cl.Append("INBOX", int64(len(raw)), &imap.AppendOptions{Time: time.Now()})
	cmd.Write([]byte(raw))
	cmd.Close()
	if _, err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestIMAPCodeAndConfirmation(t *testing.T) {
	addr := startIMAP(t)
	host, port, _ := net.SplitHostPort(addr)
	var p int
	for _, r := range port {
		p = p*10 + int(r-'0')
	}
	c := &Client{Cfg: Config{Username: "engine@test.dev", Password: "secret", IMAPHost: host, IMAPPort: p, Insecure: true}}
	start := time.Now()
	appendMail(t, addr, `From: Greenhouse <no-reply@us.greenhouse-mail.io>
Subject: Security code for your application to Acme
Content-Type: text/plain; charset=utf-8

Copy and paste this code into the security code field on your application:

Xk3P9qLm

This code expires in 10 minutes.
`)
	appendMail(t, addr, `From: Acme Recruiting <jobs@acme.com>
Subject: Thank you for applying to Acme!
Content-Type: text/html; charset=utf-8

<p>Hi Ana, we've received your application for Senior iOS Engineer.</p>
`)
	ctx := context.Background()
	code, err := c.WaitForCode(ctx, start, 5*time.Second, 100*time.Millisecond)
	if err != nil || code != "Xk3P9qLm" {
		t.Fatalf("WaitForCode = %q, %v", code, err)
	}
	ok, err := c.FindConfirmation(ctx, start, "Acme, Inc.")
	if err != nil || !ok {
		t.Errorf("FindConfirmation(Acme) = %v, %v", ok, err)
	}
	if ok, _ := c.FindConfirmation(ctx, start, "Globex"); ok {
		t.Error("confirmation for another company")
	}
	if err := c.CheckIMAP(ctx); err != nil {
		t.Error(err)
	}
}

func TestExtractCode(t *testing.T) {
	cases := map[string]string{
		"Your security code is: AB12CD34. It expires soon.":  "AB12CD34",
		"Enter this code\n  q9W2e8R1  \nto continue":         "q9W2e8R1",
		"Security code\nPlease use the following code below": "",
	}
	for text, want := range cases {
		got, ok := ExtractCode(Message{Text: text})
		if got != want || ok != (want != "") {
			t.Errorf("ExtractCode(%q) = %q, %v; want %q", text, got, ok, want)
		}
	}
}

// The iFood board (29/11/2026) asks for the Greenhouse security code in
// Portuguese, and the e-mail says "código", never "code".
func TestPortugueseSecurityCodeMail(t *testing.T) {
	m := Message{From: "iFood <no-reply@us.greenhouse-mail.io>", Subject: "Código de segurança da sua candidatura",
		Text: "Copie e cole este código no campo de código de segurança da sua candidatura:\n\nXy7Kp2Qa\n\nObrigado!"}
	if !IsCodeMail(m) {
		t.Error("Portuguese security code e-mail not recognized")
	}
	if got, ok := ExtractCode(m); !ok || got != "Xy7Kp2Qa" {
		t.Errorf("ExtractCode = %q, %v", got, ok)
	}
}

// fakeSMTP accepts one message without TLS (localhost only).
func fakeSMTP(t *testing.T) (string, *string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	got := new(string)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		w := func(s string) { conn.Write([]byte(s + "\r\n")) }
		w("220 localhost ESMTP")
		inData := false
		var data strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					inData = false
					mu.Lock()
					*got = data.String()
					mu.Unlock()
					w("250 queued")
					continue
				}
				data.WriteString(line)
				continue
			}
			switch cmd := strings.ToUpper(strings.TrimSpace(line)); {
			case strings.HasPrefix(cmd, "EHLO"):
				w("250-localhost")
				w("250 AUTH PLAIN")
			case strings.HasPrefix(cmd, "AUTH"):
				w("235 ok")
			case strings.HasPrefix(cmd, "MAIL"), strings.HasPrefix(cmd, "RCPT"):
				w("250 ok")
			case cmd == "DATA":
				inData = true
				w("354 go ahead")
			case cmd == "QUIT":
				w("221 bye")
				return
			default:
				w("250 ok")
			}
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().String(), got
}

func TestSMTPSend(t *testing.T) {
	addr, got := fakeSMTP(t)
	host, port, _ := net.SplitHostPort(addr)
	var p int
	for _, r := range port {
		p = p*10 + int(r-'0')
	}
	c := &Client{Cfg: Config{Address: "engine@test.dev", FromName: "Ana Souza", Username: "engine@test.dev", Password: "x",
		SMTPHost: host, SMTPPort: p, Insecure: true}}
	err := c.Send(context.Background(), Outgoing{To: "cto@startup.io", Subject: "Senior iOS Engineer — Ana Souza",
		Body: "Hi,\nI'd like to apply.", Attachments: []Attachment{{Filename: "Ana_Souza_Resume.pdf", ContentType: "application/pdf", Data: []byte("%PDF-1.7 fake")}}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	for _, want := range []string{"To: <cto@startup.io>", "Subject: =?UTF-8?q?", "multipart/mixed", `filename="Ana_Souza_Resume.pdf"`, "JVBERi0xLjcgZmFrZQ=="} {
		if !strings.Contains(*got, want) {
			t.Errorf("sent message lacks %q:\n%s", want, *got)
		}
	}
}

// The engine's own alerts land in the same mailbox and may quote the form's
// "thank you for applying" or mention Greenhouse codes: never count them.
func TestOwnAlertsAreIgnored(t *testing.T) {
	alert := Message{From: "me@example.org", Subject: AlertPrefix + " Applied to Acme — iOS Engineer",
		Text: "Result: confirmed on page: Thank you for applying to Acme! Greenhouse security code ABCD1234"}
	if IsConfirmation(alert, "Acme") || IsCodeMail(alert) {
		t.Error("an alert from the engine must not confirm an application or carry a code")
	}
	real := alert
	real.Subject = "Thank you for applying to Acme"
	if !IsConfirmation(real, "Acme") {
		t.Error("a real confirmation must still count")
	}
}
