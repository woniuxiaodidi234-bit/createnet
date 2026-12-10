package line

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/woniuxiaodidi234-bit/nettest/internal/tlspin"
)

func TestCheckDest(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	addr := srv.Listener.Addr().String()
	info, err := CheckDest(context.Background(), addr, "example.com") // httptest's certificate name
	if err != nil {
		t.Fatal(err)
	}
	if !info.NameMatch || info.ALPN != "h2" || info.RTT <= 0 {
		t.Errorf("info %+v", info)
	}
	if info, err := CheckDest(context.Background(), addr, "www.other.com"); err != nil || info.NameMatch {
		t.Errorf("other name: %+v %v", info, err)
	}

	old := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	old.TLS = &tls.Config{MaxVersion: tls.VersionTLS12}
	old.StartTLS()
	defer old.Close()
	if _, err := CheckDest(context.Background(), old.Listener.Addr().String(), "example.com"); err == nil {
		t.Error("TLS 1.2 target accepted")
	}
}

func TestIsPublic(t *testing.T) {
	for s, want := range map[string]bool{
		"1.1.1.1": true, "8.8.8.8": true, "2606:4700::1111": true, "::ffff:1.1.1.1": true,
		"10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false, "100.64.1.1": false,
		"127.0.0.1": false, "169.254.1.1": false, "198.18.0.1": false, "203.0.113.5": false,
		"fd00::1": false, "fe80::1": false, "::1": false, "2001:db8::1": false, "0.0.0.0": false,
	} {
		if got := IsPublic(netip.MustParseAddr(s)); got != want {
			t.Errorf("IsPublic(%s) = %v", s, got)
		}
	}
	for _, a := range LocalPublicAddrs() {
		if !IsPublic(a) {
			t.Errorf("LocalPublicAddrs returned %s", a)
		}
	}
}

func TestHubIP(t *testing.T) {
	answer := "203.0.113.9\n"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ip" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(answer))
	}))
	defer srv.Close()
	pin := tlspin.Pin(srv.Certificate())
	a, err := HubIP(context.Background(), srv.URL+"/", pin)
	if err != nil || a != netip.MustParseAddr("203.0.113.9") {
		t.Fatalf("HubIP = %v, %v", a, err)
	}
	if _, err := HubIP(context.Background(), srv.URL, "sha256//AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="); err == nil {
		t.Error("wrong pin accepted")
	}
	answer = "<html>"
	if _, err := HubIP(context.Background(), srv.URL, pin); err == nil {
		t.Error("non-IP answer accepted")
	}
}
