# 07 搭建线路（第二阶段）

第一阶段只测线路、选线路。第二阶段加上"搭线路"：选好中转以后，在落地机和中转机上各执行一行命令，就能搭好一条"电脑 → 中转 → 落地"的加密线路，并生成电脑上用的客户端配置。

```
电脑（Clash Verge Rev）──▶ 中转（nettest-probe 转发 TCP+UDP）──▶ 落地（sing-box）──▶ 游戏服务器 / 直播平台
        └──────── REALITY（TCP）/ Hysteria2（UDP）：端到端加密，中转看不到内容 ────────┘
```

- **落地**：sing-box 在**同一个端口号**上提供两种协议：TCP 上是 VLESS + Vision + REALITY，UDP 上是 Hysteria2。还可以按需加开老脚本里的协议和 TUIC，每个一个端口（第 1.1 节）。
- **中转**：默认用 `nettest-probe` 自带的用户态转发服务，把每个端口的 TCP 和 UDP 原样转给落地。也可以选 iptables 内核转发（和老 natcfg 脚本一样），或者 GOST 式的 ws、wss、tls、quic 隧道（第 2 节）。中转上没有密钥，解不开客户端的流量。
- **电脑**：Windows 和 macOS 都用 Clash Verge Rev（mihomo 内核），打开虚拟网卡（TUN）模式。走哪条线路、用哪个协议、全局还是绕过国内，都由用户在客户端里选，配置不替用户做决定（第 5 节）。

另外有一个独立的 **GOST 菜单**（`line gost`，第 12 节）：和 Multi-EasyGost 的 `gost.sh` 一样的中文菜单，用真正的 GOST v2 程序做 tls/ws/wss 加密隧道、解密、ss/socks5/http 代理、多落地均衡负载、CDN 自选节点、证书和定时重启，配置文件和那个脚本通用，适合继续用以前那套"中转加密 → 落地解密"的做法，也能接到上面 `line landing` 建的节点上。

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

**为什么默认不套 GOST 隧道**：以前的做法是用 GOST 在中转和落地之间套一层 TLS 或 WebSocket 加密隧道，里面再跑代理协议。现在 REALITY 和 Hysteria2 本身就是端到端加密、并且伪装好的，再套一层就成了"TLS 里面套 TLS"，这恰恰是已知能被识别的特征，还让中转多做一次加解密。所以默认是原样转发字节；习惯 GOST 的用户可以自己选隧道方式（第 2 节），程序用 sing-box 实现，不用 2020 年的 GOST 2.10.1。

### 1.1 其他协议（老脚本里的，可选）

落地上默认只有 REALITY 和 Hysteria2。用户可以加开下面这些协议（`--extra`，或者询问时多选），每个协议用自己的一个端口，客户端里每个协议是一个节点，用哪个用户自己选。都用落地的同一个密码（`--password`），UUID 也和 REALITY 相同。

| 协议 | 网络 | 说明 |
|---|---|---|
| TUIC v5 | UDP | 和 Hysteria2 一样基于 QUIC，可以作为 Hysteria2 的备选；拥塞控制 BBR，UDP 用 native 模式 |
| Shadowsocks 2022（`2022-blake3-aes-128-gcm`） | TCP+UDP | 最轻、客户端最多；没有伪装。密钥是 `base64(SHA-256("nettest-ss2022:" + 密码) 的前 16 字节)`，由密码算出，落地会打印出来 |
| VMess + WebSocket | TCP | 233boy v2ray 脚本的默认协议；不加 TLS，容易被识别。也是中转 ws 隧道的入口 |
| VLESS + WebSocket + TLS | TCP | 也是中转 wss 隧道的入口 |
| Trojan（TLS） | TCP | 也是中转 tls 隧道的入口 |
| Socks5（用户名 `nettest`） | TCP | 明文、不加密，只建议测试或在内网用；**只能直连落地**，中转不转发它（明文协议不该经过更多机器；Socks5 的 UDP 会发到服务端告诉它的地址，也就是绕过中转直接到落地，sing-box 还每次换一个随机端口，过不了防火墙，所以只提供 TCP） |

WebSocket 的路径是随机的（`/` 加 12 位十六进制）。带 TLS 的三个（TUIC、VLESS-WS、Trojan）用 Hysteria2 的自签名证书：Clash 配置里用 `fingerprint` 固定证书的 SHA-256；分享链接带 `allowInsecure=1`（`allow_insecure=1`），支持指纹的客户端请用 Clash 配置。只开 REALITY 但加开了这三个之一时，也会生成证书。

这些协议的隐蔽性都不如 REALITY 和 Hysteria2（VMess、SS 没有伪装，自签名 TLS 会被识别是自签名），提供它们是为了兼容老客户端和用户的习惯。

## 2. 中转的转发方式

`line relay --mode`，或者询问时选：

| 方式 | 怎么转 | 适合 |
|---|---|---|
| `forward`（默认） | nettest-probe 自带的用户态转发（服务 `nettest-forward`） | 大多数情况：不需要额外程序，OpenVZ、LXC 上也能用 |
| `iptables` | 内核 DNAT，和老 natcfg.sh 一样（服务 `nettest-relay-nat`） | 想省 CPU、习惯 iptables 的；需要 `iptables` 命令和 CAP_NET_ADMIN，只支持 IPv4 的落地 |
| `ws` | 中转上的 sing-box 把每个端口的流量装进 VMess + WebSocket 隧道，送到落地的 VMess-WS 端口 | 习惯 GOST ws 的；落地要开 VMess + WebSocket |
| `wss` | 同上，用 VLESS + WebSocket + TLS | 习惯 GOST wss 的；落地要开 VLESS + WebSocket + TLS |
| `tls` | 同上，用 Trojan（TLS） | 习惯 GOST tls 的；落地要开 Trojan |
| `quic` | 同上，用 Hysteria2（QUIC） | 中转到落地这段丢包多、想用 QUIC 抗丢包的；落地要开 Hysteria2 |

