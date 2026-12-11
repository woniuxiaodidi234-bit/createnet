//go:build linux

package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const rcLocal = "/etc/rc.local"

// unit is one of the services this program installs: the probe, or the
// port forwarder of a line (docs/07).
type unit struct {
	name string // service name
	desc string // systemd Description
	// argv are the command lines (after the program) of its processes,
	// so that the fallback mode stops exactly this service's processes.
	argv [][]string
	log  string // log file where the service manager keeps none
	// exes are the programs the unit runs; empty means the nettest ones.
	exes []string
	// hardened services only need to listen on network ports: under
	// systemd they keep root but no other capability (docs/07 section 6).
	hardened bool
}

var probeUnit = unit{
	name: serviceName,
	desc: "nettest probe (relay line measurement)",
	argv: [][]string{LiteProbeBin.Run, FullProbeBin.Run},
	log:  "/var/log/nettest-probe.log",
}

// systemdHardening limits a hardened unit. Directives that an old systemd
// does not know are logged and ignored, not fatal.
const systemdHardening = `NoNewPrivileges=true
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
ProtectSystem=full
ProtectHome=true
PrivateTmp=true
`

func (u unit) systemdPath() string { return "/etc/systemd/system/" + u.name + ".service" }
func (u unit) initPath() string    { return "/etc/init.d/" + u.name } // OpenRC and OpenWrt procd
func (u unit) marker() string      { return "# " + u.name }           // in crontab and rc.local

// matches reports whether a process command line (NUL separated, as in
// /proc/PID/cmdline) runs this unit.
func (u unit) matches(cmdline []byte) bool {
	args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	if len(args) < 2 {
		return false
	}
	for _, want := range u.argv {
		if len(args)-1 >= len(want) && slices.Equal(args[1:1+len(want)], want) {
			return true
		}
	}
	return false
}

func binaryPath(name string) string { return "/usr/local/bin/" + name }
func defaultLogPath() string        { return probeUnit.log }

func checkPrivileges() error {
	if runtime.GOOS == "android" {
		return errors.New("Android（Termux）上不能安装为系统服务，请用 run 在前台运行")
	}
	if os.Geteuid() != 0 {
		return errors.New("需要 root 权限，请用 sudo 运行")
	}
	return nil
}

type initKind int

const (
	initNone initKind = iota
	initSystemd
	initOpenRC
	initProcd
)

