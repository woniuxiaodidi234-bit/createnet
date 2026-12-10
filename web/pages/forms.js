// Candidate and test point forms, shared by the candidate list and the
// candidate detail page (docs/05 section 4).
import { html, useState } from '../lib/preact.js';
import { post, put } from '../lib/api.js';
import { Modal, Field, ErrorBox, useForm, toast } from '../lib/ui.js';
import { TYPE, STATUS, SIDE, EVIDENCE, UDP } from '../lib/fmt.js';

const opts = (map) => Object.entries(map).map(([v, t]) => html`<option value=${v}>${t}</option>`);

export function CandidateForm({ initial, providers, onSaved, onClose }) {
  const editing = !!(initial && initial.id);
  const { values: v, set, errors, setErrors } = useForm({
    provider_name: (initial && initial.provider_name) || '',
    name: (initial && initial.name) || '',
    type: (initial && initial.type) || 'nat',
    location: (initial && initial.location) || '',
    route_type: (initial && initial.route_type) || '',
    status: (initial && initial.status) || 'watching',
    price: (initial && initial.price) || '',
    bandwidth: (initial && initial.bandwidth) || '',
    udp: (initial && initial.udp) || '',
    private_latency_ms: initial && initial.private_latency_ms ? String(initial.private_latency_ms) : '',
    refund_deadline: (initial && initial.refund_deadline) || '',
    note: (initial && initial.note) || '',
  });
  const [err, setErr] = useState(null);
  const [busy, setBusy] = useState(false);

  const submit = async (e) => {
    e.preventDefault();
    const errs = {};
    if (!v.name.trim()) errs.name = '请填写名称';
    const pl = v.private_latency_ms === '' ? 0 : Number(v.private_latency_ms);
    if (v.type === 'private_line' && (!Number.isFinite(pl) || pl < 0 || pl > 1000)) errs.private_latency_ms = '应在 0–1000 毫秒之间';
    if (Object.keys(errs).length) {
      setErrors(errs);
      return;
    }
    const body = { ...v, name: v.name.trim(), provider_name: v.provider_name.trim(), private_latency_ms: v.type === 'private_line' ? pl : 0 };
    setBusy(true);
    try {
      const saved = editing ? await put('/api/candidates/' + initial.id, body) : await post('/api/candidates', body);
      toast(editing ? '已保存' : '已添加候选');
      onSaved(saved, !editing);
    } catch (e2) {
      setErr(e2);
    }
    setBusy(false);
  };

  return html`<${Modal} title=${editing ? '编辑候选' : '添加候选中转'} onClose=${onClose}
    foot=${html`<button type="button" onClick=${onClose}>取消</button><button class="primary" type="submit" form="cand-form" disabled=${busy}>${editing ? '保存' : '添加'}</button>`}>
    <${ErrorBox} error=${err} />
    <form id="cand-form" class="form" onSubmit=${submit}>
      <${Field} label="供应商" hint="输入新名称会自动创建">
        <input list="provider-list" value=${v.provider_name} onInput=${set('provider_name')} maxlength="64" placeholder="例如 某某云" />
        <datalist id="provider-list">${(providers || []).map((p) => html`<option value=${p.name} />`)}</datalist>
      <//>
      <${Field} label="名称" error=${errors.name}>
        <input class=${errors.name ? 'invalid' : ''} value=${v.name} onInput=${set('name')} maxlength="100" placeholder="例如 香港 CN2 NAT 1 号" />
      <//>
      <${Field} label="类型"><select value=${v.type} onChange=${set('type')}>${opts(TYPE)}</select><//>
      <${Field} label="状态"><select value=${v.status} onChange=${set('status')}>${opts(STATUS)}</select><//>
      <${Field} label="位置" hint="例如 香港、东京、洛杉矶；用于位置推荐和借用同类数据">
        <input value=${v.location} onInput=${set('location')} maxlength="64" />
      <//>
      <${Field} label="线路类型" hint="例如 CN2 GIA、9929、CMIN2、普通">
        <input value=${v.route_type} onInput=${set('route_type')} maxlength="64" />
      <//>
      ${v.type === 'private_line' && html`<${Field} label="专线标称延迟（毫秒）" error=${errors.private_latency_ms} hint="入口到出口之间的专线延迟，按供应商标称填写">
        <input class=${errors.private_latency_ms ? 'invalid' : ''} type="number" min="0" max="1000" step="0.1" value=${v.private_latency_ms} onInput=${set('private_latency_ms')} />
      <//>`}
      <${Field} label="价格"><input value=${v.price} onInput=${set('price')} maxlength="64" placeholder="例如 ¥30/月" /><//>
      <${Field} label="带宽"><input value=${v.bandwidth} onInput=${set('bandwidth')} maxlength="64" placeholder="例如 100Mbps" /><//>
      <${Field} label="是否支持 UDP"><select value=${v.udp} onChange=${set('udp')}>${opts(UDP)}</select><//>
      <${Field} label="退款截止日期"><input type="date" value=${v.refund_deadline} onInput=${set('refund_deadline')} /><//>
      <${Field} label="备注" full><textarea value=${v.note} onInput=${set('note')} maxlength="2000" style="font-family: inherit"></textarea><//>
    </form>
  <//>`;
}

