package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/time/rate"

	"github.com/httpepo/kalico/internal/job"
)

var (
	// ErrNotFound means the board/slug does not exist (HTTP 404).
	ErrNotFound = errors.New("not found")
	// ErrEmptyBoard is returned for empty responses that the documentation
	// says to treat as temporary failures, never as closed jobs (Ashby,
	// Workable).
	ErrEmptyBoard = errors.New("empty response, treated as a temporary failure")
	// ErrRateLimited is wrapped by answers refusing a request as too many.
	ErrRateLimited = errors.New("429 Too Many Requests")
	// ErrHostPaused marks a host left alone until the next run (see
	// RefusalPolicy): returned without a request, or wrapped with the
	// refusal that paused it.
	ErrHostPaused = errors.New("host paused until the next run")
	// ErrPrivateAddress is returned for connections to loopback, private,
	// link-local or other non-public addresses: links come from third-party
	// postings and must not reach this machine or its network.
	ErrPrivateAddress = errors.New("refusing a non-public address")
)

const (
	maxBody = 32 << 20
	// maxRetryAfter bounds the Retry-After values read, so huge ones cannot
	// overflow; any wait that long leaves the host alone for the run anyway.
	maxRetryAfter = 24 * time.Hour
)

// Default back-off on refusals. Workable's 429s of 28/11/2026 lasted hours
// and never asked for more than 30 s: five refusals in a run, after
// 10+20+40+80 s of back-off, are enough to stop asking until the next run.
const (
	refusalBackoff  = 10 * time.Second
	maxRefusals     = 5
	maxRefusalPause = 2 * time.Minute
)

// RefusalPolicy is how a client backs off a host that refuses requests as too
// many (HTTP 429). After a refusal every request to the host waits for
// Retry-After or Backoff, whichever is longer, Backoff doubling with each
// refusal of the run, in a row or not; MaxRefusals refusals, or a wait above
// MaxPause, leave the host alone until the client is rebuilt by the next run.
type RefusalPolicy struct {
	Backoff     time.Duration
	MaxRefusals int
	MaxPause    time.Duration
}

// Client is a polite HTTP client: per-host rate limits (x/time/rate), an
// honest User-Agent, bounded retries on 5xx honoring Retry-After and a
// per-host back-off on 429 (Refusals).
type Client struct {
	HTTP        *http.Client
	UserAgent   string
	DefaultRate float64            // requests per second per host
	HostRates   map[string]float64 // overrides per host
	Refusals    RefusalPolicy

	mu    sync.Mutex
	hosts map[string]*host
}

// NewClient builds a client with the given timeout and user agent.
func NewClient(timeout time.Duration, userAgent string) *Client {
	return &Client{
		HTTP:        &http.Client{Timeout: timeout, Transport: publicOnlyTransport()},
		UserAgent:   userAgent,
		DefaultRate: 5,
		HostRates:   map[string]float64{},
		Refusals:    RefusalPolicy{Backoff: refusalBackoff, MaxRefusals: maxRefusals, MaxPause: maxRefusalPause},
		hosts:       map[string]*host{},
	}
}

// nonPublicPrefixes are global-unicast ranges that are not the public
// internet (IANA special-purpose) or that tunnel an embedded IPv4 address
// past the checks (NAT64, 6to4, Teredo).
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT, Tailscale
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2002::/16"),
}

// publicOnlyTransport checks the resolved IP of every connection, so the
// first request, each redirect and DNS rebinding are all covered.
func publicOnlyTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil // a proxy would resolve the target itself, past the check
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: refuseNonPublic}
	t.DialContext = d.DialContext
	return t
}

func refuseNonPublic(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := ap.Addr().Unmap()
	if !isPublicAddress(ip) || onLocalNetwork(ip) {
		return fmt.Errorf("%w: %s", ErrPrivateAddress, ip)
	}
	return nil
}

