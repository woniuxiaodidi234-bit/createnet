// 探针 #/probes (docs/05 section 5): list, add/edit, install commands,
// token reset, SSH deploy and the line set-up commands (docs/07).
import { html, useState, useEffect, useRef } from '../lib/preact.js';
import { get, post, put, del, stream, query } from '../lib/api.js';
import { Status, Notice, ErrorBox, Modal, Field, Seg, Code, useLoad, useForm, useLocal, toast, confirmDo } from '../lib/ui.js';
import { label, ago, bytes, hostPort, DASH, ROLE_LONG, ROLE, ICMP_CAP } from '../lib/fmt.js';

const opts = (map) => Object.entries(map).map(([v, t]) => html`<option value=${v}>${t}</option>`);

function ProbeForm({ initial, onSaved, onClose }) {
  const editing = !!(initial && initial.id);
  const { values: v, set, errors, setErrors } = useForm({
    name: (initial && initial.name) || '',
    role: (initial && initial.role) || 'origin',
    listen_port: String((initial && initial.listen_port) || 9481),
    public_host: (initial && initial.public_host) || '',
    public_port: initial && initial.public_port ? String(initial.public_port) : '',
    note: (initial && initial.note) || '',
  });
  const [err, setErr] = useState(null);
  const [busy, setBusy] = useState(false);
  const submit = async (e) => {
    e.preventDefault();
    const errs = {};
    const lp = Number(v.listen_port);
    const pp = v.public_port === '' ? 0 : Number(v.public_port);
    const host = v.public_host.trim().replace(/^\[|\]$/g, '');
    if (!v.name.trim()) errs.name = '请填写名称';
    if (!(Number.isInteger(lp) && lp >= 1 && lp <= 65535)) errs.listen_port = '应在 1–65535 之间';
    if (!(Number.isInteger(pp) && pp >= 0 && pp <= 65535)) errs.public_port = '应在 0–65535 之间';
    if (host && (/[\s/]/.test(host) || host.includes('://'))) errs.public_host = '只填 IP 或域名，不要带协议和路径';
    if (Object.keys(errs).length) {
      setErrors(errs);
      return;
    }
    const body = { name: v.name.trim(), role: v.role, listen_port: lp, public_host: host, public_port: pp, note: v.note };
    setBusy(true);
    try {
      const saved = editing ? await put('/api/probes/' + initial.id, body) : await post('/api/probes', body);
      toast(editing ? '已保存' : '已添加探针');
      onSaved(saved, !editing);
    } catch (e2) { setErr(e2); }
    setBusy(false);
  };
  return html`<${Modal} title=${editing ? '编辑探针' : '添加探针'} onClose=${onClose}
    foot=${html`<button type="button" onClick=${onClose}>取消</button><button class="primary" type="submit" form="probe-form" disabled=${busy}>${editing ? '保存' : '添加并查看安装命令'}</button>`}>
    <${ErrorBox} error=${err} />
    <form id="probe-form" class="form" onSubmit=${submit}>
      <${Field} label="名称" error=${errors.name}>
        <input class=${errors.name ? 'invalid' : ''} value=${v.name} onInput=${set('name')} maxlength="64" placeholder="例如 家里电信、洛杉矶家宽" />
      <//>
      <${Field} label="角色" hint="本地：你自己的网络；落地：纯净家宽 IP 的机器；中转：买下或试用的中转机">
        <select value=${v.role} onChange=${set('role')}>${opts(ROLE_LONG)}</select>
      <//>
      <${Field} label="监听端口" error=${errors.listen_port} hint="UDP 回显和带宽测试用，TCP 和 UDP 都要放行">
        <input class=${errors.listen_port ? 'invalid' : ''} type="number" min="1" max="65535" value=${v.listen_port} onInput=${set('listen_port')} />
      <//>
      <${Field} label="公网地址" error=${errors.public_host} hint="别的探针访问它用的地址；留空则用它连接汇总端时的来源 IP">
        <input class=${errors.public_host ? 'invalid' : ''} value=${v.public_host} onInput=${set('public_host')} placeholder="可以留空" />
      <//>
      <${Field} label="公网端口" error=${errors.public_port} hint="NAT 机填映射后的外部端口；0 或留空表示和监听端口相同">
        <input class=${errors.public_port ? 'invalid' : ''} type="number" min="0" max="65535" value=${v.public_port} onInput=${set('public_port')} placeholder="同监听端口" />
      <//>
      <${Field} label="备注" full><textarea value=${v.note} onInput=${set('note')} maxlength="2000" style="font-family: inherit"></textarea><//>
    </form>
  <//>`;
}

