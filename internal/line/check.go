package line

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/tlspin"
)

// DestInfo is what CheckDest found out about a REALITY handshake target.
type DestInfo struct {
	RTT       time.Duration // TCP connect + TLS handshake
	ALPN      string        // negotiated protocol, "h2" for most sites
	NameMatch bool          // the certificate covers the server name
}

// CheckDest connects to the REALITY handshake target the way REALITY
// will: it must speak TLS 1.3 for sni, or probes of the landing look
// wrong (docs/07 section 3).
func CheckDest(ctx context.Context, dest, sni string) (DestInfo, error) {
	var info DestInfo
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	d := tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 8 * time.Second},
		Config: &tls.Config{
			ServerName:         sni,
			MinVersion:         tls.VersionTLS13,
			NextProtos:         []string{"h2", "http/1.1"},
			InsecureSkipVerify: true, // only the TLS version matters here
		},
	}
	start := time.Now()
	c, err := d.DialContext(ctx, "tcp", dest)
	if err != nil {
		return info, fmt.Errorf("无法用 TLS 1.3 连接伪装目标 %s（%v）。REALITY 要求它支持 TLS 1.3，请用 --sni 换一个网站，或加 --no-check 跳过检查", dest, err)
	}
	defer c.Close()
	info.RTT = time.Since(start)
	st := c.(*tls.Conn).ConnectionState()
	info.ALPN = st.NegotiatedProtocol
	info.NameMatch = len(st.PeerCertificates) > 0 && st.PeerCertificates[0].VerifyHostname(sni) == nil
	return info, nil
}

// nonPublic are ranges that IsGlobalUnicast and IsPrivate let through but
// that are not reachable internet addresses.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"), // documentation
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001:db8::/32"),
}

// IsPublic reports whether a is an address other machines on the internet
// can connect to (barring firewalls).
func IsPublic(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	return !slices.ContainsFunc(nonPublic, func(p netip.Prefix) bool { return p.Contains(a) })
}

// LocalPublicAddrs lists the public addresses of this machine's network
// interfaces, IPv4 first.
func LocalPublicAddrs() []netip.Addr {
	addrs, _ := net.InterfaceAddrs()
	var v4, v6 []netip.Addr
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(n.IP)
		if !ok || !IsPublic(ip) {
			continue
		}
		if ip = ip.Unmap(); ip.Is4() {
			v4 = append(v4, ip)
		} else {
			v6 = append(v6, ip)
		}
	}
	return append(v4, v6...)
}

// HubIP asks the hub which address this machine connects from
// (GET /ip). It never goes through a proxy, which would change the answer.
func HubIP(ctx context.Context, hub, pin string) (netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 8 * time.Second}).DialContext,
		TLSHandshakeTimeout: 8 * time.Second,
		TLSClientConfig:     tlspin.ClientConfig(pin),
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(hub, "/")+"/ip", nil)
	if err != nil {
		return netip.Addr{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return netip.Addr{}, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 100))
	if resp.StatusCode != http.StatusOK {
		return netip.Addr{}, fmt.Errorf("汇总端返回 %s", resp.Status)
	}
	a, err := netip.ParseAddr(strings.TrimSpace(string(b)))
	if err != nil {
		return netip.Addr{}, fmt.Errorf("汇总端的回答不是 IP 地址: %q", b)
	}
	return a.Unmap(), nil
}