// onLocalNetwork reports whether ip belongs to this machine or a network it
// is attached to: its global IPv6 addresses and their /64 pass
// isPublicAddress. Interfaces are read on each dial, as they change; an
// unreadable list refuses the connection.
func onLocalNetwork(ip netip.Addr) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return true
	}
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Masked().Contains(ip) {
			return true
		}
	}
	return false
}

func isPublicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// SetRate sets the rate limit of a host.
func (c *Client) SetRate(host string, perSecond float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.HostRates[host] = perSecond
	delete(c.hosts, host)
}

func (c *Client) host(name string) *host {
	c.mu.Lock()
	defer c.mu.Unlock()
	if h, ok := c.hosts[name]; ok {
		return h
	}
	r := c.DefaultRate
	if v, ok := c.HostRates[name]; ok {
		r = v
	}
	h := &host{limiter: rate.NewLimiter(rate.Limit(r), max(int(r), 1)), policy: c.Refusals}
	c.hosts[name] = h
	return h
}

// host is what a client knows of one host during a run.
type host struct {
	limiter *rate.Limiter
	policy  RefusalPolicy

	mu          sync.Mutex
	until       time.Time // no request before this time
	refusals    int       // this run
	lastRefusal time.Time
	paused      bool // no more requests this run
}

// wait blocks until the host may get a request: its rate limit and any pause
// after a refusal. A request whose turn falls in a pause takes a new turn
// after it, so the requests stay spaced instead of leaving together when the
// pause ends. It returns ErrHostPaused once the host is left alone.
func (h *host) wait(ctx context.Context) error {
	for {
		if err := h.holdOff(ctx); err != nil {
			return err
		}
		if err := h.limiter.Wait(ctx); err != nil {
			return err
		}
		pause, err := h.pause()
		if err != nil || pause <= 0 {
			return err
		}
	}
}

// holdOff sleeps through the pause after a refusal.
func (h *host) holdOff(ctx context.Context) error {
	for {
		pause, err := h.pause()
		if err != nil || pause <= 0 {
			return err
		}
		if err := sleep(ctx, pause); err != nil {
			return err
		}
	}
}

func (h *host) pause() (time.Duration, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.paused {
		return 0, ErrHostPaused
	}
	return time.Until(h.until), nil
}

// refused records a 429 answer to a request sent at sent and pauses the host.
// A request sent before the previous refusal was already in flight: its
// answer is that same refusal, not one more. It reports whether the host is
// now left alone for the run.
func (h *host) refused(sent time.Time, retryAfter time.Duration) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.paused || sent.Before(h.lastRefusal) {
		return h.paused
	}
	h.refusals++
	h.lastRefusal = time.Now()
	wait := max(retryAfter, h.policy.Backoff<<(h.refusals-1))
	if h.refusals >= h.policy.MaxRefusals || wait > h.policy.MaxPause {
		h.paused = true
		return true
	}
	h.until = h.lastRefusal.Add(wait)
	return false
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Get fetches a URL and returns its body. 404 maps to ErrNotFound; a 429
// wraps ErrRateLimited and backs the host off (Client.Refusals).
func (c *Client) Get(ctx context.Context, rawURL, accept string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	h := c.host(u.Host)
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := h.wait(ctx); err != nil {
			return nil, err
		}
		sent := time.Now()
		body, retryAfter, err := c.do(ctx, rawURL, accept)
		if errors.Is(err, ErrRateLimited) {
			if h.refused(sent, retryAfter) {
				return nil, fmt.Errorf("%w; %w", err, ErrHostPaused)
			}
			lastErr = err
			continue
		}
		if err == nil || errors.Is(err, ErrNotFound) || retryAfter < 0 {
			return body, err
		}
		lastErr = err
		if retryAfter == 0 {
			retryAfter = time.Duration(1+attempt*2) * time.Second
		}
		if err := sleep(ctx, retryAfter); err != nil {
			return nil, err
		}
	}
	return nil, lastErr
}

