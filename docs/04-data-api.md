# 04 数据结构与接口

## 1. 数据库（SQLite，`internal/store`）

启动时自动建表。表结构版本号存在 `meta` 表的 `schema_version` 里，升级时按版本号依次迁移。外键开启（`PRAGMA foreign_keys=ON`），使用 WAL 模式。

```sql
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);

CREATE TABLE probes (
  id            INTEGER PRIMARY KEY,
  name          TEXT NOT NULL,
  role          TEXT NOT NULL,                 -- origin | landing | relay
  token         TEXT NOT NULL UNIQUE,
  listen_port   INTEGER NOT NULL DEFAULT 9481, -- 回显服务的本机监听端口
  public_host   TEXT NOT NULL DEFAULT '',      -- 别的探针访问它用的地址，留空则用汇总端看到的来源 IP
  public_port   INTEGER NOT NULL DEFAULT 0,    -- 0 表示等于 listen_port；NAT 机填映射后的端口
  note          TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  last_seen     INTEGER NOT NULL DEFAULT 0,
  remote_ip     TEXT NOT NULL DEFAULT '',      -- 汇总端看到的来源 IP
  version       TEXT NOT NULL DEFAULT '',
  os            TEXT NOT NULL DEFAULT '',
  arch          TEXT NOT NULL DEFAULT '',
  hostname      TEXT NOT NULL DEFAULT '',
  clock_skew_ms INTEGER NOT NULL DEFAULT 0,
  caps          TEXT NOT NULL DEFAULT '{}'     -- JSON，例如 {"icmp":"raw","trace":true}
);

CREATE TABLE providers (
  id         INTEGER PRIMARY KEY,
  name       TEXT NOT NULL UNIQUE,
  website    TEXT NOT NULL DEFAULT '',
  note       TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);

CREATE TABLE candidates (
  id                 INTEGER PRIMARY KEY,
  provider_id        INTEGER REFERENCES providers(id) ON DELETE SET NULL,
  name               TEXT NOT NULL,
  type               TEXT NOT NULL,                    -- private_line | optimized | vps | nat | reference
  location           TEXT NOT NULL DEFAULT '',         -- 例如 "香港"、"东京"、"广州"
  route_type         TEXT NOT NULL DEFAULT '',         -- 例如 "CN2 GIA"、"IPLC"、"9929"
  status             TEXT NOT NULL DEFAULT 'watching', -- watching 观察中 | trial 验收中 | active 使用中 | rejected 已淘汰
  price              TEXT NOT NULL DEFAULT '',
  bandwidth          TEXT NOT NULL DEFAULT '',
  udp                TEXT NOT NULL DEFAULT '',         -- 是否支持 UDP：yes | no | 空表示未知
  private_latency_ms REAL NOT NULL DEFAULT 0,          -- 专线标称延迟
  relay_probe_id     INTEGER REFERENCES probes(id) ON DELETE SET NULL,
  forward_host       TEXT NOT NULL DEFAULT '',         -- 中转上转发到落地探针回显端口的地址
  forward_port       INTEGER NOT NULL DEFAULT 0,
  refund_deadline    TEXT NOT NULL DEFAULT '',         -- YYYY-MM-DD
  note               TEXT NOT NULL DEFAULT '',
  created_at         INTEGER NOT NULL
);

CREATE TABLE targets (
  id           INTEGER PRIMARY KEY,
  candidate_id INTEGER NOT NULL REFERENCES candidates(id) ON DELETE CASCADE,
  host         TEXT NOT NULL,
  port         INTEGER NOT NULL DEFAULT 0,        -- tcp 时必填
  method       TEXT NOT NULL,                     -- icmp | tcp
  side         TEXT NOT NULL DEFAULT 'both',      -- both | entry 入口 | exit 出口
  evidence     TEXT NOT NULL DEFAULT 'B',         -- B 测试IP/试用 | C 同机房参考
  interval_ms  INTEGER NOT NULL DEFAULT 0,        -- 0 表示用默认值
  trace        INTEGER NOT NULL DEFAULT 0,        -- 是否做路由追踪
  enabled      INTEGER NOT NULL DEFAULT 1,
  note         TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL
);

CREATE TABLE plans (
  id               INTEGER PRIMARY KEY,
  name             TEXT NOT NULL,
  origin_probe_id  INTEGER REFERENCES probes(id) ON DELETE SET NULL,
  landing_probe_id INTEGER REFERENCES probes(id) ON DELETE SET NULL,
  tz               TEXT NOT NULL DEFAULT 'Asia/Shanghai',
  peak_start       INTEGER NOT NULL DEFAULT 20,
  peak_end         INTEGER NOT NULL DEFAULT 23,
  enabled          INTEGER NOT NULL DEFAULT 1,
  created_at       INTEGER NOT NULL
);

-- 分钟统计，字段含义见 docs/03 第 4 节
CREATE TABLE rounds (
  probe_id INTEGER NOT NULL, task_key TEXT NOT NULL, ts INTEGER NOT NULL,
  sent INTEGER NOT NULL, recv INTEGER NOT NULL,
  rtt_min REAL, rtt_p50 REAL, rtt_avg REAL, rtt_p95 REAL, rtt_max REAL,
  jitter REAL, burst INTEGER NOT NULL DEFAULT 0,
  up_lost INTEGER, down_lost INTEGER, up_jitter REAL, down_jitter REAL,
  err TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (probe_id, task_key, ts)
) WITHOUT ROWID;
CREATE INDEX rounds_ts ON rounds(ts);

CREATE TABLE traces (
  id INTEGER PRIMARY KEY, probe_id INTEGER NOT NULL, task_key TEXT NOT NULL, ts INTEGER NOT NULL,
  dest TEXT NOT NULL, reached INTEGER NOT NULL,
  hops TEXT NOT NULL,                      -- JSON: [{"ttl":1,"ip":"...","rtt":1.2,"loss":0,"asn":4134,"as_name":"...","label":"163骨干"}]
  sig TEXT NOT NULL,                       -- 路由签名
  summary TEXT NOT NULL DEFAULT '',        -- 例如 "163骨干 → CN2"（读取时按当前规则重新生成）
  changed INTEGER NOT NULL DEFAULT 0,      -- 和上一次相比路由是否变化（只和上一次成功的追踪比较）
  err TEXT NOT NULL DEFAULT ''             -- 追踪失败的原因，例如没有原始套接字权限
);
CREATE INDEX traces_key ON traces(probe_id, task_key, ts);

CREATE TABLE jobs (
  id INTEGER PRIMARY KEY, probe_id INTEGER NOT NULL,
  type TEXT NOT NULL,                      -- udpburst | bw | trace | ping
  params TEXT NOT NULL,                    -- JSON，见第 4.3 节
  status TEXT NOT NULL,                    -- pending | running | done | failed
  result TEXT NOT NULL DEFAULT '', err TEXT NOT NULL DEFAULT '',
  candidate_id INTEGER, plan_id INTEGER,
  batch TEXT NOT NULL DEFAULT '',          -- 验收测试的批次 ID，同一批次按 seq 串行执行
  seq INTEGER NOT NULL DEFAULT 0,
  label TEXT NOT NULL DEFAULT '',          -- 例如 "第一段 UDP 突发 本地→中转"
  created_at INTEGER NOT NULL, started_at INTEGER NOT NULL DEFAULT 0, finished_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE alerts (
  id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, plan_id INTEGER, candidate_id INTEGER,
  kind TEXT NOT NULL,                      -- alert | recover
  title TEXT NOT NULL, message TEXT NOT NULL,
  sent INTEGER NOT NULL DEFAULT 0, err TEXT NOT NULL DEFAULT ''
);

CREATE TABLE ipinfo (
  ip TEXT PRIMARY KEY, asn INTEGER NOT NULL DEFAULT 0, as_name TEXT NOT NULL DEFAULT '',
  prefix TEXT NOT NULL DEFAULT '', country TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL
);
```

