// Charts. Time series use uPlot (canvas); the 24-hour profile is plain SVG.
//
// Palette (validated for CVD separation in light and dark mode, see the
// --s1/--s2/--s3 roles in style.css): 全程 = slot 1 (blue), 第一段 =
// slot 2 (orange), 第二段 = slot 3 (aqua). Color follows the entity in
// every chart. Two light-mode slots sit below 3:1 contrast, so every chart
// has a table view, and identity is also given by the legend keys.
import uPlot from '../vendor/uPlot.esm.js';
import { html, useState, useEffect, useRef, useMemo } from './preact.js';
import { DASH } from './fmt.js';

// ---- theme ----
let themeVersion = 0;
const themeSubs = new Set();
export function themeChanged() {
  themeVersion++;
  themeSubs.forEach((f) => f(themeVersion));
}
if (window.matchMedia) {
  const mq = window.matchMedia('(prefers-color-scheme: dark)');
  if (mq.addEventListener) mq.addEventListener('change', themeChanged);
}
function useTheme() {
  const [v, setV] = useState(themeVersion);
  useEffect(() => {
    themeSubs.add(setV);
    return () => themeSubs.delete(setV);
  }, []);
  return v;
}
function cssVar(name) {
  return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
}
function alpha(color, a) {
  const m = /^#([0-9a-f]{6})$/i.exec(color);
  if (!m) return color;
  const n = parseInt(m[1], 16);
  return `rgba(${(n >> 16) & 255},${(n >> 8) & 255},${n & 255},${a})`;
}

export function useWidth(ref) {
  const [w, setW] = useState(0);
  useEffect(() => {
    if (!ref.current) return undefined;
    setW(ref.current.clientWidth);
    const ro = new ResizeObserver((es) => setW(Math.floor(es[0].contentRect.width)));
    ro.observe(ref.current);
    return () => ro.disconnect();
  }, []);
  return w;
}