不管哪种方式，中转都转发落地的每个协议（主端口加上第 1.1 节里选了的协议），客户端用的协议、密码、节点都一样；方式只决定"中转到落地这一段"怎么走。落地没开某种隧道需要的协议时，这种方式不能选，询问时会注明。

**为什么默认用用户态转发**：

- 很多中转是 OpenVZ、LXC 的 NAT 机，改不了 iptables；有的系统已经换成 nftables，iptables 脚本不起作用。
- 以前用的 natcfg.sh 会清空整条 nat 链（Docker 等其他规则一起被删），把 FORWARD 设成 ACCEPT，而且通过 http:// 下载，可能被中间人篡改。
- 用户态转发把 TCP 拆成两段：中转到落地这段跨境链路由中转自己的 BBR 控制拥塞，不再取决于电脑上的拥塞控制算法（Windows 默认是 CUBIC），晚高峰有丢包时吞吐更稳。
- 落地地址可以是域名（家宽 DDNS），每分钟重新解析一次，优先用 IPv4。
- 代价是多一次用户态拷贝。在容器里回环实测，经过中转比直连落地，UDP 往返中位数只多 0.05–0.1 ms。

转发服务的限制（每条规则）：TCP 同时最多 4096 个连接；UDP 按客户端地址建会话，最多 512 个，120 秒没有数据就结束（`forward.json` 里的 `udp_timeout` 可改）；连接落地超时 10 秒；UDP 监听 socket 的收发缓冲区 4 MB，每个会话 1 MB（不能超过内核的 `rmem_max`、`wmem_max`，见第 6 节）。

**iptables 方式**（避开 natcfg.sh 的问题）：

- 规则只放在自己的链里：nat 表的 `NETTEST-PRE`（从 PREROUTING 跳入）、`NETTEST-POST`（从 POSTROUTING 跳入），filter 表的 `NETTEST-FWD`（从 FORWARD 跳入），不动其他规则和链的默认策略。
- 每个端口：`NETTEST-PRE` 里 `-m addrtype --dst-type LOCAL --dport 本机端口 -j DNAT --to-destination 落地IP:端口`（只改发给本机地址的包，经过这台机器的路由、容器流量不受影响）；`NETTEST-POST` 里对去落地这个端口、`--ctstate DNAT` 的包 `MASQUERADE`；`NETTEST-FWD` 里放行这些连接的两个方向（也用 `--ctstate DNAT` 限定），FORWARD 默认是 DROP（比如装了 Docker）时也能通。
- 服务 `nettest-relay-nat` 运行 `nettest-probe line nat-run`：读 `state.json`，用 `iptables-restore --noflush` 一次写好这三个链（每张表原子替换），补上缺的跳转，打开 `net.ipv4.ip_forward`。每分钟重写一次：落地是域名时跟着解析结果走（解析失败时沿用上次的地址），防火墙重载清掉规则后也会补回来。
- 服务停止时，如果还有线路用这种方式（比如只是重启服务），规则保留，新进程启动后直接替换；没有了（卸载、换成别的方式）就删掉跳转和链。`ip_forward` 不改回去（别的程序可能也需要），重启后恢复系统的设置。
- 只支持 IPv4 的落地：IPv6 的 NAT 要打开 IPv6 转发，会让系统停止接受路由通告，可能断网。

**隧道方式**（ws、wss、tls、quic）：

- 中转上也装同一个版本的 sing-box（和落地一样下载并校验，`--sing-box` 可以离线安装），服务 `nettest-relay-tunnel`，配置 `/etc/nettest/line/relay-sing-box.json`（先 `sing-box check` 再替换）。一台中转上所有隧道线路共用这一个 sing-box。
- 中转的每个端口是一个 `direct` 入站，目标改写成 `127.0.0.1:落地上对应的端口`，再经隧道出站送到落地：落地上的 sing-box 解开隧道后连自己的 `127.0.0.1:端口`，进入客户端选的那个协议。客户端的协议仍然端到端加密，中转看不到内容。
- 隧道的 TLS 不校验落地的证书（`insecure`）：证书是自签名的，里层的协议本身会认证落地（REALITY 公钥、固定的证书指纹），中间人拿不到内容。代价是隧道层本身可能被冒充，然后被丢弃或限速——和不套隧道的效果一样。
- UDP 经隧道传：ws、wss 用 VMess/VLESS 的 XUDP，tls 用 Trojan 的 UDP，quic 用 Hysteria2 的 UDP。
- 代价：中转多做一次加解密，多占 CPU 和内存（sing-box 常驻 20–40 MB）；里层是 REALITY 或 TLS 时就是 TLS 套 TLS（第 1 节）。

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
| `--extra` | 不开 | 其他协议（第 1.1 节），例如 `tuic=21003,ss,trojan`：不写端口时从主端口加一开始找空闲端口；`all` 全部，`none` 全部关掉。可用的名字：`tuic`、`ss`、`vmess-ws`、`vless-ws-tls`、`trojan`、`socks`。重复执行时保留已有协议的端口和路径 |
| `--password` | 随机 | 密码：就是 Hysteria2 的密码，VLESS 的 UUID 也由它生成（见下文）。8–128 位，只能用英文字母、数字和 `. _ ~ -`（分享链接和 YAML 里不用转义） |
| `--uuid` | 随机，或由 `--password` 生成 | 单独指定 VLESS 的 UUID（小写） |
| `-y`、`--yes` | — | 不询问，全部用参数和默认值 |
| `--ask` | — | 已经搭好时，重新询问协议、端口、密码等（直接回车保留原来的） |
| `--sni` | www.microsoft.com | REALITY 伪装的网站，必须支持 TLS 1.3 |
| `--dest` | `<sni>:443` | REALITY 握手转发到的地址 |
| `--hy2-sni` | 同 `--sni` | Hysteria2 自签名证书上的域名，也是 masquerade 反向代理的网站 |
| `--tcp-only` | 关 | 旧写法，同 `--proto reality`；`--tcp-only=false` 同 `--proto both`。不能和 `--proto` 一起用 |
| `--addr` | 自动检测 | 中转和客户端连接落地用的地址：IP 或域名（大小写、IPv6 的方括号、末尾的点都会规范掉）；`auto` 表示重新检测 |
| `--name` | 主机名 | 线路名称，显示在客户端里 |
| `--sing-box` | — | 离线安装：本机上的 sing-box 发布压缩包（同样校验 SHA-256） |
| `--reset` | — | 重新生成密钥和证书，旧的线路码、链接全部作废 |
| `--no-check` | — | 不检查伪装网站 |