## 2. 设置项（`meta` 表中的 `settings`，JSON）

```json
{
  "default_days": 7,
  "ipinfo_enabled": true,
  "retention_days": 60,
  "trace_retention_days": 30,
  "score": {
    "game": {
      "weights": {"lat": 0.25, "jit": 0.20, "loss": 0.30, "spike": 0.10, "degr": 0.15},
      "lat": [60, 250], "jit": [2, 20], "loss": [0.1, 5], "spike": [5, 60], "degr": [5, 60]
    },
    "stream": {
      "weights": {"lat": 0.10, "jit": 0.10, "loss": 0.40, "spike": 0.15, "degr": 0.25},
      "lat": [120, 400], "jit": [5, 40], "loss": [0.2, 5], "spike": [10, 100], "degr": [5, 60]
    }
  },
  "acceptance": {"udp_loss_pct": 1, "udp_max_burst": 5, "udp_spike_ms": 30},
  "route_rules": [{"prefix": "59.43.0.0/16", "label": "CN2"}],
  "asn_labels": {"4809": "CN2"},
  "alert": {
    "enabled": false,
    "loss_pct": 2, "rtt_increase_pct": 50, "window_min": 5, "cooldown_min": 30,
    "webhook": {
      "method": "POST",
      "url": "https://example.com/hook",
      "headers": {"Content-Type": "application/json"},
      "body": "{\"title\":\"{{title}}\",\"message\":\"{{message}}\"}"
    }
  }
}
```

