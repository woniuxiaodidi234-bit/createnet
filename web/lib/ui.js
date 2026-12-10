// Shared UI pieces: badges, modal, form fields, toasts, copy button and
// data-loading hooks.
import { html, useState, useEffect, useRef, useCallback } from './preact.js';
import { LEVEL_TEXT, DASH } from './fmt.js';

export function Level({ level }) {
  if (!level) return html`<span class="muted">${DASH}</span>`;
  return html`<span class=${'badge lv-' + level} title=${'可信度 ' + (LEVEL_TEXT[level] || level)}>${level}</span>`;
}

// Score shows a score with its grade; the grade word carries the meaning,
// the color only supports it.
export function Score({ score, grade }) {
  if (score === null || score === undefined) return html`<span class="muted">${DASH}</span>`;
  return html`<span class="score"><b>${Math.round(score)}</b><span class=${'badge grade grade-' + grade}>${grade}</span></span>`;
}

export function Status({ kind, children, title }) {
  return html`<span class=${'status ' + kind} title=${title}>${children}</span>`;
}

export function Notice({ kind = '', children }) {
  return html`<div class=${'notice ' + kind} role=${kind === 'error' ? 'alert' : undefined}>${children}</div>`;
}

export function ErrorBox({ error }) {
  if (!error) return null;
  return html`<${Notice} kind="error">${String(error.message || error)}<//>`;
}

export function Seg({ value, options, onChange, label }) {
  return html`<div class="seg" role="group" aria-label=${label}>
    ${options.map(
      ([v, text]) => html`<button type="button" class=${v === value ? 'on' : ''} aria-pressed=${v === value}
        onClick=${() => onChange(v)}>${text}</button>`,
    )}
  </div>`;
}

export function Modal({ title, onClose, wide, children, foot }) {
  const box = useRef(null);
  useEffect(() => {
    const onKey = (e) => { if (e.key === 'Escape') onClose(); };
    document.addEventListener('keydown', onKey);
    const first = box.current && box.current.querySelector('input, select, textarea');
    if (first) first.focus();
    return () => document.removeEventListener('keydown', onKey);
  }, []);
  return html`<div class="modal-back" onMouseDown=${(e) => { if (e.target === e.currentTarget) onClose(); }}>
    <div class=${'modal' + (wide ? ' wide' : '')} role="dialog" aria-modal="true" aria-label=${title} ref=${box}>
      <div class="modal-head"><h2>${title}</h2><button type="button" class="small" onClick=${onClose} aria-label="关闭">关闭</button></div>
      ${children}
      ${foot && html`<div class="modal-foot">${foot}</div>`}
    </div>
  </div>`;
}

export function Field({ label, error, hint, full, children }) {
  return html`<label class=${'field' + (full ? ' full' : '')}>
    <span>${label}</span>
    ${children}
    ${error && html`<div class="field-error">${error}</div>`}
    ${!error && hint && html`<div class="hint">${hint}</div>`}
  </label>`;
}

// ---- toasts ----
let toastList = [];
const toastSubs = new Set();
let toastSeq = 0;

export function toast(message, kind = '') {
  const id = ++toastSeq;
  toastList = [...toastList, { id, message, kind }];
  toastSubs.forEach((f) => f(toastList));
  setTimeout(() => {
    toastList = toastList.filter((t) => t.id !== id);
    toastSubs.forEach((f) => f(toastList));
  }, kind === 'error' ? 6000 : 3000);
}

export function Toasts() {
  const [list, setList] = useState(toastList);
  useEffect(() => {
    toastSubs.add(setList);
    return () => toastSubs.delete(setList);
  }, []);
  return html`<div class="toasts" aria-live="polite">
    ${list.map((t) => html`<div key=${t.id} class=${'toast ' + t.kind}>${t.message}</div>`)}
  </div>`;
}

async function copyText(text) {
  if (navigator.clipboard && window.isSecureContext) {
    await navigator.clipboard.writeText(text);
    return;
  }
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.setAttribute('readonly', '');
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  document.body.appendChild(ta);
  ta.select();
  const ok = document.execCommand('copy');
  document.body.removeChild(ta);
  if (!ok) throw new Error('浏览器不允许复制');
}

export function CopyButton({ text, label = '复制' }) {
  const [done, setDone] = useState(false);
  const onClick = async () => {
    try {
      await copyText(text);
      setDone(true);
      setTimeout(() => setDone(false), 1500);
    } catch (e) {
      toast('复制失败：' + e.message, 'error');
    }
  };
  return html`<button type="button" class="small copy" onClick=${onClick}>${done ? '已复制' : label}</button>`;
}

export function Code({ text }) {
  return html`<div class="code-row"><pre class="code">${text}</pre><${CopyButton} text=${text} /></div>`;
}

// useLoad runs fetcher when deps change and on reload(); the previous data
// stays while a reload is in flight so the page does not jump.
export function useLoad(fetcher, deps, { interval = 0 } = {}) {
  const [state, setState] = useState({ data: null, error: null, loading: true });
  const seq = useRef(0);
  const load = useCallback(async () => {
    const my = ++seq.current;
    setState((s) => ({ ...s, loading: true }));
    try {
      const data = await fetcher();
      if (my === seq.current) setState({ data, error: null, loading: false });
    } catch (error) {
      if (my === seq.current) setState((s) => ({ data: s.data, error, loading: false }));
    }
  }, deps);
  useEffect(() => {
    load();
    if (!interval) return undefined;
    const t = setInterval(() => { if (!document.hidden) load(); }, interval);
    return () => clearInterval(t);
  }, [load, interval]);
  return { ...state, reload: load };
}

// useForm keeps form values with per-field errors.
export function useForm(initial) {
  const [values, setValues] = useState(initial);
  const [errors, setErrors] = useState({});
  const set = (k) => (e) => {
    const t = e.target;
    const v = t.type === 'checkbox' ? t.checked : t.value;
    setValues((s) => ({ ...s, [k]: v }));
    setErrors((s) => (s[k] ? { ...s, [k]: undefined } : s));
  };
  return { values, setValues, errors, setErrors, set };
}

export function confirmDo(message, fn) {
  if (window.confirm(message)) fn();
}

// localState is useState backed by localStorage.
export function useLocal(key, initial) {
  const [v, setV] = useState(() => {
    try {
      const s = localStorage.getItem(key);
      return s === null ? initial : JSON.parse(s);
    } catch { return initial; }
  });
  const set = (nv) => {
    setV(nv);
    try { localStorage.setItem(key, JSON.stringify(nv)); } catch { /* ignore */ }
  };
  return [v, set];
}