**询问设置**：第一次搭建（或加了 `--ask`）、有终端、没加 `-y` 时，依次询问参数里没给的协议、端口、其他协议的端口、密码、地址、伪装网站和线路名称，直接回车用默认值。`line.sh` 用 `curl | sh` 运行，程序的标准输入是 `/dev/null`，所以问题和回答都走 `/dev/tty`；打不开 `/dev/tty`（cron、不带 `-t` 的 ssh、CI）时不询问，等同 `-y`。输入中途结束（Ctrl-D）时停止，不做任何修改。

- 协议：一个列表多选（编号用空格或逗号分开）：1) Hysteria2（和 REALITY 同一个端口号），2–7) 第 1.1 节的协议。VLESS + REALITY 总是开着，不在列表里：它是线路的基础（线路码、密钥和中转的主端口都建在它上面），也是 UDP 被限速或封锁时的退路。默认是已经开着的（第一次是 Hysteria2）；`0` = 只开 REALITY。用 `--proto` 或 `--extra` 给出了其中一部分时，列表里只剩没给的那部分。
- 端口：默认 443；被占用（比如机器上已经有 nginx）时说明哪个协议的端口被占用，并建议 443、8443、2053、2083、2087、2096 里第一个空闲的（这些是 CDN 常用的 HTTPS 端口，看起来仍像普通网站）。输入的端口被占用时重新询问。
- 其他协议的端口：每个选了的协议问一次。默认是原来的端口，新加的从主端口加一往后找第一个空闲、也没给别的协议用的端口号（一个协议一个号，好记）。同一个端口号的 TCP 或 UDP 已经给别的协议用了时重新询问（TCP 和 UDP 不冲突时可以同号，比如 TUIC 用 443 的 UDP、只开 REALITY 时）。
- 密码：直接回车随机生成（已经搭好时保留原来的）。所有协议共用这个密码。
- 地址：中转和客户端连接落地用的地址，默认是检测到的公网 IP；可以填 IP（IPv4 或 IPv6）或域名。家宽动态 IP 填 DDNS 域名：中转的转发每分钟重新解析一次，IP 变了会自动跟上。检测不到时必须手动输入。
- 伪装网站：默认 www.microsoft.com，改了以后 `--dest` 跟着变成 `新网站:443`。
- 线路名称：默认主机名。

**端口检查在下载 sing-box 之前**：正在运行的落地自己占着的端口和网络不算占用（比如从"只开 REALITY"改成两种都开时，只检查 UDP）；其他协议的端口一样检查，没给端口的在这里自动选。第一次搭建、没有用 `--port` 指定、也没有询问时，默认端口被占用就自动改用上面列表里第一个空闲的端口，并在结果里说明；明确指定的端口被占用时报错，并给出一个空闲的端口。

**密码和 UUID**：`--password`（或回答的密码）就是 Hysteria2 的密码；VLESS 的 UUID 由它按 Xray 的规则生成（UUIDv5，命名空间为全 0 的 UUID，和 `xray uuid -i 密码` 结果相同），这样一个密码管两个协议。sing-box 只认 UUID，所以线路码、分享链接和 Clash 配置里写的是生成后的 UUID。改密码不换 REALITY 密钥，但线路码会变，中转要重新执行 relay。

执行步骤：

1. 检查伪装网站：用 `--sni` 向 `--dest` 做一次 TLS 1.3 握手，报告 ALPN 和耗时。不支持 TLS 1.3 就停下（REALITY 要求 1.3）；证书不包含这个域名时给出警告。
2. 安装 sing-box：从 GitHub Release 下载程序里固定的版本（1.14.8），按架构选静态编译的包（amd64、arm64 用 musl 版，另有 armv7、386），校验程序里写死的 SHA-256，解出到 `/usr/local/lib/nettest/sing-box`。已经装了同一版本时跳过。
3. 第一次执行（或 `--reset`）时生成密钥：VLESS UUID、REALITY 的 X25519 密钥对和 8 位十六进制 short id、Hysteria2 密码（32 位十六进制），以及 Hysteria2 的自签名证书（ECDSA P-256，有效期 10 年）。给了密码时用它替换 Hysteria2 密码和 UUID，给了 `--uuid` 时再替换 UUID。
4. 写 sing-box 配置，先用 `sing-box check` 检查再替换；有 IPv6 时监听 `::`，否则监听 `0.0.0.0`。出站直连，域名用系统 DNS 解析，优先 IPv4。日志级别 warn。
5. 安装并启动服务 `nettest-landing`，然后做系统设置（第 6 节）。
6. 输出每个协议的端口、VLESS UUID 和密码（手动配置客户端时用；开了 SS 时还有算出的 SS 密钥，开了 Socks5 时有用户名）、要在安全组放行的全部端口、线路码、给中转用的一行命令（知道汇总端地址时）、直连落地的分享链接和配置文件 `clash-direct.yaml`（用来和经过中转对比）。

重复执行是安全的：只有明确给出的参数会改变已保存的设置，密钥不变，线路码也不变；地址、端口等变了时会提示"线路参数变了"，中转要用新的线路码重新执行 relay。