`retention_days` 是分钟数据、已结束（完成或失败）的作业和告警记录的保存天数，`trace_retention_days` 是路由追踪的保存天数，范围都是 1–3650。汇总端启动 1 分钟后清理一次过期数据，之后每 24 小时一次。

Webhook 模板里可以用的占位符有：`{{title}}`、`{{message}}`、`{{kind}}`、`{{time}}`。占位符出现在 URL 里时做 URL 编码，出现在 body 里时做 JSON 字符串转义（不带引号）。例子：

- Bark：`GET https://api.day.app/<key>/{{title}}/{{message}}`
- Server 酱：`POST https://sctapi.ftqq.com/<key>.send`，body `{"title":"{{title}}","desp":"{{message}}"}`
- Telegram：`POST https://api.telegram.org/bot<token>/sendMessage`，body `{"chat_id":"<id>","text":"{{title}}\n{{message}}"}`

## 3. HTTP 接口

所有接口都返回 JSON。出错时返回 `{"error": "中文说明"}`，并带上相应的 HTTP 状态码。

修改接口（PUT）只更新请求里出现的字段，其余字段保持原值，所以界面可以只发 `{"enabled": false}` 这样的片段。校验规则：探针角色只能是 origin/landing/relay；方案的本地探针和落地探针必须存在、角色正确且不是同一个；候选关联的中转探针必须是 relay 角色；每个候选最多 16 个测试点；测试点间隔不能小于第 03 章规定的最小间隔。

### 3.1 公开接口

