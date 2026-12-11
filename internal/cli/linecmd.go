package cli

// LineCommand is "line": building the proxy line of docs/07 on the
// landing (sing-box) and on relays (the forward service).
func LineCommand(prog string, bin ProbeBin) Command {
	cmds := map[string]Command{
		"landing":   {"在落地机上安装 sing-box（TCP 端口: VLESS+REALITY，同号 UDP 端口: Hysteria2），输出线路码", func(a []string) error { return cmdLineLanding(prog, a) }},
		"relay":     {"在中转机上转发到落地: relay <线路码>，输出客户端配置和分享链接", func(a []string) error { return cmdLineRelay(prog, bin, a) }},
		"links":     {"再次显示线路码、分享链接和客户端配置（--yaml 输出 Clash Verge Rev 配置）", func(a []string) error { return cmdLineLinks(prog, a) }},
		"status":    {"查看本机线路服务的状态", cmdLineStatus},
		"gost":      {"GOST 菜单（和 Multi-EasyGost 的 gost.sh 一样：加密隧道、解密、ss/socks5/http、均衡负载、CDN、证书、定时重启）", cmdLineGost},
		"nat-run":   {"（iptables 转发服务调用）按线路设置 iptables 转发规则，前台运行", cmdLineNATRun},
		"uninstall": {"卸载本机的线路（落地的 sing-box、中转的转发、iptables 规则和隧道；--port 只删一条中转）", func(a []string) error { return cmdLineUninstall(bin, a) }},
	}
	return Group(prog+" line", "搭建线路：落地机运行 landing，中转机运行 relay（说明见 docs/07）", cmds)
}
