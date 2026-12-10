import { html, useState } from '../lib/preact.js';
import { get, setToken } from '../lib/api.js';
import { ErrorBox } from '../lib/ui.js';

export function Login({ onLogin }) {
  const [token, setTok] = useState('');
  const [err, setErr] = useState(null);
  const [busy, setBusy] = useState(false);
  const submit = async (e) => {
    e.preventDefault();
    const t = token.trim();
    if (!t) {
      setErr(new Error('请输入管理令牌'));
      return;
    }
    setBusy(true);
    setToken(t);
    try {
      await get('/api/overview');
      onLogin();
    } catch (e2) {
      setToken('');
      setErr(e2.status === 401 ? new Error('令牌不正确') : e2);
    }
    setBusy(false);
  };
  return html`<main>
    <form class="card login" onSubmit=${submit}>
      <h1>nettest</h1>
      <p class="muted">中转线路测评 · 请输入管理令牌</p>
      <div class="spacer"></div>
      <${ErrorBox} error=${err} />
      <label class="field">
        <span>管理令牌</span>
        <input type="password" autocomplete="current-password" value=${token} onInput=${(e) => setTok(e.target.value)} placeholder="48 位十六进制字符" />
      </label>
      <div class="spacer"></div>
      <button class="primary" type="submit" disabled=${busy} style="width: 100%">${busy ? '正在验证…' : '进入'}</button>
      <p class="hint" style="margin-top: 12px">
        令牌保存在汇总端数据目录的 <code>admin_token</code> 文件里，首次启动时也会打印在日志中。
        忘记了可以在汇总端运行 <code>nettest hub reset-token</code> 重新生成。令牌只保存在这个浏览器里。
      </p>
    </form>
  </main>`;
}