| 方法与路径 | 说明 |
|---|---|
| `GET /` 及 `/assets/*` | Web 界面 |
| `GET /api/health` | `{"ok":true,"version":"..."}` |
| `GET /install.sh?t=<探针令牌>` | Linux/macOS 安装脚本；令牌有效时，在脚本里写入汇总端地址（取本次请求访问的地址）、指纹、令牌和监听端口。脚本识别系统和架构，用固定指纹下载安装包，再执行 `nettest-probe install`。令牌无效时返回一个只打印中文错误并退出的脚本 |
| `GET /dl/{file}` | 下载探针安装包；文件名必须匹配 `^nettest-probe-[a-z0-9]+-[a-z0-9]+(\.exe)?$` |
| `GET /line.sh` | 搭建线路的启动脚本（docs/07 第 3 节），`curl … \| sudo sh -s -- landing\|relay … ` 这样用。脚本里写入汇总端地址（取本次请求访问的地址），通过 HTTPS 访问时还写入公钥指纹。脚本检查 Linux 和 root、识别架构，本机没有能用的 `/usr/local/bin/nettest-probe` 时从 `/dl/` 下载（固定指纹），然后执行 `nettest-probe line 参数`，并设置环境变量 `NETTEST_HUB`、`NETTEST_PIN`。不带参数时打印用法并以错误退出。GitHub 发布里另有一个不经过汇总端的 `line.sh`，见 docs/07 第 3 节 |
| `GET /ip` | 返回请求的来源 IP（一行文本，不缓存；`--trust-proxy` 时按代理头取）。服务器搭线路时用它确定自己的公网地址 |

### 3.2 管理接口（`Authorization: Bearer <管理令牌>`）

