// 候选中转 #/candidates (docs/05 section 4): filterable list, add/edit,
// export and import.
import { html, useState, useMemo, useRef } from '../lib/preact.js';
import { get, post, del, query, getToken } from '../lib/api.js';
import { Level, Status, Notice, ErrorBox, Modal, useLoad, toast, confirmDo } from '../lib/ui.js';
import { label, TYPE, TYPE_SHORT, STATUS, UDP, DASH } from '../lib/fmt.js';
import { CandidateForm, TargetForm } from './forms.js';

const STATUS_KIND = { watching: 'off', trial: 'warn', active: 'ok', rejected: 'bad' };

async function download() {
  // Fetch with the token, then hand the browser a blob: links cannot send
  // the Authorization header.
  const res = await fetch('/api/export', { headers: { Authorization: 'Bearer ' + getToken() }, cache: 'no-store' });
  if (!res.ok) throw new Error(`导出失败（HTTP ${res.status}）`);
  const blob = await res.blob();
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  const d = new Date();
  const pad = (n) => String(n).padStart(2, '0');
  a.href = url;
  a.download = `nettest-candidates-${d.getFullYear()}${pad(d.getMonth() + 1)}${pad(d.getDate())}.json`;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function ImportResult({ res, onClose }) {
  return html`<${Modal} title="导入结果" onClose=${onClose} foot=${html`<button type="button" class="primary" onClick=${onClose}>好的</button>`}>
    <dl class="kv">
      <dt>新增供应商</dt><dd>${res.providers_created}</dd>
      <dt>新增候选</dt><dd>${res.candidates_created}</dd>
      <dt>更新候选</dt><dd>${res.candidates_updated}（按"供应商 + 名称"匹配）</dd>
      <dt>新增测试点</dt><dd>${res.targets_added}</dd>
    </dl>
    ${res.errors.length > 0 && html`<${Notice} kind="warn">
      <div>${res.errors.length} 项没有导入：</div>
      <ul class="plain small">${res.errors.slice(0, 50).map((e) => html`<li>${e}</li>`)}</ul>
    <//>`}
  <//>`;
}

export function Candidates({ ctx }) {
  const { plan, days, overview } = ctx;
  const list = useLoad(() => get('/api/candidates'), []);
  const providers = useLoad(() => get('/api/providers'), []);
  // Levels come from the plan's ranking (cached on the hub); the list works
  // without it.
  const rank = useLoad(async () => {
    if (!plan) return null;
    try { return await get(`/api/plans/${plan.id}/ranking${query({ days })}`); } catch { return null; }
  }, [plan && plan.id, days]);
  const [q, setQ] = useState('');
  const [loc, setLoc] = useState('');
  const [type, setType] = useState('');
  const [status, setStatus] = useState('');
  const [form, setForm] = useState(null); // {} new, candidate edit
  const [targetFor, setTargetFor] = useState(null);
  const [imported, setImported] = useState(null);
  const [busy, setBusy] = useState(false);
  const fileRef = useRef(null);

  const levels = useMemo(() => {
    const m = new Map();
    const r = rank.data;
    if (r) [...r.items, ...r.pending, ...r.references, ...r.rejected].forEach((x) => m.set(x.candidate_id, x));
    return m;
  }, [rank.data]);
  const cands = list.data || [];
  const locations = useMemo(() => [...new Set(cands.map((c) => c.location).filter(Boolean))].sort(), [cands]);
  const relayName = (id) => {
    const p = overview.probes.find((x) => x.id === id);
    return p ? p.name : '';
  };
  const shown = cands.filter((c) => {
    if (loc && c.location !== loc) return false;
    if (type && c.type !== type) return false;
    if (status && c.status !== status) return false;
    if (q) {
      const s = q.trim().toLowerCase();
      const hay = [c.name, c.provider_name, c.location, c.route_type, c.note, ...(c.targets || []).map((t) => t.host)].join(' ').toLowerCase();
      if (!hay.includes(s)) return false;
    }
    return true;
  });

  const reload = () => {
    list.reload();
    providers.reload();
    rank.reload();
    ctx.reloadOverview();
  };
  const remove = (c) => confirmDo(`删除候选 ${c.name}？它的测试点会一起删除。`, async () => {
    try {
      await del('/api/candidates/' + c.id);
      toast('已删除');
      reload();
    } catch (e) { toast(e.message, 'error'); }
  });
  const doExport = async () => {
    setBusy(true);
    try { await download(); } catch (e) { toast(e.message, 'error'); }
    setBusy(false);
  };
  const doImport = async (e) => {
    const f = e.target.files && e.target.files[0];
    e.target.value = '';
    if (!f) return;
    setBusy(true);
    try {
      let doc;
      try { doc = JSON.parse(await f.text()); } catch { throw new Error('文件不是有效的 JSON'); }
      const res = await post('/api/import', doc);
      setImported(res);
      reload();
    } catch (e2) { toast('导入失败：' + e2.message, 'error'); }
    setBusy(false);
  };

  return html`<div>
    <div class="page-head">
      <h1>候选中转</h1>
      <div class="row">
        <button type="button" class="primary" onClick=${() => setForm({})}>添加候选</button>
        <button type="button" onClick=${doExport} disabled=${busy}>导出 JSON</button>
        <button type="button" onClick=${() => fileRef.current && fileRef.current.click()} disabled=${busy}>导入 JSON</button>
        <input type="file" accept=".json,application/json" ref=${fileRef} onChange=${doImport} hidden />
      </div>
    </div>
    <${ErrorBox} error=${list.error} />
    <div class="filters">
      <input type="search" placeholder="搜索名称、供应商、IP" value=${q} onInput=${(e) => setQ(e.target.value)} aria-label="搜索" />
      <select value=${loc} onChange=${(e) => setLoc(e.target.value)} aria-label="位置">
        <option value="">全部位置</option>
        ${locations.map((l) => html`<option value=${l}>${l}</option>`)}
      </select>
      <select value=${type} onChange=${(e) => setType(e.target.value)} aria-label="类型">
        <option value="">全部类型</option>
        ${Object.entries(TYPE).map(([v, t]) => html`<option value=${v}>${t}</option>`)}
      </select>
      <select value=${status} onChange=${(e) => setStatus(e.target.value)} aria-label="状态">
        <option value="">全部状态</option>
        ${Object.entries(STATUS).map(([v, t]) => html`<option value=${v}>${t}</option>`)}
      </select>
      <span class="muted small">${shown.length} / ${cands.length} 个</span>
    </div>
    <section class="card">
      ${!list.data && !list.error && html`<div class="empty">正在加载…</div>`}
      ${list.data && cands.length === 0 && html`<div class="empty">
        还没有候选中转。把服务商公布的测试 IP 录进来，探针就会开始测。<br />
        <button type="button" class="primary" style="margin-top: 12px" onClick=${() => setForm({})}>添加第一个候选</button>
      </div>`}
      ${cands.length > 0 && shown.length === 0 && html`<div class="empty">没有符合筛选条件的候选。</div>`}
      ${shown.length > 0 && html`<div class="table-wrap"><table>
        <thead><tr>
          <th>名称</th><th>类型</th><th>位置 / 线路</th><th>状态</th><th>可信度</th>
          <th class="num">测试点</th><th>价格 / 带宽</th><th>UDP</th><th>中转探针</th><th></th>
        </tr></thead>
        <tbody>${shown.map((c) => {
          const r = levels.get(c.id);
          const tg = c.targets || [];
          const on = tg.filter((t) => t.enabled).length;
          return html`<tr>
            <td><div class="cell-main"><a href=${'#/candidate/' + c.id}>${c.name}</a></div><div class="cell-sub">${c.provider_name || '未填供应商'}</div></td>
            <td class="nowrap">${label(TYPE_SHORT, c.type)}</td>
            <td>${c.location || DASH}${c.route_type && html`<div class="cell-sub">${c.route_type}</div>`}</td>
            <td class="nowrap"><${Status} kind=${STATUS_KIND[c.status] || 'off'}>${label(STATUS, c.status)}<//></td>
            <td>${r ? html`<${Level} level=${r.level} />` : DASH}</td>
            <td class="num">${tg.length === 0 ? html`<span class="muted">0</span>` : on === tg.length ? tg.length : `${on}/${tg.length}`}</td>
            <td class="small">${c.price || DASH}${c.bandwidth && html`<div class="cell-sub">${c.bandwidth}</div>`}</td>
            <td class="nowrap">${label(UDP, c.udp)}</td>
            <td class="small">${c.relay_probe_id ? relayName(c.relay_probe_id) || '#' + c.relay_probe_id : DASH}</td>
            <td class="nowrap">
              <button type="button" class="link" onClick=${() => setTargetFor(c)} disabled=${tg.length >= 16}>加测试点</button>
              <button type="button" class="link" onClick=${() => setForm(c)}>编辑</button>
              <button type="button" class="link danger" onClick=${() => remove(c)}>删除</button>
            </td>
          </tr>`;
        })}</tbody>
      </table></div>`}
    </section>
    <p class="hint">可信度：A 已装中转探针实测；B 服务商测试 IP 或试用机；C 同机房参考地址；D 没有自己的数据，借用同类候选；E 没有任何数据。</p>
    ${form && html`<${CandidateForm} initial=${form.id ? form : null} providers=${providers.data}
      onClose=${() => setForm(null)}
      onSaved=${(saved, isNew) => { setForm(null); reload(); if (isNew) setTargetFor(saved); }} />`}
    ${targetFor && html`<${TargetForm} candidate=${targetFor} onClose=${() => setTargetFor(null)} onSaved=${() => { setTargetFor(null); reload(); }} />`}
    ${imported && html`<${ImportResult} res=${imported} onClose=${() => setImported(null)} />`}
  </div>`;
}
