# 07 搭建线路（第二阶段）

第一阶段只测线路、选线路。第二阶段加上"搭线路"：选好中转以后，在落地机和中转机上各执行一行命令，就能搭好一条"电脑 → 中转 → 落地"的加密线路，并生成电脑上用的客户端配置。

```
电脑（Clash Verge Rev）──▶ 中转（nettest-probe 转发 TCP+UDP）──▶ 落地（sing-box）──▶ 游戏服务器 / 直播平台
        └──────── REALITY（TCP）/ Hysteria2（UDP）：端到端加密，中转看不到内容 ────────┘
```

- **落地**：sing-box 在**同一个端口号**上提供两种协议：TCP 上是 VLESS + Vision + REALITY，UDP 上是 Hysteria2。
- **中转**：`nettest-probe` 自带的用户态转发服务，把一个端口的 TCP 和 UDP 原样转给落地。中转上没有密钥，解不开流量。
- **电脑**：Windows 和 macOS 都用 Clash Verge Rev（mihomo 内核），打开虚拟网卡（TUN）模式。走哪条线路、用哪个协议、全局还是绕过国内，都由用户在客户端里选，配置不替用户做决定（第 5 节）。

测量部分不变：探针不碰业务流量；线路的延迟、丢包和高峰表现仍由中转、落地上的探针实测（A 级）。

## 1. 协议选择

两个协议都提供，用哪个由用户在客户端里选。下表是建议：

| 用途 | 建议的协议 | 理由 |
|---|---|---|
| 游戏（TCP 和 UDP 都要） | Hysteria2（QUIC，走 UDP） | 游戏的 UDP 包直接装进 QUIC 数据报，不经过 TCP，丢一个包不会卡住后面的包（没有队头阻塞）；游戏的 TCP 连接也走这条 QUIC 连接 |
| 直播推流（RTMP、SRT 等） | VLESS + Vision + REALITY（TCP） | 长时间、大流量的 UDP 在晚高峰更容易被运营商限速或丢弃；推流不在乎几十毫秒的延迟，更看重稳定；跨境那段 TCP 由中转的 BBR 控制 |
| 其他（网页、下载） | REALITY | 同上 |

两个协议互为备用：REALITY 也能传 UDP（用 XUDP 装在 TCP 里），运营商封锁或限速 UDP 时在客户端里切到 REALITY 即可。节点组是 `select`（手动选择），不用 `url-test` 自动切换：自动切换会在游戏中途换线路，连接全部断开。

**隐蔽性**：

- REALITY 不需要自己的域名和证书，TLS 握手借用一个真实网站（默认 www.microsoft.com）。没有密钥的连接（包括主动探测）被原样转给这个网站，探测者看到的就是真网站。客户端使用 Chrome 的 TLS 指纹（uTLS），并带上 X25519MLKEM768：现在的 Chrome 都带这一项，不带反而不像 Chrome。
- Hysteria2 看起来是普通的 HTTP/3（QUIC）。证书是自签名的，域名默认和 REALITY 的伪装网站相同；没有正确密码的 HTTP/3 请求被反向代理到这个真实网站（masquerade）。客户端固定证书的 SHA-256 指纹，不走 CA 校验，所以自签名不影响安全。
- 两种协议都用 sing-box 的标准实现，流量特征和大量其他用户一样。

**为什么不用 GOST**：以前的做法是用 GOST 在中转和落地之间套一层 TLS 或 WebSocket 加密隧道，里面再跑代理协议。现在 REALITY 和 Hysteria2 本身就是端到端加密、并且伪装好的，再套一层 GOST 就成了"TLS 里面套 TLS"，这恰恰是已知能被识别的特征，还让中转多做一次加解密。GOST 2.10.1 是 2020 年的版本，也已经很旧。中转只需要原样转发字节。

## 2. 中转为什么用用户态转发，而不是 iptables

