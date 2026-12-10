package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/woniuxiaodidi234-bit/nettest/internal/probe"
)

// ProbeBin says how a program runs the probe, so that the service it
// installs calls the right file and subcommand.
type ProbeBin struct {
	Name string   // installed file name without .exe
	Run  []string // arguments that start the probe, before the flags
}

// The two programs (cmd/nettest and cmd/nettest-probe).
var (
	FullProbeBin = ProbeBin{Name: "nettest", Run: []string{"probe", "run"}}
	LiteProbeBin = ProbeBin{Name: "nettest-probe", Run: []string{"run"}}
)

const serviceName = "nettest-probe"

// service is what the platform code installs.
type service struct {
	Bin    string   // installed program path
	Args   []string // run arguments, including --config
	Config string   // config file path
	Log    string   // log file, where the service manager keeps none
}

func serviceCommands(bin ProbeBin) map[string]Command {
	return map[string]Command{
		"install":   {"安装为系统服务并启动（需要 root 或管理员权限）", func(args []string) error { return cmdInstall(bin, args) }},
		"uninstall": {"停止并卸载系统服务", cmdUninstall},
	}
}

func cmdInstall(bin ProbeBin, args []string) error {
	fset := flag.NewFlagSet("install", flag.ContinueOnError)
	var pf probeFlags
	pf.register(fset)
	if _, err := parse(fset, args, ""); err != nil {
		return err
	}
	cfg, err := pf.load(fset)
	if err != nil {
		return err
	}
	if err := checkPrivileges(); err != nil {
		return err
	}
	cfgPath, err := filepath.Abs(pf.config)
	if err != nil {
		return err
	}
	// Stop a running copy first: Windows cannot replace a running program.
	_ = stopService()
	exe, err := installBinary(bin.Name)
	if err != nil {
		return fmt.Errorf("复制程序失败: %w", err)
	}
	if err := cfg.Save(cfgPath); err != nil {
		return fmt.Errorf("写入配置文件失败: %w", err)
	}
	svc := service{
		Bin:    exe,
		Args:   append(append([]string{}, bin.Run...), "--config", cfgPath),
		Config: cfgPath,
		Log:    defaultLogPath(),
	}
	how, err := installService(svc)
	if err != nil {
		return err
	}
	fmt.Printf("探针已安装并启动\n  方式: %s\n  程序: %s\n  配置: %s\n  汇总端: %s\n", how, exe, cfgPath, cfg.Hub)
	return nil
}

func cmdUninstall(args []string) error {
	fset := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	cfgPath := fset.String("config", probe.DefaultConfigPath(), "配置文件路径")
	purge := fset.Bool("purge", false, "同时删除配置文件")
	if _, err := parse(fset, args, ""); err != nil {
		return err
	}
	if err := checkPrivileges(); err != nil {
		return err
	}
	how, err := uninstallService()
	if err != nil {
		return err
	}
	if how == noServiceFound {
		fmt.Println("没有找到已安装的探针服务")
	} else {
		fmt.Printf("已卸载探针（%s）\n", how)
	}
	if *purge {
		err := os.Remove(*cfgPath)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err == nil {
			fmt.Println("已删除配置文件", *cfgPath)
		}
		_ = os.Remove(filepath.Dir(*cfgPath)) // only succeeds when empty
	}
	return nil
}

// noServiceFound is what uninstallService reports when nothing was
// installed.
const noServiceFound = "没有找到已安装的服务"

// installBinary copies the running program to the standard location
// (unless it already runs from there) and returns that path.
func installBinary(name string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	dst := binaryPath(name)
	if sameFile(exe, dst) {
		return dst, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	src, err := os.Open(exe)
	if err != nil {
		return "", err
	}
	defer src.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, src); err != nil {
		out.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return dst, nil
}

func sameFile(a, b string) bool {
	sa, err := os.Stat(a)
	if err != nil {
		return false
	}
	sb, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(sa, sb)
}

// runProbe runs the agent until ctx ends, logging to w.
type runProbe func(ctx context.Context, w io.Writer) error

// openLog opens an append-only log file, starting over when it grows
// past 5 MB (the previous file is kept as .old).
func openLog(path string) (*os.File, error) {
	if st, err := os.Stat(path); err == nil && st.Size() > 5<<20 {
		_ = os.Rename(path, path+".old")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
}

// quoteArgs joins arguments for display.
func quoteArgs(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\"'\\$") {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		q[i] = a
	}
	return strings.Join(q, " ")
}
