package main

import (
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"runtime"

	"github.com/woniuxiaodidi234-bit/nettest/internal/cli"
	"github.com/woniuxiaodidi234-bit/nettest/internal/hub"
)

func defaultDataDir() string {
	if runtime.GOOS != "windows" && os.Geteuid() == 0 {
		return "/var/lib/nettest"
	}
	return "./data"
}

func hubCommand(web fs.FS) cli.Command {
	return cli.Command{Summary: "启动汇总端（hub reset-token 可重置管理令牌）", Run: func(args []string) error {
		if len(args) > 0 && args[0] == "reset-token" {
			fset := flag.NewFlagSet("hub reset-token", flag.ContinueOnError)
			data := fset.String("data", defaultDataDir(), "数据目录")
			if err := fset.Parse(args[1:]); err != nil {
				return err
			}
			tok, err := hub.ResetAdminToken(*data)
			if err != nil {
				return err
			}
			fmt.Println("新的管理令牌:", tok)
			fmt.Println("请重启汇总端使其生效。")
			return nil
		}
		fset := flag.NewFlagSet("hub", flag.ContinueOnError)
		data := fset.String("data", defaultDataDir(), "数据目录")
		listen := fset.String("listen", ":9480", "监听地址")
		tlsMode := fset.String("tls", "self", "TLS 模式：self（自签名证书，默认）或 off（关闭，放在反向代理后面时用）")
		cert := fset.String("tls-cert", "", "正式证书文件（PEM），和 --tls-key 一起使用")
		key := fset.String("tls-key", "", "正式证书私钥文件（PEM）")
		trust := fset.Bool("trust-proxy", false, "信任 X-Forwarded-For / X-Real-IP（放在反向代理后面时开启）")
		dist := fset.String("dist", "", "探针安装包目录（默认 <数据目录>/dist；它不存在时用程序所在目录下的 dist）")
		if err := fset.Parse(args); err != nil {
			return err
		}
		if *dist == "" {
			*dist = hub.DefaultDistDir(*data)
		}
		mode := *tlsMode
		if *cert != "" || *key != "" {
			if *cert == "" || *key == "" {
				return fmt.Errorf("--tls-cert 和 --tls-key 需要同时指定")
			}
			mode = "custom"
		}
		h, err := hub.New(hub.Options{
			DataDir: *data, Listen: *listen, TLSMode: mode, TLSCert: *cert, TLSKey: *key,
			TrustProxy: *trust, DistDir: *dist, WebFS: web,
			Logger: log.New(os.Stderr, "", log.LstdFlags),
		})
		if err != nil {
			return err
		}
		defer h.Close()
		ctx, cancel := cli.SignalContext()
		defer cancel()
		return h.Run(ctx)
	}}
}
