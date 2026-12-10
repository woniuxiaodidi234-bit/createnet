//go:build darwin

package cli

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	launchdLabel = "com.nettest.probe"
	launchdPlist = "/Library/LaunchDaemons/com.nettest.probe.plist"
)

func binaryPath(name string) string { return "/usr/local/bin/" + name }
func defaultLogPath() string        { return "/var/log/nettest-probe.log" }

func checkPrivileges() error {
	if os.Geteuid() != 0 {
		return errors.New("需要 root 权限，请用 sudo 运行")
	}
	return nil
}

func xmlText(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func loaded() bool {
	return exec.Command("launchctl", "print", "system/"+launchdLabel).Run() == nil
}

// bootout unloads the job and waits until launchd has let it go, since
// an immediate bootstrap can fail otherwise.
func bootout() {
	if !loaded() {
		return
	}
	_ = exec.Command("launchctl", "bootout", "system/"+launchdLabel).Run()
	for i := 0; i < 50 && loaded(); i++ {
		time.Sleep(100 * time.Millisecond)
	}
}

func stopService() error {
	bootout()
	return nil
}

func installService(s service) (string, error) {
	var args strings.Builder
	for _, a := range append([]string{s.Bin}, s.Args...) {
		fmt.Fprintf(&args, "\n\t\t<string>%s</string>", xmlText(a))
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>%s
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>ThrottleInterval</key>
	<integer>5</integer>
	<key>StandardOutPath</key>
	<string>%s</string>
	<key>StandardErrorPath</key>
	<string>%s</string>
</dict>
</plist>
`, launchdLabel, args.String(), xmlText(s.Log), xmlText(s.Log))
	bootout()
	if err := os.WriteFile(launchdPlist, []byte(plist), 0o644); err != nil {
		return "", err
	}
	if out, err := exec.Command("launchctl", "bootstrap", "system", launchdPlist).CombinedOutput(); err != nil {
		// Older macOS versions only know "load".
		if out2, err2 := exec.Command("launchctl", "load", "-w", launchdPlist).CombinedOutput(); err2 != nil {
			return "", fmt.Errorf("launchctl 加载失败: %v %s %s", err, strings.TrimSpace(string(out)), strings.TrimSpace(string(out2)))
		}
	}
	return "launchd，日志: " + s.Log, nil
}

func uninstallService() (string, error) {
	if _, err := os.Stat(launchdPlist); err != nil {
		return noServiceFound, nil
	}
	bootout()
	if err := os.Remove(launchdPlist); err != nil {
		return "", err
	}
	return "launchd", nil
}

// runAsService is only needed on Windows.
func runAsService(runProbe) (bool, error) { return false, nil }
