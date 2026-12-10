//go:build !linux

package cli

import "errors"

var errForwardLinux = errors.New("转发服务只能装在 Linux 上（中转机）；这里可以用 forward run 在前台运行")

func checkForwardPrivileges() error                   { return errForwardLinux }
func forwardInstall(ProbeBin, string) (string, error) { return "", errForwardLinux }
func forwardUninstall() (string, error)               { return "", errForwardLinux }
func forwardStatus() string                           { return "这个系统不支持安装转发服务" }
