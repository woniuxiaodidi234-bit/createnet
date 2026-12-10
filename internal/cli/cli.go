// Package cli implements the command line front-ends shared by the nettest
// and nettest-probe binaries.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/woniuxiaodidi234-bit/nettest/internal/measure"
	"github.com/woniuxiaodidi234-bit/nettest/internal/version"
)

// Command is a subcommand entry point; args excludes the command name.
type Command struct {
	Summary string
	Run     func(args []string) error
}

// Main dispatches to the named subcommand and exits with its status.
func Main(prog string, args []string, cmds map[string]Command) {
	cmds["version"] = Command{Summary: "显示版本", Run: func([]string) error {
		fmt.Println(version.Version)
		return nil
	}}
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		usage(prog, cmds)
		if len(args) == 0 {
			os.Exit(2)
		}
		return
	}
	c, ok := cmds[args[0]]
	if !ok {
		fmt.Fprintf(os.Stderr, "未知命令 %q\n\n", args[0])
		usage(prog, cmds)
		os.Exit(2)
	}
	if err := c.Run(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

func usage(prog string, cmds map[string]Command) {
	fmt.Fprintf(os.Stderr, "用法: %s <命令> [参数]\n\n命令:\n", prog)
	names := make([]string, 0, len(cmds))
	for n := range cmds {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(os.Stderr, "  %-10s %s\n", n, cmds[n].Summary)
	}
	fmt.Fprintf(os.Stderr, "\n查看某个命令的参数: %s <命令> -h\n", prog)
}

// SignalContext returns a context cancelled on SIGINT/SIGTERM.
func SignalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// MeasureCommands returns the one-off measurement commands.
func MeasureCommands() map[string]Command {
	return map[string]Command{
		"ping":   {"ICMP ping 测试，例如 ping 1.1.1.1", cmdPing},
		"tcping": {"TCP 连接延迟测试，例如 tcping 1.1.1.1:443", cmdTCPing},
		"udping": {"对 nettest 回显服务做 UDP 测试（需要 --key）", cmdUDPing},
		"burst":  {"UDP 突发测试，模拟游戏流量（需要 --key）", cmdBurst},
		"trace":  {"路由追踪，例如 trace 1.1.1.1", cmdTrace},
		"bw":     {"带宽测试（对端需运行 nettest 回显服务，需要 --key）", cmdBW},
		"echo":   {"单独运行回显服务（UDP 回显 + TCP 带宽）", cmdEcho},
	}
}

type seriesFlags struct {
	count    int
	interval time.Duration
	timeout  time.Duration
	size     int
	asJSON   bool
}

func (s *seriesFlags) register(fs *flag.FlagSet, size int) {
	fs.IntVar(&s.count, "c", 10, "发送次数")
	fs.DurationVar(&s.interval, "i", time.Second, "间隔")
	fs.DurationVar(&s.timeout, "W", 2*time.Second, "超时")
	fs.IntVar(&s.size, "s", size, "包大小（字节）")
	fs.BoolVar(&s.asJSON, "json", false, "以 JSON 输出汇总结果")
}

func parse(fs *flag.FlagSet, args []string, positional string) ([]string, error) {
	// Allow flags after the positional argument: "ping 1.1.1.1 -c 5".
	var pos []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if positional != "" && len(pos) != 1 {
		return nil, fmt.Errorf("需要一个参数：%s", positional)
	}
	return pos, nil
}

func printSeries(target, method string, rtts []float64, err error, asJSON bool) error {
	sum := measure.Summarize(target, method, rtts)
	if err != nil && sum.Recv == 0 {
		sum.Error = err.Error()
	}
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(sum)
	}
	for i, r := range rtts {
		if math.IsNaN(r) {
			fmt.Printf("序号 %d: 超时\n", i+1)
		} else {
			fmt.Printf("序号 %d: %.2f ms\n", i+1, r)
		}
	}
	fmt.Printf("\n--- %s %s ---\n发送 %d，收到 %d，丢包 %.1f%%\n", target, method, sum.Sent, sum.Recv, sum.LossPct)
	if sum.Recv > 0 {
		fmt.Printf("延迟 最小/中位/平均/P95/最大 = %.2f/%.2f/%.2f/%.2f/%.2f ms，抖动 %s ms\n",
			*sum.Min, *sum.P50, *sum.Avg, *sum.P95, *sum.Max, fmtPtr(sum.Jitter))
	} else if err != nil {
		fmt.Println("错误:", err)
	}
	if errors.Is(err, measure.ErrRefused) {
		fmt.Println("注意：目标端口拒绝了连接（收到 RST），延迟按 RST 返回时间计算。")
	}
	return nil
}

func fmtPtr(p *float64) string {
	if p == nil {
		return "—"
	}
	return fmt.Sprintf("%.2f", *p)
}

func cmdPing(args []string) error {
	fs := flag.NewFlagSet("ping", flag.ContinueOnError)
	var sf seriesFlags
	sf.register(fs, 56)
	pos, err := parse(fs, args, "目标地址")
	if err != nil {
		return err
	}
	ctx, cancel := SignalContext()
	defer cancel()
	ip, err := measure.ResolveIP(ctx, pos[0])
	if err != nil {
		return err
	}
	p := measure.NewICMPPinger()
	defer p.Close()
	rtts, err := measure.PingSeries(ctx, p, ip, sf.count, sf.interval, sf.timeout, sf.size)
	return printSeries(pos[0], "icmp", rtts, err, sf.asJSON)
}

