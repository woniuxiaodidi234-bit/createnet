// Formatting helpers and the Chinese labels of enum values. Missing values
// show as "—", never as 0 (docs/05 section 1).

export const DASH = '—';

const isNum = (v) => typeof v === 'number' && Number.isFinite(v);

export function num(v, digits = 0) {
  return isNum(v) ? v.toFixed(digits) : DASH;
}

// ms formats a latency or jitter in milliseconds.
export function ms(v) {
  if (!isNum(v)) return DASH;
  const d = v < 10 ? 2 : v < 100 ? 1 : 0;
  return v.toFixed(d) + ' ms';
}

// msPlain is ms without the unit, for dense tables with a unit header.
export function msPlain(v) {
  if (!isNum(v)) return DASH;
  return v.toFixed(v < 10 ? 2 : v < 100 ? 1 : 0);
}

export function pct(v) {
  if (!isNum(v)) return DASH;
  if (v === 0) return '0%';
  const d = v < 1 ? 2 : v < 10 ? 1 : 0;
  return v.toFixed(d) + '%';
}

export function perHour(v) {
  return isNum(v) ? v.toFixed(v < 10 ? 1 : 0) + ' 次/小时' : DASH;
}

export function mbps(v) {
  return isNum(v) ? (v < 10 ? v.toFixed(2) : v < 100 ? v.toFixed(1) : v.toFixed(0)) + ' Mbps' : DASH;
}

export function minutes(v) {
  if (!isNum(v) || v <= 0) return DASH;
  if (v < 60) return v + ' 分钟';
  if (v < 1440) return (v / 60).toFixed(1) + ' 小时';
  return (v / 1440).toFixed(1) + ' 天';
}

export function bytes(v) {
  if (!isNum(v)) return DASH;
  if (v < 1024) return v + ' B';
  if (v < 1 << 20) return (v / 1024).toFixed(1) + ' KB';
  return (v / (1 << 20)).toFixed(1) + ' MB';
}

export function ago(ts, now = Date.now() / 1000) {
  if (!ts) return '从未';
  const d = Math.max(0, Math.round(now - ts));
  if (d < 10) return '刚刚';
  if (d < 60) return d + ' 秒前';
  if (d < 3600) return Math.floor(d / 60) + ' 分钟前';
  if (d < 86400) return Math.floor(d / 3600) + ' 小时前';
  return Math.floor(d / 86400) + ' 天前';
}

const dtfCache = new Map();
function dtf(tz, opts) {
  const key = tz + JSON.stringify(opts);
  let f = dtfCache.get(key);
  if (!f) {
    try {
      f = new Intl.DateTimeFormat('zh-CN', { timeZone: tz || undefined, hour12: false, ...opts });
    } catch {
      f = new Intl.DateTimeFormat('zh-CN', { hour12: false, ...opts });
    }
    dtfCache.set(key, f);
  }
  return f;
}

// dateTime formats a UTC Unix time in the plan's time zone.
export function dateTime(ts, tz) {
  if (!ts) return DASH;
  return dtf(tz, { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }).format(new Date(ts * 1000));
}

export function shortTime(ts, tz) {
  if (!ts) return DASH;
  return dtf(tz, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }).format(new Date(ts * 1000));
}

export const ROLE = { origin: '本地', landing: '落地', relay: '中转' };
export const ROLE_LONG = { origin: '本地（起点）', landing: '落地', relay: '中转' };
export const TYPE = { private_line: '专线', optimized: '优化线路 VPS', vps: '普通 VPS', nat: 'NAT 机', reference: '位置参考点' };
export const TYPE_SHORT = { private_line: '专线', optimized: '优化 VPS', vps: 'VPS', nat: 'NAT', reference: '参考点' };
export const STATUS = { watching: '观察中', trial: '验收中', active: '使用中', rejected: '已淘汰' };
export const SIDE = { both: '两段都测', entry: '仅入口', exit: '仅出口' };
export const EVIDENCE = { B: 'B 测试 IP/试用', C: 'C 同机房参考' };
export const METHOD = { icmp: 'ICMP', tcp: 'TCP', udp: 'UDP' };
export const LEVEL_TEXT = {
  A: 'A 实测（中转探针）',
  B: 'B 测试 IP',
  C: 'C 同机房参考',
  D: 'D 借用同类数据',
  E: 'E 没有数据',
};
export const MODE = { fwd: '经转发端口实测', legs: '两段合成', peers: '借用同类候选' };
export const SCENE = { game: '游戏', stream: '直播' };
export const JOB_STATUS = { pending: '等待中', running: '执行中', done: '完成', failed: '失败' };
export const UDP = { '': '未知', yes: '支持', no: '不支持' };
export const ICMP_CAP = { raw: '原始套接字', udp: '非特权 ICMP', win: 'Windows ICMP', none: '不可用' };

export const DAYS = [1, 3, 7, 14, 30];

export function label(map, v) {
  return (map && map[v]) || v || DASH;
}

export function hostPort(host, port) {
  if (!host) return DASH;
  const h = host.includes(':') ? `[${host}]` : host;
  return port ? `${h}:${port}` : h;
}

// clamp keeps a number inside [lo, hi].
export function clamp(v, lo, hi) {
  return Math.min(hi, Math.max(lo, v));
}
