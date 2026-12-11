# 02 架构设计

## 1. 组件总览

```
        浏览器（Windows / macOS / Linux / iOS / Android）
                         │  HTTPS + 管理令牌
                         ▼
   ┌───────────────── 汇总端 hub（nettest hub）─────────────────┐
   │ HTTP 接口 · 长轮询任务分发 · 预估引擎 · 告警 · SSH 部署      │
   │ 内嵌 Web 界面 · SQLite 存储 · 探针安装包下载                 │
   └────────▲──────────────────▲──────────────────▲─────────────┘
            │ HTTPS 长轮询 + 结果上报（探针令牌，探针主动连出）
   ┌────────┴──────┐   ┌───────┴───────┐   ┌──────┴────────┐
   │ 本地探针 origin│   │ 落地探针 landing│   │ 中转探针 relay │（买下后才装）
   └───────┬───────┘   └───────┬───────┘   └──────┬────────┘
           │                   │                  │
           ▼                   ▼                  ▼
   候选中转的测试点（ICMP / TCP）    其他探针的回显服务（UDP 回显 / TCP 带宽，端口 9481）
```

- **汇总端**和探针用同一套代码：完整程序 `nettest` 包含汇总端、探针和命令行工具；精简程序 `nettest-probe` 只含探针，装到中转和落地上。
- **探针总是主动连接汇总端**（出站 HTTPS），所以本地探针放在家庭 NAT 后面也能工作。
- 探针之间的 UDP 回显和带宽测试只在**中转买下后**（A 级）使用，被测的一方需要有可访问的端口。
- 第二阶段加了**搭建线路**（docs/07）：落地机上装 sing-box，中转机上用 `nettest-probe` 自带的转发服务，电脑上用 Clash Verge Rev。业务流量走"电脑 → 中转 → 落地"，不经过汇总端和探针。

## 2. 组件说明

### 2.1 汇总端（hub）

- 管理探针、供应商、候选中转、测试点、方案和设置。
- 根据方案和候选**自动算出每个探针该执行的任务**（规则见 docs/03 第 3 节）。配置一变，任务版本号就加一，通过长轮询推给探针。
- 接收探针上报的分钟统计和路由追踪结果，写入 SQLite。
- 预估引擎按需计算排名、位置推荐、详情曲线，结果缓存 60 秒。
- 按需作业：UDP 突发测试（模拟游戏）、带宽测试、单次路由追踪。验收测试就是由汇总端编排的一组作业。
- SSH 一键部署：用户提供 SSH 地址和密码或私钥，汇总端登录中转，上传对应架构的探针程序，写好配置，安装为服务并启动，过程日志实时推给界面。只支持 Linux 和 macOS；普通用户登录时用 sudo（有密码就用密码，没有就要求免密 sudo，上传程序前先检查）。**凭据只用这一次，不保存，也不写进日志。**
- 告警：后台每分钟检查一次"使用中"的线路，异常时通过 Webhook 通知。
- 数据清理：每天删除超过保存期限的数据。
- 提供 `/install.sh` 和 `/dl/<文件名>`，供探针安装时下载。

### 2.2 探针（probe）

