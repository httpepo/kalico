package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/smtp"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	_ "github.com/emersion/go-message/charset" // decode non-UTF-8 mails
	gomail "github.com/emersion/go-message/mail"

	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

// Config is the dedicated mailbox.
type Config struct {
	Address  string
	FromName string
	Username string
	Password string
	IMAPHost string
	IMAPPort int
	SMTPHost string
	SMTPPort int
	// Insecure disables TLS (tests against local fake servers only).
	Insecure bool
}

// Client reads and sends mail for the applicator.
type Client struct {
	Cfg Config
	Log *slog.Logger
}

// Message is a fetched e-mail reduced to what the engine needs.
type Message struct {
	From    string
	Subject string
	Date    time.Time
	Text    string
}

func (c *Client) dialIMAP() (*imapclient.Client, error) {
	addr := net.JoinHostPort(c.Cfg.IMAPHost, strconv.Itoa(c.Cfg.IMAPPort))
	opts := &imapclient.Options{TLSConfig: &tls.Config{ServerName: c.Cfg.IMAPHost}}
	var (
		cl  *imapclient.Client
		err error
	)
	switch {
	case c.Cfg.Insecure:
		cl, err = imapclient.DialInsecure(addr, nil)
	case c.Cfg.IMAPPort == 143:
		cl, err = imapclient.DialStartTLS(addr, opts)
	default:
		cl, err = imapclient.DialTLS(addr, opts)
	}
	if err != nil {
		return nil, fmt.Errorf("imap %s: %w", addr, err)
	}
	if err := cl.Login(c.Cfg.Username, c.Cfg.Password).Wait(); err != nil {
		cl.Close()
		return nil, fmt.Errorf("imap login: %w", err)
	}
	if _, err := cl.Select("INBOX", nil).Wait(); err != nil {
		cl.Close()
		return nil, fmt.Errorf("imap select INBOX: %w", err)
	}
	return cl, nil
}

// CheckIMAP verifies the credentials.
func (c *Client) CheckIMAP(context.Context) error {
	cl, err := c.dialIMAP()
	if err != nil {
		return err
	}
	cl.Logout().Wait()
	return cl.Close()
}

// Recent returns the messages received at or after since (newest last,
// at most 40).
func (c *Client) Recent(ctx context.Context, since time.Time) ([]Message, error) {
	cl, err := c.dialIMAP()
	if err != nil {
		return nil, err
	}
	defer cl.Close()
	day := since.UTC().Add(-24 * time.Hour) // IMAP SINCE has day precision
	data, err := cl.UIDSearch(&imap.SearchCriteria{Since: time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)}, nil).Wait()
	if err != nil {
		return nil, fmt.Errorf("imap search: %w", err)
	}
	uids := data.AllUIDs()
	if len(uids) > 40 {
		uids = uids[len(uids)-40:]
	}
	if len(uids) == 0 {
		return nil, nil
	}
	section := &imap.FetchItemBodySection{Peek: true}
	bufs, err := cl.Fetch(imap.UIDSetNum(uids...), &imap.FetchOptions{
		Envelope: true, InternalDate: true, UID: true, BodySection: []*imap.FetchItemBodySection{section},
	}).Collect()
	if err != nil {
		return nil, fmt.Errorf("imap fetch: %w", err)
	}
	var out []Message
	for _, b := range bufs {
		if !b.InternalDate.IsZero() && b.InternalDate.Before(since.Add(-time.Minute)) {
			continue
		}
		m := Message{Date: b.InternalDate}
		if b.Envelope != nil {
			m.Subject = b.Envelope.Subject
			for _, a := range b.Envelope.From {
				m.From = strings.TrimSpace(a.Name + " <" + a.Addr() + ">")
			}
		}
		m.Text = bodyText(b.FindBodySection(section))
		out = append(out, m)
	}
	return out, ctx.Err()
}

// bodyText extracts readable text from a raw RFC 5322 message.
func bodyText(raw []byte) string {
	mr, err := gomail.CreateReader(bytes.NewReader(raw))
	if err != nil {
		return textutil.HTMLToText(string(raw))
	}
	var plain, html strings.Builder
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) || err != nil {
			break
		}
		if h, ok := p.Header.(*gomail.InlineHeader); ok {
			ct, _, _ := h.ContentType()
			body, _ := io.ReadAll(io.LimitReader(p.Body, 1<<20))
			switch ct {
			case "text/plain":
				plain.Write(body)
			case "text/html":
				html.Write(body)
			}
		}
	}
	if plain.Len() > 0 {
		return textutil.CleanLines(plain.String())
	}
	return textutil.HTMLToText(html.String())
}

