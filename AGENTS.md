# AGENTS.md：给 AI 编程助手的开发说明

本仓库实现 **nettest 中转线路测评工具**。动手修改之前，先读完本文件，再按需阅读 `docs/` 下的设计文档。

## 一句话说明

用户的**起点**（本地网络）和**落地**（纯净家宽 IP）都是固定的，只有中间的**中转**可以挑选。本工具在起点和落地上运行探针，中转买下后也装上探针，长期测量候选中转，估算"起点 → 中转 → 落地"这段中间链路的延迟、丢包、抖动和高峰期稳定性。最后给出排名，推荐中转应放在哪里；中转买下后做实测验收，并长期监测。

测量部分**只测线路、选线路**，不碰用户的业务流量。第二阶段加了**搭建线路**（docs/07）：落地装 sing-box（VLESS + REALITY 和 Hysteria2，可加开 TUIC、SS2022、VMess-WS、VLESS-WS-TLS、Trojan、Socks5），中转默认用探针程序自带的 TCP+UDP 转发（可选 iptables 内核转发，或用 sing-box 实现的 ws、wss、tls、quic 隧道），电脑用 Clash Verge Rev；不自己做加速客户端。另有 `line gost` 菜单（docs/07 第 12 节）：照搬用户以前用的 Multi-EasyGost 脚本，下载固定版本的 GOST v2 程序做加密隧道、解密、代理、均衡负载和证书，配置文件和那个脚本通用。

## 文档索引

| 文件 | 内容 |
|---|---|
| [docs/01-requirements.md](docs/01-requirements.md) | 背景、目标、范围、术语、使用流程 |
| [docs/02-architecture.md](docs/02-architecture.md) | 组件、部署拓扑、通信、安全、平台支持、技术选型 |
| [docs/03-measurement.md](docs/03-measurement.md) | 测量方法、分钟统计、任务分配、两段合成、可信度、评分、位置推荐、验收、告警 |
| [docs/04-data-api.md](docs/04-data-api.md) | 数据库表、设置项、HTTP 接口、探针协议、UDP/TCP 报文格式、配置文件 |
| [docs/05-ui.md](docs/05-ui.md) | Web 界面各页面 |
| [docs/06-roadmap.md](docs/06-roadmap.md) | 里程碑、验收标准、测试策略、第二阶段规划 |
| [docs/07-line.md](docs/07-line.md) | 搭建线路：协议选择、转发、命令、线路码、客户端配置、系统设置、安全 |

## 仓库结构

```
cmd/nettest/          完整程序：汇总端(hub) + 探针(probe) + 命令行测量工具
cmd/nettest-probe/    只含探针的精简程序，装在本地、落地、中转上
internal/measure/     测量库：ICMP、TCP 连接延迟、UDP 回显、路由追踪、带宽
internal/probe/       探针：任务调度、分钟聚合、结果上报、回显服务、按需作业、服务安装
internal/hub/         汇总端：HTTP 接口、长轮询、任务分配、作业、SSH 部署、告警
internal/store/       SQLite 存储层
internal/estimate/    预估引擎：两段合成、高峰分析、可信度、评分、位置排名、分段诊断
internal/proto/       汇总端和探针共用的数据结构
internal/forward/     中转的 TCP+UDP 端口转发（用户态）
internal/line/        搭建线路：密钥、线路码、sing-box 安装和配置、分享链接、Clash 配置
internal/ipinfo/      IP → ASN 查询、线路类型识别规则
web/                  内嵌 Web 界面（无需构建：Preact + htm + uPlot，已放在仓库里）
scripts/              交叉编译发布脚本
docs/                 设计文档
```

## 常用命令

```bash
go build ./...                                   # 编译
go vet ./...                                     # 静态检查
go test ./...                                    # 单元测试 + 集成测试
go run ./cmd/nettest hub --data ./data           # 本地启动汇总端（默认 https://0.0.0.0:9480）
go run ./cmd/nettest ping 1.1.1.1                # 命令行 ICMP 测试
go run ./cmd/nettest tcping 1.1.1.1:443          # 命令行 TCP 连接延迟测试
./scripts/build-release.sh                       # 交叉编译全部平台，输出到 dist/
```

## 硬性规则

1. **不用 CGO**（`CGO_ENABLED=0`），保证一份代码能交叉编译到所有平台。SQLite 用纯 Go 的 `modernc.org/sqlite`。
2. **探针必须轻**：测量功能不依赖任何外部程序（只有搭线路的 `line landing` 和隧道方式的 `line relay` 会下载固定版本的 sing-box，`line gost` 菜单会下载固定版本的 GOST；iptables 方式的中转调用系统的 iptables），常驻内存目标小于 30MB，能在 128MB 内存、OpenVZ/LXC 虚拟化、只开放少量端口的 NAT 机上运行。
3. **时间一律存 UTC Unix 秒**。只有在展示和判断高峰时段时，才换算到方案的时区。
4. **不得伪造测量数据**。测试里可以造数据，但只能放在 `_test.go` 里，或明确标注为开发用途的工具里，绝不能进入生产代码路径。
5. **测量要克制**：遵守 docs/03 规定的默认间隔和最小间隔。不做端口扫描，同机房参考 IP 只测用户亲自填写的少量地址。
6. **不收集遥测，不向第三方发送用户数据**。测量功能唯一的外部查询是 IP → ASN（Team Cymru DNS），可以在设置里关闭。搭线路时（用户手动执行）会在落地和隧道方式的中转上从 GitHub Release 下载 sing-box（可以离线安装），用 GitHub 发布的 `line.sh` 时还会从本项目的 GitHub Release 下载 nettest-probe（核对 SHA-256），并连接伪装网站检查 TLS 1.3；`line gost` 菜单里用户选择时会从 GitHub Release 下载 GOST（核对 SHA-256）、向 Let's Encrypt 申请证书、用用户自己的密钥调用 Cloudflare DNS API；这些都要在 docs/07 里写明。
7. **界面文字用中文**，代码标识符用英文。注释中英文均可，同一个文件内保持一致。
8. **改了接口、表结构或算法，必须同步更新** docs/ 里的对应章节。
9. 新功能要配测试。提交前 `go vet ./...` 和 `go test ./...` 必须通过。
10. 只用 Go 标准库和以下依赖：`modernc.org/sqlite`、`golang.org/x/net`、`golang.org/x/sys`、`golang.org/x/crypto`。要加新依赖，先在 docs/02 里写明理由。

## 当前进度

- [x] M0 设计文档
- [x] M1 测量库 + 命令行
- [x] M2 汇总端 + 探针
- [x] M3 预估引擎
- [x] M4 Web 界面
- [x] M5 部署工具（安装脚本、服务安装、SSH 一键部署、交叉编译、CI）
- [x] M6 告警、数据清理、收尾
- [x] M7 搭建线路（第二阶段）

每完成一个里程碑，就把对应项改成 `[x]`，并在 docs/06 里记录与设计不同的地方。
