//go:build linux

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/woniuxiaodidi234-bit/nettest/internal/line"
)

// TestMain keeps every test away from this machine's real gost files
// (wantedPorts reads /etc/gost/rawconf).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "nettest-gost-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	gostDir, gostHome = filepath.Join(dir, "etc-gost"), filepath.Join(dir, "root")
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// withGostDirs moves the gost files into a temporary directory.
func withGostDirs(t *testing.T) {
	t.Helper()
	oldDir, oldHome := gostDir, gostHome
	dir := t.TempDir()
	gostDir, gostHome = filepath.Join(dir, "etc-gost"), filepath.Join(dir, "root")
	t.Cleanup(func() { gostDir, gostHome = oldDir, oldHome })
}

func TestAskGostRule(t *testing.T) {
	var lists map[string][]string
	writeList := func(name string, peers []string) error {
		lists[name] = peers
		return nil
	}
	cases := []struct {
		name, input, want string
	}{
		{"plain, busy port re-asked", "1\n80\n10000\n1.2.3.4\n20000\n", "nonencrypt/10000#1.2.3.4#20000"},
		{"encrypt tls with cert check", "2\n1\ny\n32001\n1.2.3.4\nluodi.example.com\n12001\n", "encrypttls/32001#luodi.example.com#12001?secure=true"},
		{"encrypt ws", "2\n2\n32001\nzz2.example.com\n22001\n", "encryptws/32001#zz2.example.com#22001"},
		{"encrypt wss without cert", "2\n3\n\n32001\n1.2.3.4\n22001\n", "encryptwss/32001#1.2.3.4#22001"},
		{"decrypt to loopback", "3\n1\n12001\n\n22001\n", "decrypttls/12001#127.0.0.1#22001"},
		{"socks5", "4\n2\npw1\nuser\n1080\n", "socks/pw1#user#1080"},
		{"http", "4\n3\npw1\nuser\n8080\n", "http/pw1#user#8080"},
		{"load balancing", "5\n2\n10000\nips1\n1.1.1.1\n443\n\n2001:db8::2\n443\nn\n2\n", "peertls/10000#ips1#random"},
		{"cdn custom port", "6\n2\n10000\n104.16.1.1\n3\n8080\ncdn.example.com\n", "cdnws/10000#104.16.1.1:8080#cdn.example.com"},
		{"cdn plain 443", "6\n1\n10000\n104.16.1.1\n2\ncdn.example.com\n", "cdnno/10000#104.16.1.1:443#cdn.example.com"},
	}
	for _, c := range cases {
		lists = map[string][]string{}
		p, out := testPrompter(c.input)
		r, err := askGostRule(p, busy(80), writeList)
		if err != nil {
			t.Fatalf("%s: %v\n%s", c.name, err, out)
		}
		if r.Line() != c.want {
			t.Errorf("%s: %s", c.name, r.Line())
		}
		if c.name == "load balancing" && strings.Join(lists["ips1"], " ") != "1.1.1.1:443 [2001:db8::2]:443" {
			t.Errorf("list %v", lists)
		}
		if c.name == "plain, busy port re-asked" && !strings.Contains(out.String(), "80 端口已被占用") {
			t.Errorf("busy port not reported:\n%s", out)
		}
	}

	// ss: Enter takes the random password.
	p, _ := testPrompter("4\n1\n\n6\n8388\n")
	r, err := askGostRule(p, busy(), writeList)
	if err != nil || r.Kind != line.GostSS || r.D != "AEAD_CHACHA20_POLY1305" || len(r.S) != 16 || r.P != "8388" {
		t.Fatalf("ss: %+v %v", r, err)
	}

	// No more input: the question is cancelled, nothing is made.
	p, _ = testPrompter("1\n10000\n")
	if _, err := askGostRule(p, busy(), writeList); err == nil {
		t.Error("cut-off input accepted")
	}
}

func TestGostFiles(t *testing.T) {
	withGostDirs(t)
	if rs, err := loadGostRules(); err != nil || rs != nil {
		t.Fatalf("no rawconf: %v %v", rs, err)
	}
	rs := line.ParseGostRaw("decrypttls/12001#127.0.0.1#22001\nss/pw#aes-256-gcm#8388\n")
	if err := saveGostRules(rs); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(gostRawPath()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("rawconf mode: %v", err)
	}
	back, _ := loadGostRules()
	if line.GostRawText(back) != line.GostRawText(rs) {
		t.Errorf("round trip %v", back)
	}

	// tls decryption without a custom certificate gets a self-signed one.
	o, err := gostOptions(rs)
	if err != nil || !strings.HasPrefix(o.CertFile, gostSelfDir()) || !exists(o.KeyFile) {
		t.Fatalf("self-signed: %+v %v", o, err)
	}
	// A custom certificate in /root/gost_cert wins.
	_ = os.MkdirAll(gostCertDir(), 0o700)
	_ = os.WriteFile(filepath.Join(gostCertDir(), "cert.pem"), []byte("c"), 0o644)
	_ = os.WriteFile(filepath.Join(gostCertDir(), "key.pem"), []byte("k"), 0o600)
	if o, _ := gostOptions(rs); o.CertFile != filepath.Join(gostCertDir(), "cert.pem") || o.ListDir != gostHome {
		t.Errorf("custom: %+v", o)
	}

	// The rules' ports are line ports for the firewall.
	var got []string
	st := lineState{}
	for _, w := range st.wantedPorts() {
		got = append(got, w.spec())
	}
	if !slices.Equal(got, []string{"12001/tcp", "8388/tcp", "8388/udp"}) {
		t.Errorf("wanted %v", got)
	}

	if err := gostWriteList("ips1", []string{"1.1.1.1:443"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(gostListPath("ips1")); string(b) != "1.1.1.1:443\n" {
		t.Errorf("list %q", b)
	}
}

func TestGostHelpers(t *testing.T) {
	p, _ := testPrompter("\nx\nY\nno\n")
	if ok, err := askYes(p, "Q", true); err != nil || !ok {
		t.Errorf("default yes: %v %v", ok, err)
	}
	if ok, err := askYes(p, "Q", false); err != nil || !ok { // "x" re-asked, then Y
		t.Errorf("Y: %v %v", ok, err)
	}
	if ok, err := askYes(p, "Q", true); err != nil || ok {
		t.Errorf("no: %v %v", ok, err)
	}
	if n := padWidth("tls隧道", 10); n != "tls隧道   " {
		t.Errorf("pad %q", n)
	}
	if pw := randomGostPassword(); line.GostCheckPassword(pw) != nil || len(pw) != 16 {
		t.Errorf("password %q", pw)
	}
	if n := gostSelfName(); !strings.HasPrefix(n, "www.") || line.GostCheckHost(n) != nil {
		t.Errorf("name %q", n)
	}
}