const TABS = [
  ['unix', 'Linux / macOS'],
  ['windows', 'Windows'],
  ['manual', '手动安装'],
  ['termux', 'Android（Termux）'],
];

function InstallModal({ probe, hub, onClose }) {
  const info = useLoad(() => get(`/api/probes/${probe.id}/install${query({ hub })}`), [probe.id, hub]);
  // The origin probe usually runs on the computer showing this page.
  const [tab, setTab] = useState(probe.role === 'origin' && /Windows/.test(navigator.userAgent) ? 'windows' : 'unix');
  const d = info.data;
  return html`<${Modal} wide title=${'安装探针 · ' + probe.name} onClose=${onClose} foot=${html`<button type="button" class="primary" onClick=${onClose}>完成</button>`}>
    <${ErrorBox} error=${info.error} />
    ${!d && !info.error && html`<div class="empty">正在生成安装命令…</div>`}
    ${d && html`
      ${d.warnings.map((w) => html`<${Notice}>${w}<//>`)}
      <div class="tabs" role="tablist">
        ${TABS.map(([k, t]) => html`<button type="button" role="tab" aria-selected=${tab === k} class=${tab === k ? 'on' : ''} onClick=${() => setTab(k)}>${t}</button>`)}
      </div>
      ${tab === 'unix' && html`
        <p class="hint">在目标机器上用 root 或 sudo 执行。脚本会下载对应架构的探针，装成系统服务并开机自启。</p>
        <${Code} text=${d.unix} />
        ${d.pin && html`<p class="hint">命令里的 --pinnedpubkey 用来校验汇总端的自签名证书，防止中间人。</p>`}`}
      ${tab === 'windows' && html`
        <p class="hint">在<b>管理员</b> PowerShell 里执行，会安装成 Windows 服务。</p>
        <${Code} text=${d.windows} />`}
      ${tab === 'manual' && html`
        <p class="hint">机器上没有 curl，或者想自己下载时：从下面的列表下载对应平台的文件，改名为 nettest-probe，然后执行：</p>
        <${Code} text=${d.manual} />
        <p class="hint">也可以把下面的内容保存为配置文件，用 <span class="mono">nettest-probe run --config 文件路径</span> 启动：</p>
        <${Code} text=${d.config} />`}
      ${tab === 'termux' && html`
        <p class="hint">安卓手机上装 Termux，下载 android-arm64 文件后执行下面的命令。手机系统会限制后台运行，只适合临时测试；长期测量请用路由器或电脑。</p>
        <${Code} text=${d.termux} />`}
      <details style="margin-top: 12px">
        <summary>下载文件（${d.downloads.length - d.dist_missing} / ${d.downloads.length} 个可用）</summary>
        <div class="table-wrap"><table>
          <thead><tr><th>系统</th><th>架构</th><th>文件</th><th class="num">大小</th></tr></thead>
          <tbody>${d.downloads.map((f) => html`<tr>
            <td>${f.os}</td><td>${f.arch}</td>
            <td class="mono">${f.available ? html`<a href=${f.url} download>${f.file}</a>` : html`<span class="muted">${f.file}（缺失）</span>`}</td>
            <td class="num">${f.available ? bytes(f.size) : DASH}</td>
          </tr>`)}</tbody>
        </table></div>
        <p class="hint">下载链接用的是汇总端的自签名证书，浏览器可能会提示不安全，这是正常的。</p>
      </details>
      <p class="hint">令牌只用于这个探针。怀疑泄露时可以在探针列表里"重新生成令牌"，旧令牌立即失效。</p>`}
  <//>`;
}

