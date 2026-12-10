package cli

import (
	"net"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/woniuxiaodidi234-bit/nettest/internal/forward"
)

func TestLoopsBack(t *testing.T) {
	cases := []struct {
		target string
		want   bool
	}{
		{"127.0.0.1:443", true},
		{"[::1]:443", true},
		{"0.0.0.0:443", true},
		{"127.0.0.1:444", false},
		{"1.2.3.4:443", false},
		{"localhost:443", false}, // names are not resolved here
	}
	for _, c := range cases {
		if got := loopsBack(forward.Rule{Port: 443, Target: c.target}); got != c.want {
			t.Errorf("%s: %v", c.target, got)
		}
	}
}

func TestPortFree(t *testing.T) {
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	if err := portFree(forward.Rule{Port: port, TCP: true}); err == nil {
		t.Error("busy TCP port reported free")
	}
	u, err := net.ListenPacket("udp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	uport := u.LocalAddr().(*net.UDPAddr).Port
	if err := portFree(forward.Rule{Port: uport, UDP: true}); err == nil {
		t.Error("busy UDP port reported free")
	}
	// The UDP port's TCP side is (almost always) free.
	if err := portFree(forward.Rule{Port: uport, TCP: true}); err != nil {
		t.Logf("TCP %s: %v", strconv.Itoa(uport), err)
	}
}

func TestLoadForwardConfigMissing(t *testing.T) {
	cfg, err := loadForwardConfig(filepath.Join(t.TempDir(), "none.json"))
	if err != nil || len(cfg.Rules) != 0 {
		t.Errorf("missing file: %v %+v", err, cfg)
	}
}
