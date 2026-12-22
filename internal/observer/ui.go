package observer

import (
	"encoding/json"
	"fmt"
	"html"
	"strings"
)

func renderStatusHTML(snap StateSnapshot) string {
	initJSON, _ := json.Marshal(snap)
	// Prevent accidental </script> termination in embedded JSON.
	safeJSON := strings.ReplaceAll(string(initJSON), "</", `<\/`)

	// Server-side fallback summary (JS immediately upgrades with local timezone & 5s live polling).
	heroTitle := "💬 还没有检测记录"
	heroClass := "neutral"
	switch snap.OverallVerdict {
	case VerdictNormal:
		if snap.RecoveredAt != "" {
			heroTitle = "🟢 已重新观察到安全缓冲"
		} else {
			heroTitle = "🟢 已观察到安全缓冲"
		}
		heroClass = "ok"
	case VerdictSuspect:
		heroTitle = "待观察 · 本轮缺少信号"
		heroClass = "warn"
	case VerdictSignalMissing:
		heroTitle = "⚠️ 连续缺少安全缓冲信号"
		heroClass = "warn"
	case VerdictModelMismatch:
		heroTitle = "⚠️ 上游模型名称不一致"
		heroClass = "warn"
	case VerdictDisabled:
		heroTitle = "安全缓冲已关闭"
		heroClass = "info"
	case VerdictUnverifiedRelay:
		heroTitle = "检测信息不足"
		heroClass = "purple"
	case VerdictUnsupportedEndpoint:
		heroTitle = "官方 API 不适用"
		heroClass = "info"
	default:
		if snap.Retesting {
			heroTitle = "🔍 等待复测中…"
			heroClass = "info"
		}
	}

	if snap.Stale {
		heroTitle, heroClass = "历史记录 · 等待新对话", "neutral"
	}
	if snap.EffortIssue != "" {
		heroTitle, heroClass = "推理参数不兼容", "warn"
		snap.OverallSummary = snap.EffortIssue
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Codex 降智检测</title>
<style>
  :root{
    --bg:#f5f7fa;--card:#ffffff;--border:#e5e7eb;--row-border:#f3f4f6;
    --text:#111827;--text-2:#1f2937;--text-3:#374151;--muted:#6b7280;
    --pill-bg:rgba(255,255,255,.78);--pill-border:rgba(0,0,0,.07);--pill-text:#4b5563;
    --btn-bg:#ffffff;--btn-border:#d1d5db;--btn-text:#111827;--btn-hover:#f3f4f6;
    --btn-primary-bg:#111827;--btn-primary-text:#ffffff;--btn-primary-hover:#1f2937;
    --alert-bg:rgba(255,255,255,.85);--alert-border:rgba(0,0,0,.08);--alert-text:#92400e;
    --ok-bg:#ecfdf5;--ok-border:#a7f3d0;
    --warn-bg:#fffbeb;--warn-border:#fde68a;
    --bad-bg:#fef2f2;--bad-border:#fecaca;
    --info-bg:#eff6ff;--info-border:#bfdbfe;
    --purple-bg:#f5f3ff;--purple-border:#ddd6fe;
    --tag-ok-bg:#d1fae5;--tag-ok-text:#065f46;
    --tag-bad-bg:#fee2e2;--tag-bad-text:#991b1b;
    --tag-purple-bg:#ede9fe;--tag-purple-text:#5b21b6;
    --tag-muted-bg:#f3f4f6;--tag-muted-text:#6b7280;
    --toast-bg:#111827;--toast-text:#ffffff;
  }
  @media (prefers-color-scheme: dark) {
    :root{
      --bg:#0f1117;--card:#181b23;--border:#2a2f3d;--row-border:#232836;
      --text:#f3f4f6;--text-2:#e5e7eb;--text-3:#d1d5db;--muted:#9ca3af;
      --pill-bg:rgba(255,255,255,.07);--pill-border:rgba(255,255,255,.12);--pill-text:#d1d5db;
      --btn-bg:#222735;--btn-border:#363d50;--btn-text:#f3f4f6;--btn-hover:#2c3345;
      --btn-primary-bg:#10b981;--btn-primary-text:#052e1f;--btn-primary-hover:#34d399;
      --alert-bg:rgba(245,158,11,.12);--alert-border:rgba(245,158,11,.28);--alert-text:#fcd34d;
      --ok-bg:rgba(16,185,129,.12);--ok-border:rgba(16,185,129,.35);
      --warn-bg:rgba(245,158,11,.12);--warn-border:rgba(245,158,11,.35);
      --bad-bg:rgba(239,68,68,.14);--bad-border:rgba(239,68,68,.38);
      --info-bg:rgba(59,130,246,.12);--info-border:rgba(59,130,246,.35);
      --purple-bg:rgba(139,92,246,.14);--purple-border:rgba(139,92,246,.35);
      --tag-ok-bg:rgba(16,185,129,.18);--tag-ok-text:#6ee7b7;
      --tag-bad-bg:rgba(239,68,68,.2);--tag-bad-text:#fca5a5;
      --tag-purple-bg:rgba(139,92,246,.22);--tag-purple-text:#c4b5fd;
      --tag-muted-bg:#262b38;--tag-muted-text:#9ca3af;
      --toast-bg:#f3f4f6;--toast-text:#111827;
    }
  }
  *{box-sizing:border-box}
  body{font-family:-apple-system,BlinkMacSystemFont,"PingFang SC","Microsoft YaHei","Segoe UI",sans-serif;max-width:780px;margin:28px auto;padding:0 16px 40px;color:var(--text);background:var(--bg);line-height:1.55}
  .hero{border-radius:16px;padding:24px;margin-bottom:16px;border:1px solid var(--border);background:var(--card);box-shadow:0 1px 3px rgba(0,0,0,.04)}
  .hero.ok{background:var(--ok-bg);border-color:var(--ok-border)}
  .hero.warn{background:var(--warn-bg);border-color:var(--warn-border)}
  .hero.bad{background:var(--bad-bg);border-color:var(--bad-border)}
  .hero.info{background:var(--info-bg);border-color:var(--info-border)}
  .hero.purple{background:var(--purple-bg);border-color:var(--purple-border)}
  .hero-top{display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap}
  .hero h1{margin:0;font-size:22px;line-height:1.3}
  .ver-badge{font-size:12px;color:var(--muted);padding:3px 9px;border-radius:999px;border:1px solid var(--pill-border);background:var(--pill-bg)}
  .hero-desc{margin:10px 0 0;font-size:15px;color:var(--text-2)}
  .meta-row{display:flex;flex-wrap:wrap;gap:8px 10px;margin-top:14px;font-size:13px;color:var(--pill-text)}
  .meta-pill{background:var(--pill-bg);border:1px solid var(--pill-border);border-radius:999px;padding:4px 11px}
  .alert{margin-top:12px;padding:10px 12px;border-radius:10px;font-size:13px;background:var(--alert-bg);border:1px solid var(--alert-border);color:var(--alert-text)}
  .actions{display:flex;align-items:center;gap:8px;margin-top:18px;flex-wrap:wrap}
  .btn{padding:8px 14px;border-radius:10px;border:1px solid var(--btn-border);background:var(--btn-bg);color:var(--btn-text);font-size:13px;font-weight:600;cursor:pointer;transition:background .15s,opacity .15s}
  .btn:hover{background:var(--btn-hover)}
  .btn.primary{background:var(--btn-primary-bg);color:var(--btn-primary-text);border-color:var(--btn-primary-bg)}
  .btn.primary:hover{background:var(--btn-primary-hover)}
  .btn.muted-on{border-color:#f59e0b;color:#d97706}
  .live{margin-left:auto;font-size:12px;color:var(--muted);display:flex;align-items:center;gap:6px}
  .dot{width:8px;height:8px;border-radius:50%%;background:#10b981;display:inline-block}
  .card{background:var(--card);border:1px solid var(--border);border-radius:16px;padding:18px 20px;margin-bottom:16px}
  .card h2{margin:0 0 12px;font-size:15px;font-weight:600;color:var(--text-3)}
  table{width:100%%;border-collapse:collapse;font-size:14px}
  th,td{text-align:left;padding:10px 8px;border-bottom:1px solid var(--row-border)}
  th{color:var(--muted);font-weight:500;font-size:12px}
  tr:last-child td{border-bottom:none}
  .tag{display:inline-block;padding:3px 10px;border-radius:999px;font-size:12px;font-weight:600}
  .tag.ok{background:var(--tag-ok-bg);color:var(--tag-ok-text)}
  .tag.bad{background:var(--tag-bad-bg);color:var(--tag-bad-text)}
  .tag.purple{background:var(--tag-purple-bg);color:var(--tag-purple-text)}
  .tag.muted{background:var(--tag-muted-bg);color:var(--tag-muted-text)}
  .empty{padding:20px 0;text-align:center;color:var(--muted);font-size:14px}
  details{background:var(--card);border:1px solid var(--border);border-radius:14px;padding:12px 16px}
  summary{cursor:pointer;font-size:13px;color:var(--muted);font-weight:500;user-select:none}
  .tech-meta{margin:12px 0;font-size:12px;color:var(--muted);word-break:break-all;line-height:1.7}
  .tech-table{font-size:12px;overflow-wrap:anywhere}#tech-list{overflow-x:auto}.tag.warn{color:var(--alert-text);background:var(--warn-bg)}button:disabled{opacity:.55}
  .tech-table th,.tech-table td{padding:6px}
  .toast{position:fixed;bottom:20px;left:50%%;transform:translateX(-50%%);background:var(--toast-bg);color:var(--toast-text);padding:10px 16px;border-radius:10px;font-size:13px;opacity:0;pointer-events:none;transition:opacity .2s;max-width:90vw;text-align:center;box-shadow:0 4px 14px rgba(0,0,0,.2)}
  .toast.show{opacity:1}
</style>
</head>
<body>
<div id="hero" class="hero %s">
  <div class="hero-top">
    <h1 id="hero-title">%s</h1>
    <span id="ver-badge" class="ver-badge">codex-downgrade-watch</span>
  </div>
  <p id="hero-desc" class="hero-desc">%s</p>
  <div id="meta-row" class="meta-row"></div>
  <div id="extra-alerts"></div>
  <div class="actions">
    <button id="btn-retest" class="btn primary" onclick="doRetest()">开始复测</button>
    <button id="btn-sim" class="btn" onclick="doSimulate()">演练一次提醒</button>
    <button id="btn-mute" class="btn" onclick="toggleAlerts()">对话内提醒：已开启</button>
    <button class="btn" onclick="doClear()">清空记录</button>
    <span class="live"><span class="dot"></span><span id="live-text">每 5 秒自动更新 · 0 额外消耗</span></span>
  </div>
</div>

<div class="card">
  <h2>最近检测记录</h2>
  <div id="simple-list"></div>
</div>

<details id="tech-drawer">
  <summary>展开技术详情（给开发者 / 排障用）</summary>
  <div id="tech-meta" class="tech-meta"></div>
  <div id="tech-list"></div>
</details>

<div id="toast" class="toast"></div>

<script>
const PREFIX = %q;
let currentSnap = %s;

function esc(s) {
  return String(s ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
}

function fmtLocalTime(iso) {
  if (!iso) return '-';
  const d = new Date(iso);
  if (isNaN(d.getTime())) return iso;
  const now = new Date();
  const pad = n => String(n).padStart(2, '0');
  const hm = pad(d.getHours()) + ':' + pad(d.getMinutes());
  const sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate();
  if (sameDay) return '今天 ' + hm;
  const yest = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1);
  const isYest = d.getFullYear() === yest.getFullYear() && d.getMonth() === yest.getMonth() && d.getDate() === yest.getDate();
  if (isYest) return '昨天 ' + hm;
  return pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' ' + hm;
}

function toast(msg) {
  const el = document.getElementById('toast');
  el.textContent = msg;
  el.classList.add('show');
  clearTimeout(window.__toastTimer);
  window.__toastTimer = setTimeout(() => el.classList.remove('show'), 3600);
}

function render(s) {
  currentSnap = s || {};
  const hero = document.getElementById('hero');
  const titleEl = document.getElementById('hero-title');
  const verEl = document.getElementById('ver-badge');
  const descEl = document.getElementById('hero-desc');
  const metaEl = document.getElementById('meta-row');
  const alertsEl = document.getElementById('extra-alerts');
  const retestBtn = document.getElementById('btn-retest');
  const muteBtn = document.getElementById('btn-mute');
  const simBtn = document.getElementById('btn-sim');

  verEl.textContent = s.app_version ? ('v' + s.app_version) : 'codex-downgrade-watch';

  let cls = 'neutral', title = '💬 还没有检测记录', btnLabel = '开始复测';
  const v = s.overall_verdict || 'no_data';
  if (v === 'normal') {
    cls = 'ok';
    title = s.recovered_at ? '🟢 已重新观察到安全缓冲' : '🟢 已观察到安全缓冲';
    btnLabel = '开始复测';
  } else if (v === 'suspect') {
    cls = 'warn';
    title = '待观察 · 本轮缺少信号';
    btnLabel = '开始复测';
  } else if (v === 'model_mismatch') {
    cls = 'warn';
    title = '⚠️ 上游模型名称不一致';
  } else if (v === 'disabled') {
    cls = 'info';
    title = '安全缓冲已关闭';
  } else if (v === 'signal_missing') {
    cls = 'warn';
    title = '⚠️ 连续缺少安全缓冲信号';
    btnLabel = '开始复测';
  } else if (v === 'unverified_relay') {
    cls = 'purple';
    title = '检测信息不足';
    btnLabel = '开始复测';
  } else if (v === 'unsupported_endpoint') {
    cls = 'info';
    title = '官方 API 不适用';
    btnLabel = '开始复测';
  } else if (s.retesting) {
    cls = 'info';
    title = '🔍 等待新对话检测…';
    btnLabel = '重新等待';
  }

  if (s.stale) { title = '历史记录 · 等待新对话'; cls = 'neutral'; }
  hero.className = 'hero ' + cls;
  titleEl.textContent = title;
  descEl.textContent = s.effort_issue || s.overall_summary || '';
  if (s.effort_issue) {
    hero.className='hero warn';
    titleEl.textContent='推理参数不兼容';
  }
  retestBtn.textContent = btnLabel;

  if (s.inline_alerts_disabled) {
    muteBtn.textContent = '🔇 对话内提醒：已静音';
    muteBtn.className = 'btn muted-on';
  } else {
    muteBtn.textContent = '🔔 对话内提醒：已开启';
    muteBtn.className = 'btn';
  }
  simBtn.textContent = s.pending_simulation ? '🎯 演练已就绪（点击取消）' : '演练一次提醒';

  const pills = [];
  if ((s.account_count || 0) > 1 && s.active_account_label) {
    pills.push('当前：' + s.active_account_label + '（共 ' + s.account_count + ' 个已自动隔离）');
  }
  if (s.last_checked_at) pills.push('最近检测：' + fmtLocalTime(s.last_checked_at));
  if (s.last_model) pills.push('最近请求：' + s.last_model);
  if (s.plan_type) pills.push('套餐：' + s.plan_type);
  if (s.quota_5h_percent) pills.push('5h 用量：' + s.quota_5h_percent + '%%');
  if (s.quota_7d_percent) pills.push('7d 用量：' + s.quota_7d_percent + '%%');
  if (s.consecutive_misses) pills.push('连续缺失 ' + s.consecutive_misses + ' 轮');
  if (s.recovered_at && v==='normal') pills.push('信号恢复于 ' + fmtLocalTime(s.recovered_at));
  metaEl.innerHTML = pills.map(p => '<span class="meta-pill">' + esc(p) + '</span>').join('');

  const alerts = [];
  if (s.inline_alerts_disabled) {
    alerts.push('当前已静音，仍会记录信号。');
  }
  simBtn.disabled = !!s.inline_alerts_disabled && !s.pending_simulation;
  simBtn.title = simBtn.disabled ? '请先开启对话内提醒' : '';
  if (s.pending_simulation) {
    alerts.push('下一次适合显示提醒的文本回复将演练一次信号提示。');
  }

  if (s.stale && v !== 'no_data') alerts.push('上次有效记录已超过 24 小时。');
  alertsEl.innerHTML = alerts.map(a => '<div class="alert">💡 ' + esc(a) + '</div>').join('');

  const allTurns = Array.isArray(s.recent_turns) ? s.recent_turns : [];
  const mainTurns = allTurns.filter(t => t.verdict !== 'skipped').slice(-10).reverse();
  const simpleEl = document.getElementById('simple-list');
  if (mainTurns.length === 0) {
    simpleEl.innerHTML = '<div class="empty">还没有大模型检测记录，去 Codex 正常发一句话就会自动出现在这里。</div>';
  } else {
    const rows = mainTurns.map(t => {
      const m = t.requested_model || t.response_model || '-';
      let tag = '<span class="tag muted">未知</span>';
      if (t.verdict === 'normal') tag = '<span class="tag ok">观察到开启</span>';
      else if (t.verdict === 'signal_missing') tag = '<span class="tag warn">连续缺失</span>';
      else if (t.verdict === 'suspect') tag = '<span class="tag warn">单次缺失</span>';
      else if (t.verdict === 'disabled') tag = '<span class="tag muted">明确关闭</span>';
      else if (t.verdict === 'model_mismatch') tag = '<span class="tag warn">模型名有差异</span>';
      else if (t.verdict === 'unverified_relay') tag = '<span class="tag purple">无法判断</span>';
      else if (t.verdict === 'unsupported_endpoint') tag = '<span class="tag muted">官方 API 不适用</span>';
      return '<tr><td>' + esc(fmtLocalTime(t.timestamp)) + '</td><td>' + esc(m) + '</td><td>' + tag + '</td></tr>';
    }).join('');
    simpleEl.innerHTML = '<table><thead><tr><th>时间</th><th>模型</th><th>结果</th></tr></thead><tbody>' + rows + '</tbody></table>';
  }

  const learned = s.learned_frontier_models ? Object.keys(s.learned_frontier_models).sort() : [];
  document.getElementById('tech-meta').textContent =
    '上游：' + (s.upstream_url || '-') +
    ' · 监听：' + (s.listen_addr || '-') +
    ' · 账号指纹：' + (s.active_account_key || 'default') +
    '（共 ' + (s.account_count || 1) + ' 个）' +
    ' · 可比较回合：' + (s.frontier_turns || 0) +
    '（观察到开启 ' + (s.frontier_normal_turns || 0) + ' / 缺失 ' + (s.frontier_missing_turns || 0) + '） · 其他 ' + (s.frontier_unverified_turns || 0) +
    (learned.length ? (' · 已观察到信号的模型：' + learned.join(', ')) : '');

  const techEl = document.getElementById('tech-list');
  if (allTurns.length === 0) {
    techEl.innerHTML = '<div class="empty">暂无原始记录</div>';
  } else {
    const trows = allTurns.slice(-30).reverse().map(t => {
      const sb = t.safety_buffering_state || 'legacy';
      const count = (t.metadata_frames||0)+' / '+(t.signal_values||0)+' / '+(t.unrelated_frames||0);
      const models = [t.requested_model,t.response_model,t.server_model].map(m=>esc(m || '-')).join('<br>');
      return '<tr><td>' + esc(fmtLocalTime(t.timestamp)) + '<br>' + esc(t.transport) + '<br>' + esc(t.reasoning_effort === 'disabled' ? '持续模式 (disabled)' : t.reasoning_effort || '-') + '</td><td>' +
        models + '</td><td>' + esc(sb) + '<br>' + esc(t.faster_model || '-') + '</td><td>' +
        esc(count) + '</td><td>' + (t.output_tokens||0) + ' / ' + (t.reasoning_tokens||0) +
        '</td><td>' + esc(t.note || t.verdict) + '</td></tr>';
    }).join('');
    techEl.innerHTML = '<table class="tech-table"><thead><tr><th>时间 / 协议 / 推理</th><th>请求 / 返回 / 服务端</th><th>安全缓冲 / 备选</th><th>元数据帧 / 字段值 / 忽略覆盖</th><th>输出 / 推理</th><th>依据</th></tr></thead><tbody>' + trows + '</tbody></table>';
  }
}

async function poll() {
  try {
    const r = await fetch(PREFIX + 'status?format=json', {cache: 'no-store'});
    if (!r.ok) throw new Error();
    render(await r.json());
    document.getElementById('live-text').textContent='已连接 · 每 5 秒自动更新';
    document.querySelector('.live .dot').hidden=false;
  } catch (e) {
    document.getElementById('live-text').textContent='代理已断开 · 当前为历史记录';
    document.querySelector('.live .dot').hidden=true;
    document.getElementById('hero').className='hero neutral';
    document.getElementById('hero-title').textContent='本地代理已断开';
    document.getElementById('hero-desc').textContent='下方显示上一次成功连接时的记录。';
  }
}

async function doRetest() {
  try {
    const r = await fetch(PREFIX + 'retest', {method: 'POST'});
    if (!r.ok) throw new Error();
    render(await r.json());
    toast('已保留历史，等待新对话。');
  } catch (e) { toast('操作失败，请确认本地代理正在运行'); }
}

async function doSimulate() {
  try {
    const mode = currentSnap.pending_simulation ? 'off' : 'downgraded';
    const r = await fetch(PREFIX + 'simulate?mode=' + encodeURIComponent(mode), {method: 'POST'});
    if (!r.ok) throw new Error();
    render(await r.json());
    if (mode === 'off' || !currentSnap.pending_simulation) {
      toast('已取消警报演练');
    } else {
      toast('已安排一次提醒演练');
    }
  } catch (e) { toast('操作失败，请确认本地代理正在运行'); }
}

async function toggleAlerts() {
  try {
    const nextEnabled = !!currentSnap.inline_alerts_disabled;
    const r = await fetch(PREFIX + 'alerts?enabled=' + (nextEnabled ? 'true' : 'false'), {method: 'POST'});
    if (!r.ok) throw new Error();
    render(await r.json());
    toast(nextEnabled ? '已恢复 Codex 对话内自动提醒' : '已静音：后台仍检测，但不再向回复末尾插字');
  } catch (e) { toast('操作失败，请确认本地代理正在运行'); }
}

async function doClear() {
  if(!confirm('清空所有账号的本地检测记录？')) return;
  try {
    const r = await fetch(PREFIX + 'clear', {method: 'POST'});
    if (!r.ok) throw new Error();
    render(await r.json());
    toast('已清空全部历史记录');
  } catch (e) { toast('操作失败，请确认本地代理正在运行'); }
}

render(currentSnap);
setInterval(poll, 5000);
</script>
</body>
</html>`,
		heroClass, html.EscapeString(heroTitle), html.EscapeString(snap.OverallSummary),
		ControlPrefix, safeJSON,
	)
}
