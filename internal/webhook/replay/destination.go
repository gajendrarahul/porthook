package replay

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

var (
	// ErrDestination means that a URL cannot be used at all.
	ErrDestination = errors.New("unusable destination")
	// ErrBlocked means that a destination is never allowed.
	ErrBlocked = errors.New("this destination is blocked")
	// ErrNotApproved means that the user has to approve a destination first.
	ErrNotApproved = errors.New("this destination is not on your own machine and has not been approved")
)

// Resolver finds the addresses of a host. *net.Resolver implements it.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// blockedPrefixes are never legitimate webhook receivers. Some reach cloud
// metadata services; others hide an IPv4 address inside an IPv6 one, which
// would avoid the checks on it.
var blockedPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"100.100.100.200/32", // Alibaba Cloud metadata
		"168.63.129.16/32",   // Azure platform services
		"fd00:ec2::/32",      // AWS metadata
		"fd20:ce::254/128",   // Google Cloud metadata
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/32", "2001:db8::/32", "2002::/16",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

func blocked(a netip.Addr) bool {
	return a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() ||
		slices.ContainsFunc(blockedPrefixes, func(p netip.Prefix) bool { return p.Contains(a) })
}

// destination is a checked place to send to.
type destination struct {
	scheme, host string // host includes any port
	port         uint16
	addrs        []netip.Addr
	local        bool // every address is loopback
}

// ParseURL checks the form of a destination without looking it up.
func ParseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		// url.Error repeats the input, which may contain a password.
		return nil, fmt.Errorf("%w: it is not a valid URL", ErrDestination)
	}
	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, fmt.Errorf("%w: it must start with http:// or https://", ErrDestination)
	case u.Hostname() == "":
		return nil, fmt.Errorf("%w: it has no host", ErrDestination)
	case u.User != nil:
		return nil, fmt.Errorf("%w: it must not contain a user name or password; use a header instead", ErrDestination)
	}
	return u, nil
}

// resolve looks a host up once and checks every address it has. Connections
// are later made only to these addresses, so a DNS answer that changes in the
// meantime has no effect.
func resolve(ctx context.Context, r Resolver, u *url.URL) (destination, error) {
	d := destination{scheme: u.Scheme, host: u.Host, port: 80, local: true}
	if u.Scheme == "https" {
		d.port = 443
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return d, fmt.Errorf("%w: port %s is out of range", ErrDestination, p)
		}
		d.port = uint16(n)
	}
	host := u.Hostname()
	if a, err := netip.ParseAddr(host); err == nil {
		d.addrs = []netip.Addr{a}
	} else if d.addrs, err = r.LookupNetIP(ctx, "ip", host); err != nil {
		return d, fmt.Errorf("find the address of %s: %w", host, err)
	}
	if len(d.addrs) == 0 {
		return d, fmt.Errorf("%w: %s has no address", ErrDestination, host)
	}
	for i, a := range d.addrs {
		a = a.Unmap().WithZone("")
		d.addrs[i] = a
		if !a.IsLoopback() {
			d.local = false
			if blocked(a) {
				return d, fmt.Errorf("%w: %s is %s, a special address that webhooks should not go to", ErrBlocked, host, a)
			}
		}
	}
	return d, nil
}

// sameHost compares host names as DNS does.
func sameHost(a, b string) bool {
	return strings.EqualFold(strings.TrimSuffix(a, "."), strings.TrimSuffix(b, "."))
}
