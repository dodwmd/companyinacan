package outhook

import (
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/dodwmd/companyinacan/core/server/netguard"
)

// Timeouts of one delivery.
const (
	requestTimeout = 5 * time.Second
	dialTimeout    = 3 * time.Second
	// maxURL bounds a subscription's address.
	maxURL = 500
)

var (
	errAddress = errors.New("destination is not a public address")

	// azureWire is Azure's platform endpoint: a public-looking address that only a VM can reach.
	azureWire  = netip.MustParseAddr("168.63.129.16")
	globalV6   = netip.MustParsePrefix("2000::/3")
	nat64      = netip.MustParsePrefix("64:ff9b::/96")
	localNames = []string{"localhost", "local", "internal", "svc", "cluster.local", "lan", "home.arpa", "localdomain"}
)

// guard decides which addresses a webhook may connect to.
type guard struct{ deny []netip.Addr }

// newGuard refuses the given addresses (the server's own) and those of its interfaces as well.
func newGuard(own []string) guard {
	var g guard
	add := func(s string) {
		if a, err := netip.ParseAddr(s); err == nil {
			g.deny = append(g.deny, a.Unmap())
		}
	}
	for _, s := range own {
		add(s)
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok {
				add(n.IP.String())
			}
		}
	}
	return g
}

// allows reports whether ip is a public address that is neither this server's nor a cloud's.
func (g guard) allows(ip netip.Addr) bool {
	if ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !netguard.Public(ip) {
		return false
	}
	if ip.Is6() {
		if nat64.Contains(ip) {
			b := ip.As16()
			ip = netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
		} else if !globalV6.Contains(ip) {
			return false
		}
	}
	return ip != azureWire && !slices.Contains(g.deny, ip)
}

// control is the net.Dialer hook: it sees the address actually being connected to, after name
// resolution, so a name that resolves differently the second time (DNS rebinding) does not help.
func (g guard) control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || ap.Port() != 443 || !g.allows(ap.Addr()) {
		return errAddress
	}
	return nil
}

// client posts to outside addresses: no proxy (it would connect on our behalf, past the guard), no
// redirects, no connection reuse, TLS verified, and bounded in time.
func (g guard) client() *http.Client {
	return &http.Client{
		Timeout:       requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:                  nil,
			DialContext:            (&net.Dialer{Timeout: dialTimeout, Control: g.control}).DialContext,
			DisableKeepAlives:      true,
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:    dialTimeout,
			ResponseHeaderTimeout:  requestTimeout,
			MaxResponseHeaderBytes: 8 << 10,
		},
	}
}

// parseURL checks what can be told of an address without connecting: https on port 443, a public
// looking host name, no credentials. Where the name leads is checked at every connection.
func parseURL(raw string) (*url.URL, bool) {
	if len(raw) > maxURL || strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return nil, false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	labels := strings.Split(host, ".")
	if len(labels) < 2 || slices.Contains(labels, "") || strings.ContainsAny(host, ":%") {
		return nil, false
	}
	// An address instead of a name, in any of its spellings, ends in a number.
	if last := labels[len(labels)-1]; strings.Trim(last, "0123456789") == "" || strings.HasPrefix(last, "0x") {
		return nil, false
	}
	for _, n := range localNames {
		if host == n || strings.HasSuffix(host, "."+n) {
			return nil, false
		}
	}
	return u, true
}
