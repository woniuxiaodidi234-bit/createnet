// 设置 #/settings (docs/05 section 7). The whole settings document is
// edited locally and saved with one PUT after client-side validation.
import { html, useState, useEffect } from '../lib/preact.js';
import { get, put, post } from '../lib/api.js';
import { Notice, ErrorBox, Field, Seg, useLoad, toast } from '../lib/ui.js';
import { dateTime, DAYS, DASH } from '../lib/fmt.js';

const METRICS = [
  ['lat', '延迟中位数', '毫秒'],
  ['jit', '抖动', '毫秒'],
  ['loss', '丢包', '%'],
  ['spike', '尖刺（p95 − p50）', '毫秒'],
  ['degr', '高峰劣化', '%'],
];
const SCENES = [['game', '游戏'], ['stream', '直播']];

const PRESETS = {
  bark: {
    name: 'Bark',
    hint: '把 device_key 换成 Bark App 里显示的 Key。',
    webhook: {
      method: 'POST', url: 'https://api.day.app/push',
      headers: { 'Content-Type': 'application/json; charset=utf-8' },
      body: '{"device_key":"填你的 Bark Key","title":"{{title}}","body":"{{message}}","group":"nettest"}',
    },
  },
  serverchan: {
    name: 'Server 酱',
    hint: '把地址里的 SendKey 换成 Server 酱后台的 SendKey，消息会推到微信。',
    webhook: {
      method: 'POST', url: 'https://sctapi.ftqq.com/填你的SendKey.send',
      headers: { 'Content-Type': 'application/json; charset=utf-8' },
      body: '{"title":"{{title}}","desp":"{{message}}"}',
    },
  },
  telegram: {
    name: 'Telegram',
    hint: '把地址里的 TOKEN 换成机器人令牌，chat_id 换成你的会话 ID。汇总端需要能访问 api.telegram.org。',
    webhook: {
      method: 'POST', url: 'https://api.telegram.org/bot填你的TOKEN/sendMessage',
      headers: { 'Content-Type': 'application/json' },
      body: '{"chat_id":"填你的 chat_id","text":"{{title}}\\n{{message}}"}',
    },
  },
  generic: {
    name: '通用 JSON',
    hint: '发送一个 JSON 对象，适合自己写的接收程序。',
    webhook: {
      method: 'POST', url: '',
      headers: { 'Content-Type': 'application/json' },
      body: '{"title":"{{title}}","message":"{{message}}","kind":"{{kind}}","time":"{{time}}"}',
    },
  },
};

const KIND = { alert: '异常', recovery: '恢复', test: '测试' };

// rulesText turns route_rules + asn_labels into one rule per line.
function rulesText(s) {
  const lines = (s.route_rules || []).map((r) => `${r.prefix} ${r.label}`);
  const asns = Object.keys(s.asn_labels || {}).sort((a, b) => Number(a) - Number(b));
  asns.forEach((a) => lines.push(`AS${a} ${s.asn_labels[a]}`));
  return lines.join('\n');
}

const CIDR = /^([0-9.]+|[0-9a-fA-F:.]+)\/\d{1,3}$/;

function parseRules(text) {
  const rules = [];
  const asn = {};
  const errs = [];
  text.split('\n').forEach((raw, i) => {
    const line = raw.trim();
    if (!line || line.startsWith('#')) return;
    const m = line.match(/^(\S+)\s+(.+)$/);
    if (!m) {
      errs.push(`第 ${i + 1} 行缺少标签`);
      return;
    }
    const [, key, lbl] = m;
    const a = key.match(/^AS(\d+)$/i);
    if (a) asn[String(Number(a[1]))] = lbl.trim();
    else if (CIDR.test(key)) rules.push({ prefix: key, label: lbl.trim() });
    else errs.push(`第 ${i + 1} 行：${key} 既不是网段也不是 AS 号`);
  });
  return { rules, asn, errs };
}

