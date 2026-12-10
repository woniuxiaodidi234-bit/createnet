// 方案 #/plans (docs/05 section 6): a plan pairs one origin probe with one
// landing probe and sets the peak hours.
import { html, useState } from '../lib/preact.js';
import { post, put, del } from '../lib/api.js';
import { Status, Notice, ErrorBox, Modal, Field, useForm, toast, confirmDo } from '../lib/ui.js';

const COMMON_TZ = [
  'Asia/Shanghai', 'Asia/Hong_Kong', 'Asia/Taipei', 'Asia/Tokyo', 'Asia/Seoul', 'Asia/Singapore',
  'Asia/Bangkok', 'Asia/Kuala_Lumpur', 'Asia/Manila', 'Asia/Jakarta', 'Asia/Ho_Chi_Minh', 'Asia/Kolkata',
  'Asia/Dubai', 'Europe/London', 'Europe/Paris', 'Europe/Berlin', 'Europe/Moscow',
  'America/New_York', 'America/Chicago', 'America/Denver', 'America/Los_Angeles', 'America/Toronto',
  'America/Sao_Paulo', 'Australia/Sydney', 'Pacific/Auckland', 'UTC',
];

function allZones() {
  try {
    if (Intl.supportedValuesOf) return Intl.supportedValuesOf('timeZone');
  } catch { /* old browser */ }
  return COMMON_TZ;
}

function validZone(tz) {
  try {
    new Intl.DateTimeFormat('en', { timeZone: tz });
    return true;
  } catch { return false; }
}

const HOURS = Array.from({ length: 24 }, (_, i) => i);

export function peakText(p) {
  const t = `${p.peak_start}:00–${p.peak_end}:00`;
  return p.peak_end < p.peak_start ? t + '（跨零点）' : t;
}

function PlanForm({ initial, probes, onSaved, onClose }) {
  const editing = !!(initial && initial.id);
  const origins = probes.filter((p) => p.role === 'origin');
  const landings = probes.filter((p) => p.role === 'landing');
  const { values: v, set, errors, setErrors } = useForm({
    name: (initial && initial.name) || '',
    origin: String((initial && initial.origin_probe_id) || (origins[0] ? origins[0].id : '')),
    landing: String((initial && initial.landing_probe_id) || (landings[0] ? landings[0].id : '')),
    tz: (initial && initial.tz) || 'Asia/Shanghai',
    peak_start: String(initial ? initial.peak_start : 20),
    peak_end: String(initial ? initial.peak_end : 23),
    enabled: initial ? initial.enabled : true,
  });
  const [err, setErr] = useState(null);
  const [busy, setBusy] = useState(false);
  const zones = allZones();

  const submit = async (e) => {
    e.preventDefault();
    const errs = {};
    if (!v.name.trim()) errs.name = '请填写名称';
    if (!v.origin) errs.origin = '需要一个角色为"本地"的探针';
    if (!v.landing) errs.landing = '需要一个角色为"落地"的探针';
    if (!validZone(v.tz.trim())) errs.tz = '不认识的时区，格式如 Asia/Shanghai';
    if (v.peak_start === v.peak_end) errs.peak_end = '开始和结束不能相同';
    if (Object.keys(errs).length) {
      setErrors(errs);
      return;
    }
    const body = {
      name: v.name.trim(), origin_probe_id: Number(v.origin), landing_probe_id: Number(v.landing),
      tz: v.tz.trim(), peak_start: Number(v.peak_start), peak_end: Number(v.peak_end), enabled: v.enabled,
    };
    setBusy(true);
    try {
      const saved = editing ? await put('/api/plans/' + initial.id, body) : await post('/api/plans', body);
      toast(editing ? '已保存' : '已创建方案');
      onSaved(saved);
    } catch (e2) { setErr(e2); }
    setBusy(false);
  };

  const ps = Number(v.peak_start);
  const pe = Number(v.peak_end);
  const len = ps === pe ? 0 : (pe - ps + 24) % 24;
  return html`<${Modal} title=${editing ? '编辑方案' : '新建方案'} onClose=${onClose}
    foot=${html`<button type="button" onClick=${onClose}>取消</button><button class="primary" type="submit" form="plan-form" disabled=${busy}>${editing ? '保存' : '创建'}</button>`}>
    <${ErrorBox} error=${err} />
    <form id="plan-form" class="form" onSubmit=${submit}>
      <${Field} label="名称" error=${errors.name} full>
        <input class=${errors.name ? 'invalid' : ''} value=${v.name} onInput=${set('name')} maxlength="64" placeholder="例如 家里 → 洛杉矶家宽" />
      <//>
      <${Field} label="本地探针（起点）" error=${errors.origin}>
        <select class=${errors.origin ? 'invalid' : ''} value=${v.origin} onChange=${set('origin')}>
          ${origins.length === 0 && html`<option value="">没有本地探针</option>`}
          ${origins.map((p) => html`<option value=${p.id}>${p.name}${p.online ? '' : '（离线）'}</option>`)}
        </select>
      <//>
      <${Field} label="落地探针" error=${errors.landing}>
        <select class=${errors.landing ? 'invalid' : ''} value=${v.landing} onChange=${set('landing')}>
          ${landings.length === 0 && html`<option value="">没有落地探针</option>`}
          ${landings.map((p) => html`<option value=${p.id}>${p.name}${p.online ? '' : '（离线）'}</option>`)}
        </select>
      <//>
      <${Field} label="时区" error=${errors.tz} hint="高峰时段和图表时间都按这个时区显示">
        <input class=${errors.tz ? 'invalid' : ''} list="tz-list" value=${v.tz} onInput=${set('tz')} spellcheck="false" />
        <datalist id="tz-list">${zones.map((z) => html`<option value=${z} />`)}</datalist>
      <//>
      <div class="field">
        <span>高峰时段</span>
        <div class="row">
          <select value=${v.peak_start} onChange=${set('peak_start')} aria-label="高峰开始">${HOURS.map((h) => html`<option value=${h}>${h}:00</option>`)}</select>
          <span>到</span>
          <select class=${errors.peak_end ? 'invalid' : ''} value=${v.peak_end} onChange=${set('peak_end')} aria-label="高峰结束">${HOURS.map((h) => html`<option value=${h}>${h}:00</option>`)}</select>
        </div>
        ${errors.peak_end ? html`<div class="field-error">${errors.peak_end}</div>` : html`<div class="hint">${len ? `共 ${len} 小时${pe < ps ? '，跨零点' : ''}` : ''}；国内晚高峰一般是 20:00 到 23:00</div>`}
      </div>
      <label class="check full"><input type="checkbox" checked=${v.enabled} onChange=${set('enabled')} />启用（停用后探针不再为这个方案测量）</label>
    </form>
  <//>`;
}

