// 总览 #/ (docs/05 section 2): probe status, onboarding, ranking, pending
// candidates, recommended locations and providers.
import { html } from '../lib/preact.js';
import { get, query } from '../lib/api.js';
import { Level, Score, Status, Notice, ErrorBox, Seg, useLoad } from '../lib/ui.js';
import { ms, pct, minutes, ago, label, ROLE, TYPE_SHORT, SCENE, DASH, dateTime, ICMP_CAP } from '../lib/fmt.js';

export function ProbeStrip({ overview }) {
  const now = overview.server_time;
  const missing = overview.dist ? overview.dist.missing : 0;
  return html`
    ${missing > 0 && html`<${Notice}>汇总端的 dist 目录缺少 ${missing} 个平台的探针安装包，一行安装命令暂时用不了对应平台。可以用发布包里的 nettest-hub 压缩包部署汇总端，或者运行 scripts/build-release.sh。<//>`}
    <div class="probe-strip">
      ${overview.probes.length === 0 && html`<div class="muted">还没有探针。<a href="#/probes">去添加</a></div>`}
      ${overview.probes.map((p) => {
        const warns = [];
        if (p.online && Math.abs(p.clock_skew_ms) > 5000) warns.push(`时钟偏差 ${(p.clock_skew_ms / 1000).toFixed(1)} 秒`);
        if (p.caps && p.caps.icmp === 'none') warns.push('ICMP 不可用');
        if (p.last_seen && p.caps && p.caps.responder === false) warns.push('回显服务没有启动');
        return html`<a class="probe-chip" href="#/probes" title=${p.caps && p.caps.icmp ? 'ICMP：' + label(ICMP_CAP, p.caps.icmp) : ''}>
          <span class="name">${p.name}<span class="tag">${label(ROLE, p.role)}</span></span>
          <${Status} kind=${p.online ? 'ok' : p.last_seen ? 'warn' : 'off'}>${p.online ? '在线' : p.last_seen ? '离线' : '未连接过'}<//>
          <span class="small muted">最后上报：${ago(p.last_seen, now)}</span>
          ${warns.map((w) => html`<span class="small" style="color: var(--warn-text)">⚠ ${w}</span>`)}
        </a>`;
      })}
    </div>`;
}

function Onboarding({ overview }) {
  const roles = new Set(overview.probes.map((p) => p.role));
  const steps = [
    { done: roles.has('origin') && roles.has('landing'), title: '装探针', href: '#/probes', text: '在本地网络和落地机上各装一个探针。' },
    { done: overview.plans.length > 0, title: '建方案', href: '#/plans', text: '选好本地探针、落地探针和晚高峰时段。' },
    { done: overview.counts.candidates > 0, title: '录入候选', href: '#/candidates', text: '录入候选中转和服务商公布的测试 IP。' },
    { done: false, title: '等数据', text: '探针每分钟上报；10 分钟后出初步排名，3 天以上并覆盖晚高峰才比较可靠。' },
  ];
  if (steps.slice(0, 3).every((s) => s.done)) return null;
  return html`<section class="card">
    <div class="card-head"><h2>开始使用</h2></div>
    <div class="steps">
      ${steps.map((s) => html`<div class=${'step' + (s.done ? ' done' : '')}>
        <h3>${s.href ? html`<a href=${s.href}>${s.title}</a>` : s.title}</h3>
        <div class="small muted">${s.text}</div>
      </div>`)}
    </div>
  </section>`;
}

function candidateCell(r) {
  const sub = [r.provider, TYPE_SHORT[r.type] || r.type, r.location, r.route_type].filter(Boolean).join(' · ');
  return html`<div class="cell-main"><a href=${'#/candidate/' + r.candidate_id} onClick=${(e) => e.stopPropagation()}>${r.name}</a></div>
    <div class="cell-sub">${sub || DASH}${r.warnings && r.warnings.length > 0 && html` · <span title=${r.warnings.join('\n')}>⚠ ${r.warnings.length} 条提示</span>`}</div>`;
}

const SUFF_KIND = { 充分: 'ok', 基本: 'warn', 不足: 'bad' };

function RankingTable({ items, scene }) {
  if (!items.length) {
    return html`<div class="empty">还没有可以排名的候选。候选需要有测试点（B/C 级）或已关联中转探针（A 级），并积累至少 10 分钟数据。</div>`;
  }
  return html`<div class="table-wrap"><table>
    <thead><tr>
      <th class="num">排名</th><th>候选</th><th>可信度</th>
      <th class="num">高峰延迟 p50 / p95</th><th class="num">高峰丢包</th><th class="num">高峰抖动</th>
      <th class="num">闲时延迟</th><th class="num">高峰劣化</th><th>${SCENE[scene]}评分</th><th>数据量</th>
    </tr></thead>
    <tbody>
      ${items.map((r, i) => html`<tr class="clickable" onClick=${() => { location.hash = '#/candidate/' + r.candidate_id; }}>
        <td class="num">${i + 1}</td>
        <td>${candidateCell(r)}</td>
        <td><${Level} level=${r.level} /></td>
        <td class="num">${ms(r.peak.rtt_p50)} / ${ms(r.peak.rtt_p95)}</td>
        <td class="num">${pct(r.peak.loss_pct)}</td>
        <td class="num">${ms(r.peak.jitter)}</td>
        <td class="num">${ms(r.offpeak.rtt_p50)}</td>
        <td class="num">${r.degr_pct === null || r.degr_pct === undefined ? DASH : '+' + r.degr_pct.toFixed(0) + '%'}</td>
        <td>${scene === 'game' ? html`<${Score} score=${r.score_game} grade=${r.grade_game} />` : html`<${Score} score=${r.score_stream} grade=${r.grade_stream} />`}
          ${r.scored_on === 'all' && html`<div class="cell-sub" title="高峰数据不足 30 分钟，评分用的是全部数据">按全部数据</div>`}</td>
        <td><div class="num">${minutes(r.minutes)}</div>${r.sufficiency && html`<${Status} kind=${SUFF_KIND[r.sufficiency] || 'off'}>${r.sufficiency}<//>`}</td>
      </tr>`)}
    </tbody>
  </table></div>`;
}

// sentence ends a reason with a full stop when it has none.
const sentence = (s) => (/[。！？.!?]$/.test(s) ? s : s + '。');

function Pending({ items, scene }) {
  if (!items.length) return null;
  return html`<section class="card">
    <div class="card-head"><h2>待验证</h2><span class="muted small">没有自己的数据，需要实测</span></div>
    <div class="table-wrap"><table>
      <thead><tr><th>候选</th><th>可信度</th><th>说明</th><th>${SCENE[scene]}评分（参考）</th></tr></thead>
      <tbody>${items.map((r) => html`<tr>
        <td>${candidateCell(r)}</td>
        <td><${Level} level=${r.level} /></td>
        <td class="small wrap">
          ${r.level === 'D'
            ? `没有自己的数据，借用了 ${r.peers} 个同类候选（${[r.location, r.route_type].filter(Boolean).join(' · ')}）的数据。`
            : !r.reason || r.reason === '没有测试点'
              ? '还没有测试点。可以添加服务商公布的测试 IP，或同机房的参考 IP。'
              : sentence(r.reason)}
          <div class="muted">建议买月付，或在退款期内装上中转探针实测。</div>
        </td>
        <td>${r.level === 'D' ? (scene === 'game' ? html`<${Score} score=${r.score_game} grade=${r.grade_game} />` : html`<${Score} score=${r.score_stream} grade=${r.grade_stream} />`) : DASH}</td>
      </tr>`)}</tbody>
    </table></div>
  </section>`;
}

function Locations({ data, scene }) {
  const locs = data.locations || [];
  return html`<section class="card">
    <div class="card-head"><h2>推荐中转位置</h2><span class="muted small">按${SCENE[scene]}场景的最高分排序</span></div>
    ${locs.length === 0 && html`<div class="empty">给候选填写"位置"后，这里会按位置汇总。</div>`}
    <div class="cards">
      ${locs.map((l, i) => {
        const best = scene === 'game' ? l.best_game : l.best_stream;
        return html`<div class="loc-card">
          <div class="loc-name"><span class="rank">#${i + 1}</span>${l.location}${l.best_level && html`<${Level} level=${l.best_level} />`}</div>
          <div class="loc-score">${best ? Math.round(best.score) : DASH}${best && html` <span class=${'badge grade grade-' + best.grade}>${best.grade}</span>`}</div>
          <div class="small">${best ? html`最佳：<a href=${'#/candidate/' + best.candidate_id}>${best.name}</a>${best.provider && html`<span class="muted">（${best.provider}）</span>`}` : html`<span class="muted">还没有预估值</span>`}</div>
          <div class="small muted">${l.count} 个候选 · 高峰延迟 ${ms(l.peak_rtt_p50)}</div>
        </div>`;
      })}
    </div>
  </section>`;
}

function Providers({ data, scene }) {
  const ps = data.providers || [];
  if (!ps.length) return null;
  return html`<section class="card">
    <div class="card-head"><h2>供应商汇总</h2></div>
    <div class="table-wrap"><table>
      <thead><tr><th>供应商</th><th class="num">候选</th><th class="num">有预估</th><th>最佳候选（${SCENE[scene]}）</th><th>评分</th></tr></thead>
      <tbody>${ps.map((p) => {
        const best = scene === 'game' ? p.best_game : p.best_stream;
        return html`<tr>
          <td class="cell-main">${p.provider || html`<span class="muted">未填写供应商</span>`}</td>
          <td class="num">${p.count}</td>
          <td class="num">${p.rated}</td>
          <td>${best ? html`<a href=${'#/candidate/' + best.candidate_id}>${best.name}</a> <${Level} level=${best.level} />` : DASH}</td>
          <td>${best ? html`<${Score} score=${best.score} grade=${best.grade} />` : DASH}</td>
        </tr>`;
      })}</tbody>
    </table></div>
  </section>`;
}

function SmallList({ title, items, scene, note }) {
  if (!items.length) return null;
  return html`<details class="card">
    <summary><b>${title}</b>（${items.length}）${note && html` <span class="small">${note}</span>`}</summary>
    <div class="table-wrap"><table>
      <thead><tr><th>候选</th><th>可信度</th><th class="num">高峰延迟</th><th class="num">高峰丢包</th><th>${SCENE[scene]}评分</th></tr></thead>
      <tbody>${items.map((r) => html`<tr>
        <td>${candidateCell(r)}</td><td><${Level} level=${r.level} /></td>
        <td class="num">${ms(r.peak.rtt_p50)}</td><td class="num">${pct(r.peak.loss_pct)}</td>
        <td>${scene === 'game' ? html`<${Score} score=${r.score_game} grade=${r.grade_game} />` : html`<${Score} score=${r.score_stream} grade=${r.grade_stream} />`}</td>
      </tr>`)}</tbody>
    </table></div>
  </details>`;
}

export function Overview({ ctx }) {
  const { overview, plan, days, scene, setScene } = ctx;
  const res = useLoad(async () => {
    if (!plan) return null;
    const q = query({ days, scene });
    const [ranking, locations] = await Promise.all([
      get(`/api/plans/${plan.id}/ranking${q}`),
      get(`/api/plans/${plan.id}/locations${q}`),
    ]);
    return { ranking, locations };
  }, [plan && plan.id, days, scene], { interval: 60000 });

  return html`
    <${ProbeStrip} overview=${overview} />
    <${Onboarding} overview=${overview} />
    ${plan && html`
      <div class="page-head">
        <h1>${plan.name}</h1>
        <${Seg} label="场景" value=${scene} onChange=${setScene} options=${[['game', '游戏'], ['stream', '直播']]} />
      </div>
      <p class="muted small">
        最近 ${days} 天 · 晚高峰 ${plan.peak_start}:00–${plan.peak_end}:00（${plan.tz}）
        ${res.data && ` · 计算于 ${dateTime(res.data.ranking.generated_at, plan.tz)}，每分钟自动刷新`}
        ${!plan.enabled && ' · 这个方案已停用，探针不会为它测量'}
      </p>
      <${ErrorBox} error=${res.error} />
      ${res.data && html`<div class=${res.loading ? 'loading' : ''}>
        <section class="card">
          <div class="card-head"><h2>中转排名</h2><span class="muted small">只含 A–C 级（有自己的测量数据）的候选</span></div>
          <${RankingTable} items=${res.data.ranking.items} scene=${scene} />
        </section>
        <${Pending} items=${res.data.ranking.pending} scene=${scene} />
        <${Locations} data=${res.data.locations} scene=${scene} />
        <${Providers} data=${res.data.locations} scene=${scene} />
        <${SmallList} title="位置参考点" note="不能购买，只用于位置推荐" items=${res.data.ranking.references} scene=${scene} />
        <${SmallList} title="已淘汰" items=${res.data.ranking.rejected} scene=${scene} />
      </div>`}
      ${!res.data && !res.error && html`<div class="empty">正在计算…</div>`}
    `}
    ${!plan && overview.plans.length === 0 && html`<div class="empty">建好方案后，这里会显示中转排名。</div>`}
  `;
}
