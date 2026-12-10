//go:build !linux && !darwin && !windows

package cli

import (
	"errors"
	"os"
	"path/filepath"
)

var errNoService = errors.New("当前系统不支持安装为服务，请用 run 在前台运行")

func binaryPath(name string) string {
	exe, _ := os.Executable()
	return filepath.Join(filepath.Dir(exe), name)
}
func defaultLogPath() string                 { return "nettest-probe.log" }
func checkPrivileges() error                 { return errNoService }
func stopService() error                     { return nil }
func installService(service) (string, error) { return "", errNoService }
func uninstallService() (string, error)      { return "", errNoService }
func runAsService(runProbe) (bool, error)    { return false, nil }