var (
	codeOwnLine = regexp.MustCompile(`(?m)^\s*([A-Za-z0-9]{8})\s*$`)
	codeAfter   = regexp.MustCompile(`(?:code|código)[^A-Za-z0-9\n]{0,5}(?:\n\s*)?(?:is[:\s]+)?([A-Za-z0-9]{8})\b|:\s*([A-Za-z0-9]{8})\b`)
	token8      = regexp.MustCompile(`\b([A-Za-z0-9]{8})\b`)
)

// looksLikeCode accepts tokens with a digit, all-caps or inner capitals;
// ordinary words ("Security", "Applying") are rejected.
func looksLikeCode(s string) bool {
	hasDigit, hasUpperInside := strings.ContainsAny(s, "0123456789"), false
	for i, r := range s {
		if i > 0 && r >= 'A' && r <= 'Z' {
			hasUpperInside = true
		}
	}
	return hasDigit || hasUpperInside || strings.ToUpper(s) == s
}

// ExtractCode finds the 8-character Greenhouse security code in a message.
func ExtractCode(m Message) (string, bool) {
	text := m.Text
	for _, re := range []*regexp.Regexp{codeOwnLine, codeAfter, token8} {
		for _, match := range re.FindAllStringSubmatch(text, -1) {
			for _, g := range match[1:] {
				if g != "" && looksLikeCode(g) {
					return g, true
				}
			}
		}
	}
	return "", false
}

// IsCodeMail reports e-mails that carry an application security code.
func IsCodeMail(m Message) bool {
	if OwnAlert(m) {
		return false
	}
	s := textutil.Normalize(m.From + " " + m.Subject + " " + textutil.Truncate(m.Text, 2000))
	hasCode := strings.Contains(s, "code") || strings.Contains(s, "codigo")
	return hasCode && (strings.Contains(s, "greenhouse") || strings.Contains(s, "security code") ||
		strings.Contains(s, "verification code") || strings.Contains(s, "codigo de seguranca") ||
		strings.Contains(s, "codigo de verificacao"))
}

// WaitForCode polls the mailbox every poll interval (5 s) for up to timeout
// (2 min) for a security code received after since.
func (c *Client) WaitForCode(ctx context.Context, since time.Time, timeout, poll time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		msgs, err := c.Recent(ctx, since)
		if err != nil && ctx.Err() == nil {
			c.logger().Warn("imap poll failed", "err", err)
		}
		for i := len(msgs) - 1; i >= 0; i-- {
			if IsCodeMail(msgs[i]) {
				if code, ok := ExtractCode(msgs[i]); ok {
					return code, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("no security code e-mail within %s", timeout)
		case <-time.After(poll):
		}
	}
}

var confirmationPhrases = []string{"thank you for applying", "thanks for applying", "thank you for your application",
	"thanks for your application", "application received", "received your application", "your application has been received",
	"we ve received your application", "application has been submitted", "application was submitted",
	"recebemos sua candidatura", "obrigado por se candidatar", "obrigada por se candidatar"}

// AlertPrefix starts the subject of the engine's own alerts (package notify),
// which the mailbox also receives: they are never confirmations or codes.
const AlertPrefix = "[Kalico]"

// OwnAlert reports one of the engine's own alert e-mails.
func OwnAlert(m Message) bool { return strings.HasPrefix(strings.TrimSpace(m.Subject), AlertPrefix) }

// IsConfirmation reports a "thank you for applying" e-mail about company.
func IsConfirmation(m Message, company string) bool {
	if OwnAlert(m) {
		return false
	}
	padded := textutil.Padded(m.From + "\n" + m.Subject + "\n" + textutil.Truncate(m.Text, 4000))
	if _, ok := textutil.ContainsAnyPhrase(padded, confirmationPhrases); !ok {
		return false
	}
	name := job.NormalizeCompany(company)
	return name != "" && strings.Contains(padded, " "+name+" ")
}

// FindConfirmation looks for a confirmation of an application sent at since.
func (c *Client) FindConfirmation(ctx context.Context, since time.Time, company string) (bool, error) {
	msgs, err := c.Recent(ctx, since)
	if err != nil {
		return false, err
	}
	for _, m := range msgs {
		if IsConfirmation(m, company) {
			return true, nil
		}
	}
	return false, nil
}

func (c *Client) logger() *slog.Logger {
	if c.Log == nil {
		return slog.Default()
	}
	return c.Log
}

// Attachment is a file sent with an e-mail.
type Attachment struct {
	Filename    string
	ContentType string
	Data        []byte
}

// Outgoing is an e-mail to send.
type Outgoing struct {
	To          string
	Subject     string
	Body        string
	Attachments []Attachment
}

// BuildMIME renders a multipart/mixed message with a quoted-printable text
// body and base64 attachments.
func BuildMIME(fromName, from string, m Outgoing, now time.Time) ([]byte, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	var id [12]byte
	rand.Read(id[:])
	domain := from[strings.LastIndex(from, "@")+1:]
	hdr := []string{
		"From: " + (&mailAddress{fromName, from}).String(),
		"To: <" + m.To + ">",
		"Subject: " + mime.QEncoding.Encode("UTF-8", m.Subject),
		"Date: " + now.Format(time.RFC1123Z),
		"Message-ID: <" + hex.EncodeToString(id[:]) + "@" + domain + ">",
		"MIME-Version: 1.0",
		`Content-Type: multipart/mixed; boundary="` + mw.Boundary() + `"`,
	}
	head := strings.Join(hdr, "\r\n") + "\r\n\r\n"
	part, err := mw.CreatePart(textproto.MIMEHeader{
		"Content-Type":              {"text/plain; charset=UTF-8"},
		"Content-Transfer-Encoding": {"quoted-printable"},
	})
	if err != nil {
		return nil, err
	}
	qp := quotedprintable.NewWriter(part)
	qp.Write([]byte(strings.ReplaceAll(m.Body, "\n", "\r\n")))
	qp.Close()
	for _, a := range m.Attachments {
		ct := a.ContentType
		if ct == "" {
			ct = "application/octet-stream"
		}
		name := mime.QEncoding.Encode("UTF-8", a.Filename)
		part, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {ct + `; name="` + name + `"`},
			"Content-Disposition":       {`attachment; filename="` + name + `"`},
			"Content-Transfer-Encoding": {"base64"},
		})
		if err != nil {
			return nil, err
		}
		enc := base64.StdEncoding.EncodeToString(a.Data)
		for len(enc) > 76 {
			part.Write([]byte(enc[:76] + "\r\n"))
			enc = enc[76:]
		}
		part.Write([]byte(enc + "\r\n"))
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	return append([]byte(head), buf.Bytes()...), nil
}