| 方法与路径 | 说明 |
|---|---|
| `GET /api/overview` | 汇总端信息（版本、TLS 指纹、安装包是否齐全）、探针状态、方案列表、各类数量 |
| `GET /api/probes` · `POST /api/probes` · `PUT /api/probes/{id}` · `DELETE /api/probes/{id}` | 探针增删改查。POST 的参数是 `{name, role, listen_port, public_host, public_port, note}` |
| `GET /api/probes/{id}/install?hub=<界面里填写的汇总端地址>` | 返回各平台的安装命令：`{hub, token, pin, unix, windows, manual, termux, config, downloads, dist_missing, warnings}`。`unix` 是 `curl -k --pinnedpubkey ... \| sudo sh` 一行命令；`windows` 是在管理员 PowerShell 里执行的命令（PowerShell 不支持公钥固定，改为校验整个证书的 SHA-256）；`downloads` 列出各平台安装包的下载地址和是否存在。`hub` 只接受 `http(s)://主机[:端口]`，不传时取本次请求访问的地址 |
| `POST /api/probes/{id}/token` | 重新生成探针令牌 |
| `GET/POST /api/providers` · `PUT/DELETE /api/providers/{id}` | 供应商 |
| `GET/POST /api/candidates` · `PUT/DELETE /api/candidates/{id}` | 候选中转。GET 时把测试点和供应商名称一起返回；POST/PUT 可以直接传 `provider_name`，不存在的供应商会自动创建 |
| `POST /api/candidates/{id}/targets` · `PUT/DELETE /api/targets/{id}` | 测试点 |
| `GET /api/export` · `POST /api/import` | 导出、导入供应商和候选中转（含测试点）。文件格式 `{"format":"nettest-candidates","version":1,"providers":[...],"candidates":[...]}`，不含中转探针关联。导入时按"供应商名 + 候选名"合并：已有的候选更新字段，测试点按"方法 + 地址 + 端口 + 侧别"去重后追加；返回各项数量和逐条错误 |
| `GET/POST /api/plans` · `PUT/DELETE /api/plans/{id}` | 方案 |
| `GET /api/plans/{id}/ranking?days=7&scene=game` | 排名：`{plan, days, from, to, generated_at, scene, items, pending, references, rejected}`，每项的结构见第 3.4 节。`days` 只能是 1/3/7/14/30（默认取设置），`scene` 是 `game` 或 `stream` |
| `GET /api/plans/{id}/locations?days=7&scene=game` | 位置排名和供应商汇总：`{plan, days, scene, locations, providers}` |
| `GET /api/plans/{id}/candidates/{cid}?days=7` | 详情：`{plan, candidate, days, from, to, estimate, legs, series, hourly, targets, traces, jobs, batches, acceptance}`。`series` 是按时间跨度自动降采样的图表数据（步长为 1/2/5/10/15… 分钟，最多约 2100 个点，`ts`、`rtt`、`leg1_rtt`、`leg2_rtt`、`loss_pct`、`jitter` 等长，没有数据的位置为 null）；`hourly` 是 0–23 点的分布；`targets` 是每个测试点在本地侧、落地侧最近一分钟的数据；`traces` 是路由追踪的最新结果和变化历史；`batches` 是验收批次，UDP 突发作业带合格判定 `verdict`；`acceptance` 给出 A 级高峰分钟数和退款剩余天数 |
| `POST /api/plans/{id}/candidates/{cid}/acceptance` | 发起验收，返回 `{"batch":"..."}` |
| `GET /api/jobs?candidate=&batch=&status=&limit=` · `POST /api/jobs` | 查看作业；手动下发单个作业 `{probe_id, type, params, label}`，参数会校验并补全默认值 |
| `GET /api/traces?probe=&key=&limit=` | 路由追踪历史 |
| `GET /api/series?probe=&key=&from=&to=` | 某个探针某个任务的原始分钟数据 |
| `POST /api/deploy` | SSH 一键部署，参数 `{host, port, user, password, private_key, passphrase, probe_id, hub, host_key}`（`host_key` 可选，填了就校验 SSH 主机密钥的 SHA256 指纹；主机密钥按 OpenSSH 的顺序优先选 Ed25519，所以指纹和手动 `ssh` 登录时看到的一致）。普通用户登录时，上传程序之前先检查 sudo：填了密码就用 `sudo -S` 验证这个密码，没填就要求免密 sudo（`sudo -n`），不满足时直接报错。响应是逐行的 JSON（`application/x-ndjson`）：过程中每行 `{"log":"..."}`，最后一行 `{"done":true,"ok":true/false,"error":"...","host_key":"SHA256:..."}`。同一时间只能有一个部署，否则返回 409 |
| `GET /api/settings` · `PUT /api/settings` | 设置项 |
| `GET /api/alerts?limit=` · `POST /api/alerts/test` | 告警记录 `{alerts:[...], abnormal: 当前异常的候选数}`；发一条测试告警，请求里可以带 `{"webhook":{...}}` 用还没保存的配置试发，返回 `{ok, error, alert}` |
| `GET /api/ipinfo/{ip}` | 查询 IP 的 ASN 信息 |
| `GET /api/line?hub=<界面里填写的汇总端地址>` | 搭建线路的命令：`{hub, pin, landing, relay, gost, warnings}`。`landing`、`relay`、`gost`（GOST 菜单，docs/07 第 12 节）是 `curl -fsSL -k --pinnedpubkey '<指纹>' '<hub>/line.sh' \| sudo sh -s -- landing`（中转的参数是 `relay <线路码>`，由用户替换）；汇总端地址是 http:// 时不带指纹。`warnings` 列出缺少的 Linux 探针安装包（mipsle 除外：路由器不做落地和中转）。汇总端是 GitHub 发布版时（编译时写入了 `version.Repo`），还有 `release`（仓库地址）、`release_landing`、`release_relay`、`release_gost`（用 GitHub 发布的 `line.sh`、不经过汇总端的同样三条命令），否则这四项是空字符串。`hub` 的规则同 `/install` |

### 3.3 探针接口（`Authorization: Bearer <探针令牌>`）

| 方法与路径 | 说明 |
|---|---|
| `POST /api/probe/hello` | 请求 `{version, os, arch, hostname, listen_port, time_ms, caps}`；响应 `{probe_id, name, role, mesh_key, server_time_ms}` |
| `GET /api/probe/poll?v=<任务版本>` | 长轮询：任务版本变了或者有待执行的作业时立即返回，否则最多等 25 秒。响应 `{version, tasks:[Task], jobs:[Job]}` |
| `POST /api/probe/results` | `{rounds:[Round], traces:[Trace]}` |
| `POST /api/probe/jobs/{id}` | `{ok, result, error}` |