公网地址的检测顺序：`--addr` → 汇总端 `GET /ip` 看到的来源地址（直接连接、固定指纹，必须是公网地址）→ 本机网卡上的公网地址（IPv4 优先）→ 都没有时报错，要求用 `--addr` 指定。

### 3.2 中转：`line relay 线路码`

| 参数 | 默认 | 说明 |
|---|---|---|
| `--port` | 20000–50000 之间随机的空闲端口 | 本机监听的端口，TCP 和 UDP 同号 |
| `--public-port` | 同 `--port` | NAT 机映射到外面的端口 |
| `--addr` | 自动检测 | 客户端连接中转用的地址：IP 或域名 |
| `--name` | 「落地名称 经 本机主机名」 | 线路名称 |
| `--mode` | forward | 中转到落地怎么走：`forward`、`iptables`、`ws`、`wss`、`tls`、`quic`（第 2 节） |
| `--proto` | both | `both`：转发 TCP 和 UDP；`reality`：只转发 TCP，没有 Hysteria2 和 TUIC（中转机房封 UDP 或 UDP 很差时用）。落地没有任何 UDP 协议时只转发 TCP |
| `--extra` | all | 落地的其他协议在本机用哪个端口，例如 `tuic=30001,ss`（不写端口自动选：落地用的端口号在本机空闲就用同号，否则随机）；`all` 全部，`none` 只转发主端口。Socks5 不能转发 |
| `--sing-box` | — | 隧道方式离线安装 sing-box |
| `-y`、`--yes` | — | 不询问 |
| `--ask` | — | 已经搭好时重新询问 |

询问设置和落地一样：第一次给这个落地搭中转（或加了 `--ask`）、有终端、没加 `-y` 时，依次询问参数里没给的：

- 转发方式：列出第 2 节的六种，落地缺少需要的协议的注明"现在不能用"，选了会重新询问。默认 1) 直接转发。
- 转发哪些协议（落地有 UDP 协议时才问）：1) TCP 和 UDP（推荐）；2) 只转发 TCP。
- 监听端口（REALITY 和 Hysteria2 用）：默认是随机选出的空闲端口；被占用或已经给别的落地用了时重新询问（这条线路自己的转发或隧道占着的端口不算）。
- 落地开了其他协议时：中转也转发哪些（多选，默认全部；已经搭好时默认是原来选的，落地后来新开的也默认加上），然后每个问本机端口（默认同落地的端口号，被占用时随机）。
- 客户端连接用的地址：默认是检测到的公网 IP，可以填 IP 或域名；NAT 机填商家给的外部地址。
- 客户端连接用的端口：NAT 机填映射到外面的端口，不是 NAT 机直接回车（同监听端口）。
- 线路名称。

中转不问密码：中转只转发、不解密，没有自己的密钥，客户端用的就是落地的密码（在落地上设置）。给中转单独设密码要在中转上解密再加密，中转就能看到流量内容，所以不这样做。

默认不用 443：国内云服务器的 80、443 端口会检查备案。一台中转可以接多个落地，每个落地一个端口；对同一个落地重复执行会沿用原来的端口。端口不能和本机其他线路冲突，也不能转回自己。

`forward` 方式的规则写进 `/etc/nettest/forward.json`，和手动 `nettest-probe forward add` 的规则共用服务 `nettest-forward`（只增删线路自己的规则）；`iptables` 和隧道方式见第 2 节。换方式时先从原来的服务里去掉这条线路，再装到新的服务里，端口不会冲突。落地没开 Hysteria2，或者中转选了 `--proto reality` 时，客户端配置和分享链接里没有 Hysteria2（也没有 TUIC）。NAT 机（`--public-port`）上，其他协议的端口要映射成外面同号的端口，或者用 `--extra none`。执行完测一次中转到落地的 TCP 连接耗时（3 次取最小值），输出客户端配置文件 `clash-<端口>.yaml` 和分享链接；地址不是公网 IP 时提醒 NAT 机用 `--addr` 和 `--public-port`。

### 3.3 其他命令

- `line links [--yaml] [--port 端口]`：再次显示线路码、分享链接和配置文件位置。`--yaml` 只输出 Clash 配置，可以重定向到文件：有中转线路时输出中转线路，没有时输出直连落地的配置。
- `line status`：落地服务是否在运行、sing-box 版本、每个协议的 TCP 和 UDP 端口是否在监听；中转用到的服务（转发、iptables、隧道）的状态，每条中转线路的方式、每个端口转到哪里、`forward` 方式的规则是否还在、到落地的 TCP 连接耗时。
- `line uninstall [--port 端口]`：`--port` 只删一条中转线路（按主端口）。不带参数时删除本机的全部线路：中转线路的转发规则、iptables 规则和隧道服务、落地服务、sing-box 程序、内核参数文件、`/etc/nettest/line`，并关掉本工具在防火墙里打开的端口。手动添加的转发规则不受影响。
- `line nat-run`：iptables 方式的服务调用的命令，前台运行（第 2 节）。
- `line gost`：GOST 菜单（第 12 节）；`line gost start|restart|stop|list|renew` 不打开菜单，直接执行。`line status` 也显示 gost 的版本、状态和配置条数。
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
| `f` | Hysteria2 证书（DER）的 SHA-256，十六进制（用到自签名证书的协议都没开时没有） |
| `x` | 其他协议的列表：`t` 协议名、`p` 端口、`a` WebSocket 路径（没开时没有） |
| `y` | 其他协议用的密码（就是落地的密码；没开其他协议时没有） |

线路码里没有 REALITY 私钥，但拿到它就能使用这台落地，**相当于密码**。解析时忽略中间的空白（方便粘贴换了行的内容）和不认识的字段（以后可以加字段），所以老版本的线路码新版本照样能用；带 `x` 的线路码老版本会忽略其他协议。

## 5. 客户端

### 5.1 Clash Verge Rev（Windows、macOS 推荐）