// ---- time-zone helpers ----
const partsCache = new Map();
function partsFmt(tz) {
  let f = partsCache.get(tz);
  if (!f) {
    try {
      f = new Intl.DateTimeFormat('en-US', { timeZone: tz || undefined, hourCycle: 'h23', year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric' });
    } catch {
      f = new Intl.DateTimeFormat('en-US', { hourCycle: 'h23', year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric' });
    }
    partsCache.set(tz, f);
  }
  return f;
}
export function tzParts(ts, tz) {
  const o = {};
  for (const p of partsFmt(tz).formatToParts(new Date(ts * 1000))) o[p.type] = p.value;
  return { y: +o.year, mo: +o.month, d: +o.day, h: +o.hour % 24, mi: +o.minute };
}
const pad = (n) => String(n).padStart(2, '0');
export function fmtStamp(ts, tz) {
  const p = tzParts(ts, tz);
  return `${p.mo}月${p.d}日 ${pad(p.h)}:${pad(p.mi)}`;
}
export function isPeakHour(h, ps, pe) {
  return ps < pe ? h >= ps && h < pe : h >= ps || h < pe;
}

// peakRuns merges the buckets that fall in peak hours into [from, to) runs.
function peakRuns(ts, step, tz, peak) {
  if (!peak || !ts.length) return [];
  const runs = [];
  let cur = null;
  for (const t of ts) {
    const on = isPeakHour(tzParts(t, tz).h, peak.start, peak.end);
    if (on) {
      if (cur && cur[1] === t) cur[1] = t + step;
      else runs.push((cur = [t, t + step]));
    } else cur = null;
  }
  return runs;
}

// ---- zoom sync between charts of one group ----
const groups = new Map();
function joinGroup(key, u) {
  if (!key) return () => {};
  if (!groups.has(key)) groups.set(key, new Set());
  groups.get(key).add(u);
  return () => groups.get(key).delete(u);
}
let syncing = false;
function propagateX(key, src) {
  if (!key || syncing) return;
  syncing = true;
  const { min, max } = src.scales.x;
  for (const u of groups.get(key) || []) {
    if (u !== src) u.setScale('x', { min, max });
  }
  syncing = false;
}

// TimeChart draws one or more series over time with one y axis.
//   series: [{label, values, color: '--s1'}]
export function TimeChart({ ts, step = 60, series, fmt, height = 220, tz, peak, syncKey, area, yZero }) {
  const wrap = useRef(null);
  const theme = useTheme();
  const runs = useMemo(() => peakRuns(ts || [], step, tz, peak), [ts, step, tz, peak && peak.start, peak && peak.end]);
  const empty = !ts || !ts.length || series.every((s) => s.values.every((v) => v === null || v === undefined));

  useEffect(() => {
    if (empty || !wrap.current) return undefined;
    const colors = series.map((s) => cssVar(s.color));
    const text2 = cssVar('--text-2');
    const grid = cssVar('--grid');
    const axis = cssVar('--axis');
    const band = cssVar('--band');
    const surface = cssVar('--surface');
    const font = '11px ' + cssVar('--font');
    const tip = document.createElement('div');
    tip.className = 'tooltip';
    tip.style.display = 'none';

    const xValues = (u, splits, _ax, _space, incr) => splits.map((t) => {
      if (t === null) return '';
      const p = tzParts(t, tz);
      if (incr >= 86400 || (p.h === 0 && p.mi === 0)) return `${p.mo}月${p.d}日`;
      return `${pad(p.h)}:${pad(p.mi)}`;
    });
    const opts = {
      width: wrap.current.clientWidth,
      height,
      tzDate: (t) => uPlot.tzDate(new Date(t * 1000), tz || Intl.DateTimeFormat().resolvedOptions().timeZone),
      legend: { show: false },
      padding: [8, 8, 0, 0],
      cursor: {
        sync: syncKey ? { key: syncKey, scales: ['x', null] } : undefined,
        points: { size: 8, width: 2, stroke: () => surface, fill: (u, i) => colors[i - 1] },
        drag: { x: true, y: false, setScale: true },
        y: false,
      },
      scales: {
        x: { time: true },
        y: {
          range: (u, min, max) => {
            if (min === null || max === null) return [0, 1];
            if (yZero) return [0, max > 0 ? max * 1.1 : 1];
            const [a, b] = uPlot.rangeNum(min, max, 0.1, true);
            return [Math.max(0, a), b];
          },
        },
      },
      axes: [
        { stroke: text2, font, grid: { stroke: grid, width: 1 }, ticks: { stroke: axis, width: 1, size: 4 }, values: xValues, space: 70 },
        { stroke: text2, font, grid: { stroke: grid, width: 1 }, ticks: { show: false }, size: 48, values: (u, s) => s.map((v) => (v === null ? '' : String(+v.toFixed(2)))) },
      ],
      series: [
        {},
        ...series.map((s, i) => ({
          label: s.label,
          stroke: colors[i],
          width: 2,
          fill: area ? alpha(colors[i], 0.1) : undefined,
          points: { show: false },
          spanGaps: false,
        })),
      ],
      hooks: {
        drawClear: [
          (u) => {
            if (!runs.length) return;
            const { ctx, bbox } = u;
            ctx.save();
            ctx.fillStyle = band;
            for (const [a, b] of runs) {
              const x0 = Math.max(bbox.left, u.valToPos(a, 'x', true));
              const x1 = Math.min(bbox.left + bbox.width, u.valToPos(b, 'x', true));
              if (x1 > x0) ctx.fillRect(x0, bbox.top, x1 - x0, bbox.height);
            }
            ctx.restore();
          },
        ],
        setCursor: [
          (u) => {
            const i = u.cursor.idx;
            if (i === null || i === undefined || u.cursor.left < 0) {
              tip.style.display = 'none';
              return;
            }
            tip.textContent = '';
            const head = document.createElement('div');
            head.className = 'tt-time';
            head.textContent = fmtStamp(u.data[0][i], tz) + (step > 60 ? `（${step / 60} 分钟）` : '');
            tip.appendChild(head);
            series.forEach((s, k) => {
              const row = document.createElement('div');
              row.className = 'tt-row';
              const key = document.createElement('i');
              key.className = 'tt-key';
              key.style.background = colors[k];
              const val = document.createElement('b');
              val.textContent = fmt(u.data[k + 1][i]);
              const name = document.createElement('span');
              name.textContent = s.label;
              row.append(key, val, name);
              tip.appendChild(row);
            });
            tip.style.display = 'block';
            const over = u.over;
            const w = tip.offsetWidth;
            let left = u.cursor.left + 14;
            if (left + w > over.clientWidth) left = u.cursor.left - w - 14;
            tip.style.left = Math.max(0, left) + 'px';
            tip.style.top = Math.max(0, Math.min(u.cursor.top - 10, over.clientHeight - tip.offsetHeight)) + 'px';
          },
        ],
        setScale: [(u, key) => { if (key === 'x') propagateX(syncKey, u); }],
      },
    };
    const data = [ts, ...series.map((s) => s.values)];
    const u = new uPlot(opts, data, wrap.current);
    u.over.appendChild(tip);
    u.over.addEventListener('mouseleave', () => { tip.style.display = 'none'; });
    const leave = joinGroup(syncKey, u);
    const ro = new ResizeObserver(() => {
      if (wrap.current && wrap.current.clientWidth !== u.width) u.setSize({ width: wrap.current.clientWidth, height });
    });
    ro.observe(wrap.current);
    return () => {
      ro.disconnect();
      leave();
      u.destroy();
    };
  }, [ts, series, theme, height, tz, runs, empty]);

  if (empty) return html`<div class="chart-empty" style=${{ height: height + 'px' }}>这个时间窗口里还没有数据</div>`;
  return html`<div class="chart" ref=${wrap} role="img" aria-label=${series.map((s) => s.label).join('、') + '随时间的变化'}></div>`;
}

export function Legend({ items, peak }) {
  return html`<div class="legend">
    ${items.map((it) => html`<span class="key"><i class=${it.box ? 'box' : 'line'} style=${{ background: `var(${it.color})` }}></i>${it.label}</span>`)}
    ${peak && html`<span class="key"><i class="band"></i>高峰时段</span>`}
  </div>`;
}

// ChartCard wraps a chart with its title and a table view.
export function ChartCard({ title, sub, legend, children, table }) {
  const [asTable, setAsTable] = useState(false);
  return html`<section class="card chart-card">
    <div class="card-head">
      <h2>${title}${sub && html` <span class="muted small">${sub}</span>`}</h2>
      ${table && html`<button type="button" class="small" aria-pressed=${asTable} onClick=${() => setAsTable(!asTable)}>${asTable ? '看图表' : '看表格'}</button>`}
    </div>
    ${!asTable && legend}
    ${asTable ? table() : children}
  </section>`;
}

// HourBars is a column chart of one metric by hour of day (0–23), with the
// peak hours shaded. Bars are at most 24 px wide with a rounded data end.
export function HourBars({ hours, metric, fmt, color = '--s1', height = 160, label }) {
  const ref = useRef(null);
  const width = useWidth(ref);
  const [hover, setHover] = useState(null);
  const vals = hours.map((h) => h[metric]);
  const max = Math.max(0, ...vals.filter((v) => v !== null && v !== undefined));
  const top = 8;
  const bottom = 20;
  const left = 44;
  const plotH = height - top - bottom;
  const plotW = Math.max(0, width - left - 4);
  const bandW = plotW / 24;
  const barW = Math.min(24, Math.max(4, bandW * 0.62));
  const ticks = niceTicks(max);
  const yMax = ticks[ticks.length - 1] || 1;
  const y = (v) => top + plotH - (v / yMax) * plotH;
  const none = vals.every((v) => v === null || v === undefined);

  return html`<div class="hour-chart chart" ref=${ref}>
    ${none
      ? html`<div class="chart-empty" style=${{ height: height + 'px' }}>还没有数据</div>`
      : width > 0 && html`<svg height=${height} role="img" aria-label=${label + '，按 0–23 点分布'}>
      ${hours.map((h, i) => h.peak && html`<rect x=${left + i * bandW} y=${top} width=${bandW} height=${plotH} style="fill: var(--band)" />`)}
      ${ticks.map((t) => html`<g>
        <line x1=${left} x2=${left + plotW} y1=${y(t)} y2=${y(t)} style="stroke: var(--grid)" stroke-width="1" />
        <text x=${left - 6} y=${y(t) + 4} text-anchor="end">${+t.toFixed(2)}</text>
      </g>`)}
      <line x1=${left} x2=${left + plotW} y1=${top + plotH} y2=${top + plotH} style="stroke: var(--axis)" stroke-width="1" />
      ${hours.map((h, i) => {
        const v = h[metric];
        const cx = left + i * bandW + bandW / 2;
        const has = v !== null && v !== undefined;
        const by = has ? y(v) : top + plotH;
        const bh = top + plotH - by;
        const r = Math.min(4, barW / 2, bh);
        const x0 = cx - barW / 2;
        const path = has && bh > 0
          ? `M${x0},${top + plotH} V${by + r} Q${x0},${by} ${x0 + r},${by} H${x0 + barW - r} Q${x0 + barW},${by} ${x0 + barW},${by + r} V${top + plotH} Z`
          : '';
        return html`<g>
          ${path && html`<path class=${'bar' + (hover === i ? ' hl' : '')} d=${path} style=${`fill: var(${color})`} />`}
          ${(bandW >= 22 || i % 3 === 0) && html`<text x=${cx} y=${height - 5} text-anchor="middle">${i}</text>`}
          <rect x=${left + i * bandW} y=${top} width=${bandW} height=${plotH} fill="transparent" tabindex="0"
            aria-label=${`${i} 点：${has ? fmt(v) : '没有数据'}`}
            onMouseEnter=${() => setHover(i)} onMouseLeave=${() => setHover(null)}
            onFocus=${() => setHover(i)} onBlur=${() => setHover(null)} />
        </g>`;
      })}
    </svg>`}
    ${hover !== null && !none && html`<div class="tooltip" style=${{ left: Math.min(Math.max(0, left + hover * bandW + bandW / 2 - 70), Math.max(0, width - 150)) + 'px', top: '0px' }}>
      <div class="tt-time">${pad(hover)}:00–${pad((hover + 1) % 24)}:00${hours[hover].peak ? '（高峰）' : ''}</div>
      <div class="tt-row"><i class="tt-key box" style=${{ background: `var(${color})` }}></i><b>${fmt(hours[hover][metric])}</b><span>${label}</span></div>
      <div class="tt-row"><span>${hours[hover].minutes} 分钟数据</span></div>
    </div>`}
  </div>`;
}

function niceTicks(max) {
  if (!(max > 0)) return [0, 1];
  const raw = max / 4;
  const mag = Math.pow(10, Math.floor(Math.log10(raw)));
  const step = [1, 2, 2.5, 5, 10].map((m) => m * mag).find((s) => s >= raw);
  const out = [];
  for (let v = 0; v <= max + step * 0.999; v += step) out.push(+v.toFixed(6));
  if (out[out.length - 1] < max) out.push(+(out[out.length - 1] + step).toFixed(6));
  return out;
}

// SeriesTable is the table view of a time series.
export function SeriesTable({ ts, cols, tz }) {
  const rows = [];
  for (let i = ts.length - 1; i >= 0; i--) {
    if (cols.some((c) => c.values[i] !== null && c.values[i] !== undefined)) rows.push(i);
  }
  return html`<div class="table-wrap" style="max-height: 360px; overflow-y: auto">
    <table>
      <thead><tr><th>时间</th>${cols.map((c) => html`<th class="num">${c.label}</th>`)}</tr></thead>
      <tbody>${rows.map((i) => html`<tr><td class="num">${fmtStamp(ts[i], tz)}</td>${cols.map((c) => html`<td class="num">${c.fmt(c.values[i])}</td>`)}</tr>`)}</tbody>
    </table>
    ${!rows.length && html`<div class="empty">${DASH}</div>`}
  </div>`;
}
