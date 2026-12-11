# nettest：中转线路测评工具

我有本地的机器，也有落地机，缺一个高峰期不卡的中转，所以需要一个网络监测工具。

起点（本地网络）和落地（纯净家宽 IP）都是固定的，只有中转可以选。本工具会在起点和落地上（以及买下后的中转上）运行探针，长期测量候选中转，估算"起点 → 中转 → 落地"这段链路的延迟、丢包、抖动和晚高峰稳定性，然后：

- 给每个候选中转打出游戏、直播两种评分，并标出数据可信度（A–E）；
- 推荐中转放在哪个位置、选哪家供应商；
- 中转买下后，一键部署探针，实测验收；
- 长期监测正在使用的线路，出问题时判断是哪一段，并通过 Webhook 告警；
- 选好以后，用两行命令**搭好线路**：落地装 sing-box（REALITY + Hysteria2，老脚本里的 VMess、VLESS、Trojan、Shadowsocks、Socks 和 TUIC 也可以加开），中转做 TCP+UDP 转发（也可以选 iptables 或 GOST 式的 ws、wss、tls、quic 隧道），电脑（Windows、macOS）用 Clash Verge Rev，线路、协议、全局还是绕过国内都由你自己选。习惯 Multi-EasyGost（gost.sh）的，可以用 `line.sh gost` 打开一样的 GOST 菜单：tls/ws/wss 加密隧道和解密、ss/socks5/http、多落地均衡负载、CDN 自选节点、证书、定时重启，配置和原脚本通用。

测量部分不碰业务流量；不自己做加速客户端。

```
本地（起点）──── 第一段 ────▶ 候选中转 ──── 第二段 ────▶ 落地（家宽 IP）
  本地探针 测候选的入口测试点            落地探针 测候选的出口测试点
                       两段逐分钟合成 = 全程预估
          买下中转、装上中转探针以后，改为探针之间实测（A 级）
```

- 设计文档：[docs/](docs/)
- AI 编程助手请先阅读 [AGENTS.md](AGENTS.md)

## 新服务器一条命令搭线路

程序和脚本都发布在 [Releases](https://github.com/woniuxiaodidi234-bit/createnet/releases)。新开的 VPS 直接从 GitHub 下载，不需要汇总端。Debian、Ubuntu 等 Linux 都可以，用 root 执行。

落地机（装 sing-box，最后输出**线路码**）：

```bash
curl -fsSL https://github.com/woniuxiaodidi234-bit/createnet/releases/latest/download/line.sh | sudo sh -s -- landing
```

在终端里运行时，脚本会依次问你**协议、端口和密码**，直接回车用默认值：

- 协议：1) VLESS+REALITY（TCP）+ Hysteria2（UDP），推荐；2) 只开 VLESS+REALITY。
- 端口：默认 443；443 已经被 nginx 等程序占用时，会建议一个空闲的端口（8443、2053……）。
- 密码：回车随机生成；自己设的密码 8 位以上，只能用英文字母、数字和 `. _ ~ -`。它就是 Hysteria2 的密码，VLESS 的 UUID 也由它生成（和 `xray uuid -i 密码` 相同）。

也可以直接写在命令里，不再询问（`-y` 表示其他的都用默认值）：

```bash
curl -fsSL https://github.com/woniuxiaodidi234-bit/createnet/releases/latest/download/line.sh | sudo sh -s -- landing --port 8443 --proto both --password 你的密码 -y
```

脚本还会问**地址**（中转和客户端连接落地用的，默认是检测到的公网 IP；可以填 IP 或域名，家宽动态 IP 填 DDNS 域名）、伪装网站和线路名称。

中转机同样会问：转发哪些协议（TCP 和 UDP，或者只转发 TCP）、监听端口（默认随机）、客户端连接用的地址（IP 或域名，NAT 机填外部地址）和端口（NAT 机填映射端口）、线路名称。中转不问密码：它只转发、不解密，客户端用的是落地的密码。

搭好以后想改端口、协议或密码：再运行一次 `landing --ask`（回车保留原来的），或者直接加 `--port`、`--proto reality`、`--password`；改过以后中转要用新的线路码重新运行 relay。

中转机（把 `线路码` 换成落地机输出的那一串）：

