package line

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCloudflare serves the three calls Present makes.
func fakeCloudflare(t *testing.T, check func(*http.Request)) (*httptest.Server, *[]string) {
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		check(r)
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()
		res := map[string]any{"success": true, "errors": []any{}}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/zones":
			if r.URL.Query().Get("name") == "example.com" {
				res["result"] = []map[string]string{{"id": "zone1"}}
			} else {
				res["result"] = []any{}
			}
		case r.Method == http.MethodPost && r.URL.Path == "/zones/zone1/dns_records":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["type"] != "TXT" || body["name"] != "_acme-challenge.a.example.com" || body["content"] != "v1" {
				t.Errorf("record %v", body)
			}
			res["result"] = map[string]string{"id": "rec1"}
		case r.Method == http.MethodDelete && r.URL.Path == "/zones/zone1/dns_records/rec1":
			res["result"] = map[string]string{"id": "rec1"}
		default:
			res = map[string]any{"success": false, "errors": []map[string]string{{"message": "not found"}}}
			w.WriteHeader(http.StatusNotFound)
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestCloudflare(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Global API Key.
	srv, calls := fakeCloudflare(t, func(r *http.Request) {
		if r.Header.Get("X-Auth-Email") != "me@example.com" || r.Header.Get("X-Auth-Key") != "k1" || r.Header.Get("Authorization") != "" {
			t.Errorf("headers %v", r.Header)
		}
	})
	cf := Cloudflare{Email: "me@example.com", Key: "k1", API: srv.URL}
	cleanup, err := cf.Present(ctx, "_acme-challenge.a.example.com", "v1")
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	want := "GET /zones?name=_acme-challenge.a.example.com GET /zones?name=a.example.com GET /zones?name=example.com POST /zones/zone1/dns_records DELETE /zones/zone1/dns_records/rec1"
	if got := strings.Join(*calls, " "); got != want {
		t.Errorf("calls\n %s\nwant\n %s", got, want)
	}

	// API token.
	srv, _ = fakeCloudflare(t, func(r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("X-Auth-Key") != "" {
			t.Errorf("headers %v", r.Header)
		}
	})
	if _, err := (Cloudflare{Key: "tok", API: srv.URL}).Present(ctx, "_acme-challenge.a.example.com", "v1"); err != nil {
		t.Fatal(err)
	}

	// A domain the account does not have.
	if _, err := (Cloudflare{Key: "tok", API: srv.URL}).Present(ctx, "_acme-challenge.other.org", "v1"); err == nil || !strings.Contains(err.Error(), "other.org") {
		t.Errorf("unknown zone: %v", err)
	}
}

func TestCertInfo(t *testing.T) {
	c, k, err := NewCertificate("a.example.com")
	if err != nil {
		t.Fatal(err)
	}
	names, until, err := CertInfo(c, k)
	if err != nil || len(names) == 0 || names[0] != "a.example.com" || until.Before(time.Now()) {
		t.Fatalf("%v %v %v", names, until, err)
	}
	_, k2, _ := NewCertificate("b.example.com")
	if _, _, err := CertInfo(c, k2); err == nil {
		t.Error("mismatched key accepted")
	}
	if _, _, err := CertInfo([]byte("x"), nil); err == nil {
		t.Error("garbage accepted")
	}
	acct, _ := NewACMEKey()
	b, _ := KeyPEM(acct)
	if back, err := ParseKeyPEM(b); err != nil || !acct.Equal(back) {
		t.Errorf("key round trip: %v", err)
	}
	if _, _, err := IssueCert(context.Background(), CertRequest{Domain: "1.2.3.4", AccountKey: acct}); err == nil {
		t.Error("IP address accepted as domain")
	}
}

// TestIssueCertACME runs a real ACME order against a test CA such as
// pebble (docs/07 section 9) when NETTEST_ACME_DIR names its directory:
//
//	NETTEST_ACME_DIR=https://10.78.0.5:14000/dir NETTEST_ACME_DOMAIN=acme.nettest.test \
//	NETTEST_ACME_HTTP=:5002 go test ./internal/line -run ACME
//
// The CA must resolve the domain to this machine and reach NETTEST_ACME_HTTP.
// With NETTEST_ACME_DNS_API (the management address of
// pebble-challtestsrv, which pebble uses as its DNS server) the order is
// proved with dns-01 instead.
func TestIssueCertACME(t *testing.T) {
	dir := os.Getenv("NETTEST_ACME_DIR")
	if dir == "" {
		t.Skip("NETTEST_ACME_DIR not set")
	}
	acct, err := NewACMEKey()
	if err != nil {
		t.Fatal(err)
	}
	var logs []string
	var dns DNSProvider
	if u := os.Getenv("NETTEST_ACME_DNS_API"); u != "" {
		dns = challTestDNS(u) // dns-01 through pebble-challtestsrv
	}
	certPEM, keyPEM, err := IssueCert(context.Background(), CertRequest{
		DNS:        dns,
		DNSWait:    func(context.Context, string, string) {},
		Directory:  dir,
		Domain:     os.Getenv("NETTEST_ACME_DOMAIN"),
		AccountKey: acct,
		HTTPAddr:   os.Getenv("NETTEST_ACME_HTTP"),
		HTTPClient: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}, // the test CA's own certificate
		Log:        func(s string) { logs = append(logs, s) },
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(logs, "\n"))
	}
	names, until, err := CertInfo(certPEM, keyPEM)
	if err != nil || len(names) != 1 || names[0] != os.Getenv("NETTEST_ACME_DOMAIN") || until.Before(time.Now()) {
		t.Fatalf("certificate %v %v %v", names, until, err)
	}
	t.Logf("issued for %v until %v; %d PEM bytes; log: %s", names, until, len(certPEM), strings.Join(logs, " | "))
}

// challTestDNS sets TXT records in pebble-challtestsrv.
type challTestDNS string

func (u challTestDNS) Present(ctx context.Context, fqdn, value string) (func(), error) {
	post := func(path string, body map[string]string) error {
		b, _ := json.Marshal(body)
		resp, err := http.Post(string(u)+path, "application/json", strings.NewReader(string(b)))
		if err != nil {
			return err
		}
		resp.Body.Close()
		return nil
	}
	if err := post("/set-txt", map[string]string{"host": fqdn + ".", "value": value}); err != nil {
		return nil, err
	}
	return func() { _ = post("/clear-txt", map[string]string{"host": fqdn + "."}) }, nil
}
