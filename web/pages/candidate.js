// 候选详情 #/candidate/{id} (docs/05 section 3).
import { html, useState, useEffect, useMemo } from '../lib/preact.js';
import { get, post, put, del, query } from '../lib/api.js';
import { Level, Score, Status, Notice, ErrorBox, Field, useLoad, toast, confirmDo } from '../lib/ui.js';
import {
  ms, pct, perHour, minutes, mbps, ago, dateTime, shortTime, label, hostPort, DASH,
  ROLE, TYPE, STATUS, SIDE, METHOD, LEVEL_TEXT, MODE, JOB_STATUS,
} from '../lib/fmt.js';
import { TimeChart, HourBars, ChartCard, Legend, SeriesTable } from '../lib/chart.js';
import { CandidateForm, TargetForm } from './forms.js';

const LEG_NAME = { 0: '全程（转发端口）', 1: '第一段', 2: '第二段' };

function Head({ c, est, onStatus, onEdit, onDelete }) {
  const sub = [c.provider_name, label(TYPE, c.type), c.location, c.route_type].filter(Boolean).join(' · ');
  return html`<section class="detail-head" style="margin-bottom: 16px">
    <div class="title">
      <div class="small"><a href="#/">总览</a> / <a href="#/candidates">候选中转</a></div>
      <h1>${c.name}${est && html`<${Level} level=${est.level} />`}</h1>
      <div class="muted">${sub || DASH}</div>
      <div class="row" style="margin-top: 8px">
        <label class="row small">状态
          <select value=${c.status} onChange=${(e) => onStatus(e.target.value)} aria-label="状态">
            ${Object.entries(STATUS).map(([v, t]) => html`<option value=${v}>${t}</option>`)}
          </select>
        </label>
        <button type="button" class="small" onClick=${onEdit}>编辑</button>
        <button type="button" class="small danger" onClick=${onDelete}>删除</button>
      </div>
    </div>
    ${est && html`<div class="scores">
      <div class="score-tile"><div class="label">游戏评分</div><div class="value">${est.score_game === null ? DASH : Math.round(est.score_game)}${est.grade_game && html`<span class=${'badge grade grade-' + est.grade_game}>${est.grade_game}</span>`}</div></div>
      <div class="score-tile"><div class="label">直播评分</div><div class="value">${est.score_stream === null ? DASH : Math.round(est.score_stream)}${est.grade_stream && html`<span class=${'badge grade grade-' + est.grade_stream}>${est.grade_stream}</span>`}</div></div>
    </div>`}
  </section>`;
}

function EstimateTable({ est, days }) {
  const rows = [
    ['延迟中位数（p50）', (s) => ms(s.rtt_p50)],
    ['延迟 p95', (s) => ms(s.rtt_p95)],
    ['丢包', (s) => pct(s.loss_pct)],
    ['抖动', (s) => ms(s.jitter)],
    ['尖刺（p95 − p50）', (s) => ms(s.spike)],
    ['卡顿（连续丢包）', (s) => perHour(s.burst_per_hour)],
    ['数据量', (s) => minutes(s.minutes)],
  ];
  // Borrowed (D) numbers are medians of other candidates; their data
  // amount says nothing about this one.
  if (est.mode === 'peers') rows.pop();
  return html`<section class="card">
    <div class="card-head"><h2>预估值</h2><span class="muted small">本地 → 中转 → 落地 全程</span></div>
    <div class="grid grid-2">
      <div class="table-wrap"><table>
        <thead><tr><th></th><th class="num">全部</th><th class="num">高峰</th><th class="num">闲时</th></tr></thead>
        <tbody>${rows.map(([name, f]) => html`<tr><td>${name}</td><td class="num">${f(est.all)}</td><td class="num">${f(est.peak)}</td><td class="num">${f(est.offpeak)}</td></tr>`)}</tbody>
      </table></div>
      <dl class="kv">
        <dt>可信度</dt><dd><${Level} level=${est.level} /> ${LEVEL_TEXT[est.level] || DASH}</dd>
        <dt>数据来源</dt><dd>${label(MODE, est.mode)}${est.mode === 'peers' && `（${est.peers} 个同类候选的中位数）`}</dd>
        <dt>高峰劣化</dt><dd>${est.degr_pct === null || est.degr_pct === undefined ? DASH : '+' + est.degr_pct.toFixed(1) + '%（高峰比闲时慢多少）'}</dd>
        <dt>数据充分性</dt><dd>${est.sufficiency || DASH}${est.sufficiency && est.sufficiency !== '充分' && html`<span class="muted small">（建议至少测 3 天，并覆盖晚高峰${days === 1 ? '；1 天窗口只适合看最近的变化' : ''}）</span>`}</dd>
        <dt>评分依据</dt><dd>${!est.has_estimate ? DASH : est.mode === 'peers' ? '同类候选评分的中位数' : est.scored_on === 'peak' ? '高峰时段的数据' : '全部数据（高峰数据不足 30 分钟）'}</dd>
        <dt>时间窗口</dt><dd>最近 ${days} 天${est.has_estimate && est.mode !== 'peers' && est.days < days ? `，其中 ${est.days} 天有数据` : ''}</dd>
      </dl>
    </div>
  </section>`;
}

