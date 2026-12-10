//go:build linux

package cli

import "fmt"

var forwardUnit = unit{
	name:     "nettest-forward",
	desc:     "nettest port forwarding (relay line)",
	argv:     [][]string{{"forward", "run"}},
	log:      "/var/log/nettest-forward.log",
	hardened: true,
}

func checkForwardPrivileges() error { return checkPrivileges() }

// forwardInstall (re)starts the forwarding service with the config file.
func forwardInstall(bin ProbeBin, cfgPath string) (string, error) {
	exe, err := installBinary(bin.Name)
	if err != nil {
		return "", fmt.Errorf("复制程序失败: %w", err)
	}
	return installUnit(forwardUnit, service{
		Bin:    exe,
		Args:   []string{"forward", "run", "--config", cfgPath},
		Config: cfgPath,
		Log:    forwardUnit.log,
	})
}

func forwardUninstall() (string, error) { return uninstallUnit(forwardUnit) }

func forwardStatus() string { return unitStatus(forwardUnit) }