```bash
curl -fsSL https://github.com/woniuxiaodidi234-bit/createnet/releases/latest/download/line.sh | sudo sh -s -- relay 线路码
```

- 脚本下载这个版本的 `nettest-probe` 并核对 SHA-256。机器上已经是这个版本时不再下载；发布了新版本，再运行一次就会升级。
- 直接用 root 登录、系统里没有 `sudo` 时（Debian 常见），去掉命令里的 `sudo`。系统里没有 curl 时，先运行 `apt update && apt install -y curl`。
- 网卡上只有内网地址的云服务器，脚本看不出公网 IP，会提示在命令末尾加上 `--addr 公网IP`。
- ufw、firewalld 由脚本自动放行；云服务商控制台里的安全组要自己放行（脚本会提醒）：落地机是线路端口的 TCP 和 UDP（默认 443），中转机是脚本输出的转发端口的 TCP 和 UDP。
- 国内的机器连 GitHub 可能很慢甚至连不上。这时改用汇总端网页里「搭建线路」的命令（从汇总端下载），或者把 `nettest-probe-linux-amd64`（ARM 用 `arm64`）传到机器上，放到 `/usr/local/bin/nettest-probe`、`chmod +x` 以后执行 `nettest-probe line relay 线路码`。

搭好以后电脑怎么连，见下文第 5 步。测线路、挑中转需要汇总端，按下面的快速开始来。

## 快速开始

### 1. 部署汇总端