和 Netch 一样，用户自己选线路、协议和模式：Clash Verge Rev 的虚拟网卡模式接管全部程序（包括不认系统代理的游戏），Windows 和 macOS 通用，开源，支持 Hysteria2 和 REALITY。

1. 安装 Clash Verge Rev，「订阅」→「新建」→ 类型选 Local → 选择从中转机拷下来的 `clash-<端口>.yaml`（`scp root@中转:/etc/nettest/line/clash-<端口>.yaml .`，或者在中转上执行 `nettest-probe line links --yaml --port <端口>` 复制输出）。
2. 「设置」里打开「虚拟网卡模式」（需要管理员权限，按提示安装服务模式）。游戏一般不认系统代理，只有虚拟网卡模式才能接管它的 TCP 和 UDP。
3. 选线路和协议：「代理」页的「节点选择」组里，每条线路的每个协议（Hysteria2、REALITY，以及落地加开、中转也转发的其他协议）各是一个节点（名字是「线路名 协议」），选哪个走哪个，随时可以换。
4. 选模式：首页的「规则」= 绕过局域网和中国大陆（国内直连，其余走选中的节点）；「全局」= 全部走选中的节点，国内也走代理；「直连」= 不走代理。

生成的配置：

- `mixed-port: 7897`；TUN 用 `stack: mixed`、`auto-route`、`auto-detect-interface`，劫持所有 53 端口的 DNS 请求。
- DNS：fake-ip 模式，国内用阿里和腾讯的 DoH。走代理的境外域名不在本地解析，由落地解析，不会泄露给国内 DNS。
- 只有一个节点组「节点选择」：按线路的顺序列出每条线路的 Hysteria2、REALITY 和其他协议，最后是 DIRECT。默认选第一个，用户改了以后客户端会记住（`store-selected`）。
- 「全局」模式用的是名为 GLOBAL 的组。mihomo 自带的 GLOBAL 默认选 DIRECT（实测 1.19.34），切到全局反而不走代理，所以配置里定义了 GLOBAL：第一项是「节点选择」（跟着用户选的节点走），后面也列出全部节点和 DIRECT。
- 规则（「规则」模式，从上到下）：局域网直连 → 国内域名（GEOSITE cn）和国内 IP（GEOIP CN，不为它解析域名）直连 → 其余走「节点选择」。GeoSite、GeoIP 数据 Clash Verge Rev 自带。没有按进程或网站分流的规则：工具不替用户决定哪个程序走哪个协议。想按程序分，可以自己在 rules 里加 `PROCESS-NAME,进程名,节点名`。
- 只有线路地址是 IPv6 时才打开 `ipv6`。

### 5.2 其他客户端

分享链接（`hysteria2://`、`vless://`，其他协议是 `tuic://`、`ss://`（SIP002）、`vmess://`（v2rayN 的 base64 JSON）、`trojan://`、`socks://`）可以导入 v2rayN（Windows、macOS、Linux）、Shadowrocket（iOS）、NekoBox、sing-box 官方客户端等。Hysteria2 链接带 `insecure=1` 和 `pinSHA256`（证书指纹，小写十六进制，和 Hysteria 文档的写法一致）：支持 `pinSHA256` 的客户端会校验指纹；不支持的客户端只能不校验证书，安全性差一些，所以优先用 Clash Verge Rev。

软路由（OpenWrt 上的 OpenClash、mihomo 或 sing-box）可以用同一份配置里的 proxies 部分；但路由器看不到电脑上的进程，`PROCESS-NAME` 规则无效，要改成按设备 IP（`SRC-IP-CIDR`）或按目标地址分流。

## 6. 系统设置

- **BBR**：`net.core.default_qdisc=fq`、`net.ipv4.tcp_congestion_control=bbr`；内核还没加载时先 `modprobe tcp_bbr`，内核没有 BBR（4.9 以下）就跳过。容器里常常只能改拥塞控制、改不了 `default_qdisc`；4.13 以上的内核 BBR 不依赖 fq。
- **UDP 缓冲区**：`net.core.rmem_max`、`net.core.wmem_max` 提高到 16 MB（QUIC 和转发服务需要）；已经更大的不动。
- 这些值同时写进 `/etc/sysctl.d/90-nettest-line.conf`，重启后仍然有效。已经生效、但可能没写进配置文件的值也会写进去（可能是手动设置的，或者是已卸载的线路设置的），否则重启后就没了。卸载线路时删除这个文件，当前的值保持到下次重启。OpenVZ、LXC 这类容器通常改不了内核参数，这时跳过并说明。
- **防火墙**：ufw 或 firewalld 在运行时，放行线路端口的 TCP 和 UDP，并记下是本工具打开的；端口变了或卸载时关掉。原来就放行的端口不记录，也不会关。只有 iptables、并且有 DROP 或 REJECT 规则时，打印需要执行的命令，不自动修改。云服务器的安全组（控制台里的防火墙）程序改不了，每次都会提醒。
- **服务**：和探针一样支持 systemd、OpenRC、procd，都没有时退回后台进程（用 cron @reboot 或 rc.local 开机启动；这两个也没有时不能开机启动，会说明）。systemd 单元加了加固项：`NoNewPrivileges=true`、`CapabilityBoundingSet=CAP_NET_BIND_SERVICE`、`ProtectSystem=full`、`ProtectHome=true`、`PrivateTmp=true`。iptables 方式的 `nettest-relay-nat` 要改 iptables，需要 CAP_NET_ADMIN，不加这些限制。

## 7. 文件

