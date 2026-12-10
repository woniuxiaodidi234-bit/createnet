package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"

	"github.com/woniuxiaodidi234-bit/nettest/internal/probe"
)

// probeFlags are the connection flags shared by run and install.
type probeFlags struct {
	config     string
	hub        string
	token      string
	pin        string
	listenPort int
}

func (p *probeFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&p.config, "config", probe.DefaultConfigPath(), "配置文件路径")
	fs.StringVar(&p.hub, "hub", "", "汇总端地址，例如 https://1.2.3.4:9480（覆盖配置文件）")
	fs.StringVar(&p.token, "token", "", "探针令牌（覆盖配置文件）")
	fs.StringVar(&p.pin, "pin", "", "汇总端证书指纹 sha256//...（覆盖配置文件）")
	fs.IntVar(&p.listenPort, "listen-port", 0, "回显服务监听端口，默认 9481（覆盖配置文件）")
}

// load reads the config file (if present) and applies the flags.
func (p *probeFlags) load(fset *flag.FlagSet) (probe.Config, error) {
	explicit := false
	fset.Visit(func(f *flag.Flag) {
		if f.Name == "config" {
			explicit = true
		}
	})
	cfg, err := probe.LoadConfig(p.config)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) || explicit {
			return cfg, err
		}
	}
	if p.hub != "" {
		cfg.Hub = p.hub
	}
	if p.token != "" {
		cfg.Token = p.token
	}
	if p.pin != "" {
		cfg.Pin = p.pin
	}
	if p.listenPort != 0 {
		cfg.ListenPort = p.listenPort
	}
	if err := cfg.Normalize(); err != nil {
		return cfg, fmt.Errorf("%w（配置文件 %s）", err, p.config)
	}
	return cfg, nil
}

func cmdProbeRun(args []string) error {
	fset := flag.NewFlagSet("run", flag.ContinueOnError)
	var pf probeFlags
	pf.register(fset)
	if _, err := parse(fset, args, ""); err != nil {
		return err
	}
	cfg, err := pf.load(fset)
	if err != nil {
		return err
	}
	run := func(ctx context.Context, w io.Writer) error {
		a, err := probe.NewAgent(cfg, log.New(w, "", log.LstdFlags))
		if err != nil {
			return err
		}
		return a.Run(ctx)
	}
	// Under the Windows service manager the program must answer its
	// control requests instead of waiting for signals.
	if handled, err := runAsService(run); handled {
		return err
	}
	ctx, cancel := SignalContext()
	defer cancel()
	return run(ctx, os.Stderr)
}

// ProbeCommands returns the probe commands: run, install and uninstall.
func ProbeCommands(bin ProbeBin) map[string]Command {
	cmds := map[string]Command{
		"run": {"运行探针（前台）", cmdProbeRun},
	}
	for k, v := range serviceCommands(bin) {
		cmds[k] = v
	}
	return cmds
}

// Group wraps commands as one subcommand: "nettest probe run ...".
func Group(prog, summary string, cmds map[string]Command) Command {
	return Command{Summary: summary, Run: func(args []string) error {
		if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
			usage(prog, cmds)
			return nil
		}
		c, ok := cmds[args[0]]
		if !ok {
			usage(prog, cmds)
			return fmt.Errorf("未知命令 %q", args[0])
		}
		return c.Run(args[1:])
	}}
}
