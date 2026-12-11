package hub

import (
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/version"
)

func TestLineEndpoints(t *testing.T) {
	th := startHub(t, t.TempDir())
	getFrom := func(base, path string) (int, string) {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	get := func(path string) (int, string) { return getFrom(th.base, path) }

	if code, body := get("/ip"); code != 200 || body != "127.0.0.1\n" {
		t.Errorf("/ip: %d %q", code, body)
	}

	code, script := get("/line.sh")
	if code != 200 || !strings.Contains(script, "HUB='"+th.base+"'\nPIN=''\n") ||
		!strings.Contains(script, `exec "$bin" line "$@" </dev/null`) || strings.Contains(script, "@HUB@") {
		t.Fatalf("script %d:\n%s", code, script)
	}
	if sh, err := exec.LookPath("sh"); err == nil {
		f := filepath.Join(t.TempDir(), "line.sh")
		if err := os.WriteFile(f, []byte(script), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(sh, "-n", f).CombinedOutput(); err != nil {
			t.Errorf("sh -n: %v %s", err, out)
		}
		// Without arguments it stops before touching the machine.
		out, err := exec.Command(sh, f).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "错误:") {
			t.Errorf("no arguments: %v %s", err, out)
		}
	}

	var info lineInfo
	th.mustAdmin("GET", "/api/line?hub=http://1.2.3.4:9480/", nil, &info)
	if info.Hub != "http://1.2.3.4:9480" || info.Pin != "" ||
		info.Landing != "curl -fsSL 'http://1.2.3.4:9480/line.sh' | sudo sh -s -- landing" ||
		info.Relay != "curl -fsSL 'http://1.2.3.4:9480/line.sh' | sudo sh -s -- relay <线路码>" ||
		info.Gost != "curl -fsSL 'http://1.2.3.4:9480/line.sh' | sudo sh -s -- gost" {
		t.Errorf("info %+v", info)
	}
	if len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], "nettest-probe-linux-amd64") || strings.Contains(info.Warnings[0], "mipsle") {
		t.Errorf("warnings %v", info.Warnings)
	}
	if info.Release != "" || info.ReleaseLanding != "" || info.ReleaseRelay != "" || info.ReleaseGost != "" {
		t.Errorf("release commands without a release build: %+v", info)
	}
	// A release build also shows its GitHub line.sh, which needs no hub.
	version.Repo = "o/r"
	t.Cleanup(func() { version.Repo = "" })
	th.mustAdmin("GET", "/api/line?hub=http://1.2.3.4:9480/", nil, &info)
	if info.Release != "https://github.com/o/r" ||
		info.ReleaseLanding != "curl -fsSL 'https://github.com/o/r/releases/latest/download/line.sh' | sudo sh -s -- landing" ||
		info.ReleaseRelay != "curl -fsSL 'https://github.com/o/r/releases/latest/download/line.sh' | sudo sh -s -- relay <线路码>" ||
		info.ReleaseGost != "curl -fsSL 'https://github.com/o/r/releases/latest/download/line.sh' | sudo sh -s -- gost" {
		t.Errorf("release info %+v", info)
	}
	version.Repo = ""
	if code := th.admin("GET", "/api/line?hub=https://a'b", nil, nil); code != http.StatusBadRequest {
		t.Errorf("bad hub: %d", code)
	}
	if code := th.call("", "GET", "/api/line", nil, nil); code != http.StatusUnauthorized {
		t.Errorf("without login: %d", code)
	}

	// A self-signed hub pins its key in the commands for an https address,
	// never in a script served over plain HTTP. Its own hub: the pin is
	// set before it serves, as New does.
	h2, err := New(Options{DataDir: t.TempDir(), TLSMode: "off", PollWait: 2 * time.Second, Logger: testLogger(), Resolver: noDNS{}})
	if err != nil {
		t.Fatal(err)
	}
	h2.pin = "sha256//PINPINPINPINPINPINPINPINPINPINPINPINPINPIN="
	pinned := serveHub(t, h2)
	pinned.mustAdmin("GET", "/api/line?hub=https://1.2.3.4:9480", nil, &info)
	if info.Pin != h2.pin || info.Landing != "curl -fsSL -k --pinnedpubkey '"+h2.pin+"' 'https://1.2.3.4:9480/line.sh' | sudo sh -s -- landing" {
		t.Errorf("pinned info %+v", info)
	}
	if _, script := getFrom(pinned.base, "/line.sh"); !strings.Contains(script, "PIN=''") {
		t.Error("plain HTTP script carries a pin")
	}
}