- 很多中转是 OpenVZ、LXC 的 NAT 机，改不了 iptables；有的系统已经换成 nftables，iptables 脚本不起作用。
- 以前用的 natcfg.sh 会清空整条 nat 链（Docker 等其他规则一起被删），把 FORWARD 设成 ACCEPT，而且通过 http:// 下载，可能被中间人篡改。
- 用户态转发把 TCP 拆成两段：中转到落地这段跨境链路由中转自己的 BBR 控制拥塞，不再取决于电脑上的拥塞控制算法（Windows 默认是 CUBIC），晚高峰有丢包时吞吐更稳。
- 落地地址可以是域名（家宽 DDNS），每分钟重新解析一次，优先用 IPv4。
- 代价是多一次用户态拷贝。在容器里回环实测，经过中转比直连落地，UDP 往返中位数只多 0.05–0.1 ms。

转发服务的限制（每条规则）：TCP 同时最多 4096 个连接；UDP 按客户端地址建会话，最多 512 个，120 秒没有数据就结束（`forward.json` 里的 `udp_timeout` 可改）；连接落地超时 10 秒；UDP 监听 socket 的收发缓冲区 4 MB，每个会话 1 MB（不能超过内核的 `rmem_max`、`wmem_max`，见第 6 节）。

## 3. 使用方法

启动脚本 `line.sh` 有两个来源，参数一样；已经装了探针的机器也可以直接执行 `nettest-probe line ...`。