function Sources({ est, legs, probes }) {
  const pname = (id) => {
    const p = probes.find((x) => x.id === id);
    return p ? `${p.name}（${label(ROLE, p.role)}）` : '探针 #' + id;
  };
  if (!est.sources || !est.sources.length) return null;
  return html`<section class="card">
    <div class="card-head"><h2>分段数据</h2><span class="muted small">每一段用的是哪条测量数据</span></div>
    <div class="table-wrap"><table>
      <thead><tr><th>段</th><th>测量</th><th>等级</th><th class="num">分钟数</th><th class="num">高峰延迟</th><th class="num">高峰丢包</th><th class="num">高峰抖动</th></tr></thead>
      <tbody>${est.sources.map((s) => {
        const lg = legs.find((l) => l.leg === s.leg);
        const target = s.host ? hostPort(s.host, s.port) : s.leg === 1 ? '中转探针' : '落地探针';
        return html`<tr>
          <td class="nowrap">${LEG_NAME[s.leg] || DASH}</td>
          <td>${pname(s.probe_id)} → ${target} <span class="tag">${label(METHOD, s.method)}</span></td>
          <td><${Level} level=${s.level} /></td>
          <td class="num">${s.minutes}</td>
          <td class="num">${lg ? ms(lg.peak.rtt_p50) : DASH}</td>
          <td class="num">${lg ? pct(lg.peak.loss_pct) : DASH}</td>
          <td class="num">${lg ? ms(lg.peak.jitter) : DASH}</td>
        </tr>`;
      })}</tbody>
    </table></div>
  </section>`;
}