// LineCard shows the commands that build the line (docs/07).
function LineCard({ hub }) {
  const info = useLoad(() => get(`/api/line${query({ hub })}`), [hub]);
  const d = info.data;
  return html`<details class="card">
    <summary><b>搭建线路</b> <span class="small">落地装 sing-box（REALITY + Hysteria2），中转做 TCP+UDP 转发，电脑用 Clash Verge Rev</span></summary>
    <${ErrorBox} error=${info.error} />
    ${d && html`
      ${d.warnings.map((w) => html`<${Notice}>${w}<//>`)}
      <h3 style="margin: 8px 0">1. 落地机</h3>
      <p class="hint">用 root 执行。会下载 sing-box 并校验 SHA-256：TCP 端口跑 VLESS + REALITY，同号的 UDP 端口跑 Hysteria2，开启 BBR，最后输出<b>线路码</b>。还可以加开老脚本里的协议（TUIC、Shadowsocks 2022、VMess-WS、VLESS-WS-TLS、Trojan、Socks5），每个一个端口。在终端里运行时会依次询问协议（一个列表里多选）、端口、密码和地址（IP 或域名）（直接回车用默认值，443 被占用时建议空闲端口）；也可以用参数：--port 端口、--proto reality 只开 TCP、--extra tuic,ss,trojan 其他协议（all 全部）、--password 密码、--sni 伪装的网站（默认 www.microsoft.com），加 -y 不询问。</p>
      <${Code} text=${d.landing} />
      ${d.release_landing && html`<p class="hint">或者直接从 GitHub 下载（<a href=${d.release} target="_blank" rel="noopener">${d.release.replace('https://', '')}</a>，汇总端关机也能用；国内机器连 GitHub 可能很慢）：</p>
        <${Code} text=${d.release_landing} />`}
      <h3 style="margin: 12px 0 8px">2. 中转机</h3>
      <p class="hint">把命令里的 ${'<线路码>'} 换成落地输出的线路码，用 root 执行。中转默认用自带的转发服务把 TCP 和 UDP 原样转给落地；也可以选 iptables 内核转发，或 GOST 式的 ws、wss、tls、quic 隧道（--mode）。最后输出 Clash Verge Rev 配置文件和分享链接。默认在 20000–50000 之间随机选端口（国内云服务器的 80/443 端口会检查备案），NAT 机加 --addr 外部地址 --public-port 外部端口。在终端里运行时也会询问转发方式、转发的协议、端口、地址（IP 或域名）和名称。</p>
      <${Code} text=${d.relay} />
      ${d.release_relay && html`<p class="hint">或者直接从 GitHub 下载：</p>
        <${Code} text=${d.release_relay} />`}
      <h3 style="margin: 12px 0 8px">3. 电脑</h3>
      <p class="hint">Windows 和 macOS 都用 Clash Verge Rev：「订阅」→「新建」→ 类型选 Local，选中转机生成的 clash-端口.yaml；再到「设置」里打开「虚拟网卡模式」。在「代理」页的「节点选择」里选线路和协议（每条线路的每个协议是一个节点），在首页选「规则」（绕过局域网和中国大陆）或「全局」（全部走代理）。</p>
      <p class="hint">以后在服务器上：nettest-probe line links 再看链接和配置，line status 看状态，line uninstall 卸载。</p>
      <h3 style="margin: 12px 0 8px">GOST 菜单（可选）</h3>
      <p class="hint">和 Multi-EasyGost 的 gost.sh 一样的菜单，用 GOST 程序做 tls/ws/wss 加密隧道和解密、ss/socks5/http 代理、多落地均衡负载、CDN 自选节点、证书和定时重启，配置和原脚本通用。用 root 在终端里执行，按编号选择（1 安装，7 新增配置）：</p>
      <${Code} text=${d.gost} />
      ${d.release_gost && html`<p class="hint">或者直接从 GitHub 下载：</p>
        <${Code} text=${d.release_gost} />`}`}
  <//>`;
}