| 文件 | 说明 |
|---|---|
| `/etc/nettest/line/` | 线路目录，权限 0700 |
| `/etc/nettest/line/state.json` | 本机的落地和中转线路，含密钥（0600） |
| `/etc/nettest/line/sing-box.json` | 落地的 sing-box 配置（0600） |
| `/etc/nettest/line/relay-sing-box.json` | 中转隧道的 sing-box 配置（0600） |
| `/etc/nettest/line/hy2.crt`、`hy2.key` | Hysteria2 证书和私钥（私钥 0600） |
| `/etc/nettest/line/clash-direct.yaml`、`clash-<端口>.yaml` | 客户端配置，含密码（0600） |
| `/usr/local/lib/nettest/sing-box` | sing-box 程序 |
| `/etc/nettest/forward.json` | 转发规则 |
| `/etc/sysctl.d/90-nettest-line.conf` | 内核参数 |
| `/usr/bin/gost`、`/etc/gost/rawconf`、`/etc/gost/config.json`、`/root/gost_cert/` 等 | GOST 菜单的文件，和 Multi-EasyGost 相同，见第 12.4 节 |
| `/var/log/nettest-landing.log`、`nettest-forward.log`、`nettest-relay-nat.log`、`nettest-relay-tunnel.log` | 没有 systemd 时的日志；有 systemd 时用 `journalctl -u 服务名`（`nettest-landing`、`nettest-forward`、`nettest-relay-nat`、`nettest-relay-tunnel`） |

汇总端不保存任何线路密钥，线路码和客户端配置只在落地机、中转机上。

## 8. 安全要点

- sing-box 和 GOST 只下载程序里固定的版本，SHA-256 不对就拒绝安装（文件可能被篡改或不完整）。下载走系统的 HTTP 代理设置，最长 10 分钟，最大 100 MB。
- 汇总端的 `/line.sh` 下载 `nettest-probe` 时用汇总端的公钥指纹校验；GitHub 发布的 `line.sh` 核对脚本里写着的 SHA-256，不一致就丢弃，不会运行。脚本本身通过 HTTPS 从 GitHub 下载，信任 GitHub 的证书。
- 客户端固定 Hysteria2 证书的指纹：指纹不对时连接被拒绝（已实测）。
- 其他协议（第 1.1 节）和隧道方式（第 2 节）的隐蔽性不如默认的 REALITY、Hysteria2 加直接转发；Socks5 是明文，只在落地上直连、只建议测试用。不需要的协议不要开：每多开一个端口，就多一个能被扫描到的服务。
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

- 其他协议和转发方式（2026-12）：单元测试覆盖协议列表解析、端口冲突、线路码带协议的编解码、每种协议的分享链接和 Clash 节点、sing-box 入站、经中转后的端口和"只转发 TCP"、隧道配置、iptables 规则脚本（链、DNAT、MASQUERADE、FORWARD 放行）和域名解析失败时沿用旧地址、询问其他协议和转发方式。容器里用三个网络命名空间（电脑、中转所在的主机、落地）实测：`landing --extra all` 后，直连落地的 8 个节点，以及经过中转的 6 种方式 × 7 个协议（Socks5 不经过中转），用 mihomo 1.19.34 访问 TCP 服务和 UDP 回显（10/10）全部通过；iptables 方式下中转上没有程序监听这些端口，只能是内核 DNAT 转过去的；同一条线路依次换成 iptables、ws、wss、tls、quic、forward，换方式时旧服务的规则被清掉；交互式选协议和端口；落地减掉协议后中转重新 relay 只转发剩下的；`uninstall --port` 删掉隧道服务和配置，完整卸载后 iptables 里没有 NETTEST 链。

- GOST 菜单（2026-12）：单元测试覆盖 rawconf 的读写（读不懂的行原样保留，编号和文件一致）、每种方法生成的 GOST 节点（和 `gost.sh` 写出的一一对照）、config.json 的结构、输入校验、菜单每个功能的问题（端口被占用时重新询问、开了证书校验时必须填域名、均衡负载的落地列表）、自签名证书和自定义证书的选择、防火墙端口，以及 Cloudflare DNS API（假服务器，Global API Key 和 API 令牌两种认证）。ACME 用 Let's Encrypt 的测试服务器 pebble 实测：http-01 和 dns-01（pebble-challtestsrv）都签出了证书（`NETTEST_ACME_DIR` 等环境变量打开这个测试，见 `internal/line/acme_test.go`）。容器里用四个网络命名空间（电脑、zz1、zz2、落地）和真正的 GOST 2.12.0 实测，客户端是 mihomo 1.19.34 的 ss 节点，TCP 和 UDP 回显（10/10）全部通过：用户的 1 级环回做法（zz1 加密 → 落地解密到 127.0.0.1 的 ss）tls/ws/wss，2 级中转（zz1 加密 → zz2 解密转给落地）tls/ws/wss，不加密转发，均衡负载 round/random/fifo（tls 和不加密），CDN（不加密、ws、wss），6 种 ss 加密（流加密也能走 UDP），socks5（UDP 也通），http；开证书校验时，CA 签的证书能连，自签名证书和 GOST 内置证书都被拒绝；GOST 2.12.0 和 Multi-EasyGost 装的 2.11.2 互相对接（tls/ws/wss，两个方向）都通过。菜单本身用 `script` 提供终端实测：离线安装、新增 ss/解密/加密三条配置后经过本机的环回链路连通、端口重复和被占用时重新询问、删除、重启、停止、启动、更新、证书菜单、没有 crontab 时的提示、卸载后不留文件。

注意：环境变量 `NO_PROXY` 包含 127.0.0.1 时，`curl --socks5` 对这个地址也会直连、不经过代理，测出的是假结果；要加 `--noproxy ''`。

## 10. 限制

- Hysteria2 没有做端口跳跃，也没有开 salamander 混淆。有的运营商会对单个 UDP 端口的大流量限速；遇到时先在「节点选择」里切到 REALITY。
- 不做 NaiveProxy 这类需要域名和正式证书的协议；Trojan、VLESS-WS-TLS、TUIC 用自签名证书（第 1.1 节）。
- iptables 方式只支持 IPv4 的落地；NAT 机上其他协议的端口要映射成同号。
- 搭线路只支持 Linux 服务器。
- sing-box 和 GOST 的版本写死在程序里，升级要发新版 nettest（改 `internal/line/singbox.go`、`internal/line/gost.go` 里的版本号和四个 SHA-256）。
- GOST 菜单只管 GOST 自己的配置，不生成客户端配置文件；ss、socks5、http 代理要在客户端里手动填（菜单会打印参数）。