const MIN_SEC = { icmp: 1, tcp: 2 };

export function TargetForm({ candidate, initial, onSaved, onClose }) {
  const editing = !!(initial && initial.id);
  const { values: v, set, errors, setErrors } = useForm({
    host: (initial && initial.host) || '',
    method: (initial && initial.method) || 'icmp',
    port: initial && initial.port ? String(initial.port) : '',
    side: (initial && initial.side) || 'both',
    evidence: (initial && initial.evidence) || 'B',
    interval: initial && initial.interval_ms ? String(initial.interval_ms / 1000) : '',
    trace: initial ? !!initial.trace : true,
  });
  const [err, setErr] = useState(null);
  const [busy, setBusy] = useState(false);

  const submit = async (e) => {
    e.preventDefault();
    const errs = {};
    const host = v.host.trim().replace(/^\[|\]$/g, '');
    if (!host) errs.host = '请填写 IP 或域名';
    else if (/[\s/]/.test(host) || host.includes('://')) errs.host = '只填 IP 或域名，不要带协议和路径';
    const port = Number(v.port);
    if (v.method === 'tcp' && !(Number.isInteger(port) && port >= 1 && port <= 65535)) errs.port = 'TCP 需要填写 1–65535 的端口';
    const sec = v.interval === '' ? 0 : Number(v.interval);
    if (sec !== 0 && !(sec >= MIN_SEC[v.method] && sec <= 3600)) errs.interval = `不能小于 ${MIN_SEC[v.method]} 秒，也不能大于 3600 秒`;
    if (Object.keys(errs).length) {
      setErrors(errs);
      return;
    }
    const body = { host, method: v.method, port: v.method === 'tcp' ? port : 0, side: v.side, evidence: v.evidence, interval_ms: Math.round(sec * 1000), trace: v.trace };
    setBusy(true);
    try {
      const saved = editing ? await put('/api/targets/' + initial.id, body) : await post(`/api/candidates/${candidate.id}/targets`, body);
      toast(editing ? '已保存测试点' : '已添加测试点');
      onSaved(saved);
    } catch (e2) {
      setErr(e2);
    }
    setBusy(false);
  };

  return html`<${Modal} title=${(editing ? '编辑测试点' : '添加测试点') + ' · ' + candidate.name} onClose=${onClose}
    foot=${html`<button type="button" onClick=${onClose}>${editing ? '取消' : '跳过'}</button><button class="primary" type="submit" form="target-form" disabled=${busy}>${editing ? '保存' : '添加'}</button>`}>
    <p class="hint">测试点是服务商公布的测试 IP，或者和候选同机房的参考地址。本地探针和落地探针会分别测它，合成"本地 → 中转 → 落地"的估算。</p>
    <${ErrorBox} error=${err} />
    <form id="target-form" class="form" onSubmit=${submit}>
      <${Field} label="地址" error=${errors.host}>
        <input class=${errors.host ? 'invalid' : ''} value=${v.host} onInput=${set('host')} placeholder="1.2.3.4 或 test.example.com" />
      <//>
      <${Field} label="方法" hint="服务器禁 ping 时用 TCP">
        <select value=${v.method} onChange=${set('method')}><option value="icmp">ICMP（ping）</option><option value="tcp">TCP 连接延迟</option></select>
      <//>
      ${v.method === 'tcp' && html`<${Field} label="端口" error=${errors.port} hint="建议 80 或 443">
        <input class=${errors.port ? 'invalid' : ''} type="number" min="1" max="65535" value=${v.port} onInput=${set('port')} />
      <//>`}
      <${Field} label="侧别" hint=${candidate.type === 'private_line' ? '专线的入口 IP 选"仅入口"，出口 IP 选"仅出口"' : '普通中转选"两段都测"'}>
        <select value=${v.side} onChange=${set('side')}>${opts(SIDE)}</select>
      <//>
      <${Field} label="可信度等级">
        <select value=${v.evidence} onChange=${set('evidence')}>${opts(EVIDENCE)}</select>
      <//>
      <${Field} label="测量间隔（秒）" error=${errors.interval} hint=${`留空使用默认值；最小 ${MIN_SEC[v.method]} 秒`}>
        <input class=${errors.interval ? 'invalid' : ''} type="number" min="0" step="0.5" value=${v.interval} onInput=${set('interval')} placeholder="默认" />
      <//>
      <label class="check full"><input type="checkbox" checked=${v.trace} onChange=${set('trace')} />每 30 分钟做一次路由追踪</label>
    </form>
  <//>`;
}