// retryAfter reads a Retry-After header: seconds or an HTTP date.
func retryAfter(v string, now time.Time) time.Duration {
	if s, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
		if s > int(maxRetryAfter/time.Second) {
			return maxRetryAfter
		}
		return max(time.Duration(s)*time.Second, 0)
	}
	if t, err := http.ParseTime(v); err == nil {
		return min(max(t.Sub(now), 0), maxRetryAfter)
	}
	return 0
}

// do performs one request. retryAfter < 0 means "do not retry".
func (c *Client) do(ctx context.Context, rawURL, accept string) ([]byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, -1, err
	}
	req.Header.Set("User-Agent", c.UserAgent)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, -1, ctx.Err()
		}
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, 0, err
	}
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return nil, -1, ErrNotFound
	case resp.StatusCode == http.StatusTooManyRequests:
		wait := retryAfter(resp.Header.Get("Retry-After"), time.Now())
		if wait > 0 {
			return nil, wait, fmt.Errorf("GET %s: %w (retry after %s)", rawURL, ErrRateLimited, wait)
		}
		return nil, 0, fmt.Errorf("GET %s: %w", rawURL, ErrRateLimited)
	case resp.StatusCode >= 500:
		wait := time.Duration(0)
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
			wait = time.Duration(s) * time.Second
			if wait > 30*time.Second {
				return nil, -1, fmt.Errorf("GET %s: %s (retry after %s)", rawURL, resp.Status, wait)
			}
		}
		return nil, wait, fmt.Errorf("GET %s: %s", rawURL, resp.Status)
	case resp.StatusCode >= 400:
		return nil, -1, &StatusError{URL: rawURL, Status: resp.Status, Code: resp.StatusCode}
	}
	return body, 0, nil
}

// StatusError is a client-error answer (4xx other than 404/410/429): the
// request itself was refused, so retrying it changes nothing.
type StatusError struct {
	URL, Status string
	Code        int
}

func (e *StatusError) Error() string { return "GET " + e.URL + ": " + e.Status }

// GetJSON fetches and decodes a JSON document.
func (c *Client) GetJSON(ctx context.Context, rawURL string, v any) error {
	body, err := c.Get(ctx, rawURL, "application/json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf")), v); err != nil {
		return fmt.Errorf("GET %s: decode: %w", rawURL, err)
	}
	return nil
}

// Page fetches an HTML page, following redirects, and returns the final URL
// with at most 3 MB of the body. The final URL is returned even on HTTP
// errors (a redirect may already have landed on an ATS).
func (c *Client) Page(ctx context.Context, rawURL string) (string, []byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", nil, err
	}
	if err := c.host(u.Host).wait(ctx); err != nil {
		return "", nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("User-Agent", c.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8")
	// Stop at the first redirect into a whitelisted ATS: its URL is all the
	// engine needs, the form page itself is not fetched.
	client := *c.HTTP
	ats := ""
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if ok, _ := job.HostStatus(next.URL.String()); ok {
			ats = next.URL.String()
			return http.ErrUseLastResponse
		}
		return nil
	}
	resp, err := client.Do(req)
	if ats != "" {
		if err == nil {
			resp.Body.Close()
		}
		return ats, nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	final := resp.Request.URL.String()
	if resp.StatusCode >= 400 {
		return final, nil, fmt.Errorf("%s: HTTP %d", rawURL, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 3<<20))
	return final, body, err
}

// parseTime understands the date formats used by the sources. dateOnly is
// true when the value carries no time of day.
func parseTime(s string) (t time.Time, dateOnly bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05 MST", "2006-01-02 15:04:05 -0700",
		"2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05", "2006-01-02 15:04:05", time.RFC1123Z, time.RFC1123,
		"Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, false
		}
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// unixSeconds converts epoch seconds (or milliseconds) to time.
func unixSeconds(v int64) time.Time {
	switch {
	case v <= 0:
		return time.Time{}
	case v > 1e12:
		return time.UnixMilli(v)
	default:
		return time.Unix(v, 0)
	}
}
