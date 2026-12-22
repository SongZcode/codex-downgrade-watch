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
  :root{--bg:#f5f7fa;--card:#fff;--border:#e5e7eb;--text:#111827;--muted:#6b7280}
  *{box-sizing:border-box}
  body{font-family:-apple-system,BlinkMacSystemFont,"PingFang SC","Microsoft YaHei","Segoe UI",sans-serif;max-width:760px;margin:28px auto;padding:0 16px 40px;color:var(--text);background:var(--bg);line-height:1.55}
  .hero{border-radius:16px;padding:24px;margin-bottom:16px;border:1px solid var(--border);background:var(--card);box-shadow:0 1px 3px rgba(0,0,0,.04)}
  .hero.ok{background:#ecfdf5;border-color:#a7f3d0}
  .hero.warn{background:#fffbeb;border-color:#fde68a}
  .hero.bad{background:#fef2f2;border-color:#fecaca}
  .hero.info{background:#eff6ff;border-color:#bfdbfe}
  .hero.purple{background:#f5f3ff;border-color:#ddd6fe}
  .hero-top{display:flex;align-items:flex-start;justify-content:space-between;gap:12px;flex-wrap:wrap}
  .hero h1{margin:0;font-size:22px;line-height:1.3}
  .hero-desc{margin:10px 0 0;font-size:15px;color:#1f2937}
  .meta-row{display:flex;flex-wrap:wrap;gap:8px 16px;margin-top:14px;font-size:13px;color:#4b5563}
  .meta-pill{background:rgba(255,255,255,.75);border:1px solid rgba(0,0,0,.07);border-radius:999px;padding:4px 11px}
  .alert{margin-top:12px;padding:10px 12px;border-radius:10px;font-size:13px;background:rgba(255,255,255,.8);border:1px solid rgba(0,0,0,.08);color:#92400e}
  .actions{display:flex;align-items:center;gap:10px;margin-top:18px;flex-wrap:wrap}
  .btn{padding:9px 16px;border-radius:10px;border:1px solid #d1d5db;background:#fff;color:#111827;font-size:13px;font-weight:600;cursor:pointer;transition:background .15s}
  .btn:hover{background:#f3f4f6}
  .btn.primary{background:#111827;color:#fff;border-color:#111827}
  .btn.primary:hover{background:#1f2937}
  .live{margin-left:auto;font-size:12px;color:var(--muted);display:flex;align-items:center;gap:6px}
  .dot{width:8px;height:8px;border-radius:50%%;background:#10b981;display:inline-block}
  .card{background:var(--card);border:1px solid var(--border);border-radius:16px;padding:18px 20px;margin-bottom:16px}
  .card h2{margin:0 0 12px;font-size:15px;font-weight:600;color:#374151}
  table{width:100%%;border-collapse:collapse;font-size:14px}
  th,td{text-align:left;padding:10px 8px;border-bottom:1px solid #f3f4f6}
  th{color:var(--muted);font-weight:500;font-size:12px}
  tr:last-child td{border-bottom:none}
  .tag{display:inline-block;padding:3px 10px;border-radius:999px;font-size:12px;font-weight:600}
  .tag.ok{background:#d1fae5;color:#065f46}
  .tag.bad{background:#fee2e2;color:#991b1b}
  .tag.purple{background:#ede9fe;color:#5b21b6}
  .tag.muted{background:#f3f4f6;color:#6b7280}
  .empty{padding:20px 0;text-align:center;color:var(--muted);font-size:14px}
  details{background:var(--card);border:1px solid var(--border);border-radius:14px;padding:12px 16px}
  summary{cursor:pointer;font-size:13px;color:var(--muted);font-weight:500;user-select:none}
  .tech-meta{margin:12px 0;font-size:12px;color:var(--muted);word-break:break-all}
  .tech-table{font-size:12px}
  .tech-table th,.tech-table td{padding:6px}
  .toast{position:fixed;bottom:20px;left:50%%;transform:translateX(-50%%);background:#111827;color:#fff;padding:10px 16px;border-radius:10px;font-size:13px;opacity:0;pointer-events:none;transition:opacity .2s}
  .toast.show{opacity:1}
</style>
</head>
<body>
<div id="hero" class="hero %s">
  <div class="hero-top"><h1 id="hero-title">%s</h1></div>
  <p id="hero-desc" class="hero-desc">%s</p>
  <div id="meta-row" class="meta-row"></div>
  <div id="extra-alerts"></div>
  <div class="actions">
    <button id="btn-retest" class="btn primary" onclick="doRetest()">复测是否恢复</button>
    <button class="btn" onclick="doClear()">换号 / 清空记录</button>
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
  setTimeout(() => el.classList.remove('show'), 2800);
}

function render(s) {
  currentSnap = s || {};
  const hero = document.getElementById('hero');
  const titleEl = document.getElementById('hero-title');
  const descEl = document.getElementById('hero-desc');
  const metaEl = document.getElementById('meta-row');
  const alertsEl = document.getElementById('extra-alerts');
  const retestBtn = document.getElementById('btn-retest');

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

  const pills = [];
  if (s.last_checked_at) pills.push('最近检测：' + fmtLocalTime(s.last_checked_at));
  if (s.last_model) pills.push('当前模型：' + s.last_model);
  if (s.downgrade_since && v !== 'normal') {
    pills.push('已降智：' + fmtDuration(s.downgrade_since) + '（自 ' + fmtLocalTime(s.downgrade_since) + '）');
  }
  if (s.recovered_at && v === 'normal') {
    const dur = s.last_downgrade_since ? '（曾降智 ' + fmtDuration(s.last_downgrade_since, s.recovered_at) + '）' : '';
    pills.push('恢复于：' + fmtLocalTime(s.recovered_at) + dur);
  }
  metaEl.innerHTML = pills.map(p => '<span class="meta-pill">' + esc(p) + '</span>').join('');

  const alerts = [];
  if (s.mixed_pool_warning) alerts.push(s.mixed_pool_warning);
  if (s.stale && v !== 'no_data') alerts.push('上次检测已是 24 小时以前了，在 Codex 里随便聊一句即可查看今天是否恢复。');
  alertsEl.innerHTML = alerts.map(a => '<div class="alert">💡 ' + esc(a) + '</div>').join('');

  // Simple list: only meaningful frontier checks (hide skipped system calls like codex-auto-review / luna).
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

  // Developer technical drawer (collapsed by default)
  document.getElementById('tech-meta').textContent =
    '上游：' + (s.upstream_url || '-') +
    ' · 监听：' + (s.listen_addr || '-') +
    ' · 有效前沿回合：' + (s.frontier_turns || 0) +
    '（正常 ' + (s.frontier_normal_turns || 0) + ' / 缺失 ' + (s.frontier_missing_turns || 0) + ' / 未透传 ' + (s.frontier_unverified_turns || 0) + '）';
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
      toast('已进入复测模式：现在去 Codex 正常发一句话，页面会自动显示结果！');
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
