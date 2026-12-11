//go:build !linux

package cli

import "errors"

var errLineLinux = errors.New("线路只能搭在 Linux 服务器上（落地机和中转机）；电脑上请用 Clash Verge Rev 导入中转机生成的配置")

func cmdLineLanding(string, []string) error         { return errLineLinux }
func cmdLineRelay(string, ProbeBin, []string) error { return errLineLinux }
func cmdLineLinks(string, []string) error           { return errLineLinux }
func cmdLineStatus([]string) error                  { return errLineLinux }
func cmdLineUninstall(ProbeBin, []string) error     { return errLineLinux }
func cmdLineNATRun([]string) error                  { return errLineLinux }
func cmdLineGost([]string) error                    { return errLineLinux }