**从 GitHub 下载**（不需要汇总端，汇总端关机也能用）。公开仓库 [woniuxiaodidi234-bit/createnet](https://github.com/woniuxiaodidi234-bit/createnet) 的每个发布里都有 `line.sh`：

```bash
# 1. 落地机（root）
curl -fsSL https://github.com/woniuxiaodidi234-bit/createnet/releases/latest/download/line.sh | sudo sh -s -- landing
# 2. 中转机（root）：线路码是第 1 步输出的
curl -fsSL https://github.com/woniuxiaodidi234-bit/createnet/releases/latest/download/line.sh | sudo sh -s -- relay 线路码
```

**从汇总端下载**（国内机器连不上 GitHub 时用）。在汇总端网页「探针」页的「搭建线路」里复制：

```bash
curl -fsSL -k --pinnedpubkey 'sha256//…' 'https://汇总端:9480/line.sh' | sudo sh -s -- landing
curl -fsSL -k --pinnedpubkey 'sha256//…' 'https://汇总端:9480/line.sh' | sudo sh -s -- relay 线路码
```

两个脚本都只是启动器：检查是 Linux 和 root，识别架构，确保本机有合适的 `/usr/local/bin/nettest-probe`，然后执行 `nettest-probe line 参数`。它们不会把这台机器注册成探针。两者由同一个模板生成（`internal/line/launcher.go`），区别是：

| | GitHub 发布的 `line.sh` | 汇总端的 `/line.sh` |
|---|---|---|
| 程序从哪里下载 | 同一个发布（`releases/download/<版本>/nettest-probe-linux-<架构>`） | 汇总端的 `/dl/` |
| 怎么防篡改 | 脚本里写着这个版本每个架构的 SHA-256，下载后核对，不一致就丢弃 | 用汇总端的公钥指纹建立连接 |
| 什么时候下载 | 本机程序的 `nettest-probe version` 不是这个版本时（所以新版本的脚本会顺便升级程序） | 本机程序没有 `line` 命令时 |
| 传给 `nettest-probe line` 的环境变量 | `NETTEST_LINE_URL`（最新发布的 `line.sh` 地址） | `NETTEST_HUB`、`NETTEST_PIN` |

落地机输出的"在中转机上执行"命令，用的就是落地机自己运行的那个启动脚本：有 `NETTEST_HUB` 用汇总端，否则有 `NETTEST_LINE_URL` 用 GitHub；直接运行 `nettest-probe line` 时，先用探针配置里的汇总端，再用程序所属的发布（编译时写入的 `version.Repo`）。

自动检测公网地址的顺序：`--addr`，汇总端的 `GET /ip`（有汇总端时），网卡上的公网地址。从 GitHub 下载、又没有汇总端时，网卡上只有内网地址的云服务器（阿里云、腾讯云、AWS 等的 1:1 NAT）检测不到，需要在命令末尾加上 `--addr 公网IP`。不用第三方的"查本机 IP"服务（AGENTS.md 规则 6）。

发布由 CI 完成：公开仓库的 main 分支每次推送且测试通过时自动发布下一个版本（末位加一），推送 `v*` 标签或在 Actions 页面手动运行 ci 并填写版本号时发布指定的版本；`scripts/build-release.sh` 在环境变量 `RELEASE_REPO=<仓库>` 下编译，把仓库名写进程序（`version.Repo`），并用 `scripts/linesh` 按刚编好的 `nettest-probe-linux-*` 生成 `line.sh`，再和其他文件一起上传到 GitHub Release（docs/06 第 3 节）。

### 3.1 落地：`line landing`

| 参数 | 默认 | 说明 |
|---|---|---|
| `--port` | 443 | TCP 给 REALITY，同号的 UDP 给 Hysteria2 |
| `--proto` | both | `both`：REALITY（TCP）+ Hysteria2（UDP）；`reality`：只开 REALITY |
| `--password` | 随机 | 密码：就是 Hysteria2 的密码，VLESS 的 UUID 也由它生成（见下文）。8–128 位，只能用英文字母、数字和 `. _ ~ -`（分享链接和 YAML 里不用转义） |
| `--uuid` | 随机，或由 `--password` 生成 | 单独指定 VLESS 的 UUID（小写） |
| `-y`、`--yes` | — | 不询问，全部用参数和默认值 |
| `--ask` | — | 已经搭好时，重新询问端口、协议和密码（直接回车保留原来的） |
| `--sni` | www.microsoft.com | REALITY 伪装的网站，必须支持 TLS 1.3 |
| `--dest` | `<sni>:443` | REALITY 握手转发到的地址 |
| `--hy2-sni` | 同 `--sni` | Hysteria2 自签名证书上的域名，也是 masquerade 反向代理的网站 |
| `--tcp-only` | 关 | 旧写法，同 `--proto reality`；`--tcp-only=false` 同 `--proto both`。不能和 `--proto` 一起用 |
| `--addr` | 自动检测 | 中转和客户端连接落地用的地址：IP 或域名（大小写、IPv6 的方括号、末尾的点都会规范掉）；`auto` 表示重新检测 |
| `--name` | 主机名 | 线路名称，显示在客户端里 |
| `--sing-box` | — | 离线安装：本机上的 sing-box 发布压缩包（同样校验 SHA-256） |
| `--reset` | — | 重新生成密钥和证书，旧的线路码、链接全部作废 |
| `--no-check` | — | 不检查伪装网站 |

**询问设置**：第一次搭建（或加了 `--ask`）、有终端、没加 `-y` 时，依次询问参数里没给的协议、端口、密码、地址、伪装网站和线路名称，直接回车用默认值。`line.sh` 用 `curl | sh` 运行，程序的标准输入是 `/dev/null`，所以问题和回答都走 `/dev/tty`；打不开 `/dev/tty`（cron、不带 `-t` 的 ssh、CI）时不询问，等同 `-y`。输入中途结束（Ctrl-D）时停止，不做任何修改。

- 协议：1) REALITY + Hysteria2（推荐）；2) 只开 REALITY。不提供"只开 Hysteria2"：REALITY 是 UDP 被限速或封锁时的退路，线路码和客户端配置都要求有它。
- 端口：默认 443；被占用（比如机器上已经有 nginx）时说明哪个协议的端口被占用，并建议 443、8443、2053、2083、2087、2096 里第一个空闲的（这些是 CDN 常用的 HTTPS 端口，看起来仍像普通网站）。输入的端口被占用时重新询问。
- 密码：直接回车随机生成（已经搭好时保留原来的）。
- 地址：中转和客户端连接落地用的地址，默认是检测到的公网 IP；可以填 IP（IPv4 或 IPv6）或域名。家宽动态 IP 填 DDNS 域名：中转的转发每分钟重新解析一次，IP 变了会自动跟上。检测不到时必须手动输入。
- 伪装网站：默认 www.microsoft.com，改了以后 `--dest` 跟着变成 `新网站:443`。
- 线路名称：默认主机名。