// toDraft keeps numbers as strings so that inputs can be half-typed.
function toDraft(s) {
  const str = (v) => String(v);
  const scene = (sc) => {
    const o = { weights: {} };
    METRICS.forEach(([k]) => {
      o[k] = [str(sc[k][0]), str(sc[k][1])];
      o.weights[k] = str(sc.weights[k] || 0);
    });
    return o;
  };
  return {
    default_days: s.default_days,
    ipinfo_enabled: s.ipinfo_enabled,
    retention_days: str(s.retention_days),
    trace_retention_days: str(s.trace_retention_days),
    score: { game: scene(s.score.game), stream: scene(s.score.stream) },
    acceptance: {
      udp_loss_pct: str(s.acceptance.udp_loss_pct),
      udp_max_burst: str(s.acceptance.udp_max_burst),
      udp_spike_ms: str(s.acceptance.udp_spike_ms),
    },
    rules: rulesText(s),
    alert: {
      enabled: s.alert.enabled,
      loss_pct: str(s.alert.loss_pct),
      rtt_increase_pct: str(s.alert.rtt_increase_pct),
      window_min: str(s.alert.window_min),
      cooldown_min: str(s.alert.cooldown_min),
      method: s.alert.webhook.method || 'POST',
      url: s.alert.webhook.url || '',
      headers: JSON.stringify(s.alert.webhook.headers || {}, null, 2),
      body: s.alert.webhook.body || '',
    },
  };
}

