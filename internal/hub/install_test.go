package hub

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanHubURL(t *testing.T) {
	good := map[string]string{
		"https://1.2.3.4:9480":      "https://1.2.3.4:9480",
		"https://1.2.3.4:9480/":     "https://1.2.3.4:9480",
		" http://hub.example.com ":  "http://hub.example.com",
		"https://[2001:db8::1]:943": "https://[2001:db8::1]:943",
	}
	for in, want := range good {
		got, err := cleanHubURL(in)
		if err != nil || got != want {
			t.Errorf("cleanHubURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "1.2.3.4:9480", "ftp://1.2.3.4", "https://a'b.com", "https://x.com/path",
		"https://u:p@x.com", "https://x.com?q=1", "https://x.com:0", "https://x.com:99999",
		"https://$(id).com", "https://x.com#f",
	} {
		if got, err := cleanHubURL(in); err == nil {
			t.Errorf("cleanHubURL(%q) = %q, want error", in, got)
		}
	}
}

func TestDefaultDistDir(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	pkg := filepath.Join(root, "pkg")
	exe := filepath.Join(pkg, "nettest")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	// Neither exists: <data>/dist.
	if got := defaultDistDir(data, exe); got != filepath.Join(data, "dist") {
		t.Errorf("nothing present: got %q", got)
	}
	if got := defaultDistDir(data, ""); got != filepath.Join(data, "dist") {
		t.Errorf("unknown executable: got %q", got)
	}
	// Tarball layout: dist next to the executable.
	if err := os.MkdirAll(filepath.Join(pkg, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := defaultDistDir(data, exe); got != filepath.Join(pkg, "dist") {
		t.Errorf("tarball layout: got %q", got)
	}
	// Through a symlink to the executable (e.g. /usr/local/bin/nettest).
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "bin", "nettest")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err == nil && os.Symlink(exe, link) == nil {
		if got := defaultDistDir(data, link); got != filepath.Join(pkg, "dist") {
			t.Errorf("symlinked executable: got %q", got)
		}
	}
	// <data>/dist wins once it exists.
	if err := os.MkdirAll(filepath.Join(data, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := defaultDistDir(data, exe); got != filepath.Join(data, "dist") {
		t.Errorf("data dist present: got %q", got)
	}
}

func TestInstallEndpoints(t *testing.T) {
	th := startHub(t, t.TempDir())
	var p created
	th.mustAdmin("POST", "/api/probes", map[string]any{"name": "中转", "role": "relay", "listen_port": 20001}, &p)
	tok := th.probeToken(p.ID)

	var info installInfo
	th.mustAdmin("GET", fmt.Sprintf("/api/probes/%d/install?hub=https://1.2.3.4:9480/", p.ID), nil, &info)
	if info.Hub != "https://1.2.3.4:9480" || info.Token != tok || info.Pin != "" {
		t.Errorf("info %+v", info)
	}
	if !strings.Contains(info.Unix, "https://1.2.3.4:9480/install.sh?t="+tok) || strings.Contains(info.Unix, "pinnedpubkey") {
		t.Errorf("unix command %q", info.Unix)
	}
	if !strings.Contains(info.Windows, "--listen-port 20001") || !strings.Contains(info.Manual, "--token '"+tok+"'") {
		t.Errorf("commands %q / %q", info.Windows, info.Manual)
	}
	if len(info.Downloads) != len(ReleaseTargets) || info.DistMissing != len(ReleaseTargets) || len(info.Warnings) != 2 {
		t.Errorf("downloads %d missing %d warnings %v", len(info.Downloads), info.DistMissing, info.Warnings)
	}
	if code := th.admin("GET", fmt.Sprintf("/api/probes/%d/install?hub=https://a'b", p.ID), nil, nil); code != http.StatusBadRequest {
		t.Errorf("bad hub: %d", code)
	}
	if code := th.admin("GET", "/api/probes/999/install", nil, nil); code != http.StatusNotFound {
		t.Errorf("missing probe: %d", code)
	}

	get := func(path string) (int, string) {
		resp, err := http.Get(th.base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, script := get("/install.sh?t=" + tok)
	if code != 200 || !strings.Contains(script, "HUB='"+th.base+"'") || !strings.Contains(script, "TOKEN='"+tok+"'") ||
		!strings.Contains(script, "LISTEN_PORT=20001") {
		t.Fatalf("script %d:\n%s", code, script)
	}
	_, bad := get("/install.sh?t=nope")
	if !strings.Contains(bad, "exit 1") || strings.Contains(bad, "TOKEN=") {
		t.Errorf("invalid token script:\n%s", bad)
	}
	if sh, err := exec.LookPath("sh"); err == nil {
		for _, s := range []string{script, bad} {
			f := filepath.Join(t.TempDir(), "install.sh")
			if err := os.WriteFile(f, []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(sh, "-n", f).CombinedOutput(); err != nil {
				t.Errorf("sh -n: %v %s", err, out)
			}
		}
	}

	// Downloads come from the dist directory, by exact file name only.
	if err := os.MkdirAll(th.opts.DistDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(th.opts.DistDir, "nettest-probe-linux-amd64"), []byte("ELF..."), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, body := get("/dl/nettest-probe-linux-amd64"); code != 200 || body != "ELF..." {
		t.Errorf("download %d %q", code, body)
	}
	for _, path := range []string{"/dl/nettest-probe-linux-arm64", "/dl/hub.db", "/dl/..%2fadmin_token", "/dl/nettest-probe-linux-amd64.sh"} {
		if code, _ := get(path); code != http.StatusNotFound {
			t.Errorf("%s: %d", path, code)
		}
	}
	th.mustAdmin("GET", fmt.Sprintf("/api/probes/%d/install?hub=http://1.2.3.4:9480", p.ID), nil, &info)
	if info.DistMissing != len(ReleaseTargets)-1 || len(info.Warnings) != 0 {
		t.Errorf("after adding a package: missing %d warnings %v", info.DistMissing, info.Warnings)
	}
}