**端口检查在下载 sing-box 之前**：正在运行的落地自己占着的端口不算占用（只有从"只开 REALITY"改成两种都开时，还要检查 UDP）。第一次搭建、没有用 `--port` 指定、也没有询问时，默认端口被占用就自动改用上面列表里第一个空闲的端口，并在结果里说明；明确指定的端口被占用时报错，并给出一个空闲的端口。

**密码和 UUID**：`--password`（或回答的密码）就是 Hysteria2 的密码；VLESS 的 UUID 由它按 Xray 的规则生成（UUIDv5，命名空间为全 0 的 UUID，和 `xray uuid -i 密码` 结果相同），这样一个密码管两个协议。sing-box 只认 UUID，所以线路码、分享链接和 Clash 配置里写的是生成后的 UUID。改密码不换 REALITY 密钥，但线路码会变，中转要重新执行 relay。

执行步骤：

1. 检查伪装网站：用 `--sni` 向 `--dest` 做一次 TLS 1.3 握手，报告 ALPN 和耗时。不支持 TLS 1.3 就停下（REALITY 要求 1.3）；证书不包含这个域名时给出警告。
2. 安装 sing-box：从 GitHub Release 下载程序里固定的版本（1.14.8），按架构选静态编译的包（amd64、arm64 用 musl 版，另有 armv7、386），校验程序里写死的 SHA-256，解出到 `/usr/local/lib/nettest/sing-box`。已经装了同一版本时跳过。
3. 第一次执行（或 `--reset`）时生成密钥：VLESS UUID、REALITY 的 X25519 密钥对和 8 位十六进制 short id、Hysteria2 密码（32 位十六进制），以及 Hysteria2 的自签名证书（ECDSA P-256，有效期 10 年）。给了密码时用它替换 Hysteria2 密码和 UUID，给了 `--uuid` 时再替换 UUID。
4. 写 sing-box 配置，先用 `sing-box check` 检查再替换；有 IPv6 时监听 `::`，否则监听 `0.0.0.0`。出站直连，域名用系统 DNS 解析，优先 IPv4。日志级别 warn。
5. 安装并启动服务 `nettest-landing`，然后做系统设置（第 6 节）。
6. 输出 VLESS UUID 和 Hysteria2 密码（手动配置客户端时用）、线路码、给中转用的一行命令（知道汇总端地址时）、直连落地的分享链接和配置文件 `clash-direct.yaml`（用来和经过中转对比）。

重复执行是安全的：只有明确给出的参数会改变已保存的设置，密钥不变，线路码也不变；地址、端口等变了时会提示"线路参数变了"，中转要用新的线路码重新执行 relay。

公网地址的检测顺序：`--addr` → 汇总端 `GET /ip` 看到的来源地址（直接连接、固定指纹，必须是公网地址）→ 本机网卡上的公网地址（IPv4 优先）→ 都没有时报错，要求用 `--addr` 指定。

### 3.2 中转：`line relay 线路码`

| 参数 | 默认 | 说明 |
|---|---|---|
| `--port` | 20000–50000 之间随机的空闲端口 | 本机监听的端口，TCP 和 UDP 同号 |
| `--public-port` | 同 `--port` | NAT 机映射到外面的端口 |
| `--addr` | 自动检测 | 客户端连接中转用的地址：IP 或域名 |
| `--name` | 「落地名称 经 本机主机名」 | 线路名称 |
| `--proto` | both | `both`：转发 TCP 和 UDP（REALITY + Hysteria2）；`reality`：只转发 TCP，这条中转线路只用 REALITY（中转机房封 UDP 或 UDP 很差时用）。落地本来就没开 Hysteria2 时只转发 TCP |
| `-y`、`--yes` | — | 不询问 |
| `--ask` | — | 已经搭好时重新询问 |

询问设置和落地一样：第一次给这个落地搭中转（或加了 `--ask`）、有终端、没加 `-y` 时，依次询问参数里没给的：