function Charts({ det, plan }) {
  const s = det.series;
  const tz = plan.tz;
  const peak = useMemo(() => ({ start: plan.peak_start, end: plan.peak_end }), [plan.peak_start, plan.peak_end]);
  const has = (arr) => arr && arr.some((v) => v !== null);
  const lat = useMemo(() => {
    const out = [{ label: '全程', values: s.rtt, color: '--s1' }];
    if (has(s.leg1_rtt)) out.push({ label: '第一段', values: s.leg1_rtt, color: '--s2' });
    if (has(s.leg2_rtt)) out.push({ label: '第二段', values: s.leg2_rtt, color: '--s3' });
    return out;
  }, [s]);
  const loss = useMemo(() => [{ label: '全程丢包', values: s.loss_pct, color: '--s1' }], [s]);
  const jit = useMemo(() => [{ label: '全程抖动', values: s.jitter, color: '--s1' }], [s]);
  const stepText = s.step >= 3600 ? `每 ${s.step / 3600} 小时一个点` : `每 ${s.step / 60} 分钟一个点`;
  const sync = 'cand-' + det.candidate.id;
  const lossFmt = (v) => pct(v);
  return html`
    <${ChartCard} title="延迟" sub=${`毫秒 · ${stepText} · 拖动可放大，双击还原`}
      legend=${html`<${Legend} items=${lat} peak />`}
      table=${() => html`<${SeriesTable} ts=${s.ts} tz=${tz} cols=${lat.map((x) => ({ label: x.label + '（ms）', values: x.values, fmt: ms }))} />`}>
      <${TimeChart} ts=${s.ts} step=${s.step} series=${lat} fmt=${ms} tz=${tz} peak=${peak} syncKey=${sync} height=${240} />
    <//>
    <div class="grid grid-2">
      <${ChartCard} title="丢包" sub="全程，%" legend=${html`<${Legend} items=${[]} peak />`}
        table=${() => html`<${SeriesTable} ts=${s.ts} tz=${tz} cols=${[{ label: '丢包', values: s.loss_pct, fmt: lossFmt }]} />`}>
        <${TimeChart} ts=${s.ts} step=${s.step} series=${loss} fmt=${lossFmt} tz=${tz} peak=${peak} syncKey=${sync} height=${160} area yZero />
      <//>
      <${ChartCard} title="抖动" sub="全程，毫秒" legend=${html`<${Legend} items=${[]} peak />`}
        table=${() => html`<${SeriesTable} ts=${s.ts} tz=${tz} cols=${[{ label: '抖动（ms）', values: s.jitter, fmt: ms }]} />`}>
        <${TimeChart} ts=${s.ts} step=${s.step} series=${jit} fmt=${ms} tz=${tz} peak=${peak} syncKey=${sync} height=${160} yZero />
      <//>
    </div>
    <${ChartCard} title="24 小时分布" sub=${`全程，按 ${tz} 的整点统计`} legend=${html`<${Legend} items=${[]} peak />`}
      table=${() => html`<div class="table-wrap"><table>
        <thead><tr><th class="num">时段</th><th class="num">延迟中位数</th><th class="num">丢包</th><th class="num">抖动</th><th class="num">数据量</th></tr></thead>
        <tbody>${det.hourly.map((h) => html`<tr><td class="num">${h.hour}:00${h.peak ? '（高峰）' : ''}</td><td class="num">${ms(h.rtt_p50)}</td><td class="num">${pct(h.loss_pct)}</td><td class="num">${ms(h.jitter)}</td><td class="num">${h.minutes ? h.minutes + ' 分钟' : DASH}</td></tr>`)}</tbody>
      </table></div>`}>
      <div class="grid grid-2">
        <div><h3 class="small muted" style="font-weight: 500">延迟中位数（ms）</h3><${HourBars} hours=${det.hourly} metric="rtt_p50" fmt=${ms} label="延迟中位数" /></div>
        <div><h3 class="small muted" style="font-weight: 500">丢包（%）</h3><${HourBars} hours=${det.hourly} metric="loss_pct" fmt=${lossFmt} label="丢包" /></div>
      </div>
    <//>`;
}

function lastText(last) {
  if (!last) return html`<span class="muted">还没有数据</span>`;
  if (last.recv === 0) return html`<${Status} kind="bad" title=${last.err}>无响应${last.err ? '：' + last.err : ''}<//>`;
  const loss = last.sent ? (100 * (last.sent - last.recv)) / last.sent : null;
  return html`<span class="num">${ms(last.p50)} · 丢包 ${pct(loss)}</span> <span class="muted small">${ago(last.ts)}</span>`;
}

