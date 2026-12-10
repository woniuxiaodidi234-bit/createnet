//go:build windows

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/woniuxiaodidi234-bit/nettest/internal/probe"
)

func binaryPath(name string) string {
	pf := os.Getenv("ProgramFiles")
	if pf == "" {
		pf = `C:\Program Files`
	}
	return filepath.Join(pf, "nettest", name+".exe")
}

func defaultLogPath() string {
	return filepath.Join(filepath.Dir(probe.DefaultConfigPath()), "probe.log")
}

func checkPrivileges() error {
	m, err := mgr.Connect()
	if err != nil {
		return errors.New("需要管理员权限：请用“以管理员身份运行”打开 PowerShell 后再执行")
	}
	_ = m.Disconnect()
	return nil
}

func stopAndWait(s *mgr.Service) error {
	st, err := s.Query()
	if err != nil {
		return err
	}
	if st.State == svc.Stopped {
		return nil
	}
	if st.State != svc.StopPending {
		if _, err := s.Control(svc.Stop); err != nil {
			return err
		}
	}
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
		if st, err = s.Query(); err != nil {
			return err
		}
		if st.State == svc.Stopped {
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return errors.New("等待服务停止超时")
}

func stopService() error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return nil // not installed
	}
	defer s.Close()
	return stopAndWait(s)
}

func installService(sv service) (string, error) {
	m, err := mgr.Connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	conf := mgr.Config{
		DisplayName: "nettest probe",
		Description: "nettest 中转线路测评探针",
		StartType:   mgr.StartAutomatic,
	}
	s, err := m.OpenService(serviceName)
	if err == nil {
		cur, err := s.Config()
		if err != nil {
			s.Close()
			return "", err
		}
		parts := []string{syscall.EscapeArg(sv.Bin)}
		for _, a := range sv.Args {
			parts = append(parts, syscall.EscapeArg(a))
		}
		cur.BinaryPathName = strings.Join(parts, " ")
		cur.DisplayName, cur.Description, cur.StartType = conf.DisplayName, conf.Description, conf.StartType
		if err := s.UpdateConfig(cur); err != nil {
			s.Close()
			return "", fmt.Errorf("更新服务配置失败: %w", err)
		}
	} else if s, err = m.CreateService(serviceName, sv.Bin, conf, sv.Args...); err != nil {
		return "", fmt.Errorf("创建服务失败: %w", err)
	}
	defer s.Close()
	_ = s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
		{Type: mgr.ServiceRestart, Delay: time.Minute},
	}, 86400)
	if err := s.Start(); err != nil {
		return "", fmt.Errorf("启动服务失败: %w", err)
	}
	return "Windows 服务，日志: " + sv.Log, nil
}

func uninstallService() (string, error) {
	m, err := mgr.Connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return noServiceFound, nil
	}
	defer s.Close()
	if err := stopAndWait(s); err != nil {
		return "", err
	}
	if err := s.Delete(); err != nil {
		return "", err
	}
	return "Windows 服务", nil
}

// runAsService runs the probe under the service control manager when the
// program was started by it.
func runAsService(run runProbe) (bool, error) {
	is, err := svc.IsWindowsService()
	if err != nil || !is {
		return false, nil
	}
	var w io.Writer = io.Discard
	if f, err := openLog(defaultLogPath()); err == nil {
		defer f.Close()
		w = f
	}
	return true, svc.Run(serviceName, &winService{run: run, w: w})
}

type winService struct {
	run runProbe
	w   io.Writer
}

func (ws *winService) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- ws.run(ctx, ws.w) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				select {
				case <-done:
				case <-time.After(10 * time.Second):
				}
				return false, 0
			}
		case err := <-done:
			if err != nil {
				fmt.Fprintln(ws.w, "探针退出:", err)
				return false, 1 // a failure exit lets the recovery actions restart it
			}
			return false, 0
		}
	}
}