export function Plans({ ctx }) {
  const { overview } = ctx;
  const probes = overview.probes;
  const plans = overview.plans;
  const [form, setForm] = useState(null);
  const pname = (id) => {
    const p = probes.find((x) => x.id === id);
    return p ? html`${p.name} <${Status} kind=${p.online ? 'ok' : p.last_seen ? 'warn' : 'off'}>${p.online ? '在线' : '离线'}<//>` : html`<span style="color: var(--crit-text)">已删除</span>`;
  };
  const remove = (p) => confirmDo(`删除方案 ${p.name}？测量数据不会删除，重新建同样的方案就能接着用。`, async () => {
    try {
      await del('/api/plans/' + p.id);
      toast('已删除');
      ctx.reloadOverview();
    } catch (e) { toast(e.message, 'error'); }
  });
  const missing = html`<span style="color: var(--crit-text)">未选择（探针已删除），请编辑</span>`;
  const hasRoles = probes.some((p) => p.role === 'origin') && probes.some((p) => p.role === 'landing');

  return html`<div>
    <div class="page-head">
      <h1>方案</h1>
      <button type="button" class="primary" onClick=${() => setForm({})} disabled=${!hasRoles}>新建方案</button>
    </div>
    ${!hasRoles && html`<${Notice} kind="info">方案需要一个角色为"本地"的探针和一个角色为"落地"的探针。<a href="#/probes">先去添加探针</a><//>`}
    <section class="card">
      ${plans.length === 0
        ? html`<div class="empty">还没有方案。方案 = 一个本地探针 + 一个落地探针 + 高峰时段；所有候选中转都在方案下排名。</div>`
        : html`<div class="table-wrap"><table>
        <thead><tr><th>名称</th><th>本地探针</th><th>落地探针</th><th>时区</th><th>高峰时段</th><th>状态</th><th></th></tr></thead>
        <tbody>${plans.map((p) => html`<tr>
          <td class="cell-main">${p.name}</td>
          <td>${p.origin_probe_id ? pname(p.origin_probe_id) : missing}</td>
          <td>${p.landing_probe_id ? pname(p.landing_probe_id) : missing}</td>
          <td class="small">${p.tz}</td>
          <td class="small nowrap">${peakText(p)}</td>
          <td><${Status} kind=${p.enabled ? 'ok' : 'off'}>${p.enabled ? '启用' : '已停用'}<//></td>
          <td class="nowrap">
            <button type="button" class="link" onClick=${() => setForm(p)}>编辑</button>
            <button type="button" class="link danger" onClick=${() => remove(p)}>删除</button>
          </td>
        </tr>`)}</tbody>
      </table></div>`}
    </section>
    <p class="hint">一个方案对应一条"本地 → 中转 → 落地"的线路需求。有多个本地网络或多个落地时，可以建多个方案，在顶部切换。</p>
    ${form && html`<${PlanForm} initial=${form.id ? form : null} probes=${probes} onClose=${() => setForm(null)}
      onSaved=${() => { setForm(null); ctx.reloadOverview(); }} />`}
  </div>`;
}