- 转发哪些协议（落地开了 Hysteria2 时才问）：1) TCP 和 UDP（推荐）；2) 只转发 TCP。
- 监听端口：默认是随机选出的空闲端口；被占用或已经给别的落地用了时重新询问（这条线路自己占着的端口不算）。
- 客户端连接用的地址：默认是检测到的公网 IP，可以填 IP 或域名；NAT 机填商家给的外部地址。
- 客户端连接用的端口：NAT 机填映射到外面的端口，不是 NAT 机直接回车（同监听端口）。
- 线路名称。

中转不问密码：中转只转发、不解密，没有自己的密钥，客户端用的就是落地的密码（在落地上设置）。给中转单独设密码要在中转上解密再加密，中转就能看到流量内容，所以不这样做。

默认不用 443：国内云服务器的 80、443 端口会检查备案。一台中转可以接多个落地，每个落地一个端口；对同一个落地重复执行会沿用原来的端口。端口不能和本机其他线路冲突，也不能转回自己。

转发规则写进 `/etc/nettest/forward.json`，和手动 `nettest-probe forward add` 的规则共用服务 `nettest-forward`。落地没开 Hysteria2，或者中转选了 `--proto reality` 时，只转发 TCP，客户端配置和分享链接里也只有 REALITY。执行完测一次中转到落地的 TCP 连接耗时（3 次取最小值），输出客户端配置文件 `clash-<端口>.yaml` 和分享链接；地址不是公网 IP 时提醒 NAT 机用 `--addr` 和 `--public-port`。

### 3.3 其他命令

- `line links [--yaml] [--port 端口]`：再次显示线路码、分享链接和配置文件位置。`--yaml` 只输出 Clash 配置，可以重定向到文件：有中转线路时输出中转线路，没有时输出直连落地的配置。
- `line status`：落地服务是否在运行、sing-box 版本、TCP 和 UDP 端口是否在监听；每条中转线路的转发规则是否还在、到落地的 TCP 连接耗时。
- `line uninstall [--port 端口]`：`--port` 只删一条中转线路。不带参数时删除本机的全部线路：指向本机落地的中转规则、落地服务、sing-box 程序、内核参数文件、`/etc/nettest/line`，并关掉本工具在防火墙里打开的端口。手动添加的转发规则不受影响。
- `forward add <本地端口> <目标主机:端口> [--tcp|--udp]`、`forward del <本地端口>`、`forward list`、`forward run`：通用的端口转发（不加密）。

### 3.4 让探针测全程

线路端口通向 sing-box，探针的 UDP 回显用不了它。要让 nettest 实测"本地 → 中转 → 落地"全程（A 级的 `fwd` 数据，docs/03 第 3 节），在中转上再加一条转发，指向落地探针的回显端口（默认 9481）：

```bash
nettest-probe forward add 23457 落地地址:9481
```

然后在候选中转里填写转发地址（中转的公网地址）和这个端口。这条转发和线路共用同一个转发服务，测到的就是线路实际经过的路径：中转的转发程序，加上中转到落地的网络。

## 4. 线路码

`nl1:` 加上 JSON 的 base64url 编码（不带填充）：

| 字段 | 含义 |
|---|---|
| `m` | 线路名称 |
| `h`、`p` | 落地地址和端口 |
| `u` | VLESS UUID |
| `k`、`s` | REALITY 公钥和 short id |
| `n` | REALITY 的 SNI |
| `w` | Hysteria2 密码（只开 TCP 时没有） |
| `c` | Hysteria2 的 SNI（和 `n` 相同时省略） |
| `f` | Hysteria2 证书（DER）的 SHA-256，十六进制 |

线路码里没有 REALITY 私钥，但拿到它就能使用这台落地，**相当于密码**。解析时忽略中间的空白（方便粘贴换了行的内容）和不认识的字段（以后可以加字段）。

## 5. 客户端

### 5.1 Clash Verge Rev（Windows、macOS 推荐）

和 Netch 一样，用户自己选线路、协议和模式：Clash Verge Rev 的虚拟网卡模式接管全部程序（包括不认系统代理的游戏），Windows 和 macOS 通用，开源，支持 Hysteria2 和 REALITY。

