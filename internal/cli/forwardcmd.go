package cli

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"

	"github.com/woniuxiaodidi234-bit/nettest/internal/forward"
	"github.com/woniuxiaodidi234-bit/nettest/internal/probe"
)

// defaultForwardConfig sits next to the probe's config file.
func defaultForwardConfig() string {
	return filepath.Join(filepath.Dir(probe.DefaultConfigPath()), "forward.json")
}

// ForwardCommand is "forward": the relay's port forwarding of a line
// (docs/07). The rules live in forward.json; add and del rewrite it and
// restart the nettest-forward service.
func ForwardCommand(prog string, bin ProbeBin) Command {
	cmds := map[string]Command{
		"add":  {"添加或修改一条转发: add <本地端口> <目标主机:端口> [--tcp | --udp]，默认 TCP 和 UDP 都转发", func(a []string) error { return cmdForwardAdd(bin, a) }},
		"del":  {"删除一条转发: del <本地端口>", func(a []string) error { return cmdForwardDel(bin, a) }},
		"list": {"列出转发规则和服务状态", cmdForwardList},
		"run":  {"按配置文件运行转发（前台运行，服务调用的就是它）", cmdForwardRun},
	}
	return Group(prog+" forward", "端口转发（中转用）：add 添加、del 删除、list 查看", cmds)
}

func loadForwardConfig(path string) (forward.Config, error) {
	cfg, err := forward.LoadConfig(path)
	if errors.Is(err, fs.ErrNotExist) {
		return forward.Config{}, nil
	}
	return cfg, err
}

func cmdForwardAdd(bin ProbeBin, args []string) error {
	fset := flag.NewFlagSet("forward add", flag.ContinueOnError)
	cfgPath := fset.String("config", defaultForwardConfig(), "配置文件路径")
	tcpOnly := fset.Bool("tcp", false, "只转发 TCP")
	udpOnly := fset.Bool("udp", false, "只转发 UDP")
	pos, err := parse(fset, args, "")
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return errors.New("用法: forward add <本地端口> <目标主机:端口>，例如 forward add 443 1.2.3.4:443")
	}
	port, err := strconv.Atoi(pos[0])
	if err != nil {
		return fmt.Errorf("本地端口 %q 不是数字", pos[0])
	}
	r := forward.Rule{Port: port, Target: pos[1], TCP: *tcpOnly || !*udpOnly, UDP: *udpOnly || !*tcpOnly}
	if err := r.Validate(); err != nil {
		return err
	}
	if loopsBack(r) {
		return fmt.Errorf("目标 %s 就是本机的 %d 端口，会形成死循环", r.Target, r.Port)
	}
	if err := checkForwardPrivileges(); err != nil {
		return err
	}
	path, err := filepath.Abs(*cfgPath)
	if err != nil {
		return err
	}
	cfg, replaced, how, err := addForwardRule(bin, path, r)
	if err != nil {
		return err
	}
	verb := "已添加"
	if replaced {
		verb = "已修改"
	}
	fmt.Printf("%s转发 %d → %s（%s）\n  方式: %s\n  配置: %s\n", verb, r.Port, r.Target, r.Protocols(), how, path)
	printForwardRules(cfg)
	return nil
}

// addForwardRule adds or replaces the rule for r.Port in the config file
// at path and (re)starts the forwarding service. replaced says whether the
// port already had a rule.
func addForwardRule(bin ProbeBin, path string, r forward.Rule) (cfg forward.Config, replaced bool, how string, err error) {
	cfg, err = loadForwardConfig(path)
	if err != nil {
		return cfg, false, "", err
	}
	for _, old := range cfg.Rules {
		replaced = replaced || old.Port == r.Port
	}
	// A port already in the config is held by the running forwarder.
	if !replaced {
		if err := portFree(r); err != nil {
			return cfg, false, "", err
		}
	}
	cfg.Set(r)
	if err := cfg.Save(path); err != nil {
		return cfg, false, "", fmt.Errorf("写入配置文件失败: %w", err)
	}
	how, err = forwardInstall(bin, path)
	return cfg, replaced, how, err
}