// build validates the draft; it returns [settings, errors].
function build(base, d) {
  const e = {};
  const num = (path, v, { min = -Infinity, max = Infinity, int = false, gt } = {}) => {
    const n = Number(v);
    if (v === '' || !Number.isFinite(n) || (int && !Number.isInteger(n)) || n < min || n > max || (gt !== undefined && n <= gt)) {
      e[path] = true;
      return 0;
    }
    return n;
  };
  const out = { ...base };
  out.default_days = d.default_days;
  out.ipinfo_enabled = d.ipinfo_enabled;
  out.retention_days = num('retention_days', d.retention_days, { min: 1, max: 3650, int: true });
  out.trace_retention_days = num('trace_retention_days', d.trace_retention_days, { min: 1, max: 3650, int: true });
  out.score = {};
  SCENES.forEach(([sk]) => {
    const sc = d.score[sk];
    const o = { weights: {} };
    let total = 0;
    METRICS.forEach(([k]) => {
      const good = num(`score.${sk}.${k}.0`, sc[k][0], { min: 0 });
      const bad = num(`score.${sk}.${k}.1`, sc[k][1], { min: 0 });
      if (!e[`score.${sk}.${k}.0`] && !e[`score.${sk}.${k}.1`] && !(good < bad)) e[`score.${sk}.${k}.1`] = 'bad 要大于 good';
      if (k === 'loss' && good <= 0) e[`score.${sk}.${k}.0`] = '丢包的 good 要大于 0';
      o[k] = [good, bad];
      const w = num(`score.${sk}.weights.${k}`, sc.weights[k], { min: 0 });
      o.weights[k] = w;
      total += w;
    });
    if (total <= 0) e[`score.${sk}.total`] = '权重之和要大于 0';
    out.score[sk] = o;
  });
  out.acceptance = {
    udp_loss_pct: num('acceptance.udp_loss_pct', d.acceptance.udp_loss_pct, { min: 0, max: 100 }),
    udp_max_burst: num('acceptance.udp_max_burst', d.acceptance.udp_max_burst, { min: 1, int: true }),
    udp_spike_ms: num('acceptance.udp_spike_ms', d.acceptance.udp_spike_ms, { min: 0 }),
  };
  const pr = parseRules(d.rules);
  if (pr.errs.length) e.rules = pr.errs.join('；');
  out.route_rules = pr.rules;
  out.asn_labels = pr.asn;
  const a = d.alert;
  let headers = {};
  try {
    headers = JSON.parse(a.headers || '{}');
    if (!headers || typeof headers !== 'object' || Array.isArray(headers) || Object.values(headers).some((v) => typeof v !== 'string')) throw new Error();
  } catch {
    e['alert.headers'] = '请求头要写成 JSON 对象，值都是字符串，例如 {"Content-Type": "application/json"}';
  }
  const url = a.url.trim();
  if (url && !/^https?:\/\//.test(url)) e['alert.url'] = '地址要以 http:// 或 https:// 开头';
  if (a.enabled && !url) e['alert.url'] = '启用告警需要填写 Webhook 地址';
  out.alert = {
    enabled: a.enabled,
    loss_pct: num('alert.loss_pct', a.loss_pct, { gt: 0, max: 100 }),
    rtt_increase_pct: num('alert.rtt_increase_pct', a.rtt_increase_pct, { gt: 0 }),
    window_min: num('alert.window_min', a.window_min, { min: 1, max: 60, int: true }),
    cooldown_min: num('alert.cooldown_min', a.cooldown_min, { min: 1, int: true }),
    webhook: { method: a.method, url, headers, body: a.body },
  };
  return [out, e];
}

function NumInput({ d, path, err, set, step = 'any', ...rest }) {
  const v = path.split('.').reduce((o, k) => o[k], d);
  const bad = err[path];
  return html`<input type="number" step=${step} class=${bad ? 'invalid' : ''} value=${v}
    onInput=${(ev) => set(path, ev.target.value)} aria-invalid=${bad ? 'true' : undefined} ...${rest} />`;
}

function ScoreTable({ d, sk, err, set }) {
  const sc = d.score[sk];
  const total = METRICS.reduce((t, [k]) => t + (Number(sc.weights[k]) || 0), 0);
  const msgs = METRICS.flatMap(([k, name]) => [err[`score.${sk}.${k}.0`], err[`score.${sk}.${k}.1`]]
    .filter((m) => typeof m === 'string').map((m) => `${name}：${m}`));
  if (err[`score.${sk}.total`]) msgs.push(err[`score.${sk}.total`]);
  return html`<div>
    <div class="table-wrap"><table class="score-table">
      <thead><tr><th>指标</th><th class="num">good（100 分）</th><th class="num">bad（0 分）</th><th class="num">权重</th><th class="num">占比</th></tr></thead>
      <tbody>${METRICS.map(([k, name, unit]) => {
        const w = Number(sc.weights[k]) || 0;
        return html`<tr>
          <td>${name}<span class="muted small">（${unit}）</span></td>
          <td class="num"><${NumInput} d=${d} path=${`score.${sk}.${k}.0`} err=${err} set=${set} min="0" aria-label=${name + ' good'} /></td>
          <td class="num"><${NumInput} d=${d} path=${`score.${sk}.${k}.1`} err=${err} set=${set} min="0" aria-label=${name + ' bad'} /></td>
          <td class="num"><${NumInput} d=${d} path=${`score.${sk}.weights.${k}`} err=${err} set=${set} min="0" step="0.05" aria-label=${name + ' 权重'} /></td>
          <td class="num muted">${total > 0 ? Math.round((100 * w) / total) + '%' : DASH}</td>
        </tr>`;
      })}</tbody>
    </table></div>
    ${msgs.length > 0 && html`<div class="field-error">${msgs.join('；')}</div>`}
  </div>`;
}

function Alerts({ plans }) {
  const list = useLoad(() => get('/api/alerts?limit=30'), [], { interval: 60000 });
  // Show each alert in its plan's time zone (docs/05 section 1).
  const tz = (a) => {
    const p = plans.find((x) => x.id === a.plan_id) || plans[0];
    return p ? p.tz : undefined;
  };
  return html`<div>
    <h3 style="margin: 16px 0 8px">最近的告警</h3>
    <${ErrorBox} error=${list.error} />
    ${list.data && list.data.abnormal > 0 && html`<${Notice}>当前有 ${list.data.abnormal} 个候选处于异常状态。<//>`}
    ${list.data && list.data.alerts.length === 0 && html`<div class="empty">还没有告警记录。</div>`}
    ${list.data && list.data.alerts.length > 0 && html`<div class="table-wrap" style="max-height: 360px; overflow-y: auto"><table>
      <thead><tr><th>时间</th><th>类型</th><th>内容</th><th>发送</th></tr></thead>
      <tbody>${list.data.alerts.map((a) => html`<tr>
        <td class="small nowrap">${dateTime(a.ts, tz(a))}</td>
        <td class="nowrap">${KIND[a.kind] || a.kind}</td>
        <td class="small wrap"><b>${a.title}</b><div style="white-space: pre-wrap">${a.message}</div></td>
        <td class="small wrap">${a.sent ? '已发送' : html`<span style="color: var(--crit-text)">失败${a.error ? '：' + a.error : ''}</span>`}</td>
      </tr>`)}</tbody>
    </table></div>`}
  </div>`;
}

export function SettingsPage({ ctx }) {
  const loaded = useLoad(() => get('/api/settings'), []);
  const [d, setD] = useState(null);
  const [err, setErr] = useState({});
  const [saveErr, setSaveErr] = useState(null);
  const [busy, setBusy] = useState(false);
  const [dirty, setDirty] = useState(false);
  const [preset, setPreset] = useState('');
  const [testing, setTesting] = useState(false);

  useEffect(() => {
    if (loaded.data && !dirty) setD(toDraft(loaded.data));
  }, [loaded.data]);
  useEffect(() => {
    if (!dirty) return undefined;
    const warn = (e) => { e.preventDefault(); e.returnValue = ''; };
    window.addEventListener('beforeunload', warn);
    return () => window.removeEventListener('beforeunload', warn);
  }, [dirty]);

  if (!d) return loaded.error ? html`<${ErrorBox} error=${loaded.error} />` : html`<div class="empty">正在加载…</div>`;

  const set = (path, value) => {
    setD((old) => {
      const nd = structuredClone(old);
      const keys = path.split('.');
      let o = nd;
      keys.slice(0, -1).forEach((k) => { o = o[k]; });
      o[keys[keys.length - 1]] = value;
      return nd;
    });
    setErr((e) => {
      const ne = { ...e };
      delete ne[path];
      return ne;
    });
    setDirty(true);
  };
  const on = (path) => (ev) => set(path, ev.target.type === 'checkbox' ? ev.target.checked : ev.target.value);
  const bad = (path) => (err[path] ? 'invalid' : '');
  const msg = (path, text) => (err[path] ? (typeof err[path] === 'string' ? err[path] : text) : undefined);

  const save = async () => {
    setSaveErr(null);
    const [doc, e] = build(loaded.data, d);
    setErr(e);
    if (Object.keys(e).length) {
      toast('有填写错误，请检查标红的项目', 'error');
      setTimeout(() => {
        const el = document.querySelector('.invalid, .field-error');
        if (el) el.scrollIntoView({ behavior: 'smooth', block: 'center' });
      }, 0);
      return;
    }
    setBusy(true);
    try {
      const saved = await put('/api/settings', doc);
      setDirty(false);
      setD(toDraft(saved));
      loaded.reload();
      ctx.setDefaultDays(saved.default_days);
      toast('设置已保存');
    } catch (e2) { setSaveErr(e2); }
    setBusy(false);
  };
  const reset = () => {
    setD(toDraft(loaded.data));
    setErr({});
    setDirty(false);
  };
  const applyPreset = (k) => {
    setPreset(k);
    const p = PRESETS[k];
    if (!p) return;
    setD((old) => ({ ...old, alert: { ...old.alert, method: p.webhook.method, url: p.webhook.url, headers: JSON.stringify(p.webhook.headers, null, 2), body: p.webhook.body } }));
    setDirty(true);
  };
  const test = async () => {
    const [doc, e] = build(loaded.data, { ...d, alert: { ...d.alert, enabled: true } });
    const keys = ['alert.url', 'alert.headers'];
    const bads = keys.filter((k) => e[k]);
    if (bads.length) {
      setErr((old) => ({ ...old, ...Object.fromEntries(bads.map((k) => [k, e[k]])) }));
      return;
    }
    setTesting(true);
    try {
      const r = await post('/api/alerts/test', { webhook: doc.alert.webhook });
      if (r.ok) toast('测试告警已发送，请查看是否收到');
      else toast('发送失败：' + r.error, 'error');
    } catch (e2) { toast(e2.message, 'error'); }
    setTesting(false);
  };

  return html`<div>
    <div class="page-head"><h1>设置</h1>${dirty && html`<span class="muted small">有未保存的修改</span>`}</div>
    <${ErrorBox} error=${saveErr} />

    <section class="card">
      <div class="card-head"><h2>通用</h2></div>
      <div class="form">
        <div class="field">
          <span>默认时间窗口</span>
          <${Seg} label="默认时间窗口" value=${d.default_days} onChange=${(v) => set('default_days', v)} options=${DAYS.map((x) => [x, x + ' 天'])} />
        </div>
        <${Field} label="测量数据保存天数" error=${msg('retention_days', '1–3650 的整数')} hint="每分钟统计的保存时间，过期自动清理">
          <input type="number" min="1" max="3650" class=${bad('retention_days')} value=${d.retention_days} onInput=${on('retention_days')} />
        <//>
        <${Field} label="路由追踪保存天数" error=${msg('trace_retention_days', '1–3650 的整数')}>
          <input type="number" min="1" max="3650" class=${bad('trace_retention_days')} value=${d.trace_retention_days} onInput=${on('trace_retention_days')} />
        <//>
        <label class="check full"><input type="checkbox" checked=${d.ipinfo_enabled} onChange=${on('ipinfo_enabled')} />
          查询路由节点的 ASN（通过 Team Cymru 的 DNS 服务，用来识别 CN2、9929 等线路；这是本工具唯一的外部查询）</label>
      </div>
    </section>

    <section class="card">
      <div class="card-head"><h2>评分</h2></div>
      <p class="hint">每个指标达到 good 得 100 分，差到 bad 得 0 分，中间按线性计算（丢包按对数）。总分是各项按权重的加权平均：85 分以上为优，70 以上为良，55 以上为中，其余为差。</p>
      <div class="grid grid-2">
        ${SCENES.map(([sk, name]) => html`<div><h3 style="margin: 4px 0 8px">${name}</h3><${ScoreTable} d=${d} sk=${sk} err=${err} set=${set} /></div>`)}
      </div>
    </section>

    <section class="card">
      <div class="card-head"><h2>验收标准</h2><span class="muted small">买后验收的 UDP 突发测试，超过任一上限判为不合格</span></div>
      <div class="form">
        <${Field} label="UDP 丢包上限（%）" error=${msg('acceptance.udp_loss_pct', '0–100')}>
          <${NumInput} d=${d} path="acceptance.udp_loss_pct" err=${err} set=${set} min="0" max="100" />
        <//>
        <${Field} label="最长连续丢包上限（个）" error=${msg('acceptance.udp_max_burst', '至少为 1 的整数')}>
          <${NumInput} d=${d} path="acceptance.udp_max_burst" err=${err} set=${set} min="1" step="1" />
        <//>
        <${Field} label="延迟尖刺上限（毫秒）" error=${msg('acceptance.udp_spike_ms', '不能为负')} hint="p95 减 p50">
          <${NumInput} d=${d} path="acceptance.udp_spike_ms" err=${err} set=${set} min="0" />
        <//>
      </div>
    </section>

    <section class="card">
      <div class="card-head"><h2>告警</h2><span class="muted small">每分钟检查使用中的线路，异常时推送</span></div>
      <div class="form">
        <label class="check full"><input type="checkbox" checked=${d.alert.enabled} onChange=${on('alert.enabled')} />启用告警（只检查状态为"使用中"的候选）</label>
        <${Field} label="丢包阈值（%）" error=${msg('alert.loss_pct', '要大于 0')} hint="检测窗口内全程丢包超过它就告警">
          <${NumInput} d=${d} path="alert.loss_pct" err=${err} set=${set} min="0" />
        <//>
        <${Field} label="延迟上涨阈值（%）" error=${msg('alert.rtt_increase_pct', '要大于 0')} hint="相比之前 24 小时的中位数上涨多少">
          <${NumInput} d=${d} path="alert.rtt_increase_pct" err=${err} set=${set} min="0" />
        <//>
        <${Field} label="检测窗口（分钟）" error=${msg('alert.window_min', '1–60 的整数')}>
          <${NumInput} d=${d} path="alert.window_min" err=${err} set=${set} min="1" max="60" step="1" />
        <//>
        <${Field} label="冷却时间（分钟）" error=${msg('alert.cooldown_min', '至少为 1 的整数')} hint="同一条线路两次告警的最小间隔">
          <${NumInput} d=${d} path="alert.cooldown_min" err=${err} set=${set} min="1" step="1" />
        <//>
      </div>
      <h3 style="margin: 16px 0 8px">Webhook</h3>
      <div class="row" style="margin-bottom: 8px">
        <span class="small muted">预设：</span>
        ${Object.entries(PRESETS).map(([k, p]) => html`<button type="button" class=${'small' + (preset === k ? ' primary' : '')} onClick=${() => applyPreset(k)}>${p.name}</button>`)}
      </div>
      ${preset && PRESETS[preset] && html`<${Notice} kind="info">${PRESETS[preset].hint}<//>`}
      <div class="form">
        <${Field} label="方法">
          <select value=${d.alert.method} onChange=${on('alert.method')}>${['POST', 'GET', 'PUT'].map((m) => html`<option value=${m}>${m}</option>`)}</select>
        <//>
        <${Field} label="地址" error=${msg('alert.url', '')}>
          <input class=${bad('alert.url')} value=${d.alert.url} onInput=${on('alert.url')} placeholder="https://..." spellcheck="false" />
        <//>
        <${Field} label="请求头（JSON）" full error=${msg('alert.headers', '')}>
          <textarea class=${bad('alert.headers')} value=${d.alert.headers} onInput=${on('alert.headers')} spellcheck="false" rows="3"></textarea>
        <//>
        ${d.alert.method !== 'GET' && html`<${Field} label="请求体模板" full hint="可用的占位符：{{title}} 标题、{{message}} 内容、{{kind}} 类型、{{time}} 时间（方案时区）。请求体里的值会按 JSON 字符串转义，地址里的值会按 URL 转义。">
          <textarea value=${d.alert.body} onInput=${on('alert.body')} spellcheck="false" rows="4"></textarea>
        <//>`}
      </div>
      <div class="row" style="margin-top: 12px">
        <button type="button" onClick=${test} disabled=${testing}>${testing ? '正在发送…' : '发送测试告警'}</button>
        <span class="hint">用当前填写的内容发送，不需要先保存</span>
      </div>
      <${Alerts} plans=${ctx.plans} />
    </section>

    <section class="card">
      <div class="card-head"><h2>线路识别规则</h2><span class="muted small">路由追踪里给节点打标签，例如 CN2、9929</span></div>
      <${Field} label="每行一条：网段或 AS 号，空格，标签" full error=${msg('rules', '')} hint="例如 59.43.0.0/16 CN2 或 AS4809 CN2。网段规则优先于 AS 号规则；以 # 开头的行会被忽略。">
        <textarea class=${bad('rules')} value=${d.rules} onInput=${on('rules')} spellcheck="false" rows="10"></textarea>
      <//>
    </section>

    <div class="sticky-foot">
      <button type="button" onClick=${reset} disabled=${!dirty || busy}>放弃修改</button>
      <button type="button" class="primary" onClick=${save} disabled=${busy}>${busy ? '正在保存…' : '保存设置'}</button>
    </div>
  </div>`;
}