- 启动后先向汇总端发送 hello 登记，然后进入长轮询，拿到任务列表和作业。
- **持续任务**（ICMP、TCP、UDP、路由追踪）按各自的间隔执行；结果按**分钟**聚合，每 15 秒批量上报一次。
- **回显服务**：在 `listen_port`（默认 9481）同时监听 UDP 回显和 TCP 带宽测试，只响应带有正确认证字段的请求。
- 汇总端连不上时，结果先存在内存里（最多 5 万条分钟记录），恢复后补传；超过上限就丢弃最旧的记录。
- 支持安装为系统服务：Linux 用 systemd；没有 systemd 时，Alpine 等用 OpenRC，OpenWrt 用 procd，其余退回到后台进程加 cron @reboot（没有 cron 时用 /etc/rc.local）。macOS 用 launchd，Windows 用服务控制管理器（SCM，失败后自动重启）。程序安装到 `/usr/local/bin/`（Windows 是 `%ProgramFiles%\nettest\`），配置文件在 `/etc/nettest/probe.json`（macOS 是 `/Library/Application Support/nettest/`，Windows 是 `%ProgramData%\nettest\`）。

### 2.3 Web 界面

- 由汇总端内嵌并提供，不需要单独部署。
- 纯 ES Module，不需要构建步骤：Preact + htm 负责界面，uPlot 负责时间序列图表，相关文件都放在仓库的 `web/vendor/` 下。
- 适配手机屏幕，提供 PWA manifest，可以"添加到主屏幕"。

### 2.4 命令行

- `nettest ping|tcping|udping|burst|trace|bw <目标>`、`nettest echo`：不依赖汇总端的单次测量，方便手动排查（`nettest-probe` 里也有）。
- `nettest hub [--data 目录] [--listen :9480] [--tls self|off] [--tls-cert 文件 --tls-key 文件] [--trust-proxy] [--dist 目录]`：启动汇总端；`nettest hub reset-token` 重置管理令牌。不指定 `--dist` 时，先用 `<数据目录>/dist`，它不存在就用程序所在目录下的 `dist/`（发布包的布局），所以发布包解压后可以直接运行。
- `nettest probe run|install|uninstall`，以及精简程序里的 `nettest-probe run|install|uninstall`：前台运行探针、安装为系统服务、卸载。参数 `--config`、`--hub`、`--token`、`--pin`、`--listen-port`，命令行参数覆盖配置文件。`install` 会把程序复制到标准位置、写好配置文件、注册服务并启动；`uninstall --purge` 会同时删除配置文件。
- `nettest-probe line landing|relay|links|status|uninstall`（`nettest line ...` 相同）：搭建线路，只支持 Linux，见 docs/07。
- `nettest-probe forward add|del|list|run`：TCP+UDP 端口转发，规则在 `/etc/nettest/forward.json`，安装为服务 `nettest-forward`。中转线路就是一条转发规则。

### 2.5 搭建线路（第二阶段）

- **落地**：`line landing` 下载固定版本的 sing-box（校验 SHA-256），生成密钥和自签名证书，配置 VLESS + REALITY（TCP）和 Hysteria2（同号 UDP），可加开 TUIC、SS2022、VMess-WS、VLESS-WS-TLS、Trojan、Socks5（各一个端口），安装为服务 `nettest-landing`，输出线路码。
- **中转**：`line relay <线路码>` 在本机给落地的每个协议开一个端口，默认把 TCP 和 UDP 原样转给落地（`internal/forward`，用户态转发）；也可以选 iptables 内核转发（服务 `nettest-relay-nat`，只用自己的链），或者用 sing-box 实现的 ws、wss、tls、quic 隧道（服务 `nettest-relay-tunnel`）。输出 Clash Verge Rev 配置和分享链接。
- **汇总端**：提供启动脚本 `/line.sh`（没装探针程序的服务器先从汇总端下载，再执行 `line`）、`GET /ip`（让服务器知道自己的公网地址）和 `GET /api/line`（界面上的命令）。汇总端不保存线路的密钥。
- **GitHub 发布**：每个发布里还有一个 `line.sh`，从同一个发布下载 `nettest-probe` 并核对 SHA-256，不需要汇总端（docs/07 第 3 节）。
- 协议选择、转发方式、客户端和安全细节见 docs/07。

## 3. 部署拓扑

| 角色 | 放在哪里 | 端口 |
|---|---|---|
| 汇总端 | 一台常开、外网能访问的 Linux：可以是落地机，也可以另外租一台便宜 VPS | TCP 9480（HTTPS，可改） |
| 本地探针 | 本地常开的电脑、软路由或 NAS | 不需要入站端口 |
| 落地探针 | 落地机 | TCP+UDP 9481（A 级测试时需要外部能访问） |
| 中转探针 | 买下的中转 | TCP+UDP 9481；NAT 机填写映射后的公网端口 |
| 线路落地（sing-box） | 落地机 | TCP+UDP 同号，默认 443（`line landing --port`） |
| 线路中转（转发服务） | 中转 | TCP+UDP 同号，默认在 20000–50000 之间随机（国内云的 80/443 会检查备案）；NAT 机用 `--public-port` 填映射后的端口 |

汇总端和落地探针可以装在同一台机器上。

## 4. 通信

| 链路 | 协议 | 说明 |
|---|---|---|
| 探针 → 汇总端 | HTTPS + JSON | hello、长轮询（最长 25 秒）、上报结果、回报作业结果。请求头 `Authorization: Bearer <探针令牌>` |
| 浏览器 → 汇总端 | HTTPS + JSON | REST 接口，请求头 `Authorization: Bearer <管理令牌>` |
| 探针 → 探针 | UDP 回显 / TCP 带宽 | 自定义二进制格式，带认证字段，见 docs/04 |
| 探针 → 测试点 | ICMP Echo / TCP 握手 / 路由追踪 | 标准协议 |
| 汇总端 → 中转 | SSH | 只在一键部署时使用 |

## 5. 安全

1. **TLS**：汇总端默认使用**自签名证书**（首次启动时生成，保存在数据目录）。探针用**公钥指纹固定**（SPKI SHA-256）来验证汇总端，安装命令里自带指纹，`curl` 用 `--pinnedpubkey` 校验。也可以用 `--tls-cert/--tls-key` 指定正式证书，或用 `--tls=off` 关闭 TLS，放到 Caddy/Nginx 后面。
2. **管理令牌**：首次启动时随机生成，打印到控制台，并保存在数据目录的 `admin_token` 文件里。可以用 `nettest hub reset-token` 重置。
3. **探针令牌**：每个探针一个，随机 32 字节。令牌明文存在汇总端数据库里，以便随时重新生成安装命令；这是个人工具的取舍。
4. **回显认证**：汇总端生成一个 `mesh_key` 下发给所有探针。UDP 回显和 TCP 带宽的请求里必须带上由它派生的 8 字节认证值，否则直接丢弃。回包大小等于请求大小，不会被用来做放大攻击。
5. **限流**：回显服务最多跟踪 4096 个会话；带宽测试同时最多 2 个，单次最长 60 秒。
6. **SSH 凭据**只在部署时使用一次，不写入数据库和日志。主机指纹首次信任后记录下来，供界面展示。用普通用户登录时，程序先以这个用户的身份上传到 `/tmp`，再由 root 复制成一个新文件放到安装目录（不是直接移动过去），所以以 root 运行的探针程序属主是 root，登录用户事后不能替换它。
7. **测量克制**：最小间隔是 ICMP 1 秒、TCP 2 秒；同机房参考（C 级）的默认间隔是 10 秒；不扫描网段和端口。
8. **线路**：线路码、分享链接和客户端配置都含密码，只保存在落地机和中转机上（文件权限 0600），汇总端不保存。sing-box 只安装程序里固定的版本，SHA-256 不对就拒绝；客户端固定 Hysteria2 自签名证书的指纹。线路服务的 systemd 单元加了加固项。详见 docs/07 第 8 节。

## 6. 数据目录

**汇总端**（`--data`，默认 `/var/lib/nettest`，非 root 用户运行时默认 `./data`）：

```
nettest.db           SQLite 数据库
tls/cert.pem         自签名证书
tls/key.pem
admin_token          管理令牌
dist/                探针安装包：nettest-probe-<os>-<arch>[.exe]，供下载和 SSH 部署
                     （这个目录不存在时，改用程序所在目录下的 dist/）
