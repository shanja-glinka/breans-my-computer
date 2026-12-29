package netguard

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// ErrRefused is the error of a dial whose connected address the policy refused. Callers test
// it with errors.Is; its text is never shown to a user.
var ErrRefused = errors.New("outbound address refused")

// deniedPrefixes lists the ranges an outbound connection must not be in (R9). It is built per
// call so the package holds no mutable global.
func deniedPrefixes() []netip.Prefix {
	list := []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"::/96", "::1/128", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001:db8::/32", "fc00::/7", "fe80::/10", "ff00::/8",
	}
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// Allowed reports whether a machine at ip may be dialed. IPv4-mapped IPv6 is unmapped first;
// a 6to4 address (2002::/16) is judged by the IPv4 address it embeds; an address with a zone,
// the unspecified address and the zero address are refused.
func Allowed(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.Zone() != "" || ip.IsUnspecified() {
		return false
	}
	if ip.Is6() && netip.MustParsePrefix("2002::/16").Contains(ip) {
		b := ip.As16()
		if !Allowed(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})) {
			return false
		}
	}
	for _, p := range deniedPrefixes() {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// Dialer returns a net.Dialer that gives up a connect after timeout and checks the address
// actually being connected with Allowed. The check runs after name resolution, so a name that
// resolves to a private address is refused too. allowPrivate lifts the check for development.
func Dialer(timeout time.Duration, allowPrivate bool) *net.Dialer {
	return &net.Dialer{Timeout: timeout, Control: control(allowPrivate)}
}

// control is the net.Dialer hook that refuses a connection to an address the policy stops.
func control(allowPrivate bool) func(network, address string, c syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		if allowPrivate {
			return nil
		}
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !Allowed(ap.Addr()) {
			return ErrRefused
		}
		return nil
	}
}

// Transport returns an HTTP transport that never uses a proxy from the environment and connects
// only through Dialer(timeout, allowPrivate), so the address of every connection is checked,
// TLS included. Otherwise it is a clone of http.DefaultTransport. Transport does not stop
// redirects: an http.Client over it follows a redirect to another address, and each new
// connection is checked, but callers that talk to external hosts must use Client, which
// returns the 3xx response instead.
func Transport(timeout time.Duration, allowPrivate bool) *http.Transport {
	var t *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		t = base.Clone()
	} else {
		t = &http.Transport{}
	}
	t.Proxy = nil
	t.DialContext = Dialer(timeout, allowPrivate).DialContext
	// Both TLS hooks of a cloned transport would dial past the address check.
	t.DialTLSContext = nil
	t.DialTLS = nil //nolint:staticcheck // the deprecated hook is cleared exactly because a clone may carry it
	return t
}

// Client returns an HTTP client over Transport(timeout, allowPrivate). Its timeout bounds one
// whole exchange, and it does not follow redirects: a 3xx response goes back to the caller,
// which decides whether a new address is worth asking for.
func Client(timeout time.Duration, allowPrivate bool) *http.Client {
	return &http.Client{
		Transport:     Transport(timeout, allowPrivate),
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
