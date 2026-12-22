package observer

import (
	"encoding/json"
	"fmt"
	"html"
	"strings"
	"time"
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
			heroTitle = "🎉 已恢复正常！"
		} else {
			heroTitle = "✅ 没有降智，正常使用中"
		}
		heroClass = "ok"
	case VerdictSuspect:
		heroTitle = "⚠️ 疑似降智，请再聊 1 句确认"
		heroClass = "warn"
	case VerdictDowngraded:
		heroTitle = "🚨 已被降智（切到小模型了）"
		heroClass = "bad"
	case VerdictUnverifiedRelay:
		heroTitle = "❓ 当前中转站不支持检测"
		heroClass = "purple"
	case VerdictUnsupportedEndpoint:
		heroTitle = "ℹ️ API Key 模式无需检测"
		heroClass = "info"
	default:
		if snap.Retesting {
			heroTitle = "🔍 等待复测中…"
			heroClass = "info"
		}
	}

	_ = time.Now // keep time package available if needed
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
  .tech-table{font-size:12px}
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
    <button id="btn-retest" class="btn primary" onclick="doRetest()">复测是否恢复</button>
    <button id="btn-sim" class="btn" onclick="doSimulate()">试看警报效果</button>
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

function fmtDuration(startIso, endIso) {
  if (!startIso) return '';
  const a = new Date(startIso).getTime();
  const b = endIso ? new Date(endIso).getTime() : Date.now();
  if (isNaN(a) || isNaN(b) || b <= a) return '不到 1 分钟';
  const mins = Math.floor((b - a) / 60000);
  if (mins < 1) return '不到 1 分钟';
  const days = Math.floor(mins / 1440);
  const hours = Math.floor((mins %% 1440) / 60);
  const remMins = mins %% 60;
  if (days > 0 && hours > 0) return days + ' 天 ' + hours + ' 小时';
  if (days > 0) return days + ' 天';
  if (hours > 0 && remMins > 0) return hours + ' 小时 ' + remMins + ' 分钟';
  if (hours > 0) return hours + ' 小时';
  return remMins + ' 分钟';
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

  let cls = 'neutral', title = '💬 还没有检测记录', btnLabel = '重新测一次';
  const v = s.overall_verdict || 'no_data';
  if (v === 'normal') {
    cls = 'ok';
    title = s.recovered_at ? '🎉 已恢复正常！' : '✅ 没有降智，正常使用中';
    btnLabel = '重新测一次';
  } else if (v === 'suspect') {
    cls = 'warn';
    title = '⚠️ 疑似降智，请再聊 1 句确认';
    btnLabel = '重新复测';
  } else if (v === 'downgraded') {
    cls = 'bad';
    title = '🚨 已被降智（偷偷切到小模型了）';
    btnLabel = '复测是否恢复';
  } else if (v === 'unverified_relay') {
    cls = 'purple';
    title = '❓ 当前中转站不支持检测';
    btnLabel = '重新测一次';
  } else if (v === 'unsupported_endpoint') {
    cls = 'info';
    title = 'ℹ️ API Key 模式无需检测';
    btnLabel = '重新测一次';
  } else if (s.retesting) {
    cls = 'info';
    title = s.downgrade_since ? '🔍 等待复测是否恢复…' : '🔍 等待新对话检测…';
    btnLabel = '重新等待';
  }

  hero.className = 'hero ' + cls;
  titleEl.textContent = title;
  descEl.textContent = s.overall_summary || '';
  retestBtn.textContent = btnLabel;

  if (s.inline_alerts_disabled) {
    muteBtn.textContent = '🔇 对话内提醒：已静音';
    muteBtn.className = 'btn muted-on';
  } else {
    muteBtn.textContent = '🔔 对话内提醒：已开启';
    muteBtn.className = 'btn';
  }
  simBtn.textContent = s.pending_simulation ? '🎯 演练已就绪（去发1句）' : '试看警报效果';

  const pills = [];
  if ((s.account_count || 0) > 1 && s.active_account_label) {
    pills.push('当前：' + s.active_account_label + '（共 ' + s.account_count + ' 个已自动隔离）');
  }
  if (s.last_checked_at) pills.push('最近检测：' + fmtLocalTime(s.last_checked_at));
  if (s.last_model) pills.push('当前模型：' + s.last_model);
  if (s.plan_type) pills.push('套餐：' + s.plan_type);
  if (s.quota_5h_percent) pills.push('5h 用量：' + s.quota_5h_percent + '%%');
  if (s.quota_7d_percent) pills.push('7d 用量：' + s.quota_7d_percent + '%%');
  if (s.downgrade_since && v !== 'normal') {
    pills.push('已降智：' + fmtDuration(s.downgrade_since) + '（自 ' + fmtLocalTime(s.downgrade_since) + '）');
  }
  if (s.recovered_at && v === 'normal') {
    const dur = s.last_downgrade_since ? '（曾降智 ' + fmtDuration(s.last_downgrade_since, s.recovered_at) + '）' : '';
    pills.push('恢复于：' + fmtLocalTime(s.recovered_at) + dur);
  }
  metaEl.innerHTML = pills.map(p => '<span class="meta-pill">' + esc(p) + '</span>').join('');

  const alerts = [];
  if (s.inline_alerts_disabled) {
    alerts.push('当前已静音：后台仍在零消耗静默检测，但不会往 Codex 回复末尾插入提醒文字。');
  }
  if (s.pending_simulation) {
    alerts.push('警报演练已就绪：现在去 Codex 随便发一句话，回复末尾就会亮起演练警报（仅触发一次，自动解除）。');
  }
  if (s.mixed_pool_warning) alerts.push(s.mixed_pool_warning);
  if (s.stale && v !== 'no_data') alerts.push('上次检测已是 24 小时以前了，在 Codex 里随便聊一句即可查看今天是否恢复。');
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
      if (t.verdict === 'normal') tag = '<span class="tag ok">✅ 正常</span>';
      else if (t.verdict === 'downgraded') tag = '<span class="tag bad">❌ 降智</span>';
      else if (t.verdict === 'unverified_relay') tag = '<span class="tag purple">❓ 中转不支持</span>';
      else if (t.verdict === 'unsupported_endpoint') tag = '<span class="tag muted">API Key 不适用</span>';
      return '<tr><td>' + esc(fmtLocalTime(t.timestamp)) + '</td><td>' + esc(m) + '</td><td>' + tag + '</td></tr>';
    }).join('');
    simpleEl.innerHTML = '<table><thead><tr><th>时间</th><th>模型</th><th>结果</th></tr></thead><tbody>' + rows + '</tbody></table>';
  }

  const learned = s.learned_frontier_models ? Object.keys(s.learned_frontier_models).sort() : [];
  document.getElementById('tech-meta').textContent =
    '上游：' + (s.upstream_url || '-') +
    ' · 监听：' + (s.listen_addr || '-') +
    ' · 账号桶：' + (s.active_account_key || 'default') +
    '（共 ' + (s.account_count || 1) + ' 个）' +
    ' · 有效前沿回合：' + (s.frontier_turns || 0) +
    '（正常 ' + (s.frontier_normal_turns || 0) + ' / 缺失 ' + (s.frontier_missing_turns || 0) + ' / 未透传 ' + (s.frontier_unverified_turns || 0) + '）' +
    (learned.length ? (' · 已自动学习旗舰模型：' + learned.join(', ')) : '');

  const techEl = document.getElementById('tech-list');
  if (allTurns.length === 0) {
    techEl.innerHTML = '<div class="empty">暂无原始记录</div>';
  } else {
    const trows = allTurns.slice(-30).reverse().map(t => {
      let sb = '缺失';
      if (!t.metadata_observed) sb = '无元数据';
      else if (t.safety_buffering_enabled) sb = 'true';
      else if (t.verdict === 'unverified_relay') sb = '未透传';
      else if (t.verdict === 'skipped') sb = '-';
      return '<tr><td>' + esc(fmtLocalTime(t.timestamp)) + '</td><td>' + esc(t.transport) + '</td><td>' +
        esc(t.requested_model || t.response_model) + '</td><td>' + esc(sb) + '</td><td>' +
        esc(t.faster_model || '-') + '</td><td>' + (t.output_tokens || 0) + ' / ' + (t.reasoning_tokens || 0) +
        '</td><td>' + esc(t.verdict) + '</td></tr>';
    }).join('');
    techEl.innerHTML = '<table class="tech-table"><thead><tr><th>时间</th><th>协议</th><th>模型</th><th>safety-buffering</th><th>faster-model</th><th>out/rsn</th><th>verdict</th></tr></thead><tbody>' + trows + '</tbody></table>';
  }
}

