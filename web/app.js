// Entry point: login gate, top bar, hash router (docs/05 section 1).
import { html, render, useState, useEffect, useCallback } from './lib/preact.js';
import { get, getToken, setToken, onUnauthorized } from './lib/api.js';
import { Toasts, useLocal, Seg, ErrorBox } from './lib/ui.js';
import { DAYS } from './lib/fmt.js';
import { themeChanged } from './lib/chart.js';
import { Login } from './pages/login.js';
import { Overview } from './pages/overview.js';
import { CandidatePage } from './pages/candidate.js';
import { Candidates } from './pages/candidates.js';
import { Probes } from './pages/probes.js';
import { Plans } from './pages/plans.js';
import { SettingsPage } from './pages/settings.js';

const NAV = [
  ['overview', '#/', '总览'],
  ['candidates', '#/candidates', '候选中转'],
  ['probes', '#/probes', '探针'],
  ['plans', '#/plans', '方案'],
  ['settings', '#/settings', '设置'],
];

function parseHash() {
  const h = location.hash.replace(/^#/, '') || '/';
  const i = h.indexOf('?');
  const path = i >= 0 ? h.slice(0, i) : h;
  const params = new URLSearchParams(i >= 0 ? h.slice(i + 1) : '');
  const parts = path.split('/').filter(Boolean);
  if (parts[0] === 'candidate' && /^\d+$/.test(parts[1] || '')) return { name: 'candidate', id: Number(parts[1]), params };
  const name = NAV.some(([n]) => n === parts[0]) ? parts[0] : 'overview';
  return { name, params };
}

function applyTheme(t) {
  const root = document.documentElement;
  if (t === 'light' || t === 'dark') root.dataset.theme = t;
  else delete root.dataset.theme;
  themeChanged();
}

const THEME_NEXT = { auto: 'light', light: 'dark', dark: 'auto' };
const THEME_TEXT = { auto: '主题：自动', light: '主题：浅色', dark: '主题：深色' };

function App() {
  const [authed, setAuthed] = useState(!!getToken());
  const [route, setRoute] = useState(parseHash);
  const [theme, setTheme] = useLocal('nettest.theme', 'auto');
  const [planId, setPlanId] = useLocal('nettest.plan', 0);
  const [daysPick, setDays] = useLocal('nettest.days', 0);
  const [scene, setScene] = useLocal('nettest.scene', 'game');
  const [defaultDays, setDefaultDays] = useState(7);
  const [overview, setOverview] = useState(null);
  const [ovErr, setOvErr] = useState(null);

  useEffect(() => {
    onUnauthorized(() => {
      setToken('');
      setAuthed(false);
      setOverview(null);
    });
    const f = () => {
      setRoute(parseHash());
      window.scrollTo(0, 0);
    };
    window.addEventListener('hashchange', f);
    return () => window.removeEventListener('hashchange', f);
  }, []);
  useEffect(() => applyTheme(theme), [theme]);

  const reloadOverview = useCallback(async () => {
    try {
      const o = await get('/api/overview');
      setOverview(o);
      setOvErr(null);
      return o;
    } catch (e) {
      setOvErr(e);
      return null;
    }
  }, []);

  useEffect(() => {
    if (!authed) return undefined;
    reloadOverview();
    get('/api/settings').then((s) => setDefaultDays(s.default_days || 7)).catch(() => {});
    const t = setInterval(() => { if (!document.hidden) reloadOverview(); }, 30000);
    return () => clearInterval(t);
  }, [authed]);

  const plans = (overview && overview.plans) || [];
  const plan = plans.find((p) => p.id === planId) || plans[0] || null;
  useEffect(() => {
    if (plan && plan.id !== planId) setPlanId(plan.id);
  }, [plan && plan.id]);
  const days = DAYS.includes(daysPick) ? daysPick : defaultDays;

  if (!authed) {
    return html`<${Login} onLogin=${() => setAuthed(true)} /><${Toasts} />`;
  }

  const ctx = { overview, reloadOverview, plans, plan, days, scene, setScene, route, setDefaultDays };
  let page;
  if (!overview) {
    page = ovErr ? html`<${ErrorBox} error=${ovErr} />` : html`<div class="empty">正在加载…</div>`;
  } else {
    switch (route.name) {
      case 'candidate': page = html`<${CandidatePage} key=${route.id} id=${route.id} ctx=${ctx} />`; break;
      case 'candidates': page = html`<${Candidates} ctx=${ctx} />`; break;
      case 'probes': page = html`<${Probes} ctx=${ctx} />`; break;
      case 'plans': page = html`<${Plans} ctx=${ctx} />`; break;
      case 'settings': page = html`<${SettingsPage} ctx=${ctx} />`; break;
      default: page = html`<${Overview} ctx=${ctx} />`;
    }
  }
  const active = route.name === 'candidate' ? 'overview' : route.name;
  const showPlanControls = route.name === 'overview' || route.name === 'candidate';

  return html`
    <header class="topbar">
      <div class="topbar-inner">
        <a class="brand" href="#/">nettest<small>中转线路测评</small></a>
        <nav class="nav" aria-label="导航">
          ${NAV.map(([n, href, text]) => html`<a href=${href} class=${n === active ? 'active' : ''} aria-current=${n === active ? 'page' : undefined}>${text}</a>`)}
        </nav>
        <select class="nav-select" aria-label="导航" value=${active} onChange=${(e) => { location.hash = NAV.find(([n]) => n === e.target.value)[1]; }}>
          ${NAV.map(([n, , text]) => html`<option value=${n}>${text}</option>`)}
        </select>
        <div class="controls">
          ${showPlanControls && plans.length > 0 && html`<div class="plan-controls">
            <select aria-label="方案" value=${plan ? plan.id : ''} onChange=${(e) => setPlanId(Number(e.target.value))}>
              ${plans.map((p) => html`<option value=${p.id}>${p.name}${p.enabled ? '' : '（已停用）'}</option>`)}
            </select>
            <${Seg} label="时间窗口" value=${days} onChange=${setDays} options=${DAYS.map((d) => [d, d + ' 天'])} />
          </div>`}
          <div class="account">
            <button type="button" class="small" onClick=${() => setTheme(THEME_NEXT[theme] || 'auto')} title="切换浅色/深色">${THEME_TEXT[theme] || THEME_TEXT.auto}</button>
            <button type="button" class="small" onClick=${() => { setToken(''); setAuthed(false); setOverview(null); }}>退出</button>
          </div>
        </div>
      </div>
    </header>
    <main>${page}</main>
    <${Toasts} />`;
}

render(html`<${App} />`, document.getElementById('app'));
