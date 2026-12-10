package tlspin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPinnedClient(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	pin := Pin(srv.Certificate())
	if !strings.HasPrefix(pin, "sha256//") || len(pin) != len("sha256//")+44 {
		t.Fatalf("pin format %q", pin)
	}
	get := func(pin string) error {
		c := &http.Client{Transport: &http.Transport{TLSClientConfig: ClientConfig(pin)}}
		resp, err := c.Get(srv.URL)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := get(pin); err != nil {
		t.Fatalf("matching pin rejected: %v", err)
	}
	if err := get("sha256//AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="); err == nil || !strings.Contains(err.Error(), "指纹不匹配") {
		t.Fatalf("wrong pin accepted: %v", err)
	}
	if ClientConfig("") != nil {
		t.Fatal("empty pin must use normal CA validation")
	}
}