func detectInit() initKind {
	if st, err := os.Stat("/run/systemd/system"); err == nil && st.IsDir() {
		if _, err := exec.LookPath("systemctl"); err == nil {
			return initSystemd
		}
	}
	if exists("/sbin/openrc-run") || exists("/usr/sbin/openrc-run") {
		return initOpenRC
	}
	if exists("/sbin/procd") && exists("/etc/rc.common") {
		return initProcd
	}
	return initNone
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func runCmd(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %v %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// shQuote quotes one argument for /bin/sh.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func shLine(bin string, args []string) string {
	parts := []string{shQuote(bin)}
	for _, a := range args {
		parts = append(parts, shQuote(a))
	}
	return strings.Join(parts, " ")
}

// systemdLine quotes a command for ExecStart (specifiers and variables
// escaped).
func systemdLine(bin string, args []string) string {
	q := func(s string) string {
		r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$")
		return `"` + r.Replace(s) + `"`
	}
	parts := []string{q(bin)}
	for _, a := range args {
		parts = append(parts, q(a))
	}
	return strings.Join(parts, " ")
}

func stopService() error                       { return stopUnit(probeUnit) }
func installService(s service) (string, error) { return installUnit(probeUnit, s) }
func uninstallService() (string, error)        { return uninstallUnit(probeUnit) }

func stopUnit(u unit) error {
	switch {
	case exists(u.systemdPath()):
		_ = runCmd("systemctl", "stop", u.name)
	case exists(u.initPath()):
		_ = runCmd(u.initPath(), "stop")
	}
	killStray(u)
	return nil
}

func installUnit(u unit, s service) (string, error) {
	switch detectInit() {
	case initSystemd:
		extra := ""
		if u.hardened {
			extra = systemdHardening
		}
		unitFile := fmt.Sprintf(`[Unit]
Description=%s
Wants=network-online.target
After=network-online.target

[Service]
ExecStart=%s
Restart=always
RestartSec=5
LimitNOFILE=65536
%s
[Install]
WantedBy=multi-user.target
`, u.desc, systemdLine(s.Bin, s.Args), extra)
		if err := os.WriteFile(u.systemdPath(), []byte(unitFile), 0o644); err != nil {
			return "", err
		}
		for _, args := range [][]string{{"daemon-reload"}, {"enable", u.name}, {"restart", u.name}} {
			if err := runCmd("systemctl", args...); err != nil {
				return "", err
			}
		}
		time.Sleep(2 * time.Second)
		if err := runCmd("systemctl", "is-active", "--quiet", u.name); err != nil {
			return "", fmt.Errorf("服务启动后很快退出了，请用 journalctl -u %s -n 50 查看原因", u.name)
		}
		return "systemd，查看日志: journalctl -u " + u.name + " -f", nil
	case initOpenRC:
		script := fmt.Sprintf(`#!/sbin/openrc-run
description=%s
command=%s
command_args=%s
command_background=true
pidfile="/run/%s.pid"
output_log=%s
error_log=%s

depend() {
	need net
}
`, shQuote(u.desc), shQuote(s.Bin), shQuote(strings.Join(quoteEach(s.Args), " ")), u.name, shQuote(s.Log), shQuote(s.Log))
		if err := os.WriteFile(u.initPath(), []byte(script), 0o755); err != nil {
			return "", err
		}
		_ = runCmd("rc-service", u.name, "stop")
		if err := runCmd("rc-update", "add", u.name, "default"); err != nil {
			return "", err
		}
		if err := runCmd("rc-service", u.name, "start"); err != nil {
			return "", err
		}
		return "OpenRC，日志: " + s.Log, nil
	case initProcd:
		var cmd strings.Builder
		cmd.WriteString(shQuote(s.Bin))
		for _, a := range s.Args {
			cmd.WriteString(" " + shQuote(a))
		}
		script := fmt.Sprintf(`#!/bin/sh /etc/rc.common
START=99
USE_PROCD=1

start_service() {
	procd_open_instance
	procd_set_param command %s
	procd_set_param respawn
	procd_set_param stdout 1
	procd_set_param stderr 1
	procd_close_instance
}
`, cmd.String())
		if err := os.WriteFile(u.initPath(), []byte(script), 0o755); err != nil {
			return "", err
		}
		if err := runCmd(u.initPath(), "enable"); err != nil {
			return "", err
		}
		if err := runCmd(u.initPath(), "restart"); err != nil {
			return "", err
		}
		return "OpenWrt procd，查看日志: logread -f", nil
	}
	return fallbackInstall(u, s)
}

// quoteEach shell-quotes arguments for OpenRC's command_args, which the
// init script expands with eval.
func quoteEach(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = shQuote(a)
	}
	return out
}

// fallbackInstall starts a background process and registers it to start
// at boot through cron or rc.local (docs/02: no systemd → cron @reboot +
// nohup).
func fallbackInstall(u unit, s service) (string, error) {
	killStray(u)
	line := shLine(s.Bin, s.Args) + " >>" + shQuote(s.Log) + " 2>&1"
	boot := "未设置开机启动（没有找到 systemd、OpenRC、cron 或 rc.local）"
	if _, err := exec.LookPath("crontab"); err == nil {
		if err := editCrontab(u.marker(), func(lines []string) []string {
			return append(lines, "@reboot "+line+" "+u.marker())
		}); err == nil {
			boot = "开机由 cron @reboot 启动"
		}
	}
	if !strings.HasPrefix(boot, "开机") && exists(rcLocal) {
		if err := editRCLocal(u.marker(), line+" & "+u.marker()); err == nil {
			boot = "开机由 /etc/rc.local 启动"
		}
	}
	if err := startDetached(s); err != nil {
		return "", err
	}
	return "后台进程，" + boot + "，日志: " + s.Log, nil
}

func startDetached(s service) error {
	logf, err := openLog(s.Log)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd := exec.Command(s.Bin, s.Args...)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	// Reap it if it ends while this program still runs (the gost menu
	// restarts services many times), so no zombie stays behind.
	go func() { _ = cmd.Wait() }()
	time.Sleep(time.Second)
	if syscall.Kill(pid, 0) != nil {
		return fmt.Errorf("启动后很快退出了，请查看日志 %s", s.Log)
	}
	return nil
}