### 3.4 排名条目

```json
{
  "candidate_id": 3, "name": "某家 香港 NAT", "provider": "某家", "type": "nat",
  "location": "香港", "route_type": "CN2 GIA", "status": "watching",
  "level": "B", "has_estimate": true,
  "sufficiency": "基本", "days": 3, "minutes": 4320, "peak_minutes": 540,
  "all":     {"minutes": 4320, "rtt_p50": 48.2, "rtt_p95": 61.0, "loss_pct": 0.12, "jitter": 1.8, "spike": 12.8, "burst_per_hour": 0.1},
  "peak":    {"minutes": 540, "rtt_p50": 52.0, "rtt_p95": 70.3, "loss_pct": 0.35, "jitter": 2.6, "spike": 18.3, "burst_per_hour": 0.4},
  "offpeak": {"minutes": 3780, "rtt_p50": 47.5, "rtt_p95": 58.1, "loss_pct": 0.08, "jitter": 1.6, "spike": 10.6, "burst_per_hour": 0.05},
  "degr_pct": 9.5,
  "score_game": 78, "grade_game": "良", "score_stream": 81, "grade_stream": "良",
  "scored_on": "peak", "mode": "legs",
  "peers": 0, "peer_ids": [], "reason": "",
  "warnings": ["本地探针测 1.2.3.4（ICMP）在时间窗口内没有任何响应，可能禁 ping 或端口未开放，已忽略"],
  "sources": [{"leg": 1, "level": "B", "probe_id": 1, "key": "tgt:5:tcp", "target_id": 5, "host": "1.2.3.4", "port": 443, "method": "tcp", "minutes": 4320, "recv": 51800}]
}
```

`mode` 表示全程数据的来源：`fwd`（经转发端口实测）、`legs`（两段合成）、`peers`（借用同类候选）。`scored_on` 表示评分用的是高峰数据（`peak`）还是全部数据（`all`，高峰数据不足 30 分钟时）。`reason` 说明没有自己的预估值的原因。

## 4. 探针协议结构（`internal/proto`）

### 4.1 Task

```json
{"key": "tgt:12:icmp", "type": "icmp", "host": "1.2.3.4", "port": 0, "interval_ms": 2000, "timeout_ms": 2000, "size": 56}
```

`type` 可以是 `icmp`、`tcp`、`udp`、`trace`，`key` 的格式见 docs/03 第 3 节。

### 4.2 Round 与 Trace

```json
{"key": "tgt:12:icmp", "ts": 1765267200, "sent": 30, "recv": 30, "min": 40.1, "p50": 41.0, "avg": 41.3, "p95": 43.9, "max": 45.2,
 "jitter": 0.8, "burst": 0, "up_lost": null, "down_lost": null, "up_jitter": null, "down_jitter": null, "err": ""}

{"key": "trc:12", "ts": 1765267200, "dest": "1.2.3.4", "reached": true,
 "hops": [{"ttl": 1, "ip": "192.168.1.1", "rtt": 1.1, "loss": 0}, {"ttl": 2, "ip": "", "rtt": null, "loss": 1}]}
```

### 4.3 Job

```json
{"id": 7, "type": "udpburst", "params": {"host": "5.6.7.8", "port": 9481, "rate": 50, "duration_s": 60, "size": 100}}
{"id": 8, "type": "bw",       "params": {"host": "5.6.7.8", "port": 9481, "mode": "upload", "duration_s": 10, "streams": 1}}
{"id": 9, "type": "trace",    "params": {"host": "5.6.7.8"}}
{"id": 10, "type": "ping",    "params": {"host": "5.6.7.8", "method": "icmp", "count": 10, "port": 0}}
```

作业结果的结构见 `internal/measure` 中的 `BurstResult`、`BWResult`、`TraceResult`、`PingSummary`。