func cmdTCPing(args []string) error {
	fs := flag.NewFlagSet("tcping", flag.ContinueOnError)
	var sf seriesFlags
	sf.register(fs, 0)
	pos, err := parse(fs, args, "目标地址:端口")
	if err != nil {
		return err
	}
	if _, _, err := net.SplitHostPort(pos[0]); err != nil {
		return fmt.Errorf("地址格式应为 主机:端口")
	}
	ctx, cancel := SignalContext()
	defer cancel()
	rtts, err := measure.TCPPingSeries(ctx, pos[0], sf.count, sf.interval, sf.timeout)
	return printSeries(pos[0], "tcp", rtts, err, sf.asJSON)
}

func cmdUDPing(args []string) error {
	fs := flag.NewFlagSet("udping", flag.ContinueOnError)
	var sf seriesFlags
	sf.register(fs, measure.EchoDefaultLen)
	key := fs.String("key", "", "汇总端的 mesh_key（在探针配置或界面设置里可以看到）")
	pos, err := parse(fs, args, "目标地址:端口")
	if err != nil {
		return err
	}
	if *key == "" {
		return errors.New("缺少 --key")
	}
	ctx, cancel := SignalContext()
	defer cancel()
	rtts, err := measure.UDPPingSeries(ctx, pos[0], measure.DeriveAuth(*key), sf.count, sf.interval, sf.timeout, sf.size)
	if err != nil {
		return err
	}
	return printSeries(pos[0], "udp", rtts, nil, sf.asJSON)
}

func cmdBurst(args []string) error {
	fs := flag.NewFlagSet("burst", flag.ContinueOnError)
	key := fs.String("key", "", "mesh_key")
	rate := fs.Int("rate", 50, "每秒发包数")
	dur := fs.Duration("t", 60*time.Second, "持续时间")
	size := fs.Int("s", 100, "包大小（字节）")
	asJSON := fs.Bool("json", false, "JSON 输出")
	pos, err := parse(fs, args, "目标地址:端口")
	if err != nil {
		return err
	}
	if *key == "" {
		return errors.New("缺少 --key")
	}
	ctx, cancel := SignalContext()
	defer cancel()
	res, err := measure.UDPBurst(ctx, pos[0], measure.DeriveAuth(*key), measure.BurstOptions{Rate: *rate, Duration: *dur, Size: *size})
	if res == nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(res)
	}
	fmt.Printf("发送 %d，收到 %d，丢包 %.2f%%（去程 %.2f%%，回程 %.2f%%）\n", res.Sent, res.Recv, res.LossPct, res.UpLossPct, res.DownLossPct)
	fmt.Printf("延迟 P50/P95/P99/最大 = %s/%s/%s/%s ms\n", fmtPtr(res.RTTP50), fmtPtr(res.RTTP95), fmtPtr(res.RTTP99), fmtPtr(res.RTTMax))
	fmt.Printf("抖动 %s ms（去程 %s，回程 %s），最长连续丢包 %d，卡顿次数 %d\n", fmtPtr(res.Jitter), fmtPtr(res.UpJitter), fmtPtr(res.DownJitter), res.MaxBurst, res.BurstEvents)
	return nil
}

func cmdTrace(args []string) error {
	fs := flag.NewFlagSet("trace", flag.ContinueOnError)
	maxHops := fs.Int("m", 30, "最大跳数")
	asJSON := fs.Bool("json", false, "JSON 输出")
	pos, err := parse(fs, args, "目标地址")
	if err != nil {
		return err
	}
	ctx, cancel := SignalContext()
	defer cancel()
	res, err := measure.Traceroute(ctx, pos[0], measure.TraceOptions{MaxHops: *maxHops})
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(res)
	}
	for _, h := range res.Hops {
		ip := h.IP
		if ip == "" {
			ip = "*"
		}
		fmt.Printf("%2d  %-40s %s ms\n", h.TTL, ip, fmtPtr(h.RTT))
	}
	if !res.Reached {
		fmt.Println("（没有到达目标）")
	}
	return nil
}

func cmdBW(args []string) error {
	fs := flag.NewFlagSet("bw", flag.ContinueOnError)
	key := fs.String("key", "", "mesh_key")
	mode := fs.String("mode", "upload", "upload 上传 | download 下载")
	dur := fs.Duration("t", 10*time.Second, "时长（最长 60 秒）")
	streams := fs.Int("P", 1, "并发连接数（1–8）")
	asJSON := fs.Bool("json", false, "JSON 输出")
	pos, err := parse(fs, args, "目标地址:端口")
	if err != nil {
		return err
	}
	if *key == "" {
		return errors.New("缺少 --key")
	}
	ctx, cancel := SignalContext()
	defer cancel()
	res, err := measure.BandwidthTest(ctx, pos[0], measure.DeriveAuth(*key), *mode, *dur, *streams)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(res)
	}
	parts := make([]string, len(res.PerSecMbps))
	for i, v := range res.PerSecMbps {
		parts[i] = fmt.Sprintf("%.1f", v)
	}
	fmt.Printf("%s 平均 %.2f Mbps，最低一秒 %.2f Mbps，卡顿秒数 %d\n每秒: %s\n", res.Mode, res.Mbps, res.MinSecMbps, res.StallSeconds, strings.Join(parts, " "))
	return nil
}

func cmdEcho(args []string) error {
	fs := flag.NewFlagSet("echo", flag.ContinueOnError)
	listen := fs.String("listen", ":9481", "监听地址（UDP 和 TCP 同一个端口）")
	key := fs.String("key", "", "mesh_key")
	if _, err := parse(fs, args, ""); err != nil {
		return err
	}
	if *key == "" {
		return errors.New("缺少 --key")
	}
	r, err := measure.ListenResponder(*listen)
	if err != nil {
		return err
	}
	r.SetMeshKey(*key)
	fmt.Printf("回显服务已启动，端口 %d（按 Ctrl+C 退出）\n", r.Port())
	ctx, cancel := SignalContext()
	defer cancel()
	<-ctx.Done()
	return r.Close()
}