type mailAddress struct{ name, addr string }

func (a *mailAddress) String() string {
	if a.name == "" {
		return "<" + a.addr + ">"
	}
	return mime.QEncoding.Encode("UTF-8", a.name) + " <" + a.addr + ">"
}

// Send delivers an e-mail through SMTP: implicit TLS on port 465, STARTTLS
// otherwise (required unless Insecure).
func (c *Client) Send(ctx context.Context, m Outgoing) error {
	raw, err := BuildMIME(c.Cfg.FromName, c.Cfg.Address, m, time.Now())
	if err != nil {
		return err
	}
	addr := net.JoinHostPort(c.Cfg.SMTPHost, strconv.Itoa(c.Cfg.SMTPPort))
	dialer := &net.Dialer{Timeout: 30 * time.Second}
	var conn net.Conn
	if c.Cfg.SMTPPort == 465 && !c.Cfg.Insecure {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: c.Cfg.SMTPHost})
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("smtp %s: %w", addr, err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	conn.SetDeadline(deadline)
	sc, err := smtp.NewClient(conn, c.Cfg.SMTPHost)
	if err != nil {
		conn.Close()
		return fmt.Errorf("smtp: %w", err)
	}
	defer sc.Close()
	if ok, _ := sc.Extension("STARTTLS"); ok && c.Cfg.SMTPPort != 465 && !c.Cfg.Insecure {
		if err := sc.StartTLS(&tls.Config{ServerName: c.Cfg.SMTPHost}); err != nil {
			return fmt.Errorf("smtp starttls: %w", err)
		}
	} else if !c.Cfg.Insecure && c.Cfg.SMTPPort != 465 {
		return errors.New("smtp: server does not offer STARTTLS; refusing to send the password in clear text")
	}
	if ok, _ := sc.Extension("AUTH"); ok {
		if err := sc.Auth(smtp.PlainAuth("", c.Cfg.Username, c.Cfg.Password, c.Cfg.SMTPHost)); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}
	if err := sc.Mail(c.Cfg.Address); err != nil {
		return fmt.Errorf("smtp MAIL FROM: %w", err)
	}
	if err := sc.Rcpt(m.To); err != nil {
		return fmt.Errorf("smtp RCPT TO %s: %w", m.To, err)
	}
	w, err := sc.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	if _, err := w.Write(raw); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp: %w", err)
	}
	return sc.Quit()
}