// removeForwardRule deletes the rule for port. With no rules left it
// uninstalls the service and deletes the file; otherwise it restarts the
// service. found says whether there was such a rule.
func removeForwardRule(bin ProbeBin, path string, port int) (cfg forward.Config, found bool, how string, err error) {
	cfg, err = loadForwardConfig(path)
	if err != nil || !cfg.Remove(port) {
		return cfg, false, "", err
	}
	if len(cfg.Rules) == 0 {
		how, err := forwardUninstall()
		if err != nil {
			return cfg, true, "", err
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return cfg, true, "", err
		}
		return cfg, true, how, nil
	}
	if err := cfg.Save(path); err != nil {
		return cfg, true, "", err
	}
	how, err = forwardInstall(bin, path)
	return cfg, true, how, err
}

// loopsBack catches a rule whose target is this same port on this host.
func loopsBack(r forward.Rule) bool {
	host, port, _ := net.SplitHostPort(r.Target)
	ip, err := netip.ParseAddr(host)
	return err == nil && (ip.IsLoopback() || ip.IsUnspecified()) && port == strconv.Itoa(r.Port)
}

// portFree checks that no other program holds the port.
func portFree(r forward.Rule) error {
	addr := ":" + strconv.Itoa(r.Port)
	if r.TCP {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("本机的 TCP %d 端口已被占用，请换一个端口（%v）", r.Port, err)
		}
		l.Close()
	}
	if r.UDP {
		l, err := net.ListenPacket("udp", addr)
		if err != nil {
			return fmt.Errorf("本机的 UDP %d 端口已被占用，请换一个端口（%v）", r.Port, err)
		}
		l.Close()
	}
	return nil
}

func cmdForwardDel(bin ProbeBin, args []string) error {
	fset := flag.NewFlagSet("forward del", flag.ContinueOnError)
	cfgPath := fset.String("config", defaultForwardConfig(), "配置文件路径")
	pos, err := parse(fset, args, "本地端口")
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(pos[0])
	if err != nil {
		return fmt.Errorf("本地端口 %q 不是数字", pos[0])
	}
	if err := checkForwardPrivileges(); err != nil {
		return err
	}
	path, err := filepath.Abs(*cfgPath)
	if err != nil {
		return err
	}
	cfg, found, how, err := removeForwardRule(bin, path, port)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("没有本地端口 %d 的转发规则", port)
	}
	if len(cfg.Rules) == 0 {
		fmt.Printf("已删除端口 %d 的转发；没有别的规则了，转发服务已卸载（%s）\n", port, how)
		return nil
	}
	fmt.Printf("已删除端口 %d 的转发，转发服务已重启（%s）\n", port, how)
	printForwardRules(cfg)
	return nil
}

func cmdForwardList(args []string) error {
	fset := flag.NewFlagSet("forward list", flag.ContinueOnError)
	cfgPath := fset.String("config", defaultForwardConfig(), "配置文件路径")
	if _, err := parse(fset, args, ""); err != nil {
		return err
	}
	cfg, err := loadForwardConfig(*cfgPath)
	if err != nil {
		return err
	}
	if len(cfg.Rules) == 0 {
		fmt.Println("还没有转发规则")
		return nil
	}
	printForwardRules(cfg)
	fmt.Println("服务状态:", forwardStatus())
	return nil
}

func printForwardRules(cfg forward.Config) {
	fmt.Println("转发规则:")
	for _, r := range cfg.Rules {
		fmt.Printf("  本机 %-5d → %s（%s）\n", r.Port, r.Target, r.Protocols())
	}
}

func cmdForwardRun(args []string) error {
	fset := flag.NewFlagSet("forward run", flag.ContinueOnError)
	cfgPath := fset.String("config", defaultForwardConfig(), "配置文件路径")
	if _, err := parse(fset, args, ""); err != nil {
		return err
	}
	cfg, err := forward.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	ctx, cancel := SignalContext()
	defer cancel()
	return forward.NewServer(log.New(os.Stderr, "", log.LstdFlags)).Run(ctx, cfg)
}
