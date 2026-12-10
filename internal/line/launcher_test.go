package line

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

var placeholder = regexp.MustCompile(`@[A-Z]+@`)

func testSums(amd64 string) map[string]string {
	sums := map[string]string{}
	for i, a := range LauncherArchs {
		sums[a] = strings.Repeat(string(rune('a'+i)), 64)
	}
	if amd64 != "" {
		sums["amd64"] = amd64
	}
	return sums
}

func TestLauncherScript(t *testing.T) {
	hub, err := Launcher{Hub: "https://1.2.3.4:9480", Pin: "sha256//abc="}.Script()
	if err != nil || !strings.Contains(hub, "HUB='https://1.2.3.4:9480'\nPIN='sha256//abc='\n") ||
		!strings.Contains(hub, `NETTEST_HUB="$HUB" NETTEST_PIN="$PIN" exec "$bin" line "$@" </dev/null`) || placeholder.MatchString(hub) {
		t.Fatalf("hub launcher %v:\n%s", err, hub)
	}
	rel, err := Launcher{Repo: "owner/repo", Tag: "v1.2.3", Sums: testSums("")}.Script()
	if err != nil || !strings.Contains(rel, "REPO='owner/repo'\nTAG='v1.2.3'\n") || !strings.Contains(rel, "  amd64) sum="+strings.Repeat("a", 64)+" ;;\n") ||
		!strings.Contains(rel, `NETTEST_LINE_URL="https://github.com/$REPO/releases/latest/download/line.sh" exec "$bin" line "$@" </dev/null`) ||
		placeholder.MatchString(rel) || strings.Contains(rel, "NETTEST_HUB") {
		t.Fatalf("release launcher %v:\n%s", err, rel)
	}
	// Every architecture the script recognises has a checksum.
	for _, a := range LauncherArchs {
		if !strings.Contains(rel, "arch="+a+" ;;") || !strings.Contains(rel, "  "+a+") sum=") {
			t.Errorf("architecture %s missing", a)
		}
	}
	if sh, err := exec.LookPath("sh"); err == nil {
		for name, s := range map[string]string{"hub": hub, "release": rel} {
			f := filepath.Join(t.TempDir(), "line.sh")
			if err := os.WriteFile(f, []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(sh, "-n", f).CombinedOutput(); err != nil {
				t.Errorf("%s: sh -n: %v %s", name, err, out)
			}
		}
	}

	bad := []Launcher{
		{},
		{Hub: "https://h'x"},
		{Hub: "https://h", Pin: "$(reboot)"},
		{Repo: "owner", Tag: "v1", Sums: testSums("")},
		{Repo: "o/r;x", Tag: "v1", Sums: testSums("")},
		{Repo: "o/..", Tag: "v1", Sums: testSums("")},
		{Repo: "o/r", Tag: "", Sums: testSums("")},
		{Repo: "o/r", Tag: "v1'", Sums: testSums("")},
		{Repo: "o/r", Tag: "v1", Sums: testSums("ABC")},
		{Repo: "o/r", Tag: "v1", Sums: map[string]string{"amd64": strings.Repeat("a", 64)}},
	}
	for _, l := range bad {
		if _, err := l.Script(); err == nil {
			t.Errorf("accepted %+v", l)
		}
	}
}

func TestOneLiner(t *testing.T) {
	if got := OneLiner("https://1.2.3.4:9480/line.sh", "sha256//abc=", "relay nl1:x"); got !=
		"curl -fsSL -k --pinnedpubkey 'sha256//abc=' 'https://1.2.3.4:9480/line.sh' | sudo sh -s -- relay nl1:x" {
		t.Errorf("pinned %q", got)
	}
	if got := OneLiner(ReleaseURL("o/r"), "", "landing"); got !=
		"curl -fsSL 'https://github.com/o/r/releases/latest/download/line.sh' | sudo sh -s -- landing" {
		t.Errorf("release %q", got)
	}
}

// TestReleaseLauncherRuns runs the release line.sh with stand-ins for the
// system tools and the release file: it downloads the program once,
// checks its SHA-256, and passes its arguments on.
func TestReleaseLauncherRuns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, tool := range []string{"sha256sum", "cut", "mkdir", "chmod", "mv", "rm", "cp"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	dir := t.TempDir()
	write := func(path, s string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
	}
	fake := filepath.Join(dir, "fake")
	if err := os.Mkdir(fake, 0o755); err != nil {
		t.Fatal(err)
	}
	// The release file stands in for nettest-probe: it knows its version
	// and says what it was asked to run.
	program := "#!/bin/sh\ncase \"$1\" in\n  version) echo v9.9.9 ;;\n  line) [ \"$2\" = -h ] && exit 0; shift; echo \"RUN $* URL=$NETTEST_LINE_URL\" ;;\nesac\n"
	src := filepath.Join(dir, "release-file")
	write(src, program, 0o755)
	sum := sha256.Sum256([]byte(program))
	// A root Linux x86_64 machine, and a curl that logs the address and
	// hands out the release file.
	write(filepath.Join(fake, "id"), "#!/bin/sh\necho \"${FAKE_UID:-0}\"\n", 0o755)
	write(filepath.Join(fake, "uname"), "#!/bin/sh\ncase \"$1\" in -s) echo Linux ;; -m) echo x86_64 ;; esac\n", 0o755)
	write(filepath.Join(fake, "curl"), "#!/bin/sh\nout=\nprev=\nfor a; do [ \"$prev\" = -o ] && out=$a; prev=$a; done\necho \"$prev\" >>\"$CURL_LOG\"\ncp \"$SRC\" \"$out\"\n", 0o755)
	log := filepath.Join(dir, "curl.log")
	binDir := filepath.Join(dir, "bin")

	script := func(sums map[string]string) string {
		s, err := Launcher{Repo: "o/r", Tag: "v9.9.9", Sums: sums}.Script()
		if err != nil {
			t.Fatal(err)
		}
		// Install into the test directory instead of /usr/local/bin.
		f := filepath.Join(dir, "line.sh")
		write(f, strings.ReplaceAll(s, "/usr/local/bin", binDir), 0o644)
		return f
	}
	run := func(f string, env []string, args ...string) (string, error) {
		cmd := exec.Command(sh, append([]string{f}, args...)...)
		cmd.Env = append(os.Environ(), "PATH="+fake+string(os.PathListSeparator)+os.Getenv("PATH"),
			"CURL_LOG="+log, "SRC="+src, "NETTEST_HUB=", "NETTEST_LINE_URL=")
		cmd.Env = append(cmd.Env, env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	downloads := func() int {
		b, _ := os.ReadFile(log)
		return strings.Count(string(b), "\n")
	}
	installed := filepath.Join(binDir, "nettest-probe")

	good := script(testSums(hex.EncodeToString(sum[:])))
	out, err := run(good, nil, "landing", "--port", "8443")
	if err != nil || !strings.Contains(out, "下载 https://github.com/o/r/releases/download/v9.9.9/nettest-probe-linux-amd64") ||
		!strings.Contains(out, "RUN landing --port 8443 URL=https://github.com/o/r/releases/latest/download/line.sh") || downloads() != 1 {
		t.Fatalf("first run (%d downloads): %v\n%s", downloads(), err, out)
	}
	// The machine has this version now: no second download.
	out, err = run(good, nil, "relay", "nl1:x")
	if err != nil || strings.Contains(out, "下载") || !strings.Contains(out, "RUN relay nl1:x") || downloads() != 1 {
		t.Fatalf("second run (%d downloads): %v\n%s", downloads(), err, out)
	}
	if out, err := run(good, nil); err == nil || !strings.Contains(out, "缺少参数") {
		t.Errorf("no arguments: %v %s", err, out)
	}
	if out, err := run(good, []string{"FAKE_UID=1000"}, "landing"); err == nil || !strings.Contains(out, "root") {
		t.Errorf("not root: %v %s", err, out)
	}

	// A file that does not match the release is thrown away.
	if err := os.Remove(installed); err != nil {
		t.Fatal(err)
	}
	tampered := script(testSums(strings.Repeat("0", 64)))
	out, err = run(tampered, nil, "landing")
	if err == nil || !strings.Contains(out, "SHA-256 不一致") || strings.Contains(out, "RUN") {
		t.Fatalf("tampered: %v\n%s", err, out)
	}
	left, _ := filepath.Glob(filepath.Join(binDir, "*"))
	if len(left) != 0 {
		t.Errorf("files left after a failed check: %v", left)
	}
}
