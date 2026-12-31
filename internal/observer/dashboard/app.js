'use strict';

// Some browsers restore an older app frame instead of the requested size.
// Fit only a standalone app at launch. Never resize an ordinary browser tab.
if (location.search === '?window=popup' && window === top &&
    matchMedia('(display-mode: standalone), (display-mode: minimal-ui)').matches &&
    (innerWidth > 430 || innerHeight > 360)) {
  try {
    window.resizeTo(356 + Math.max(0,outerWidth-innerWidth), 268 + Math.max(0,outerHeight-innerHeight));
  } catch {
    // Window management is optional. Polling and alert controls must still work.
  }
}

const $ = id => document.getElementById(id);
const bell = $('bell');
const pad = n => String(n).padStart(2,'0');
let tag = '', pending = null, timer, feedbackTimer, muted = false;

function show(state, title, sub) {
  $('result').dataset.state = state;
  $('title').textContent = title;
  $('sub').textContent = sub;
}

function checkedAt(iso) {
  const date = new Date(iso);
  if (!iso || !Number.isFinite(date.getTime())) return '下一次对话时自动检测';
  const day = date.toDateString() === new Date().toDateString() ? '' : (date.getMonth()+1) + ' 月 ' + date.getDate() + ' 日 ';
  return '上次检测 ' + day + [date.getHours(),date.getMinutes(),date.getSeconds()].map(pad).join(':');
}

function feedback(text) {
  clearTimeout(feedbackTimer);
  $('feedback').textContent = text;
  feedbackTimer = setTimeout(() => { $('feedback').textContent = ''; }, 2500);
}

async function refresh(toggle = false) {
  if (pending) {
    if (!toggle || bell.disabled) return;
    // A background refresh must never swallow a click on the bell.
    pending.abort();
  }
  clearTimeout(timer);
  const request = new AbortController();
  pending = request;
  const timeout = setTimeout(() => request.abort(), 3500);
  if (toggle) bell.disabled = true;
  try {
    const path = toggle ? './alerts?enabled=' + muted + '&view=dashboard' : './status?format=json&view=dashboard';
    const r = await fetch(path, {
      method: toggle ? 'POST' : 'GET', signal:request.signal,
      headers: tag && !toggle ? {'If-None-Match':tag} : {}, cache:'no-store', redirect:'error'
    });
    if (r.status === 304 && tag && !toggle) return;
    if (!r.ok) throw Error();
    const s = await r.json();
    if (pending !== request) return;
    if (!['normal','downgraded','unknown','waiting'].includes(s.state) || !s.title) throw Error();
    tag = r.headers.get('ETag') || '';
    muted = s.inline_alerts_disabled;
    bell.setAttribute('aria-pressed',String(!muted));
    bell.title = muted ? '开启对话提醒' : '关闭对话提醒';
    bell.disabled = false;
    show(s.state, s.title, checkedAt(s.last_checked_at));
    if (toggle) feedback(s.storage_issue ? '设置未能保存，重启后请检查' : muted ? '已关闭对话提醒' : '已开启对话提醒');
  } catch {
    if (pending !== request) return;
    tag = '';
    bell.disabled = true;
    show('offline','检测服务未连接','请启动本机插件');
    if (toggle) feedback('未能确认提醒设置');
  } finally {
    clearTimeout(timeout);
    if (pending === request) {
      pending = null;
      if (!document.hidden) timer = setTimeout(() => refresh(), 5000);
    }
  }
}

bell.onclick = () => refresh(true);
document.addEventListener('visibilitychange',() => {
  clearTimeout(timer);
  if (!document.hidden) refresh();
});
refresh();