## 11. 旧脚本的问题（为什么不沿用）

| 旧做法 | 问题 |
|---|---|
| 233boy 的 v2ray 脚本 | 默认 VMess + TCP，没有 TLS，特征明显，容易被识别；下载时用 `wget --no-check-certificate`，不校验证书。它提供的 VMess、VLESS、Trojan、Shadowsocks、Socks 现在可以在落地上加开（第 1.1 节），sing-box 校验 SHA-256 后安装 |
| v2ray666.com 的脚本 | 地址已经 404 |
| arloor 的 natcfg.sh（iptables 转发） | 会清空整条 nat 链，Docker 等其他规则一起被删；把 FORWARD 设成 ACCEPT；通过 http:// 下载，可能被篡改；只转发，不加密。现在的 `--mode iptables` 只用自己的链，见第 2 节 |
| GOST 2.10.1 | 2020 年的版本；在 REALITY、Hysteria2 外面再套 GOST 加密会变成 TLS 套 TLS，反而更容易被识别（第 1 节）。想要隧道的可以用 `--mode ws/wss/tls/quic`，由 sing-box 实现 |
| KANIKIG 的 Multi-EasyGost（gost.sh） | 用户一直在用的脚本，现在由 `line gost` 提供同样的菜单（第 12 节）。它的问题：下载 GOST 和脚本时用 `wget --no-check-certificate`，不校验证书也不核对 SHA-256；定时重启写进 `/etc/crontab` 的格式（`0 0 */6 * * ? *`）cron 不认，实际不会执行；ss 只开 TCP；没有自定义证书时解密端用 GOST 内置证书，证书上写着 GOST，容易被认出来；配置目录 `chmod 777`；选错一项就直接退出 |
| docker-compose 1.26 | Compose v1 已经停止维护（现在是 `docker compose`）；搭线路也用不到 Docker |
| `service networking restart`"清缓存" | 不会清任何缓存；在 Debian 上还可能让 SSH 断开 |

## 12. GOST 菜单：`line gost`（和 Multi-EasyGost 一样）

用户以前一直用 KANIKIG 的 Multi-EasyGost（`gost.sh`）做"中转加密、落地解密"。`line gost` 用真正的 GOST v2 程序提供同样的菜单，问题和顺序都一样，配置文件也一样，所以：

- 已经用 `gost.sh` 配好的机器，运行 `line gost` 能直接看到、删除、重启原来的配置；两个工具可以混着用。
- 用新工具配的 GOST 节点，和别的机器上 `gost.sh` 装的 GOST（2.11.2）能互相对接（已实测，第 9 节）。

```bash
curl -fsSL https://github.com/woniuxiaodidi234-bit/createnet/releases/latest/download/line.sh | sudo sh -s -- gost
```

已经装了 nettest-probe 的机器直接执行 `nettest-probe line gost`。菜单要在终端里运行（问题通过 `/dev/tty` 读键盘）。

### 12.1 主菜单

| 编号 | 功能 | 和 gost.sh 的不同 |
|---|---|---|
| 1 | 安装 gost | 安装固定版本 GOST 2.12.0（v2 的最后一版），核对 SHA-256；连不上 GitHub 时可以输入事先传上来的安装包路径（代替 gost.sh 的"大陆镜像"） |
| 2 | 更新 gost | 已经是 2.12.0 时说明；旧版本（例如 gost.sh 装的 2.11.2）换成 2.12.0，配置保留 |
| 3 | 卸载 gost | 先确认；删除程序、服务（包括 gost.sh 装在 `/usr/lib/systemd/system` 的）、`/etc/gost`、本工具加的定时任务；证书目录和均衡负载列表留着 |
| 4、5、6 | 启动、停止、重启 | 启动和重启都按 rawconf 重新生成 config.json；没有配置时不启动 |
| 7 | 新增gost转发配置 | 见第 12.2 节 |
| 8 | 查看现有gost配置 | ss、socks5、http 显示加密方式、用户名和密码 |
| 9 | 删除一则gost配置 | 输入 0 取消 |
| 10 | gost定时重启配置 | 每几小时或每天几点重启；写进 root 的 crontab（`line gost restart`），gost.sh 写进 `/etc/crontab` 的那种不能执行的行会被删掉 |
| 11 | 自定义TLS证书配置 | 见第 12.3 节 |
| 0 | 退出 | gost.sh 执行一项就退出，这里回到菜单 |

输入错了会重新问，不会像 gost.sh 那样直接退出。

### 12.2 新增配置（菜单 7）

| 选项 | GOST 配置（S 本机端口，D 目标，P 目标端口） | 说明 |
|---|---|---|
| [1] tcp+udp流量转发, 不加密 | `tcp://:S/D:P`、`udp://:S/D:P` | |
| [2] 加密隧道流量转发：tls / ws / wss | `tcp://:S`、`udp://:S`，链 `relay+tls://D:P` | tls、wss 会问"落地机是否开启了自定义tls证书"，选是时目标必须填域名，链上加 `?secure=true`，校验落地的证书 |
| [3] 解密由gost传输而来的流量并转发：tls / ws / wss | `relay+tls://:S/D:P?cert=…&key=…` | 目标默认 127.0.0.1（交给本机的节点，例如 gost 的 ss 或 `line landing` 的 sing-box）；只监听 TCP，UDP 在隧道里 |
| [4] 一键安装ss/socks5/http代理 | `ss://加密:密码@:P` 加 `ssu://…`、`socks5://用户:密码@:P`、`http://用户:密码@:P` | 密码直接回车用随机生成的 16 位；ss 的 6 种加密和 gost.sh 相同；**ss 同时开了 UDP**（gost.sh 只开 TCP） |
| [5] 进阶：多落地均衡负载：不加密 / tls / ws / wss | `tcp://:S?ip=/root/名字.txt&strategy=…` 或链 `relay+tls://:?ip=…` | 落地列表一行一个 `IP:端口`，可以随时编辑，重启生效；策略 round、random、fifo |
| [6] 进阶：转发CDN自选节点：不加密 / ws / wss | `tcp://:S/IP:端口?host=域名` 或链 `relay+ws://IP:端口?host=域名` | 端口 80、443 或自定义 |