function Targets({ c, statuses, onChange }) {
  const [form, setForm] = useState(null);
  const toggle = async (t) => {
    try {
      await put('/api/targets/' + t.id, { enabled: !t.enabled });
      onChange();
    } catch (e) { toast(e.message, 'error'); }
  };
  const remove = (t) => confirmDo(`删除测试点 ${t.host}？它的历史数据会保留到过期。`, async () => {
    try {
      await del('/api/targets/' + t.id);
      toast('已删除');
      onChange();
    } catch (e) { toast(e.message, 'error'); }
  });
  const targets = c.targets || [];
  return html`<section class="card">
    <div class="card-head">
      <h2>测试点</h2>
      <span class="muted small">${targets.length} / 16</span>
      <button type="button" class="small primary" disabled=${targets.length >= 16} onClick=${() => setForm({})}>添加测试点</button>
    </div>
    ${targets.length === 0 && html`<div class="empty">还没有测试点。添加服务商公布的测试 IP，本地和落地探针就会开始测它。</div>`}
    ${targets.length > 0 && html`<div class="table-wrap"><table>
      <thead><tr><th>地址</th><th>方法</th><th>侧别</th><th>等级</th><th class="num">间隔</th><th>追踪</th><th>启用</th><th>最近一分钟</th><th></th></tr></thead>
      <tbody>${targets.map((t) => {
        const st = statuses.filter((s) => s.target_id === t.id);
        return html`<tr>
          <td class="mono">${hostPort(t.host, t.method === 'tcp' ? t.port : 0)}</td>
          <td>${label(METHOD, t.method)}</td>
          <td>${label(SIDE, t.side)}</td>
          <td><${Level} level=${t.evidence} /></td>
          <td class="num">${t.interval_ms ? t.interval_ms / 1000 + ' 秒' : '默认'}</td>
          <td>${t.trace ? '是' : '否'}</td>
          <td><input type="checkbox" checked=${t.enabled} onChange=${() => toggle(t)} aria-label="启用" /></td>
          <td class="small">${!t.enabled ? html`<span class="muted">已停用</span>` : st.length === 0 ? html`<span class="muted">${DASH}</span>` : st.map((s) => html`<div>${label(ROLE, s.role)}侧：${lastText(s.last)}</div>`)}</td>
          <td class="nowrap"><button type="button" class="link" onClick=${() => setForm(t)}>编辑</button><button type="button" class="link danger" onClick=${() => remove(t)}>删除</button></td>
        </tr>`;
      })}</tbody>
    </table></div>`}
    ${form && html`<${TargetForm} candidate=${c} initial=${form.id ? form : null} onClose=${() => setForm(null)} onSaved=${() => { setForm(null); onChange(); }} />`}
  </section>`;
}

function Hops({ hops }) {
  return html`<div class="table-wrap"><table class="hops">
    <thead><tr><th class="num">跳</th><th>IP</th><th>ASN</th><th>线路</th><th class="num">延迟</th><th class="num">丢包</th></tr></thead>
    <tbody>${hops.map((hp) => html`<tr>
      <td class="num">${hp.ttl}</td>
      <td class="mono">${hp.ip || '*'}</td>
      <td class="small">${hp.asn ? 'AS' + hp.asn + (hp.as_name ? ' ' + hp.as_name : '') : DASH}</td>
      <td>${hp.label ? html`<span class="tag">${hp.label}</span>` : ''}</td>
      <td class="num">${ms(hp.rtt)}</td>
      <td class="num">${pct(hp.loss * 100)}</td>
    </tr>`)}</tbody>
  </table></div>`;
}