汇总端放在一台常开、外网能访问的 Linux 上，可以是落地机，也可以另租一台便宜的 VPS。从 [Releases](https://github.com/woniuxiaodidi234-bit/createnet/releases) 下载 `nettest-hub-linux-amd64.tar.gz`（ARM 服务器用 `arm64`），或者自己编译（见下文），然后：

```bash
tar xzf nettest-hub-linux-amd64.tar.gz
```

```bash
cd nettest-hub-linux-amd64 && sudo ./nettest hub
```

首次启动会打印**管理令牌**和证书指纹，数据保存在 `/var/lib/nettest`（非 root 运行时是 `./data`）。防火墙放行 TCP 9480，用浏览器打开 `https://服务器IP:9480`。证书是自签名的，浏览器提示不安全时选择继续访问，再输入管理令牌登录。令牌忘了可以看 `/var/lib/nettest/admin_token`，或者用 `sudo ./nettest hub reset-token` 重置（重置后重启汇总端）。

发布包里的 `dist/` 目录是各平台的探针安装包，汇总端会自动找到它，用来提供安装命令和 SSH 部署。

**常驻运行**：把整个目录放到 `/opt/nettest`，写一个 systemd 服务。

```bash
sudo mkdir -p /opt/nettest && sudo cp -r nettest dist /opt/nettest/
```

```bash
sudo tee /etc/systemd/system/nettest-hub.service >/dev/null <<'EOF'
[Unit]
Description=nettest hub
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/opt/nettest/nettest hub --data /var/lib/nettest
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF
```

```bash
sudo systemctl daemon-reload && sudo systemctl enable --now nettest-hub
```

已经有域名和反向代理（Caddy、Nginx）时，可以用 `--tls off --listen 127.0.0.1:9480 --trust-proxy` 放到代理后面，或者用 `--tls-cert`、`--tls-key` 指定正式证书。

### 2. 安装探针

在界面的"探针"页添加**本地探针**和**落地探针**，点"安装命令"复制对应平台的一行命令：

| 平台 | 做法 |
|---|---|
| Linux、macOS | 在终端里运行 `curl … \| sudo sh`。命令里带着汇总端的证书指纹，下载时会校验 |
| Windows | 在"以管理员身份运行"的 PowerShell 里运行，探针装成 Windows 服务 |
| 路由器、NAS | 选"手动安装"，下载对应架构的程序后执行界面给出的 `install` 命令 |
| Android | 在 Termux 里运行 android/arm64 版探针（前台运行，手机更适合用来看结果） |

探针会装成系统服务并开机自启（Linux 支持 systemd、OpenRC、OpenWrt procd，都没有时退回到 cron 或 rc.local）。探针总是主动连接汇总端，所以本地探针在家庭 NAT 后面也能工作。落地探针和中转探针在 A 级实测和验收时要被其他探针访问，需要放行 TCP+UDP 9481（端口可以在界面里改；NAT 机填写映射后的公网端口）。

卸载（`--purge` 同时删除配置文件；程序本身留在原处，不需要可以再删掉）：

```bash
sudo nettest-probe uninstall --purge && sudo rm /usr/local/bin/nettest-probe
```

Windows 上在管理员 PowerShell 里运行 `& "$env:ProgramFiles\nettest\nettest-probe.exe" uninstall --purge`，再删除 `%ProgramFiles%\nettest` 目录。

### 3. 建方案，录入候选

1. **方案**：选一个本地探针和一个落地探针，设置时区和晚高峰时段（默认北京时间 20:00–23:00）。
2. **候选中转**：填写供应商、类型（专线、优化 VPS、普通 VPS、NAT）、位置和线路类型，再添加测试点：
   - 服务商公布的测试 IP：B 级，最可信的买前数据；
   - 同机房的参考 IP：C 级；
   - 什么都没有的候选也可以录入，系统会借用同位置、同线路类型候选的数据估算（D 级）。
3. 候选可以导出成 JSON 文件，换一台汇总端后再导入。

### 4. 看结果，买下，验收

- 至少测 3 天，并覆盖晚高峰和周末。**总览**页给出排名（游戏、直播两种评分）、位置推荐和供应商汇总；点进候选可以看延迟、丢包、抖动曲线和 24 小时分布。
- 买下排名靠前的候选（优先选月付或有退款期的）。先在"探针"页添加一个角色为"中转"的探针，再到候选详情里关联它，点"部署中转探针"用 **SSH 一键部署**装好（也可以复制安装命令手动装）。保存后系统自动开始 A 级实测；需要时点"发起验收"（模拟游戏的 UDP 突发测试和分方向的带宽测试，填写了转发地址和端口时再测一次全程）。
- 把选中的中转标为"使用中"，在**设置**里填写 Webhook（Bark、Server 酱、Telegram 或通用 JSON），线路出问题时会收到告警，并告诉你是哪一段出了问题。

### 5. 搭线路

在**探针**页展开「搭建线路」复制命令，或者用上面从 GitHub 下载的命令（详细说明见 [docs/07](docs/07-line.md)）：

1. **落地机**（root）：`curl … /line.sh | sudo sh -s -- landing`。下载并校验 sing-box，TCP 端口跑 VLESS + REALITY（借用 www.microsoft.com 的握手做伪装，可用 `--sni` 换），同号 UDP 端口跑 Hysteria2，开启 BBR，最后输出**线路码**。端口、协议和密码会询问，也可以用 `--port`、`--proto`、`--password` 给出；`--extra tuic,ss,vmess-ws,vless-ws-tls,trojan,socks`（或 `all`）加开其他协议，每个一个端口。
2. **中转机**（root）：`curl … /line.sh | sudo sh -s -- relay 线路码`。开一个高位端口（端口、协议、地址都会询问，默认随机端口；国内云的 80/443 要备案），把落地每个协议的 TCP 和 UDP 转给落地，输出 Clash Verge Rev 配置文件和分享链接。转发方式会询问，也可以用 `--mode` 给出：`forward`（默认，自带的转发）、`iptables`（内核转发，像 natcfg）、`ws`、`wss`、`tls`、`quic`（GOST 式隧道，落地要开对应的协议）。中转上没有密钥，看不到内容。
3. **电脑**：Clash Verge Rev（Windows、macOS 通用）→「订阅」→「新建」→ 类型选 Local，选中转生成的 `clash-端口.yaml`；在「设置」里打开「虚拟网卡模式」。怎么走由你决定：「代理」页的「节点选择」里选线路和协议（每条线路的每个协议是一个节点，打游戏建议 Hysteria2，UDP 被限速时换 REALITY）；首页选「规则」（绕过局域网和中国大陆）或「全局」（全部走代理，国内也走）。

**GOST 菜单**（和 Multi-EasyGost 的 gost.sh 一样）：在任意一台机器上用 root 执行 `curl … /line.sh | sudo sh -s -- gost`（已装好的执行 `nettest-probe line gost`），按编号选择：1 安装，7 新增配置（[1] 不加密转发、[2] 加密隧道、[3] 解密、[4] ss/socks5/http、[5] 均衡负载、[6] CDN），8 查看，9 删除，10 定时重启，11 证书。以前用 gost.sh 配好的机器，菜单里能直接看到原来的配置。说明见 docs/07 第 12 节。

以后在服务器上用 `nettest-probe line links` 再看配置和链接，`line status` 看状态，`line uninstall` 卸载。想让探针实测经过这条线路的全程，在中转上再加一条指向落地探针回显端口的转发（见 docs/07 第 3.4 节）。

## 命令行工具

不依赖汇总端，手动排查时用（`nettest-probe` 里也有这些命令）：

```bash
nettest ping 1.1.1.1            # ICMP
nettest tcping 1.1.1.1:443      # TCP 连接延迟
nettest trace 1.1.1.1           # 路由追踪
nettest echo                    # 运行回显服务，配合 udping、burst、bw 使用
nettest version
```

`udping`（UDP 往返和分方向丢包）、`burst`（模拟游戏流量）、`bw`（带宽）需要对端运行回显服务，并用 `--key` 指定相同的认证密钥。

## 端口

| 端口 | 用途 |
|---|---|
| TCP 9480 | 汇总端：Web 界面和探针连接（HTTPS），`--listen` 可改 |
| TCP + UDP 9481 | 探针的回显服务：A 级实测和验收时使用，界面里可改 |
| TCP + UDP 443 | 线路落地（sing-box），`line landing --port` 可改 |
| TCP + UDP 20000–50000 中随机一个 | 线路中转，`line relay --port` 可指定 |

## 安全和隐私

- 汇总端默认使用自签名证书，探针用公钥指纹校验汇总端；管理接口需要管理令牌，每个探针有自己的令牌。
- SSH 部署用的密码或私钥只使用一次，不保存，也不写进日志。
- 不收集遥测，不向第三方发送数据。唯一的外部查询是用 Team Cymru 的 DNS 服务查询路由追踪里 IP 的归属 ASN，可以在设置里关闭。
- 分钟数据默认保存 60 天，路由追踪保存 30 天，可以在设置里修改。
- 搭线路时（手动执行）会从 GitHub 下载固定版本的 sing-box 并校验 SHA-256（落地上，以及选了隧道方式的中转上；也可以 `--sing-box` 离线安装），并检查伪装网站是否支持 TLS 1.3。用 GitHub 发布的 `line.sh` 时，还会从本项目的 Releases 下载 `nettest-probe` 并核对 SHA-256。线路码、分享链接和客户端配置都含密码，只保存在落地机和中转机上，汇总端不保存。

## 从源码编译

需要 Go 1.26 或更新版本，不需要 CGO。

```bash
go build -o nettest ./cmd/nettest
```

```bash
go build -o nettest-probe ./cmd/nettest-probe
```

交叉编译全部平台，输出到 `dist/`（汇总端发布包、各平台的完整程序和探针、`SHA256SUMS`）：

```bash
./scripts/build-release.sh v0.1.0
```

在源码目录里直接运行汇总端（`--dist` 指向上一步的输出）：

```bash
go run ./cmd/nettest hub --data ./data --dist ./dist
```

公开仓库的 main 分支每次推送、测试通过后，GitHub Actions 自动把版本号加一（v0.1.1 → v0.1.2）编译并发布到 Releases；推送 `v*` 标签，或者在 Actions 页面手动运行 ci 并填写版本号（例如 `v0.2.0`）也会发布，用来跳到新的大版本号。发布里还有从 GitHub 下载程序的 `line.sh`（设置 `RELEASE_REPO=owner/name` 时由 `build-release.sh` 生成）。

## 开发

```bash
go vet ./...
```

```bash
go test ./...
```

界面在 `web/` 下，不需要构建。用演示数据看界面效果（数据全部是测试代码生成的）：

```bash
NETTEST_UI_DEMO=127.0.0.1:19480 go test ./internal/hub -run TestUIDemo -v -timeout 0
```

修改代码前请先读 [AGENTS.md](AGENTS.md) 和 [docs/](docs/)。
