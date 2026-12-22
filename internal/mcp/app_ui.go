package mcp

import (
	"encoding/json"
	"fmt"
	"strings"

	"codex-downgrade-watch/internal/observer"
)

const (
	AppResourceURI = "ui://codex-downgrade-watch/status.html"
	AppMIMEType    = "text/html;profile=mcp-app"
)

// RenderMCPAppHTML returns a self-contained, zero-external-dependency MCP App
// HTML document (SEP-1865) that renders an interactive visual status card
// directly inside Codex Desktop conversations (adapting to light/dark themes).
func RenderMCPAppHTML(initialSnap observer.StateSnapshot, dashboardURL string) string {
	initPayload := map[string]any{
		"snapshot":      initialSnap,
		"dashboard_url": dashboardURL,
	}
	raw, _ := json.Marshal(initPayload)
	safeJSON := strings.ReplaceAll(string(raw), "</", `<\/`)

	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Codex 降智检测</title>
<style>
  :root{
    --bg:var(--color-background-primary, #ffffff);
    --bg-sub:var(--color-background-secondary, #f8fafc);
    --fg:var(--color-text-primary, #111827);
    --muted:var(--color-text-secondary, #6b7280);
    --border:var(--color-border-primary, #e5e7eb);
    --ok-bg:#ecfdf5; --ok-bd:#a7f3d0; --ok-fg:#065f46;
    --warn-bg:#fffbeb; --warn-bd:#fde68a; --warn-fg:#92400e;
    --bad-bg:#fef2f2; --bad-bd:#fecaca; --bad-fg:#991b1b;
    --info-bg:#eff6ff; --info-bd:#bfdbfe; --info-fg:#1e40af;
    --purp-bg:#f5f3ff; --purp-bd:#ddd6fe; --purp-fg:#5b21b6;
    --pill-bg:rgba(255,255,255,.78);
    --btn-bg:#ffffff; --btn-fg:#111827; --btn-bd:#d1d5db;
    --btn-pri-bg:#111827; --btn-pri-fg:#ffffff;
  }
  html[data-theme="dark"]{
    --bg:var(--color-background-primary, #18181b);
    --bg-sub:var(--color-background-secondary, #27272a);
    --fg:var(--color-text-primary, #f4f4f5);
    --muted:var(--color-text-secondary, #a1a1aa);
    --border:var(--color-border-primary, #3f3f46);
    --ok-bg:rgba(16,185,129,.14); --ok-bd:rgba(16,185,129,.35); --ok-fg:#6ee7b7;
    --warn-bg:rgba(245,158,11,.14); --warn-bd:rgba(245,158,11,.35); --warn-fg:#fcd34d;
    --bad-bg:rgba(239,68,68,.15); --bad-bd:rgba(239,68,68,.38); --bad-fg:#fca5a5;
    --info-bg:rgba(59,130,246,.14); --info-bd:rgba(59,130,246,.35); --info-fg:#93c5fd;
    --purp-bg:rgba(139,92,246,.14); --purp-bd:rgba(139,92,246,.35); --purp-fg:#c4b5fd;
    --pill-bg:rgba(24,24,27,.6);
    --btn-bg:#27272a; --btn-fg:#f4f4f5; --btn-bd:#3f3f46;
    --btn-pri-bg:#f4f4f5; --btn-pri-fg:#18181b;
  }
  *{box-sizing:border-box}
  html,body{margin:0;padding:0;background:transparent;color:var(--fg);font-family:var(--font-sans,-apple-system,BlinkMacSystemFont,"PingFang SC","Microsoft YaHei","Segoe UI",sans-serif);line-height:1.5}
  .wrap{padding:4px 2px 6px}
  .card{border-radius:14px;padding:16px 18px;border:1px solid var(--border);background:var(--bg)}
  .hero{border-radius:14px;padding:18px;border:1px solid var(--border);background:var(--bg-sub);margin-bottom:10px}
  .hero.ok{background:var(--ok-bg);border-color:var(--ok-bd)}
  .hero.warn{background:var(--warn-bg);border-color:var(--warn-bd)}
  .hero.bad{background:var(--bad-bg);border-color:var(--bad-bd)}
  .hero.info{background:var(--info-bg);border-color:var(--info-bd)}
  .hero.purple{background:var(--purp-bg);border-color:var(--purp-bd)}
  .title-row{display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap}
  .title{margin:0;font-size:18px;font-weight:700;display:flex;align-items:center;gap:8px}
  .desc{margin:8px 0 0;font-size:13.5px;opacity:.92}
  .pills{display:flex;flex-wrap:wrap;gap:6px 10px;margin-top:11px;font-size:12px;color:var(--muted)}
  .pill{background:var(--pill-bg);border:1px solid var(--border);border-radius:999px;padding:3px 10px;color:var(--fg)}
  .alert{margin-top:10px;padding:8px 10px;border-radius:8px;font-size:12.5px;background:var(--pill-bg);border:1px solid var(--border)}
  .actions{display:flex;flex-wrap:wrap;align-items:center;gap:8px;margin-top:14px}
  .btn{padding:7px 12px;border-radius:9px;border:1px solid var(--btn-bd);background:var(--btn-bg);color:var(--btn-fg);font-size:12.5px;font-weight:600;cursor:pointer}
  .btn:hover{opacity:.88}
  .btn:disabled{opacity:.5;cursor:wait}
  .btn.pri{background:var(--btn-pri-bg);color:var(--btn-pri-fg);border-color:var(--btn-pri-bg)}
  .status-msg{font-size:12px;color:var(--muted);margin-left:auto}
  .list-title{margin:0 0 8px;font-size:13px;font-weight:600;color:var(--muted)}
  table{width:100%%;border-collapse:collapse;font-size:13px}
  th,td{text-align:left;padding:7px 6px;border-bottom:1px solid var(--border)}
  th{color:var(--muted);font-weight:500;font-size:11.5px}
  tr:last-child td{border-bottom:none}
  .tag{display:inline-block;padding:2px 8px;border-radius:999px;font-size:11.5px;font-weight:600}
  .tag.ok{background:var(--ok-bg);color:var(--ok-fg)}
  .tag.bad{background:var(--bad-bg);color:var(--bad-fg)}
  .tag.purple{background:var(--purp-bg);color:var(--purp-fg)}
  .tag.muted{background:var(--bg-sub);color:var(--muted)}
  .empty{padding:12px 0;text-align:center;color:var(--muted);font-size:12.5px}
  details{margin-top:10px;border:1px solid var(--border);border-radius:12px;padding:8px 12px;background:var(--bg)}
  summary{cursor:pointer;font-size:12px;color:var(--muted);user-select:none}
  .tech{margin-top:8px;font-size:11.5px;color:var(--muted);word-break:break-all}
</style>
</head>
<body>
<div class="wrap">
  <div id="hero" class="hero">
    <div class="title-row">
      <h1 id="hero-title" class="title">加载中…</h1>
    </div>
    <p id="hero-desc" class="desc"></p>
    <div id="pills" class="pills"></div>
    <div id="alerts"></div>
    <div class="actions">
      <button id="btn-retest" class="btn pri" onclick="act('start_codex_recovery_retest')">复测是否恢复</button>
      <button id="btn-refresh" class="btn" onclick="act('check_codex_downgrade_status')">刷新</button>
      <button id="btn-win" class="btn" onclick="act('open_codex_downgrade_dashboard')">独立窗口</button>
      <button id="btn-clear" class="btn" onclick="act('clear_codex_downgrade_history')">换号清空</button>
      <span id="status-msg" class="status-msg">0 额外探测消耗</span>
    </div>
  </div>

  <div class="card">
    <div class="list-title">最近检测记录</div>
    <div id="list"></div>
  </div>

  <details>
    <summary>展开技术详情（给开发者 / 排障用）</summary>
    <div id="tech" class="tech"></div>
  </details>
</div>

<script>
const INIT = %s;
let currentSnap = INIT.snapshot || {};
let nextId = 1;
const pending = new Map();

function esc(s){return String(s??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));}

function fmtTime(iso){
  if(!iso)return '-';
  const d=new Date(iso); if(isNaN(d.getTime()))return iso;
  const now=new Date(), pad=n=>String(n).padStart(2,'0');
  const hm=pad(d.getHours())+':'+pad(d.getMinutes());
  if(d.getFullYear()===now.getFullYear()&&d.getMonth()===now.getMonth()&&d.getDate()===now.getDate())return '今天 '+hm;
  const y=new Date(now.getFullYear(),now.getMonth(),now.getDate()-1);
  if(d.getFullYear()===y.getFullYear()&&d.getMonth()===y.getMonth()&&d.getDate()===y.getDate())return '昨天 '+hm;
  return pad(d.getMonth()+1)+'-'+pad(d.getDate())+' '+hm;
}

function fmtDur(aIso,bIso){
  if(!aIso)return '';
  const a=new Date(aIso).getTime(), b=bIso?new Date(bIso).getTime():Date.now();
  if(isNaN(a)||isNaN(b)||b<=a)return '不到 1 分钟';
  const m=Math.floor((b-a)/60000);
  if(m<1)return '不到 1 分钟';
  const d=Math.floor(m/1440), h=Math.floor((m%%1440)/60), rm=m%%60;
  if(d>0&&h>0)return d+' 天 '+h+' 小时';
  if(d>0)return d+' 天';
  if(h>0&&rm>0)return h+' 小时 '+rm+' 分钟';
  if(h>0)return h+' 小时';
  return rm+' 分钟';
}

function applyHostContext(ctx){
  if(!ctx)return;
  if(ctx.theme==='dark'||ctx.theme==='light') document.documentElement.setAttribute('data-theme',ctx.theme);
  const vars=ctx.styles&&ctx.styles.variables;
  if(vars&&typeof vars==='object'){
    for(const [k,v] of Object.entries(vars)){
      if(typeof v==='string') document.documentElement.style.setProperty(k.startsWith('--')?k:'--'+k, v);
    }
  }
}

function notifySize(){
  try{
    const h=Math.ceil(document.documentElement.scrollHeight);
    window.parent.postMessage({jsonrpc:'2.0',method:'ui/notifications/size-changed',params:{height:h}},'*');
  }catch(e){}
}

function render(s){
  if(!s||typeof s!=='object')return;
  currentSnap=s;
  const v=s.overall_verdict||'no_data';
  let cls='', title='💬 还没有检测记录', btn='重新测一次';
  if(v==='normal'){
    cls='ok'; title=s.recovered_at?'🎉 已恢复正常！':'✅ 没有降智，正常使用中'; btn='重新测一次';
  }else if(v==='suspect'){
    cls='warn'; title='⚠️ 疑似降智，请再聊 1 句确认'; btn='重新复测';
  }else if(v==='downgraded'){
    cls='bad'; title='🚨 已被降智（偷偷切到小模型了）'; btn='复测是否恢复';
  }else if(v==='unverified_relay'){
    cls='purple'; title='❓ 当前中转站不支持检测'; btn='重新测一次';
  }else if(v==='unsupported_endpoint'){
    cls='info'; title='ℹ️ API Key 模式无需检测'; btn='重新测一次';
  }else if(s.retesting){
    cls='info'; title=s.downgrade_since?'🔍 等待复测是否恢复…':'🔍 等待新对话检测…'; btn='重新等待';
  }
  document.getElementById('hero').className='hero '+cls;
  document.getElementById('hero-title').textContent=title;
  document.getElementById('hero-desc').textContent=s.overall_summary||'';
  document.getElementById('btn-retest').textContent=btn;

  const pills=[];
  if(s.last_checked_at) pills.push('最近检测：'+fmtTime(s.last_checked_at));
  if(s.last_model) pills.push('模型：'+s.last_model);
  if(s.downgrade_since && v!=='normal') pills.push('已降智：'+fmtDur(s.downgrade_since)+'（自 '+fmtTime(s.downgrade_since)+'）');
  if(s.recovered_at && v==='normal'){
    const dur=s.last_downgrade_since?'（曾降智 '+fmtDur(s.last_downgrade_since,s.recovered_at)+'）':'';
    pills.push('恢复于：'+fmtTime(s.recovered_at)+dur);
  }
  document.getElementById('pills').innerHTML=pills.map(p=>'<span class="pill">'+esc(p)+'</span>').join('');

  const alerts=[];
  if(s.mixed_pool_warning) alerts.push(s.mixed_pool_warning);
  if(s.stale && v!=='no_data') alerts.push('上次检测已超过 24 小时，发一句对话即可看今天是否恢复。');
  document.getElementById('alerts').innerHTML=alerts.map(a=>'<div class="alert">💡 '+esc(a)+'</div>').join('');

  const turns=(Array.isArray(s.recent_turns)?s.recent_turns:[]).filter(t=>t.verdict!=='skipped').slice(-6).reverse();
  const listEl=document.getElementById('list');
  if(!turns.length){
    listEl.innerHTML='<div class="empty">还没有大模型检测记录，发一句对话后点“刷新”即可看到。</div>';
  }else{
    const rows=turns.map(t=>{
      const m=t.requested_model||t.response_model||'-';
      let tag='<span class="tag muted">未知</span>';
      if(t.verdict==='normal') tag='<span class="tag ok">✅ 正常</span>';
      else if(t.verdict==='downgraded') tag='<span class="tag bad">❌ 降智</span>';
      else if(t.verdict==='unverified_relay') tag='<span class="tag purple">❓ 中转不支持</span>';
      return '<tr><td>'+esc(fmtTime(t.timestamp))+'</td><td>'+esc(m)+'</td><td>'+tag+'</td></tr>';
    }).join('');
    listEl.innerHTML='<table><thead><tr><th>时间</th><th>模型</th><th>结果</th></tr></thead><tbody>'+rows+'</tbody></table>';
  }

  document.getElementById('tech').textContent=
    '上游：'+(s.upstream_url||'-')+' · 监听：'+(s.listen_addr||'-')+
    ' · 有效前沿回合：'+(s.frontier_turns||0)+'（正常 '+(s.frontier_normal_turns||0)+
    ' / 缺失 '+(s.frontier_missing_turns||0)+' / 未透传 '+(s.frontier_unverified_turns||0)+'）'+
    (INIT.dashboard_url?' · 网页看板：'+INIT.dashboard_url:'');
  requestAnimationFrame(notifySize);
}

function sendRPC(method, params){
  return new Promise((resolve, reject)=>{
    const id=nextId++;
    pending.set(id,{resolve,reject});
    window.parent.postMessage({jsonrpc:'2.0',id,method,params},'*');
    setTimeout(()=>{
      if(pending.has(id)){pending.delete(id);reject(new Error('timeout'));}
    },12000);
  });
}

async function act(toolName){
  const msgEl=document.getElementById('status-msg');
  msgEl.textContent='处理中…';
  try{
    const res=await sendRPC('tools/call',{name:toolName,arguments:{}});
    if(res&&res.structuredContent&&res.structuredContent.overall_verdict){
      render(res.structuredContent);
    }
    if(toolName==='start_codex_recovery_retest') msgEl.textContent='已进入复测，发一句话后点刷新';
    else if(toolName==='open_codex_downgrade_dashboard') msgEl.textContent='已打开独立窗口';
    else if(toolName==='clear_codex_downgrade_history') msgEl.textContent='已清空记录';
    else msgEl.textContent='已刷新';
  }catch(e){
    msgEl.textContent='可在浏览器打开看板查看';
  }
}

window.addEventListener('message', ev=>{
  const msg=ev.data;
  if(!msg||typeof msg!=='object'||msg.jsonrpc!=='2.0')return;
  if(msg.id!==undefined && (msg.result!==undefined||msg.error!==undefined)){
    const p=pending.get(msg.id);
    if(p){pending.delete(msg.id); msg.error?p.reject(msg.error):p.resolve(msg.result);}
    return;
  }
  if(msg.method==='ping' && msg.id!==undefined){
    window.parent.postMessage({jsonrpc:'2.0',id:msg.id,result:{}},'*');
    return;
  }
  if(msg.method==='ui/notifications/tool-result'){
    const sc=msg.params&&msg.params.structuredContent;
    if(sc&&sc.overall_verdict) render(sc);
  }else if(msg.method==='ui/notifications/host-context-changed'){
    applyHostContext(msg.params);
  }
});

// Detect prefers-color-scheme fallback before host handshake completes.
if(window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches){
  document.documentElement.setAttribute('data-theme','dark');
}
render(currentSnap);

if(window.ResizeObserver){
  new ResizeObserver(()=>notifySize()).observe(document.body);
}

// SEP-1865 MCP Apps handshake
sendRPC('ui/initialize',{
  appInfo:{name:'codex-downgrade-watch',version:'1.3.0'},
  appCapabilities:{},
  protocolVersion:'2026-01-26'
}).then(res=>{
  if(res&&res.hostContext) applyHostContext(res.hostContext);
  window.parent.postMessage({jsonrpc:'2.0',method:'ui/notifications/initialized',params:{}},'*');
  notifySize();
}).catch(()=>{});
</script>
</body>
</html>`, safeJSON)
}