// editCrontab rewrites root's crontab without the entries that carry
// marker.
func editCrontab(marker string, add func([]string) []string) error {
	out, _ := exec.Command("crontab", "-l").Output() // fails when empty
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		if l != "" && !hasMarker(l, marker) {
			lines = append(lines, l)
		}
	}
	lines = add(lines)
	cmd := exec.Command("crontab", "-")
	cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
	return cmd.Run()
}

// hasMarker reports whether a crontab or rc.local line ends with marker
// ("# nettest-probe" must not match a "# nettest-probe-x" line).
func hasMarker(line, marker string) bool {
	return strings.HasSuffix(strings.TrimSpace(line), marker)
}

// editRCLocal removes the line carrying marker from rc.local and, if line
// is not empty, adds it before the final "exit 0".
func editRCLocal(marker, line string) error {
	b, err := os.ReadFile(rcLocal)
	if err != nil {
		return err
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if !hasMarker(l, marker) {
			lines = append(lines, l)
		}
	}
	if line != "" {
		at := len(lines)
		for i := len(lines) - 1; i >= 0; i-- {
			if strings.TrimSpace(lines[i]) == "exit 0" {
				at = i
				break
			}
		}
		lines = append(lines[:at], append([]string{line}, lines[at:]...)...)
	}
	return os.WriteFile(rcLocal, []byte(strings.Join(lines, "\n")+"\n"), 0o755)
}

// unitPIDs finds the unit's processes started by the fallback method:
// processes of the unit's installed program with its command line.
func unitPIDs(u unit) []int {
	exes := u.exes
	if len(exes) == 0 {
		exes = []string{binaryPath(LiteProbeBin.Name), binaryPath(FullProbeBin.Name)}
	}
	self := os.Getpid()
	ents, _ := os.ReadDir("/proc")
	var pids []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		exe, err := os.Readlink(filepath.Join("/proc", e.Name(), "exe"))
		if err != nil {
			continue
		}
		if !slices.Contains(exes, strings.TrimSuffix(exe, " (deleted)")) {
			continue
		}
		cmdline, _ := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if u.matches(cmdline) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// killStray stops the unit's fallback processes and returns how many it
// stopped.
func killStray(u unit) int {
	pids := unitPIDs(u)
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(5 * time.Second)
	for _, pid := range pids {
		for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
			time.Sleep(100 * time.Millisecond)
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	return len(pids)
}

func uninstallUnit(u unit) (string, error) {
	var done []string
	if exists(u.systemdPath()) {
		_ = runCmd("systemctl", "disable", "--now", u.name)
		if err := os.Remove(u.systemdPath()); err != nil {
			return "", err
		}
		_ = runCmd("systemctl", "daemon-reload")
		done = append(done, "systemd")
	}
	if exists(u.initPath()) {
		if detectInit() == initOpenRC {
			_ = runCmd("rc-service", u.name, "stop")
			_ = runCmd("rc-update", "del", u.name, "default")
		} else {
			_ = runCmd(u.initPath(), "stop")
			_ = runCmd(u.initPath(), "disable")
		}
		if err := os.Remove(u.initPath()); err != nil {
			return "", err
		}
		done = append(done, "init 脚本")
	}
	if _, err := exec.LookPath("crontab"); err == nil {
		if out, _ := exec.Command("crontab", "-l").Output(); bytes.Contains(out, []byte(u.marker())) {
			if err := editCrontab(u.marker(), func(l []string) []string { return l }); err == nil {
				done = append(done, "cron")
			}
		}
	}
	if b, err := os.ReadFile(rcLocal); err == nil && bytes.Contains(b, []byte(u.marker())) {
		if err := editRCLocal(u.marker(), ""); err == nil {
			done = append(done, "rc.local")
		}
	}
	if killStray(u) > 0 {
		done = append(done, "后台进程")
	}
	if len(done) == 0 {
		return noServiceFound, nil
	}
	return strings.Join(done, "、"), nil
}

// runAsService is only needed on Windows.
func runAsService(runProbe) (bool, error) { return false, nil }