本机端口会检查：已经用在别的 gost 配置里、被本机的线路（`line landing`、`line relay`）用了、或者被别的程序占着，都会重新询问。新增后打印下一步（例如在落地上配对应的解密）和要在安全组里放行的端口。

用户以前的两种做法，对应的菜单选择：

- **1 级环回**（中转加密，落地自己解密给本机的节点）：落地 7 → [3] 解密，tls，端口 12001，目标 127.0.0.1，端口 22001（节点的端口；节点可以是菜单 [4] 的 ss，也可以是 `line landing --extra ss` 等建的 sing-box 节点）；中转 7 → [2] 加密，tls，端口 32001，目标落地的域名或 IP，端口 12001。客户端连中转的 32001，用节点的协议和密码。
- **2 级中转**（zz1 加密 → zz2 解密后转给落地）：zz1 7 → [2] 加密，端口 32001，目标 zz2，端口 22001；zz2 7 → [3] 解密，端口 22001，目标落地，端口 22001；落地在 22001 上建节点。

### 12.3 证书（菜单 11）

解密端（tls、wss）用的证书：

1. `/root/gost_cert/cert.pem` 和 `key.pem` 都在时用它们（自定义证书，和 gost.sh 相同）。
2. 否则用本工具给这台机器生成的自签名证书（`/etc/gost/self-cert/`，名字是随机的 `www.xxxx.com`）。gost.sh 这时用 GOST 内置的证书，证书上写着 GOST，主动探测一眼就能认出来。加密端不开证书校验时，两种都能连。

菜单 11 的三项：

- **[1] ACME一键申请证书**：向 Let's Encrypt 申请（gost.sh 用 acme.sh 和 ZeroSSL，要先注册 ZeroSSL 邮箱；这里不用邮箱），ECDSA P-256 证书。验证方式：
  - **HTTP 申请**：本机临时在 80 端口回答验证请求，域名要解析到本机，80 端口要空着并在安全组里放行。
  - **Cloudflare DNS API 申请**：用 Global API Key（同时填账户邮箱）或 API 令牌（邮箱直接回车，令牌要有"区域.DNS 编辑"权限）在 Cloudflare 上临时加一条 `_acme-challenge` TXT 记录，签好后删掉。不需要 80 端口。
  - 申请成功后写进 `/root/gost_cert`，重启 gost；设置每天一次的 `line gost renew` 定时任务，到期前 30 天自动续签（HTTP 方式续签时，如果 gost 自己占着 80 端口，先停一下 gost）。申请用的域名、方式和 Cloudflare 密钥存在 `/etc/gost/acme.json`（0600），ACME 账户私钥在 `/etc/gost/acme-account.pem`（0600）。
- **[2] 手动上传证书**：建好 `/root/gost_cert`，把 `cert.pem`（含证书链）和 `key.pem` 传进去，再用菜单 6 重启。
- **[3] 查看或删除自定义证书**：显示证书上的域名和有效期，并检查私钥和证书是否是一对；可以删除，之后改用自签名证书。

### 12.4 文件和服务

| 文件 | 说明 |
|---|---|
| `/usr/bin/gost` | GOST 2.12.0 程序（和 gost.sh 同一位置） |
| `/etc/gost/rawconf` | 配置列表，一行一条：`方法/本机端口#目标#目标端口`，格式和 gost.sh 相同（0600，含代理密码） |
| `/etc/gost/config.json` | 由 rawconf 生成的 GOST 配置：第一条在最外层，其余在 `Routes` 里，和 gost.sh 的结构相同（0600） |
| `/etc/gost/self-cert/` | 自动生成的自签名证书 |
| `/etc/gost/acme.json`、`acme-account.pem` | ACME 续签用的设置和账户私钥（0600） |
| `/root/gost_cert/cert.pem`、`key.pem` | 自定义证书（和 gost.sh 相同） |
| `/root/名字.txt` | 均衡负载的落地列表（和 gost.sh 相同） |

服务名是 `gost`，和 gost.sh 相同：systemd 下写 `/etc/systemd/system/gost.service`（会盖过 gost.sh 装在 `/usr/lib/systemd/system` 的同名服务），没有 systemd 时和其他服务一样退回 OpenRC、procd 或后台进程（第 6 节）。这个服务不加 `ProtectHome` 等加固项：GOST 要读 `/root` 下的证书和列表。防火墙（ufw、firewalld）和线路端口一起管理：gost 配置用到的端口会被放行，删掉配置后关掉。

### 12.5 外部连接

只在用户在菜单里选择时才发生：安装或更新时从 GitHub 下载 GOST（`github.com/ginuerzh/gost/releases`，核对 SHA-256）；申请证书时连接 Let's Encrypt（`acme-v02.api.letsencrypt.org`），选 Cloudflare 时连接 `api.cloudflare.com`，用的是用户自己填的密钥。

### 12.6 隐蔽性

GOST 的 relay+tls、relay+wss 是标准 TLS，外面看是一个 HTTPS 服务；用自定义证书（有真实域名）时更像普通网站。里面跑 ss 或 VMess 这类本身不是 TLS 的协议最合适；里面再跑 REALITY、Trojan、VLESS-TLS 会变成 TLS 套 TLS（第 1 节）。ws 隧道是明文 WebSocket，只用来套 CDN。