function Routes({ traces, tz }) {
  return html`<section class="card">
    <div class="card-head"><h2>路由</h2><span class="muted small">每 30 分钟追踪一次，路径变化会记录下来</span></div>
    ${traces.length === 0 && html`<div class="empty">给测试点勾选"路由追踪"后，这里会显示本地侧和落地侧的路由。</div>`}
    ${traces.map((tv) => html`<details open=${traces.length <= 2}>
      <summary>
        <b>${label(ROLE, tv.role)}侧 → ${tv.host}</b>
        ${tv.latest && html` · <span class="trace-summary">${tv.latest.summary || '没有识别出线路'}</span> · <span class="small">${shortTime(tv.latest.ts, tz)}</span>`}
        ${tv.changes.length > 0 && html` · <span class="small">变化 ${tv.changes.length} 次</span>`}
      </summary>
      ${!tv.latest && html`<div class="muted small">还没有追踪结果</div>`}
      ${tv.latest && tv.latest.err && html`<${Notice} kind="error">追踪失败：${tv.latest.err}<//>`}
      ${tv.latest && !tv.latest.err && html`
        ${!tv.latest.reached && html`<div class="small muted">没有到达目标（后面的路由不回应，这很常见）</div>`}
        <${Hops} hops=${tv.latest.hops || []} />`}
      ${tv.changes.length > 0 && html`<div style="margin-top: 8px">
        <div class="small muted">路由变化记录</div>
        <ul class="plain small">${tv.changes.slice(0, 10).map((ch) => html`<li><span class="num">${dateTime(ch.ts, tz)}</span> → ${ch.summary || '（无标签）'}</li>`)}</ul>
      </div>`}
    </details>`)}
  </section>`;
}

function burstText(r) {
  if (!r) return DASH;
  return `丢包 ${pct(r.loss_pct)}（上行 ${r.up_lost} / 下行 ${r.down_lost} 个）· 最长连续丢包 ${r.max_burst} 个 · 延迟 p50 ${ms(r.rtt_p50)}、p95 ${ms(r.rtt_p95)} · 抖动 ${ms(r.jitter)}`;
}
function bwText(r) {
  if (!r) return DASH;
  return `平均 ${mbps(r.mbps)} · 最低一秒 ${mbps(r.min_sec_mbps)}${r.stall_seconds ? ` · 卡住 ${r.stall_seconds} 秒` : ''}`;
}