## 5. UDP 回显报文（大端序）

| 偏移 | 长度 | 字段 |
|---|---|---|
| 0 | 4 | 魔数 `NTU1` |
| 4 | 8 | 认证值 = SHA-256("nettest-echo-v1" + mesh_key) 的前 8 字节 |
| 12 | 1 | 类型：1 请求，2 回包 |
| 13 | 3 | 保留 |
| 16 | 8 | 会话 ID |
| 24 | 4 | 序号 |
| 28 | 8 | 发送方的发送墙钟时间（Unix 纳秒） |
| 36 | 8 | 回显方的接收墙钟时间（Unix 纳秒，仅回包） |
| 44 | 4 | 回显方在该会话中累计收到的包数（仅回包） |
| 48 | n | 填充，总长度 = 请求长度（48–1400 字节） |

回显方收到长度不对、魔数或认证值不对的包都直接丢弃，回包长度和请求长度相同。会话超过 5 分钟没有新包就清理掉；会话数上限是 4096 个。

## 6. TCP 带宽协议

1. 客户端发送 32 字节的请求头：魔数 `NTB1`（4 字节）、认证值（8）、模式（1：1 表示上传，2 表示下载）、保留（3）、时长毫秒数（4，大端序，不超过 60000）、保留（12）。
2. 服务端回 1 个字节：0 表示可以开始，1 表示忙，2 表示请求无效。
3. **上传**：客户端持续发送数据，时间到后半关闭连接；服务端回一行 JSON `{"bytes":N,"per_sec":[...]}`（每秒收到的字节数），然后关闭连接。
4. **下载**：服务端持续发送数据，时间到后关闭连接；客户端自己统计每秒收到的字节数。
5. 有多条连接时，客户端把各条连接每秒的字节数按秒对齐后相加。

## 7. 探针配置文件

```json
{
  "hub": "https://1.2.3.4:9480",
  "token": "探针令牌",
  "pin": "sha256//BASE64(SPKI SHA-256)",
  "listen_port": 9481
}
```

`pin` 为空时，按系统 CA 校验证书（适用于汇总端使用正式证书的情况）。命令行参数会覆盖配置文件里的同名项。

## 8. 转发配置文件（`/etc/nettest/forward.json`）

```json
{
  "rules": [
    {"port": 23456, "target": "203.0.113.7:443", "tcp": true, "udp": true}
  ],
  "udp_timeout": 120
}
```

每条规则把本机 `port` 的 TCP 和（或）UDP 转发到 `target`（`主机:端口`，主机可以是域名，每分钟重新解析）。`udp_timeout` 是 UDP 会话的空闲超时（秒，默认 120，可省略）。`nettest-probe forward add/del` 和 `line relay/uninstall` 都改这个文件，改完重启服务 `nettest-forward`；没有规则时删除文件并卸载服务。

## 9. 线路状态（`/etc/nettest/line/state.json`，0600）

```json
{
  "landing": {"name": "...", "addr": "...", "port": 443, "sni": "www.microsoft.com", "dest": "www.microsoft.com:443",
              "uuid": "...", "private_key": "...", "public_key": "...", "short_id": "...", "hy2_password": "...", "cert_sha256": "..."},
  "relays": [{"port": 23456, "addr": "...", "name": "...", "landing": {线路码里的字段}}],
  "firewall": [{"tool": "ufw", "port": 443, "proto": "tcp"}]
}
```

空值的字段不写：`hy2_sni`（和 `sni` 相同）、`tcp_only`、`hy2_password` 和 `cert_sha256`（只开 TCP 时）、`public_port`（和 `port` 相同）。`landing` 只在落地机上有，`relays` 只在中转机上有；`firewall` 记录本工具在 ufw/firewalld 里打开的端口，卸载或换端口时据此关闭。线路码的格式见 docs/07 第 4 节。
