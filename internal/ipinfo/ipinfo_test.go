package ipinfo

import (
	"context"
	"net"
	"net/netip"
	"testing"

	"github.com/woniuxiaodidi234-bit/nettest/internal/settings"
)

type fakeTXT map[string][]string

func (f fakeTXT) LookupTXT(_ context.Context, name string) ([]string, error) {
	if v, ok := f[name]; ok {
		return v, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

func TestOriginName(t *testing.T) {
	if got := OriginName(netip.MustParseAddr("202.97.1.2")); got != "2.1.97.202.origin.asn.cymru.com" {
		t.Fatalf("v4 name %q", got)
	}
	got := OriginName(netip.MustParseAddr("2001:db8::1"))
	want := "1.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2.origin6.asn.cymru.com"
	if got != want {
		t.Fatalf("v6 name\n got %q\nwant %q", got, want)
	}
}

func TestPublic(t *testing.T) {
	for ip, want := range map[string]bool{
		"8.8.8.8": true, "10.0.0.1": false, "192.168.1.1": false, "100.64.1.1": false,
		"127.0.0.1": false, "169.254.1.1": false, "2400:3200::1": true, "fd00::1": false, "::1": false,
	} {
		if got := Public(netip.MustParseAddr(ip)); got != want {
			t.Errorf("Public(%s) = %v", ip, got)
		}
	}
}

func TestLookup(t *testing.T) {
	c := &Client{R: fakeTXT{
		"2.1.97.202.origin.asn.cymru.com": {"4134 | 202.97.0.0/16 | CN | apnic | 2002-01-01", "4134 | 202.97.0.0/18 | CN | apnic | 2002-01-01"},
		"AS4134.asn.cymru.com":            {"4134 | CN | apnic | 2002-01-01 | CHINANET-BACKBONE No.31,Jin-rong Street, CN"},
	}}
	in, err := c.Lookup(context.Background(), netip.MustParseAddr("202.97.1.2"))
	if err != nil {
		t.Fatal(err)
	}
	if in.ASN != 4134 || in.Prefix != "202.97.0.0/18" || in.Country != "CN" || in.ASName != "CHINANET-BACKBONE No.31,Jin-rong Street, CN" {
		t.Fatalf("unexpected %+v", in)
	}
	in, err = c.Lookup(context.Background(), netip.MustParseAddr("9.9.9.9"))
	if err != nil || in.ASN != 0 {
		t.Fatalf("unannounced: %+v %v", in, err)
	}
	in, err = c.Lookup(context.Background(), netip.MustParseAddr("10.1.1.1"))
	if err != nil || in.ASN != 0 {
		t.Fatalf("private: %+v %v", in, err)
	}
}

func TestLabelAndSummary(t *testing.T) {
	s := settings.Default()
	if got := Label("59.43.1.1", 4134, s.RouteRules, s.ASNLabels); got != "CN2" {
		t.Fatalf("prefix rule: %q", got)
	}
	if got := Label("1.2.3.4", 4809, s.RouteRules, s.ASNLabels); got != "CN2" {
		t.Fatalf("asn rule: %q", got)
	}
	if got := Label("1.2.3.4", 13335, s.RouteRules, s.ASNLabels); got != "" {
		t.Fatalf("no rule: %q", got)
	}
	if got := Summary([]string{"", "163骨干", "163骨干", "", "CN2", "CN2"}); got != "163骨干 → CN2" {
		t.Fatalf("summary %q", got)
	}
}
