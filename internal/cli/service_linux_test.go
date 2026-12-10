//go:build linux

package cli

import (
	"os/exec"
	"strings"
	"testing"
)

func TestServiceQuoting(t *testing.T) {
	got := systemdLine("/usr/local/bin/nettest-probe", []string{"run", "--config", `/etc/a b/50%$x"y.json`})
	want := `"/usr/local/bin/nettest-probe" "run" "--config" "/etc/a b/50%%$$x\"y.json"`
	if got != want {
		t.Errorf("systemdLine = %s\nwant          %s", got, want)
	}
	// The shell line must survive a round trip through sh.
	args := []string{"run", "--config", "/tmp/it's here/probe.json", "$(id)"}
	line := shLine("printf", append([]string{`%s\n`}, args...))
	out, err := exec.Command("sh", "-c", line).Output()
	if err != nil {
		t.Skip("no sh:", err)
	}
	if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); strings.Join(got, "|") != strings.Join(args, "|") {
		t.Errorf("sh round trip: %q", got)
	}
	// OpenRC evaluates command_args once more.
	inner := strings.Join(quoteEach(args), " ")
	out, err = exec.Command("sh", "-c", "command_args="+shQuote(inner)+"; eval printf '%s\\\\n' $command_args").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); strings.Join(got, "|") != strings.Join(args, "|") {
		t.Errorf("openrc eval round trip: %q", got)
	}
}

func TestUnitMatches(t *testing.T) {
	cl := func(args ...string) []byte { return []byte(strings.Join(args, "\x00") + "\x00") }
	cases := []struct {
		u    unit
		cmd  []byte
		want bool
	}{
		{probeUnit, cl("/usr/local/bin/nettest-probe", "run", "--config", "/etc/nettest/probe.json"), true},
		{probeUnit, cl("/usr/local/bin/nettest", "probe", "run", "--config", "x"), true},
		{probeUnit, cl("/usr/local/bin/nettest-probe", "forward", "run", "--config", "x"), false},
		{probeUnit, cl("/usr/local/bin/nettest-probe", "install", "--hub", "run"), false},
		{probeUnit, cl("/usr/local/bin/nettest-probe"), false},
		{forwardUnit, cl("/usr/local/bin/nettest-probe", "forward", "run", "--config", "x"), true},
		{forwardUnit, cl("/usr/local/bin/nettest", "forward", "run"), true},
		{forwardUnit, cl("/usr/local/bin/nettest-probe", "run", "--config", "x"), false},
		{forwardUnit, cl("/usr/local/bin/nettest-probe", "forward", "list"), false},
	}
	for _, c := range cases {
		if got := c.u.matches(c.cmd); got != c.want {
			t.Errorf("%s matches %q = %v", c.u.name, c.cmd, got)
		}
	}
}

func TestHasMarker(t *testing.T) {
	probe := "@reboot '/usr/local/bin/nettest-probe' 'run' >>'/var/log/nettest-probe.log' 2>&1 " + probeUnit.marker()
	fwd := "'/usr/local/bin/nettest-probe' 'forward' 'run' >>'/var/log/nettest-forward.log' 2>&1 & " + forwardUnit.marker()
	if !hasMarker(probe, probeUnit.marker()) || hasMarker(probe, forwardUnit.marker()) {
		t.Error("probe line")
	}
	if !hasMarker(fwd, forwardUnit.marker()) || hasMarker(fwd, probeUnit.marker()) {
		t.Error("forward line")
	}
	if hasMarker("# nettest-probe-old", probeUnit.marker()) {
		t.Error("a longer marker matched")
	}
}