1. 安装 Clash Verge Rev，「订阅」→「新建」→ 类型选 Local → 选择从中转机拷下来的 `clash-<端口>.yaml`（`scp root@中转:/etc/nettest/line/clash-<端口>.yaml .`，或者在中转上执行 `nettest-probe line links --yaml --port <端口>` 复制输出）。
2. 「设置」里打开「虚拟网卡模式」（需要管理员权限，按提示安装服务模式）。游戏一般不认系统代理，只有虚拟网卡模式才能接管它的 TCP 和 UDP。
3. 选线路和协议：「代理」页的「节点选择」组里，每条线路的 Hysteria2 和 REALITY 各是一个节点（名字是「线路名 协议」），选哪个走哪个，随时可以换。
4. 选模式：首页的「规则」= 绕过局域网和中国大陆（国内直连，其余走选中的节点）；「全局」= 全部走选中的节点，国内也走代理；「直连」= 不走代理。

生成的配置：

- `mixed-port: 7897`；TUN 用 `stack: mixed`、`auto-route`、`auto-detect-interface`，劫持所有 53 端口的 DNS 请求。
- DNS：fake-ip 模式，国内用阿里和腾讯的 DoH。走代理的境外域名不在本地解析，由落地解析，不会泄露给国内 DNS。
- 只有一个节点组「节点选择」：按线路的顺序列出每条线路的 Hysteria2、REALITY，最后是 DIRECT。默认选第一个，用户改了以后客户端会记住（`store-selected`）。
- 「全局」模式用的是名为 GLOBAL 的组。mihomo 自带的 GLOBAL 默认选 DIRECT（实测 1.19.34），切到全局反而不走代理，所以配置里定义了 GLOBAL：第一项是「节点选择」（跟着用户选的节点走），后面也列出全部节点和 DIRECT。
- 规则（「规则」模式，从上到下）：局域网直连 → 国内域名（GEOSITE cn）和国内 IP（GEOIP CN，不为它解析域名）直连 → 其余走「节点选择」。GeoSite、GeoIP 数据 Clash Verge Rev 自带。没有按进程或网站分流的规则：工具不替用户决定哪个程序走哪个协议。想按程序分，可以自己在 rules 里加 `PROCESS-NAME,进程名,节点名`。
- 只有线路地址是 IPv6 时才打开 `ipv6`。

### 5.2 其他客户端

分享链接（`hysteria2://`、`vless://`）可以导入 v2rayN（Windows、macOS、Linux）、Shadowrocket（iOS）、NekoBox、sing-box 官方客户端等。Hysteria2 链接带 `insecure=1` 和 `pinSHA256`（证书指纹，小写十六进制，和 Hysteria 文档的写法一致）：支持 `pinSHA256` 的客户端会校验指纹；不支持的客户端只能不校验证书，安全性差一些，所以优先用 Clash Verge Rev。

软路由（OpenWrt 上的 OpenClash、mihomo 或 sing-box）可以用同一份配置里的 proxies 部分；但路由器看不到电脑上的进程，`PROCESS-NAME` 规则无效，要改成按设备 IP（`SRC-IP-CIDR`）或按目标地址分流。

## 6. 系统设置