```

**线路**（Linux）：`/etc/nettest/line/`（密钥、sing-box 配置、证书、客户端配置）、`/etc/nettest/forward.json`（转发规则）、`/usr/local/lib/nettest/sing-box`、`/etc/sysctl.d/90-nettest-line.conf`，见 docs/07 第 7 节。

**探针**：配置文件默认是 `/etc/nettest/probe.json`（Windows 为 `C:\ProgramData\nettest\probe.json`，macOS 为 `/Library/Application Support/nettest/probe.json`），也可以用 `--config` 指定。

## 7. 可靠性

- 探针上报失败时，按 1、2、4…最长 60 秒的间隔退避重试；分钟记录用 `(probe_id, task_key, ts)` 作主键做 upsert，重复上报不会产生重复数据。
- 时钟偏差：hello 时探针会带上本机时间。偏差超过 5 秒时，汇总端在界面上提示"请开启 NTP 时间同步"。合成两段数据时按分钟对齐，几秒的偏差影响不大。
- 汇总端重启后，探针的长轮询会自动重连，内存里缓存的结果会补传。
- 探针离线超过 2 分钟，界面上就显示为离线。

## 8. 平台能力

| 能力 | Linux | macOS | Windows | Android（Termux） |
|---|---|---|---|---|
| ICMP ping | root、CAP_NET_RAW，或 `ping_group_range` 允许时可用 | 不需要权限（SOCK_DGRAM） | 原始套接字，一般不需要管理员 | 视设备而定，不行时用 TCP |
| TCP 连接延迟 | ✅ | ✅ | ✅ | ✅ |
| UDP 回显 | ✅ | ✅ | ✅ | ✅ |
| 路由追踪 | 需要 root 或 CAP_NET_RAW | 需要 root | 视系统而定 | 通常不可用 |
| 安装为服务 | systemd / cron | launchd | SCM | — |

ICMP 不可用时，探针会在上报里注明原因，汇总端自动改用该测试点的 TCP 数据（如果有的话）。

## 9. 技术选型

| 选择 | 理由 |
|---|---|
| Go 1.26，`CGO_ENABLED=0` | 编译出来就是一个文件，交叉编译方便，占用资源少，适合配置很低的 NAT 机；GOST 也是 Go 写的（线路本身没有用 GOST，见 docs/07 第 1 节；`line gost` 菜单下载 GOST v2 程序单独运行，不链接进 nettest，见 docs/07 第 12 节） |
| `modernc.org/sqlite` | 纯 Go 实现的 SQLite，不需要 CGO |
| `golang.org/x/net` | ICMP 和 IPv4/IPv6 套接字控制 |
| `golang.org/x/crypto/ssh` | SSH 一键部署 |
| `golang.org/x/crypto/acme` | `line gost` 菜单申请 Let's Encrypt 证书（代替 Multi-EasyGost 用的 acme.sh，不用再下载一个脚本）；已有的依赖，没有新增模块 |
| `golang.org/x/sys` | Windows 服务、套接字选项 |
| `net/http` 自带的 ServeMux（Go 1.22 起支持按方法和路径参数路由） | 不需要第三方路由库 |
| Preact + htm + uPlot（放在 `web/vendor/`） | 界面不需要 Node 构建步骤，`go build` 就能得到完整程序 |
| `time/tzdata` | 把时区数据打包进程序，Windows 和精简系统上也能正确换算高峰时段 |
| 落地服务端用 sing-box 1.14.8（单独下载的程序，不是 Go 依赖） | 一个进程同时提供 VLESS + REALITY 和 Hysteria2；有静态编译的 Linux 包（amd64、arm64 的 musl 版，armv7、386），不依赖 glibc。它不编进 nettest，只由 `line landing` 下载到落地机，版本和 SHA-256 固定在 `internal/line/singbox.go`。探针的测量功能仍然不依赖任何外部程序 |
| 中转默认用自带的用户态转发（`internal/forward`，只用标准库） | 不依赖 iptables，NAT 机和 OpenVZ/LXC 上也能用；TCP 拆成两段，跨境那段由中转的 BBR 控制；落地可以用域名。iptables 和隧道方式是给习惯老脚本的用户的选项。理由见 docs/07 第 2 节 |
| `line gost` 菜单用 GOST 2.12.0（单独下载的程序） | 用户以前的 Multi-EasyGost 脚本基于 GOST v2；用同一个程序才能和用户已有的 GOST 节点（2.11.2）对接，并且原样支持均衡负载、CDN Host、ss 的老加密方式。2.12.0 是 v2 的最后一版，有 amd64、arm64、armv7、386 的静态包；版本和 SHA-256 固定在 `internal/line/gost.go`。不编进 nettest |
| 客户端推荐 Clash Verge Rev（mihomo 内核） | Windows、macOS 通用，开源；支持 Hysteria2、REALITY、虚拟网卡和按进程分流，可以代替 macOS 上没有的 Netch |

第一阶段把计划中的 Flutter 原生客户端换成了内嵌 Web 界面，原因有三：五个平台都能直接用浏览器打开；iOS 不需要签名和开发者账号；在当前开发环境里可以完整验证。原生 App 放到第二阶段，届时可以复用这套 Web 界面，并通过 gomobile 内嵌 Go 探针，让手机也能直接充当起点测试（见 docs/06）。
