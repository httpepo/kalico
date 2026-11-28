package collector

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// politeClient is the test client leaving a host alone after maxRefusals
// refusals.
func politeClient(maxRefusals int) *Client {
	c := client()
	c.Refusals.MaxRefusals = maxRefusals
	return c
}

// refusing answers 429 (with retryAfter, when set) to every request.
func refusing(t *testing.T, retryAfter string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestHostLeftAloneAfterRefusals(t *testing.T) {
	srv, hits := refusing(t, "")
	other := serve(t, map[string]string{"/ok": `{}`})
	c := politeClient(3)
	ctx := context.Background()
	if _, err := c.Get(ctx, srv.URL+"/a", ""); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("refused board = %v, want ErrRateLimited", err)
	}
	for _, path := range []string{"/b", "/c"} {
		if _, err := c.Get(ctx, srv.URL+path, ""); !errors.Is(err, ErrHostPaused) {
			t.Errorf("%s after 3 refusals = %v, want ErrHostPaused", path, err)
		}
	}
	if n := hits.Load(); n != 3 {
		t.Errorf("requests sent = %d, want 3 (none once the host is paused)", n)
	}
	if _, err := c.Get(ctx, other.URL+"/ok", ""); err != nil {
		t.Errorf("another host must keep answering: %v", err)
	}
}

func TestRetryAfterHoldsEveryRequestToTheHost(t *testing.T) {
	srv := serve(t, map[string]string{"/b": `{}`})
	c := politeClient(3)
	u, _ := url.Parse(srv.URL)
	c.host(u.Host).refused(time.Now(), time.Second)
	start := time.Now()
	if _, err := c.Get(context.Background(), srv.URL+"/b", ""); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited < 900*time.Millisecond {
		t.Errorf("request sent %s after a refusal with Retry-After: 1, want >= 1s", waited)
	}
}

func TestRetryAfterHeaderIsHonored(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	start := time.Now()
	if _, err := politeClient(3).Get(context.Background(), srv.URL+"/a", ""); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited < 900*time.Millisecond {
		t.Errorf("retried after %s, want >= the 1s of Retry-After", waited)
	}
}

func TestLongRetryAfterLeavesTheHostAloneForTheRun(t *testing.T) {
	srv, hits := refusing(t, "3600")
	c := politeClient(5)
	ctx := context.Background()
	if _, err := c.Get(ctx, srv.URL+"/a", ""); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("refused board = %v, want ErrRateLimited", err)
	}
	if _, err := c.Get(ctx, srv.URL+"/b", ""); !errors.Is(err, ErrHostPaused) {
		t.Errorf("after Retry-After: 3600 = %v, want ErrHostPaused", err)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("requests sent = %d, want 1", n)
	}
}

// Refusals add up over the run even when accepted requests come between
// them: a host answering every other request is still left alone.
func TestRefusalsAddUpOverTheRun(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1)%2 == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	c := politeClient(3)
	ctx := context.Background()
	for i := range 2 {
		if _, err := c.Get(ctx, srv.URL+"/x", ""); err != nil {
			t.Fatalf("board %d: %v (its refusal is followed by an accepted retry)", i, err)
		}
	}
	if _, err := c.Get(ctx, srv.URL+"/x", ""); !errors.Is(err, ErrRateLimited) || !errors.Is(err, ErrHostPaused) {
		t.Errorf("third refusal of the run = %v, want the 429 that paused the host", err)
	}
	if _, err := c.Get(ctx, srv.URL+"/x", ""); !errors.Is(err, ErrHostPaused) {
		t.Errorf("after the pause = %v, want ErrHostPaused", err)
	}
	if n := hits.Load(); n != 5 {
		t.Errorf("requests sent = %d, want 5", n)
	}
}

// The production policy: 10, 20, 40 and 80 s after the first four refusals,
// the host left alone at the fifth or when asked to wait above 2 min.
func TestDefaultRefusalPolicy(t *testing.T) {
	h := NewClient(time.Second, "test").host("apply.workable.com")
	for i, want := range []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second} {
		if h.refused(time.Now(), 0) {
			t.Fatalf("refusal %d left the host alone, want a pause of %s", i+1, want)
		}
		if got := h.until.Sub(h.lastRefusal); got != want {
			t.Errorf("pause after refusal %d = %s, want %s", i+1, got, want)
		}
	}
	if !h.refused(time.Now(), 0) {
		t.Error("the fifth refusal must leave the host alone")
	}
	h = NewClient(time.Second, "test").host("apply.workable.com")
	if h.refused(time.Now(), 2*time.Minute) || h.until.Sub(h.lastRefusal) != 2*time.Minute {
		t.Errorf("Retry-After: 120 must be honored, pause = %s", h.until.Sub(h.lastRefusal))
	}
	if !NewClient(time.Second, "test").host("apply.workable.com").refused(time.Now(), 3*time.Minute) {
		t.Error("Retry-After above 2 min must leave the host alone")
	}
}

// Requests already in flight when the host refuses get the same answer: they
// are one refusal, not several.
func TestRefusalsOfRequestsInFlightCountOnce(t *testing.T) {
	const parallel = 4
	var hits atomic.Int32
	all := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n > parallel {
			io.WriteString(w, `{}`)
			return
		}
		if n == parallel {
			close(all)
		}
		<-all
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)
	c := politeClient(2)
	var wg sync.WaitGroup
	for i := range parallel {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Get(context.Background(), srv.URL+"/x", ""); err != nil {
				t.Errorf("board %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
}

func TestRetryAfterValue(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Duration{
		"7":                             7 * time.Second,
		"":                              0,
		"soon":                          0,
		"-3":                            0,
		"Sat, 28 Nov 2026 12:00:30 GMT": 30 * time.Second,
		"Sat, 28 Nov 2026 11:59:00 GMT": 0,
	} {
		if got := retryAfter(v, now); got != want {
			t.Errorf("retryAfter(%q) = %s, want %s", v, got, want)
		}
	}
}
