package applicator

import (
	"context"
	"math/rand/v2"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/proto"
)

// Human paces interactions like a person: keystrokes 45–110 ms apart and
// short pauses between fields (documentation §6).
type Human struct {
	MinKey, MaxKey time.Duration
	Fast           bool // tests: no delays
}

func (h Human) jitter(min, max time.Duration) time.Duration {
	if h.Fast || max <= min {
		return 0
	}
	return min + time.Duration(rand.Int64N(int64(max-min)))
}

// Pause waits between actions (250–900 ms).
func (h Human) Pause(ctx context.Context) {
	sleep(ctx, h.jitter(250*time.Millisecond, 900*time.Millisecond))
}

func sleep(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// typeAttempts bounds how often a field is cleared and typed again when the
// page changed its value meanwhile (Lever fills the e-mail from the resume
// while it is being typed). Masked inputs that reformat the value keep the
// last attempt.
const typeAttempts = 2

// Type focuses el, clears it and types text key by key, then types it again
// if the field does not hold text.
func (h Human) Type(ctx context.Context, page *rod.Page, el *rod.Element, text string) error {
	if err := el.ScrollIntoView(); err != nil {
		return err
	}
	if err := el.Click(proto.InputMouseButtonLeft, 1); err != nil {
		if err := el.Focus(); err != nil {
			return err
		}
	}
	for range typeAttempts {
		if err := h.clearAndType(ctx, page, el, text); err != nil {
			return err
		}
		if v, err := el.Property("value"); err != nil || v.Nil() || v.Str() == text {
			return nil
		}
	}
	return nil
}

func (h Human) clearAndType(ctx context.Context, page *rod.Page, el *rod.Element, text string) error {
	if _, err := el.Eval(`() => { this.focus(); if ('value' in this) { this.value = ''; this.dispatchEvent(new Event('input', {bubbles: true})); } }`); err != nil {
		return err
	}
	for _, r := range text {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := typeRune(page, r); err != nil {
			return err
		}
		sleep(ctx, h.jitter(h.MinKey, h.MaxKey))
	}
	return nil
}

// typeRune sends a real key press for keyboard characters and inserts the
// rest (accents, emoji) as text input.
func typeRune(page *rod.Page, r rune) error {
	if r == '\n' {
		return page.Keyboard.Type(input.Enter)
	}
	if r >= 32 && r < 127 && keyDefined(input.Key(r)) {
		return page.Keyboard.Type(input.Key(r))
	}
	return page.InsertText(string(r))
}

func keyDefined(k input.Key) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	k.Info()
	return true
}