function Batch({ b, tz }) {
  const finished = b.jobs.filter((j) => j.status === 'done' || j.status === 'failed').length;
  return html`<div class="card" style="margin-bottom: 8px; padding: 12px">
    <div class="card-head" style="margin-bottom: 8px">
      <h3>验收 ${dateTime(b.created_at, tz)}</h3>
      ${!b.done && html`<${Status} kind="warn">进行中 ${finished}/${b.jobs.length}<//>`}
      ${b.done && html`<${Status} kind=${b.pass ? 'ok' : 'bad'}>${b.pass ? 'UDP 突发测试全部合格' : '有不合格项'}<//>`}
    </div>
    <div class="table-wrap"><table>
      <thead><tr><th>项目</th><th>状态</th><th>结果</th></tr></thead>
      <tbody>${b.jobs.map((j) => html`<tr>
        <td>${j.label || j.type}</td>
        <td class="nowrap">${j.status === 'done' && j.verdict
          ? html`<${Status} kind=${j.verdict.pass ? 'ok' : 'bad'}>${j.verdict.pass ? '合格' : '不合格'}<//>`
          : html`<${Status} kind=${j.status === 'failed' ? 'bad' : j.status === 'done' ? 'ok' : 'off'}>${label(JOB_STATUS, j.status)}<//>`}</td>
        <td class="small wrap">
          ${j.status === 'failed' && html`<span style="color: var(--crit-text)">${j.error}</span>`}
          ${j.status === 'done' && (j.type === 'udpburst' ? burstText(j.result) : j.type === 'bw' ? bwText(j.result) : '')}
          ${j.verdict && !j.verdict.pass && html`<div style="color: var(--crit-text)">${j.verdict.reasons.join('；')}</div>`}
        </td>
      </tr>`)}</tbody>
    </table></div>
  </div>`;
}

function Acceptance({ det, plan, probes, onChange }) {
  const c = det.candidate;
  const relays = probes.filter((p) => p.role === 'relay');
  const [v, setV] = useState({ relay: c.relay_probe_id || '', host: c.forward_host || '', port: c.forward_port || '', refund: c.refund_deadline || '' });
  const [err, setErr] = useState(null);
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    setV({ relay: c.relay_probe_id || '', host: c.forward_host || '', port: c.forward_port || '', refund: c.refund_deadline || '' });
  }, [c.relay_probe_id, c.forward_host, c.forward_port, c.refund_deadline]);
  const set = (k) => (e) => setV({ ...v, [k]: e.target.value });
  const save = async () => {
    setErr(null);
    const port = v.host ? Number(v.port) : 0;
    if (v.host && !(Number.isInteger(port) && port >= 1 && port <= 65535)) {
      setErr(new Error('转发端口应在 1–65535 之间'));
      return;
    }
    setBusy(true);
    try {
      await put('/api/candidates/' + c.id, { relay_probe_id: v.relay ? Number(v.relay) : 0, forward_host: v.host.trim(), forward_port: port, refund_deadline: v.refund });
      toast('已保存');
      onChange();
    } catch (e) { setErr(e); }
    setBusy(false);
  };
  const start = async () => {
    setErr(null);
    setBusy(true);
    try {
      await post(`/api/plans/${plan.id}/candidates/${c.id}/acceptance`);
      toast('已发起验收，约需 3–4 分钟');
      onChange();
    } catch (e) { setErr(e); }
    setBusy(false);
  };
  const relay = relays.find((p) => p.id === c.relay_probe_id);
  const acc = det.acceptance;
  const running = det.batches.some((b) => !b.done);
  const deployHref = '#/probes?' + new URLSearchParams({ deploy: v.relay || '', host: v.host || (relay && relay.public_host) || '' }).toString();
  const open = c.status === 'trial' || c.status === 'active';
  return html`<details class="card" open=${open}>
    <summary><b>买后验收</b> <span class="small">关联中转探针后做 UDP 突发和带宽测试</span></summary>
    <${ErrorBox} error=${err} />
    <div class="form">
      <${Field} label="中转探针" hint=${relays.length === 0 ? '还没有角色为“中转”的探针，先到探针页添加' : '装在这台中转上的探针'}>
        <select value=${v.relay} onChange=${set('relay')}>
          <option value="">不关联</option>
          ${relays.map((p) => html`<option value=${p.id}>${p.name}${p.online ? '' : '（离线）'}</option>`)}
        </select>
      <//>
      <${Field} label="退款截止日期" hint=${acc.refund_days_left === null || acc.refund_days_left === undefined ? '' : acc.refund_days_left >= 0 ? `还剩 ${acc.refund_days_left} 天` : '已经过了退款期'}>
        <input type="date" value=${v.refund} onInput=${set('refund')} />
      <//>
      <${Field} label="转发地址" hint="中转上转发到落地的入口（可选），用于测全程">
        <input value=${v.host} onInput=${set('host')} placeholder="中转的 IP 或域名" />
      <//>
      <${Field} label="转发端口"><input type="number" min="1" max="65535" value=${v.port} onInput=${set('port')} /><//>
    </div>
    <div class="row" style="margin-top: 12px">
      <button type="button" onClick=${save} disabled=${busy}>保存</button>
      <a class="btn" href=${deployHref}>部署中转探针</a>
      <button type="button" class="primary" onClick=${start} disabled=${busy || running || !c.relay_probe_id || !plan} title=${!c.relay_probe_id ? '先关联中转探针并保存' : ''}>${running ? '验收进行中…' : '发起验收'}</button>
    </div>
    <div class="spacer"></div>
    ${acc.a_level
      ? html`<${Notice} kind=${acc.a_level_peak_minutes >= 120 ? 'ok' : 'info'}>A 级长期数据已覆盖晚高峰 ${acc.a_level_peak_minutes} 分钟${acc.a_level_peak_minutes < 120 ? '，建议至少覆盖 2 个晚高峰再做决定' : ''}。<//>`
      : html`<${Notice} kind="info">还没有 A 级长期数据。关联中转探针后，探针之间会持续互测。<//>`}
    ${det.batches.length > 0 && html`<h3 style="margin: 12px 0 8px">验收记录</h3>${det.batches.map((b) => html`<${Batch} b=${b} tz=${plan.tz} />`)}`}
    <p class="hint">合格标准（可在设置里修改）：UDP 丢包、最长连续丢包、延迟尖刺不超过上限。带宽只显示数值，不判定。</p>
  </details>`;
}

export function CandidatePage({ id, ctx }) {
  const { plan, days, overview } = ctx;
  const [editing, setEditing] = useState(false);
  const det = useLoad(async () => {
    if (plan) return get(`/api/plans/${plan.id}/candidates/${id}${query({ days })}`);
    const list = await get('/api/candidates');
    const c = list.find((x) => x.id === id);
    if (!c) throw new Error('候选不存在');
    return { candidate: c, noPlan: true };
  }, [plan && plan.id, id, days], { interval: 60000 });
  const providers = useLoad(() => get('/api/providers'), []);
  const probes = overview.probes;
  const running = det.data && det.data.batches && det.data.batches.some((b) => !b.done);
  useEffect(() => {
    if (!running) return undefined;
    const t = setInterval(det.reload, 5000);
    return () => clearInterval(t);
  }, [running]);

  if (!det.data) return det.error ? html`<${ErrorBox} error=${det.error} />` : html`<div class="empty">正在加载…</div>`;
  const d = det.data;
  const c = d.candidate;
  const est = d.estimate;
  const setStatus = async (s) => {
    try {
      await put('/api/candidates/' + c.id, { status: s });
      toast('状态已改为' + STATUS[s]);
      det.reload();
    } catch (e) { toast(e.message, 'error'); }
  };
  // One notice for the reason and the warnings (the warnings often repeat
  // the reason).
  const notes = est ? [...(est.warnings || [])] : [];
  if (est && est.reason && !notes.some((w) => w.includes(est.reason))) notes.unshift(est.reason);
  const hasSeries = !!(d.series && d.series.rtt && d.series.rtt.some((v) => v !== null));
  const remove = () => confirmDo(`删除候选 ${c.name}？测试点会一起删除。`, async () => {
    try {
      await del('/api/candidates/' + c.id);
      toast('已删除');
      location.hash = '#/candidates';
    } catch (e) { toast(e.message, 'error'); }
  });

  return html`<div class=${det.loading ? 'loading' : ''}>
    <${Head} c=${c} est=${est} onStatus=${setStatus} onEdit=${() => setEditing(true)} onDelete=${remove} />
    <${ErrorBox} error=${det.error} />
    ${d.noPlan && html`<${Notice} kind="info">还没有方案。先到"方案"页选好本地探针和落地探针，才能看到预估值。<//>`}
    ${notes.length > 0 && html`<${Notice}>${notes.length === 1 ? notes[0] : html`<ul class="plain">${notes.map((n) => html`<li>${n}</li>`)}</ul>`}<//>`}
    ${est && est.has_estimate && html`<${EstimateTable} est=${est} days=${d.days} />`}
    ${est && html`<${Sources} est=${est} legs=${d.legs} probes=${probes} />`}
    ${est && hasSeries && html`<${Charts} det=${d} plan=${plan} />`}
    <${Targets} c=${c} statuses=${d.targets || []} onChange=${det.reload} />
    ${d.traces && html`<${Routes} traces=${d.traces} tz=${plan.tz} />`}
    ${d.acceptance && html`<${Acceptance} det=${d} plan=${plan} probes=${probes} onChange=${() => { det.reload(); ctx.reloadOverview(); }} />`}
    ${c.note && html`<section class="card"><h2>备注</h2><p style="white-space: pre-wrap">${c.note}</p></section>`}
    ${editing && html`<${CandidateForm} initial=${c} providers=${providers.data} onClose=${() => setEditing(false)} onSaved=${() => { setEditing(false); det.reload(); }} />`}
  </div>`;
}
