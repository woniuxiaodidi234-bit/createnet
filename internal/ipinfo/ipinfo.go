// Package ipinfo maps IP addresses to their origin ASN with the Team Cymru
// DNS interface and labels route hops (docs/03 section 14).
//
// This is the only external lookup nettest performs; the hub lets the user
// switch it off in the settings.
package ipinfo

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"

	"github.com/woniuxiaodidi234-bit/nettest/internal/settings"
)

// Info is the routing information of one IP.
type Info struct {
	ASN     int    `json:"asn"`
	ASName  string `json:"as_name"`
	Prefix  string `json:"prefix"`
	Country string `json:"country"`
}

// TXTResolver is the subset of *net.Resolver used here.
type TXTResolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("64:ff9b::/96"),
}

// Public reports whether ip is a globally routed unicast address, the only
// kind worth looking up.
func Public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range reserved {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// OriginName returns the Cymru origin query name of ip.
func OriginName(ip netip.Addr) string {
	ip = ip.Unmap()
	if ip.Is4() {
		b := ip.As4()
		return fmt.Sprintf("%d.%d.%d.%d.origin.asn.cymru.com", b[3], b[2], b[1], b[0])
	}
	b := ip.As16()
	var sb strings.Builder
	for i := 15; i >= 0; i-- {
		fmt.Fprintf(&sb, "%x.%x.", b[i]&0x0f, b[i]>>4)
	}
	sb.WriteString("origin6.asn.cymru.com")
	return sb.String()
}

func fields(txt string) []string {
	parts := strings.Split(strings.Trim(txt, `"`), "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

// ParseOrigin parses "4134 | 202.97.0.0/16 | CN | apnic | 2002-01-01".
// When several ASNs announce the prefix the first one is used.
func ParseOrigin(txt string) (Info, bool) {
	f := fields(txt)
	if len(f) < 3 {
		return Info{}, false
	}
	asns := strings.Fields(f[0])
	if len(asns) == 0 {
		return Info{}, false
	}
	asn, err := strconv.Atoi(asns[0])
	if err != nil || asn <= 0 {
		return Info{}, false
	}
	if _, err := netip.ParsePrefix(f[1]); err != nil {
		return Info{}, false
	}
	return Info{ASN: asn, Prefix: f[1], Country: f[2]}, true
}

// ParseASName parses "4134 | CN | apnic | 2002-01-01 | CHINANET-BACKBONE No.31,Jin-rong Street, CN".
func ParseASName(txt string) (string, bool) {
	f := fields(txt)
	if len(f) < 5 || f[4] == "" {
		return "", false
	}
	return strings.Join(f[4:], "|"), true
}

// Client performs lookups and caches AS names in memory.
type Client struct {
	R TXTResolver

	mu    sync.Mutex
	names map[int]string
}

// NewClient returns a client using the system resolver.
func NewClient() *Client { return &Client{R: net.DefaultResolver} }

func notFound(err error) bool {
	var de *net.DNSError
	return errors.As(err, &de) && de.IsNotFound
}

// Lookup returns the origin of ip. An address that nobody announces yields
// a zero Info and no error.
func (c *Client) Lookup(ctx context.Context, ip netip.Addr) (Info, error) {
	if !Public(ip) {
		return Info{}, nil
	}
	txts, err := c.R.LookupTXT(ctx, OriginName(ip))
	if notFound(err) {
		return Info{}, nil
	}
	if err != nil {
		return Info{}, err
	}
	best, bestBits := Info{}, -1
	for _, t := range txts {
		in, ok := ParseOrigin(t)
		if !ok {
			continue
		}
		if p, _ := netip.ParsePrefix(in.Prefix); p.Bits() > bestBits {
			best, bestBits = in, p.Bits()
		}
	}
	if best.ASN == 0 {
		return best, nil
	}
	best.ASName = c.asName(ctx, best.ASN)
	return best, nil
}

func (c *Client) asName(ctx context.Context, asn int) string {
	c.mu.Lock()
	name, ok := c.names[asn]
	c.mu.Unlock()
	if ok {
		return name
	}
	txts, err := c.R.LookupTXT(ctx, fmt.Sprintf("AS%d.asn.cymru.com", asn))
	if err != nil && !notFound(err) {
		return "" // transient: try again next time
	}
	for _, t := range txts {
		if n, ok := ParseASName(t); ok {
			name = n
			break
		}
	}
	c.mu.Lock()
	if c.names == nil {
		c.names = map[int]string{}
	}
	c.names[asn] = name
	c.mu.Unlock()
	return name
}

// Label returns the route label of a hop: prefix rules first, then the
// ASN table. "" when nothing matches.
func Label(ip string, asn int, rules []settings.RouteRule, asnLabels map[string]string) string {
	if addr, err := netip.ParseAddr(ip); err == nil {
		addr = addr.Unmap()
		bestBits, label := -1, ""
		for _, r := range rules {
			p, err := netip.ParsePrefix(r.Prefix)
			if err == nil && p.Contains(addr) && p.Bits() > bestBits {
				bestBits, label = p.Bits(), r.Label
			}
		}
		if label != "" {
			return label
		}
	}
	if asn > 0 {
		return asnLabels[strconv.Itoa(asn)]
	}
	return ""
}

// Summary joins the labels of a path in order, dropping blanks and
// consecutive repeats: "163骨干 → CN2".
func Summary(labels []string) string {
	var out []string
	for _, l := range labels {
		if l == "" || (len(out) > 0 && out[len(out)-1] == l) {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, " → ")
}