function Deploy({ probes, hub, initial }) {
  const { values: v, set, setValues, errors, setErrors } = useForm({
    host: initial.host || '',
    port: '22',
    user: 'root',
    password: '',
    private_key: '',
    passphrase: '',
    probe_id: initial.probe || (probes[0] ? String(probes[0].id) : ''),
    host_key: '',
  });
  const [auth, setAuth] = useState('password');
  const [lines, setLines] = useState([]);
  const [result, setResult] = useState(null);
  const [running, setRunning] = useState(false);
  const [err, setErr] = useState(null);
  const logRef = useRef(null);
  const boxRef = useRef(null);
  useEffect(() => {
    if (initial.probe && boxRef.current) boxRef.current.scrollIntoView({ behavior: 'smooth', block: 'start' });
  }, []);
  useEffect(() => {
    if (logRef.current) logRef.current.scrollTop = logRef.current.scrollHeight;
  }, [lines]);
  useEffect(() => {
    if (!v.probe_id && probes[0]) setValues((s) => ({ ...s, probe_id: String(probes[0].id) }));
  }, [probes.length]);

  const submit = async (e) => {
    e.preventDefault();
    const errs = {};
    const port = Number(v.port);
    if (!v.host.trim()) errs.host = '请填写主机地址';
    if (!(Number.isInteger(port) && port >= 1 && port <= 65535)) errs.port = '应在 1–65535 之间';
    if (!v.user.trim()) errs.user = '请填写用户名';
    if (auth === 'password' && !v.password) errs.password = '请填写密码';
    if (auth === 'key' && !v.private_key.trim()) errs.private_key = '请粘贴私钥';
    if (!v.probe_id) errs.probe_id = '请选择探针';
    if (Object.keys(errs).length) {
      setErrors(errs);
      return;
    }
    const body = {
      host: v.host.trim(), port, user: v.user.trim(), probe_id: Number(v.probe_id), hub,
      host_key: v.host_key.trim(),
      password: auth === 'password' ? v.password : '',
      private_key: auth === 'key' ? v.private_key : '',
      passphrase: auth === 'key' ? v.passphrase : '',
    };
    setErr(null);
    setResult(null);
    setLines([]);
    setRunning(true);
    try {
      await stream('/api/deploy', body, (msg) => {
        if (msg.done) setResult(msg);
        else if (msg.log !== undefined) setLines((l) => [...l, msg.log]);
      });
    } catch (e2) { setErr(e2); }
    setRunning(false);
  };

  const p = probes.find((x) => String(x.id) === String(v.probe_id));
  return html`<section class="card" id="deploy" ref=${boxRef}>
    <div class="card-head"><h2>SSH 一键部署</h2><span class="muted small">汇总端通过 SSH 登录目标机器，上传探针并装成服务</span></div>
    ${probes.length === 0
      ? html`<div class="empty">先添加一个探针，再用它的令牌部署。</div>`
      : html`<form class="form" onSubmit=${submit}>
      <${Field} label="主机" error=${errors.host}><input class=${errors.host ? 'invalid' : ''} value=${v.host} onInput=${set('host')} placeholder="IP 或域名" /><//>
      <${Field} label="SSH 端口" error=${errors.port}><input class=${errors.port ? 'invalid' : ''} type="number" min="1" max="65535" value=${v.port} onInput=${set('port')} /><//>
      <${Field} label="用户名" error=${errors.user} hint="不是 root 时需要有 sudo 权限"><input class=${errors.user ? 'invalid' : ''} value=${v.user} onInput=${set('user')} autocomplete="off" /><//>
      <${Field} label="部署哪个探针" error=${errors.probe_id}>
        <select value=${v.probe_id} onChange=${set('probe_id')}>
          ${probes.map((x) => html`<option value=${x.id}>${x.name}（${label(ROLE, x.role)}）</option>`)}
        </select>
      <//>
      <div class="field full">
        <span>登录方式</span>
        <${Seg} label="登录方式" value=${auth} onChange=${setAuth} options=${[['password', '密码'], ['key', '私钥']]} />
      </div>
      ${auth === 'password' && html`<${Field} label="密码" error=${errors.password} hint="只用于这次部署，汇总端不保存">
        <input class=${errors.password ? 'invalid' : ''} type="password" value=${v.password} onInput=${set('password')} autocomplete="new-password" />
      <//>`}
      ${auth === 'key' && html`
        <${Field} label="私钥" error=${errors.private_key} full hint="OpenSSH 或 PEM 格式，只用于这次部署，汇总端不保存">
          <textarea class=${errors.private_key ? 'invalid' : ''} value=${v.private_key} onInput=${set('private_key')} placeholder="-----BEGIN OPENSSH PRIVATE KEY-----" spellcheck="false"></textarea>
        <//>
        <${Field} label="私钥密码"><input type="password" value=${v.passphrase} onInput=${set('passphrase')} autocomplete="new-password" placeholder="没有就留空" /><//>`}
      <${Field} label="主机指纹（可选）" full hint="填写后会核对 SSH 主机密钥，不一致就中止；格式 SHA256:…">
        <input value=${v.host_key} onInput=${set('host_key')} placeholder="SHA256:..." spellcheck="false" />
      <//>
      <div class="full row">
        <button type="submit" class="primary" disabled=${running}>${running ? '正在部署…' : '开始部署'}</button>
        ${p && !p.online && p.last_seen > 0 && html`<span class="hint">这个探针之前连接过；重新部署会覆盖旧的安装。</span>`}
      </div>
    </form>`}
    <${ErrorBox} error=${err} />
    ${(lines.length > 0 || running) && html`<pre class="code log" ref=${logRef} aria-live="polite">${lines.join('\n') || '连接中…'}</pre>`}
    ${result && (result.ok
      ? html`<${Notice} kind="ok">部署完成。探针一般在几秒内上线，可以在上面的列表里看到状态。<//>`
      : html`<${Notice} kind="error">部署失败：${result.error}<//>`)}
    ${result && result.host_key && html`<div class="small" style="margin-top: 8px">
      这台机器的 SSH 主机指纹：<span class="mono">${result.host_key}</span>
      ${!v.host_key && html` <button type="button" class="link" onClick=${() => setValues((s) => ({ ...s, host_key: result.host_key }))}>填入上面</button>`}
    </div>`}
  </section>`;
}

function skewText(p) {
  if (!p.last_seen) return DASH;
  const v = p.clock_skew_ms;
  const sign = v > 0 ? '+' : v < 0 ? '−' : '';
  const text = Math.abs(v) < 1000 ? `${sign}${Math.abs(v)} 毫秒` : `${sign}${(Math.abs(v) / 1000).toFixed(1)} 秒`;
  return Math.abs(p.clock_skew_ms) > 5000 ? html`<span style="color: var(--warn-text)">⚠ ${text}</span>` : text;
}

export function Probes({ ctx }) {
  const { overview, route } = ctx;
  const probes = overview.probes;
  const [hub, setHub] = useLocal('nettest.hub', location.origin);
  const [hubDraft, setHubDraft] = useState(hub);
  const [form, setForm] = useState(null);
  const [install, setInstall] = useState(null);
  const params = route.params;
  const deployInit = { probe: params.get('deploy') || '', host: params.get('host') || '' };

  const reload = () => ctx.reloadOverview();
  const remove = (p) => confirmDo(`删除探针 ${p.name}？它的测量数据会一起删除，用到它的方案需要重新选择探针。`, async () => {
    try {
      await del('/api/probes/' + p.id);
      toast('已删除');
      reload();
    } catch (e) { toast(e.message, 'error'); }
  });
  const resetToken = (p) => confirmDo(`重新生成 ${p.name} 的令牌？旧令牌立即失效，需要用新的安装命令重新安装（或修改探针配置文件里的 token）。`, async () => {
    try {
      await post(`/api/probes/${p.id}/token`);
      toast('已生成新令牌');
      setInstall(p);
    } catch (e) { toast(e.message, 'error'); }
  });
  const saveHub = () => {
    const s = hubDraft.trim().replace(/\/+$/, '');
    if (!/^https?:\/\/[^/\s]+$/.test(s)) {
      toast('地址格式应为 https://主机:端口', 'error');
      return;
    }
    setHub(s);
    setHubDraft(s);
    toast('已保存汇总端地址');
  };
  const now = overview.server_time;

  return html`<div>
    <div class="page-head">
      <h1>探针</h1>
      <button type="button" class="primary" onClick=${() => setForm({})}>添加探针</button>
    </div>
    <section class="card">
      <div class="card-head"><h2>汇总端地址</h2></div>
      <div class="row">
        <input value=${hubDraft} onInput=${(e) => setHubDraft(e.target.value)} style="flex: 1 1 280px; max-width: 420px" aria-label="汇总端地址" spellcheck="false" />
        <button type="button" onClick=${saveHub} disabled=${hubDraft === hub}>保存</button>
        ${hub !== location.origin && html`<button type="button" class="link" onClick=${() => { setHub(location.origin); setHubDraft(location.origin); }}>用当前地址</button>`}
      </div>
      <p class="hint">安装命令里探针连接汇总端用的地址，默认是浏览器当前访问的地址。如果你通过内网或 SSH 隧道打开界面，而探针要走公网，请改成公网地址。</p>
    </section>
    <section class="card">
      ${probes.length === 0
        ? html`<div class="empty">还没有探针。先在本地网络和落地机上各装一个。<br />
            <button type="button" class="primary" style="margin-top: 12px" onClick=${() => setForm({})}>添加第一个探针</button></div>`
        : html`<div class="table-wrap"><table>
        <thead><tr>
          <th>名称</th><th>角色</th><th>状态</th><th>版本</th><th>系统</th><th>公网地址</th>
          <th>ICMP</th><th class="num">时钟偏差</th><th>最后上报</th><th></th>
        </tr></thead>
        <tbody>${probes.map((p) => {
          const caps = p.caps || {};
          // Other probes reach landing and relay probes at this address; the
          // origin only connects out, so its source IP is just informative.
          const port = p.public_port || p.listen_port;
          const addr = p.public_host ? hostPort(p.public_host, port)
            : p.remote_ip ? (p.role === 'origin' ? p.remote_ip : hostPort(p.remote_ip, port)) : '';
          return html`<tr>
            <td class=${p.note ? 'wrap' : ''}><div class="cell-main">${p.name}</div>${p.note && html`<div class="cell-sub">${p.note}</div>`}${p.hostname && html`<div class="cell-sub">主机名 ${p.hostname}</div>`}</td>
            <td class="nowrap">${label(ROLE, p.role)}</td>
            <td class="nowrap">
              <${Status} kind=${p.online ? 'ok' : p.last_seen ? 'warn' : 'off'}>${p.online ? '在线' : p.last_seen ? '离线' : '未连接过'}<//>
              ${p.online && html`<div class="cell-sub">${p.tasks} 个测量任务</div>`}
              ${p.last_seen > 0 && caps.responder === false && html`<div class="cell-sub" style="color: var(--warn-text)">⚠ 回显服务没有启动</div>`}
            </td>
            <td class="small">${p.version || DASH}</td>
            <td class="small nowrap">${p.os ? `${p.os}/${p.arch}` : DASH}</td>
            <td class="small mono">${addr || DASH}${!p.public_host && p.remote_ip && html`<div class="cell-sub">${p.role === 'origin' ? '来源 IP' : '按来源 IP'}</div>`}</td>
            <td class="small">${caps.icmp ? html`<span style=${caps.icmp === 'none' ? 'color: var(--warn-text)' : ''}>${caps.icmp === 'none' ? '⚠ ' : ''}${label(ICMP_CAP, caps.icmp)}</span>` : DASH}</td>
            <td class="num small">${skewText(p)}</td>
            <td class="small nowrap">${ago(p.last_seen, now)}</td>
            <td class="nowrap">
              <button type="button" class="link" onClick=${() => setInstall(p)}>安装命令</button>
              <button type="button" class="link" onClick=${() => setForm(p)}>编辑</button>
              <button type="button" class="link" onClick=${() => resetToken(p)}>重新生成令牌</button>
              <button type="button" class="link danger" onClick=${() => remove(p)}>删除</button>
            </td>
          </tr>`;
        })}</tbody>
      </table></div>`}
    </section>
    ${probes.some((p) => p.caps && p.caps.icmp === 'none') && html`<${Notice}>有探针不能发 ICMP（通常是容器里没有 NET_RAW 权限，或 Linux 的 ping_group_range 不包含当前用户）。这些探针的 ICMP 测试点会失败，可以给测试点改用 TCP 方法。<//>`}
    <${Deploy} key=${deployInit.probe + '|' + deployInit.host} probes=${probes} hub=${hub} initial=${deployInit} />
    <${LineCard} hub=${hub} />
    ${form && html`<${ProbeForm} initial=${form.id ? form : null} onClose=${() => setForm(null)}
      onSaved=${(saved, isNew) => { setForm(null); reload(); if (isNew) setInstall(saved); }} />`}
    ${install && html`<${InstallModal} probe=${install} hub=${hub} onClose=${() => setInstall(null)} />`}
  </div>`;
}
