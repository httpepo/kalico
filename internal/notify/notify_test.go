package notify

import (
	"context"
	"testing"
	"time"

	"github.com/httpepo/kalico/internal/mail"
)

type fakeMail struct{ sent []mail.Outgoing }

func (f *fakeMail) Send(_ context.Context, m mail.Outgoing) error {
	f.sent = append(f.sent, m)
	return nil
}

type fakeKV map[string]string

func (f fakeKV) GetKV(_ context.Context, k string) (string, bool, error) {
	v, ok := f[k]
	return v, ok, nil
}

func (f fakeKV) SetKV(_ context.Context, k, v string) error {
	f[k] = v
	return nil
}

func TestSendRateLimitsRecurringProblems(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	m, banners := &fakeMail{}, 0
	n := &Notifier{Mail: m, To: "me@example.org", Mac: true, KV: fakeKV{}, Repeat: 2 * time.Hour,
		Now: func() time.Time { return now }, banner: func(string, string) error { banners++; return nil }}
	n.Send(ctx, "ratelimit:ashby", "ashby is refusing requests", "body")
	n.Send(ctx, "ratelimit:ashby", "ashby is refusing requests", "body")
	now = now.Add(3 * time.Hour)
	n.Send(ctx, "ratelimit:ashby", "ashby is refusing requests", "body")
	n.Send(ctx, "", "Applied to Acme — iOS Engineer", "body")
	n.Send(ctx, "", "Applied to Beta — iOS Engineer", "body")
	if len(m.sent) != 4 || banners != 4 {
		t.Fatalf("sent %d e-mails and %d banners, want 4 and 4: %+v", len(m.sent), banners, m.sent)
	}
	if m.sent[0].To != "me@example.org" || m.sent[0].Subject != "[Kalico] ashby is refusing requests" {
		t.Errorf("first alert = %+v", m.sent[0])
	}
	var none *Notifier
	none.Send(ctx, "", "nothing", "no panic") // alerts off
}

func TestSendReportAttachesFiles(t *testing.T) {
	m, banners := &fakeMail{}, 0
	n := &Notifier{Mail: m, To: "me@example.org", Mac: true, banner: func(string, string) error { banners++; return nil }}
	pdf := mail.Attachment{Filename: "resume.pdf", ContentType: "application/pdf", Data: []byte("%PDF")}
	n.SendReport(context.Background(), "Applied to Acme — iOS Engineer", "body", []mail.Attachment{pdf})
	if len(m.sent) != 1 || banners != 1 || m.sent[0].Subject != "[Kalico] Applied to Acme — iOS Engineer" ||
		len(m.sent[0].Attachments) != 1 || m.sent[0].Attachments[0].Filename != "resume.pdf" {
		t.Errorf("sent = %+v, banners = %d", m.sent, banners)
	}
	var none *Notifier
	none.SendReport(context.Background(), "nothing", "no panic", nil)
}

func TestAppleScriptString(t *testing.T) {
	if got := appleScriptString(`Applied to "Acme" \ Paris` + "\nnext"); got != `Applied to \"Acme\" \\ Paris next` {
		t.Errorf("escaped = %q", got)
	}
}