- **BBR**：`net.core.default_qdisc=fq`、`net.ipv4.tcp_congestion_control=bbr`；内核还没加载时先 `modprobe tcp_bbr`，内核没有 BBR（4.9 以下）就跳过。容器里常常只能改拥塞控制、改不了 `default_qdisc`；4.13 以上的内核 BBR 不依赖 fq。
- **UDP 缓冲区**：`net.core.rmem_max`、`net.core.wmem_max` 提高到 16 MB（QUIC 和转发服务需要）；已经更大的不动。
- 这些值同时写进 `/etc/sysctl.d/90-nettest-line.conf`，重启后仍然有效。已经生效、但可能没写进配置文件的值也会写进去（可能是手动设置的，或者是已卸载的线路设置的），否则重启后就没了。卸载线路时删除这个文件，当前的值保持到下次重启。OpenVZ、LXC 这类容器通常改不了内核参数，这时跳过并说明。
- **防火墙**：ufw 或 firewalld 在运行时，放行线路端口的 TCP 和 UDP，并记下是本工具打开的；端口变了或卸载时关掉。原来就放行的端口不记录，也不会关。只有 iptables、并且有 DROP 或 REJECT 规则时，打印需要执行的命令，不自动修改。云服务器的安全组（控制台里的防火墙）程序改不了，每次都会提醒。
- **服务**：和探针一样支持 systemd、OpenRC、procd，都没有时退回后台进程（用 cron @reboot 或 rc.local 开机启动；这两个也没有时不能开机启动，会说明）。systemd 单元加了加固项：`NoNewPrivileges=true`、`CapabilityBoundingSet=CAP_NET_BIND_SERVICE`、`ProtectSystem=full`、`ProtectHome=true`、`PrivateTmp=true`。

## 7. 文件

| 文件 | 说明 |
|---|---|
| `/etc/nettest/line/` | 线路目录，权限 0700 |
| `/etc/nettest/line/state.json` | 本机的落地和中转线路，含密钥（0600） |
| `/etc/nettest/line/sing-box.json` | sing-box 配置（0600） |
| `/etc/nettest/line/hy2.crt`、`hy2.key` | Hysteria2 证书和私钥（私钥 0600） |
| `/etc/nettest/line/clash-direct.yaml`、`clash-<端口>.yaml` | 客户端配置，含密码（0600） |
| `/usr/local/lib/nettest/sing-box` | sing-box 程序 |
| `/etc/nettest/forward.json` | 转发规则 |
| `/etc/sysctl.d/90-nettest-line.conf` | 内核参数 |
| `/var/log/nettest-landing.log`、`/var/log/nettest-forward.log` | 没有 systemd 时的日志；有 systemd 时用 `journalctl -u nettest-landing`（或 `nettest-forward`） |

汇总端不保存任何线路密钥，线路码和客户端配置只在落地机、中转机上。

## 8. 安全要点

- sing-box 只下载程序里固定的版本，SHA-256 不对就拒绝安装（文件可能被篡改或不完整）。下载走系统的 HTTP 代理设置，最长 10 分钟，最大 100 MB。
- 汇总端的 `/line.sh` 下载 `nettest-probe` 时用汇总端的公钥指纹校验；GitHub 发布的 `line.sh` 核对脚本里写着的 SHA-256，不一致就丢弃，不会运行。脚本本身通过 HTTPS 从 GitHub 下载，信任 GitHub 的证书。
- 客户端固定 Hysteria2 证书的指纹：指纹不对时连接被拒绝（已实测）。
- 自己设的密码比随机密码（128 位）弱：要求至少 8 位，建议用长一些的随机字符串；任何人知道密码就能用这条线路。
- 线路码、分享链接、配置文件都含密码，不要外传；泄露后在落地上执行 `line landing --reset` 换掉密钥，再在中转上用新的线路码执行 relay。

## 9. 测试

单元测试覆盖：密钥（和 `sing-box generate reality-keypair` 的结果对照）、线路码编解码和篡改、主机名和线路名校验、证书、sing-box 安装（正确和错误的 SHA-256）、sing-box 配置、分享链接、Clash 配置、伪装网站检查（拒绝 TLS 1.2）、转发（TCP、UDP、连接数上限）、防火墙规则对账、内核参数计划、汇总端的 `/line.sh`、`/ip`、`/api/line`，密码生成 UUID（和 Xray 的 `xray uuid -i` 对照）和密码校验，询问设置（落地和中转的每个问题、默认值、端口被占用时建议空闲端口并重新询问、只开 REALITY 时不检查 UDP、地址接受 IP 和域名并规范大小写和方括号、输入结束时停止）、只转发 TCP 的中转（链接里没有 Hysteria2，防火墙只开 TCP），以及两种启动脚本（`sh -n` 语法检查；GitHub 版用假的 `curl`、`uname`、`id` 实际运行：第一次下载并核对 SHA-256，第二次不重复下载，SHA-256 不对时丢弃文件、不运行）。

