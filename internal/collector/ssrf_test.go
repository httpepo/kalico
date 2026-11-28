package collector

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestIsPublicAddress(t *testing.T) {
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"8.8.8.8", true},
		{"2606:4700:4700::1111", true},
		{"127.0.0.1", false},
		{"::1", false},
		{"::ffff:127.0.0.1", false},
		{"10.1.2.3", false},
		{"172.16.5.4", false},
		{"192.168.0.1", false},
		{"100.100.1.1", false},
		{"169.254.169.254", false},
		{"fe80::1", false},
		{"fd00::1", false},
		{"0.0.0.0", false},
		{"::", false},
		{"224.0.0.1", false},
		{"0.1.2.3", false},
		{"192.0.0.8", false},
		{"198.18.0.1", false},
		{"240.0.0.1", false},
		{"64:ff9b::7f00:1", false},
		{"64:ff9b:1::a00:1", false},
		{"2002:7f00:1::1", false},
		{"2001:0:4136:e378::1", false},
	} {
		if got := isPublicAddress(netip.MustParseAddr(tc.addr)); got != tc.want {
			t.Errorf("isPublicAddress(%s) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

// Apply links come from third-party postings: the production client must not
// reach this machine or its network.
func TestPageRefusesPrivateAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("request reached %s", r.URL)
	}))
	defer srv.Close()
	c := NewClient(5*time.Second, "test")
	if _, _, err := c.Page(context.Background(), srv.URL); !errors.Is(err, ErrPrivateAddress) {
		t.Errorf("Page(%s) error = %v, want ErrPrivateAddress", srv.URL, err)
	}
}

// Global IPv6 addresses of this machine and its /64 neighbours pass
// isPublicAddress, but are still this machine and its network.
func TestRefuseNonPublicCoversLocalInterfaces(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		p, err := netip.ParsePrefix(a.String())
		if err != nil {
			continue
		}
		neighbour := p.Masked().Addr().Next()
		for _, ip := range []netip.Addr{p.Addr(), neighbour} {
			if !p.Contains(ip) {
				continue
			}
			if err := refuseNonPublic("tcp", netip.AddrPortFrom(ip, 80).String(), nil); !errors.Is(err, ErrPrivateAddress) {
				t.Errorf("refuseNonPublic(%s) = %v, want ErrPrivateAddress", ip, err)
			}
		}
	}
}

func TestPublicOnlyTransportIgnoresProxy(t *testing.T) {
	if publicOnlyTransport().Proxy != nil {
		t.Error("a proxy would resolve the target itself and bypass the address check")
	}
}