async function poll() {
  try {
    const r = await fetch(PREFIX + 'status?format=json', {cache: 'no-store'});
    if (r.ok) render(await r.json());
  } catch (e) {}
}

async function doRetest() {
  try {
    const r = await fetch(PREFIX + 'retest', {method: 'POST'});
    if (r.ok) {
      render(await r.json());
      toast('已进入复测模式：现在去 Codex 正常发一句话，页面和回复会自动显示结果！');
    }
  } catch (e) { toast('操作失败，请确认本地代理正在运行'); }
}

async function doSimulate() {
  try {
    const mode = currentSnap.pending_simulation ? 'off' : 'downgraded';
    const r = await fetch(PREFIX + 'simulate?mode=' + encodeURIComponent(mode), {method: 'POST'});
    if (r.ok) {
      render(await r.json());
      if (mode === 'off') {
        toast('已取消警报演练');
      } else {
        toast('已武装演练：去 Codex 随便发一句话就能看到降智警报效果（触发 1 次自动解除）');
      }
    }
  } catch (e) { toast('操作失败，请确认本地代理正在运行'); }
}

async function toggleAlerts() {
  try {
    const nextEnabled = !!currentSnap.inline_alerts_disabled;
    const r = await fetch(PREFIX + 'alerts?enabled=' + (nextEnabled ? 'true' : 'false'), {method: 'POST'});
    if (r.ok) {
      render(await r.json());
      toast(nextEnabled ? '已恢复 Codex 对话内自动提醒' : '已静音：后台仍检测，但不再向回复末尾插字');
    }
  } catch (e) { toast('操作失败，请确认本地代理正在运行'); }
}

async function doClear() {
  try {
    const r = await fetch(PREFIX + 'clear', {method: 'POST'});
    if (r.ok) {
      render(await r.json());
      toast('已清空全部历史记录');
    }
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