2026-12 在容器里做了全流程实测：汇总端加 `/line.sh` 装好落地（伪装目标是本地的 TLS 1.3 假网站）和中转，用 mihomo 1.19.34（Clash Verge Rev 用的内核）按生成的配置连接：

- Hysteria2 和 REALITY 节点都能经过中转访问 TCP 服务，UDP 回显 20/20（100 字节）和 5/5（1200 字节）；当时的配置还有按进程分流的规则，`PROCESS-NAME` 选对了组（后来按用户的意见去掉了，见第 5.1 节）；带 X25519MLKEM768 也能连上 sing-box 1.14.8；`mihomo -t` 检查生成的配置通过。
- 主动探测中转和落地的端口，不论 SNI 对不对，看到的都是伪装网站（TLS 1.3，h2）。
- 停掉中转的转发后，TCP 和 UDP 都失败（证明流量确实经过中转）；证书指纹改错一位后 Hysteria2 拒绝连接。
- 重复执行 landing、relay 时密钥和端口不变；`uninstall --port` 和完整卸载只删本工具建的东西，手动添加的转发规则保留；离线安装时错误的压缩包被拒绝。
- 回环测试中，中转转发让 UDP 往返中位数增加 0.05–0.1 ms。
- 去掉按进程分流以后，用 mihomo 1.19.34 加载生成的配置：`mihomo -t` 通过；「节点选择」列出全部线路的两种协议；GLOBAL 默认是「节点选择」，在「节点选择」里换了节点后全局模式跟着换；规则模式和全局模式可以互相切换。
- 询问设置（用 `script` 提供终端，另一个程序占着 443）：第一次 landing 建议并采用 8443，密码生成的 UUID 和 Xray 一致；`-y` 时自动改用 8443；`--port 443` 报错并给出 8443；`--ask` 全部回车时线路码不变；relay 对非数字、被占用的端口重新询问；relay 询问时选"只转发 TCP"、填 NAT 外部地址（域名）和端口，输出只有 REALITY 的链接；落地地址填域名（`LOCALHOST.` 规范成 `localhost`）时中转按域名转发并连通，中转地址填 `[2001:db8::7]` 时链接写成 `[2001:db8::7]:端口`；`relay --ask` 全部回车时沿用自己的端口。

注意：环境变量 `NO_PROXY` 包含 127.0.0.1 时，`curl --socks5` 对这个地址也会直连、不经过代理，测出的是假结果；要加 `--noproxy ''`。

## 10. 限制

- Hysteria2 没有做端口跳跃，也没有开 salamander 混淆。有的运营商会对单个 UDP 端口的大流量限速；遇到时先在「节点选择」里切到 REALITY。
- 不做 NaiveProxy、Trojan 这类需要域名和正式证书的协议。
- 搭线路只支持 Linux 服务器。
- sing-box 的版本写死在程序里，升级要发新版 nettest（改 `internal/line/singbox.go` 里的版本号和四个 SHA-256）。

## 11. 旧脚本的问题（为什么不沿用）

| 旧做法 | 问题 |
|---|---|
| 233boy 的 v2ray 脚本 | 默认 VMess + TCP，没有 TLS，特征明显，容易被识别；下载时用 `wget --no-check-certificate`，不校验证书 |
| v2ray666.com 的脚本 | 地址已经 404 |
| arloor 的 natcfg.sh（iptables 转发） | 会清空整条 nat 链，Docker 等其他规则一起被删；把 FORWARD 设成 ACCEPT；通过 http:// 下载，可能被篡改；只转发，不加密 |
| GOST 2.10.1 | 2020 年的版本；在 REALITY、Hysteria2 外面再套 GOST 加密会变成 TLS 套 TLS，反而更容易被识别（第 1 节） |
| docker-compose 1.26 | Compose v1 已经停止维护（现在是 `docker compose`）；搭线路也用不到 Docker |
| `service networking restart`"清缓存" | 不会清任何缓存；在 Debian 上还可能让 SSH 断开 |
