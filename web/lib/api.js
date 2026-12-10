// HTTP access to the hub API (docs/04 section 3). Every call carries the
// admin token kept in localStorage; a 401 sends the user back to login.

const TOKEN_KEY = 'nettest.token';

export function getToken() {
  try { return localStorage.getItem(TOKEN_KEY) || ''; } catch { return ''; }
}

export function setToken(t) {
  try {
    if (t) localStorage.setItem(TOKEN_KEY, t);
    else localStorage.removeItem(TOKEN_KEY);
  } catch { /* storage disabled */ }
}

export class ApiError extends Error {
  constructor(status, message) {
    super(message);
    this.status = status;
  }
}

let unauthorized = () => {};
export function onUnauthorized(fn) { unauthorized = fn; }

function headers(json) {
  const h = { Authorization: 'Bearer ' + getToken() };
  if (json) h['Content-Type'] = 'application/json';
  return h;
}

async function fail(res) {
  if (res.status === 401) {
    unauthorized();
    return new ApiError(401, '管理令牌无效或已经重置，请重新登录');
  }
  let msg = '';
  try { msg = (await res.json()).error || ''; } catch { /* not JSON */ }
  return new ApiError(res.status, msg || `请求失败（HTTP ${res.status}）`);
}

export async function api(method, path, body) {
  let res;
  try {
    res = await fetch(path, {
      method,
      headers: headers(body !== undefined),
      body: body !== undefined ? JSON.stringify(body) : undefined,
      cache: 'no-store',
    });
  } catch (e) {
    throw new ApiError(0, '无法连接汇总端：' + (e && e.message ? e.message : e));
  }
  if (!res.ok) throw await fail(res);
  const text = await res.text();
  if (!text) return null;
  try { return JSON.parse(text); } catch { throw new ApiError(res.status, '汇总端返回的数据格式错误'); }
}

export const get = (path) => api('GET', path);
export const post = (path, body) => api('POST', path, body === undefined ? {} : body);
export const put = (path, body) => api('PUT', path, body);
export const del = (path) => api('DELETE', path);

// stream posts body and calls onLine for every JSON line of the reply
// (used by the SSH deploy, which reports its progress line by line).
export async function stream(path, body, onLine) {
  let res;
  try {
    res = await fetch(path, { method: 'POST', headers: headers(true), body: JSON.stringify(body), cache: 'no-store' });
  } catch (e) {
    throw new ApiError(0, '无法连接汇总端：' + (e && e.message ? e.message : e));
  }
  if (!res.ok) throw await fail(res);
  const reader = res.body.getReader();
  const dec = new TextDecoder();
  let buf = '';
  for (;;) {
    const { value, done } = await reader.read();
    if (value) buf += dec.decode(value, { stream: true });
    let i;
    while ((i = buf.indexOf('\n')) >= 0) {
      const line = buf.slice(0, i).trim();
      buf = buf.slice(i + 1);
      if (line) {
        try { onLine(JSON.parse(line)); } catch { onLine({ log: line }); }
      }
    }
    if (done) break;
  }
  if (buf.trim()) {
    try { onLine(JSON.parse(buf)); } catch { onLine({ log: buf }); }
  }
}

// query builds "?a=1&b=2" from the defined values of obj.
export function query(obj) {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(obj)) {
    if (v !== undefined && v !== null && v !== '') p.set(k, String(v));
  }
  const s = p.toString();
  return s ? '?' + s : '';
}
