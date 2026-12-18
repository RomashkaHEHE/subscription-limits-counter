'use strict';
// Dashboard. Plain DOM, no build step: what you see here is what runs.

const S = {
  me: null, ov: null, usage: null, adminGroups: null,
  group: +localStorage.getItem('slc.group') || 0,
  period: localStorage.getItem('slc.period') || 'window',
  tool: '', user: 0, device: 0, model: '', project: '',
  open: new Set(), live: false, route: location.hash === '#admin' ? 'admin' : 'main',
};
const SVC = { claude: 'Claude', codex: 'Codex' };
const KIND = { '5h': '5 часов', '7d': '7 дней' };
const PALETTE = ['#8fa3b8', '#c2a58c', '#93b28f', '#b08fae', '#bdb68c', '#8cb5b2', '#b8918f', '#a49cc4'];

// ---------- helpers ----------
function h(tag, attrs, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'class') el.className = v;
    else if (k === 'style' && typeof v === 'object') Object.assign(el.style, v);
    else el.setAttribute(k, v === true ? '' : v);
  }
  for (const c of kids.flat(9)) if (c != null && c !== false) el.append(c instanceof Node ? c : String(c));
  return el;
}
function svg(tag, attrs, ...kids) {
  const el = document.createElementNS('http://www.w3.org/2000/svg', tag);
  for (const [k, v] of Object.entries(attrs || {})) if (v != null) el.setAttribute(k, v);
  for (const c of kids.flat(9)) if (c != null) el.append(c);
  return el;
}
async function api(path, opts = {}) {
  const r = await fetch(path, { credentials: 'same-origin', cache: 'no-store', ...opts,
    headers: { 'Content-Type': 'application/json', ...(opts.headers || {}) } });
  if (r.status === 401 && !path.startsWith('/api/session')) { S.me = null; render(); throw new Error('unauthorized'); }
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(j.error || ('HTTP ' + r.status));
  return j;
}
const fmtTok = n => { n = +n || 0; return n >= 1e9 ? (n / 1e9).toFixed(2) + 'B' : n >= 1e6 ? (n / 1e6).toFixed(1) + 'M' : n >= 1e3 ? (n / 1e3).toFixed(n >= 1e4 ? 0 : 1) + 'k' : String(n); };
const fmtUsd = n => '$' + ((+n || 0) >= 100 ? (+n).toFixed(0) : (+n || 0).toFixed(2));
const fmtPct = (n, d = 1) => (+n || 0).toFixed(d).replace(/\.0+$/, '') + '%';
const fmtInt = n => (+n || 0).toLocaleString('ru-RU');
function fmtWhen(ms) {
  const d = new Date(ms), n = new Date();
  const t = d.toLocaleTimeString('ru-RU', { hour: '2-digit', minute: '2-digit' });
  if (d.toDateString() === n.toDateString()) return 'сегодня ' + t;
  const y = new Date(n); y.setDate(n.getDate() + 1);
  if (d.toDateString() === y.toDateString()) return 'завтра ' + t;
  return d.toLocaleDateString('ru-RU', { day: '2-digit', month: '2-digit' }) + ' ' + t;
}
function fmtIn(ms) {
  let s = Math.max(0, (ms - Date.now()) / 1000);
  const d = Math.floor(s / 86400); s -= d * 86400;
  const hh = Math.floor(s / 3600); s -= hh * 3600;
  const m = Math.floor(s / 60);
  if (d) return `${d} д ${hh} ч`;
  if (hh) return `${hh} ч ${m} мин`;
  return `${m} мин`;
}
function fmtAgo(ms) {
  if (!ms) return 'никогда';
  const s = (Date.now() - ms) / 1000;
  if (s < 90) return 'только что';
  if (s < 3600) return Math.round(s / 60) + ' мин назад';
  if (s < 86400) return Math.round(s / 3600) + ' ч назад';
  return Math.round(s / 86400) + ' д назад';
}
const q = text => h('span', { class: 'q', 'data-tip': text }, '?');

// tooltip
const tipEl = document.getElementById('tip');
document.addEventListener('mouseover', e => {
  const t = e.target.closest('[data-tip]');
  if (!t) { tipEl.classList.add('hidden'); return; }
  tipEl.textContent = t.getAttribute('data-tip');
  tipEl.classList.remove('hidden');
});
document.addEventListener('mousemove', e => {
  if (tipEl.classList.contains('hidden')) return;
  const w = tipEl.offsetWidth, hh = tipEl.offsetHeight;
  tipEl.style.left = Math.min(e.clientX + 12, innerWidth - w - 8) + 'px';
  tipEl.style.top = (e.clientY + 16 + hh > innerHeight ? e.clientY - hh - 10 : e.clientY + 16) + 'px';
});

// ---------- data ----------
function users() { return (S.ov && S.ov.users) || []; }
function devices() { return users().flatMap(u => u.devices); }
function userColor(uid) {
  const i = users().findIndex(u => u.id === uid);
  return PALETTE[(i < 0 ? 0 : i) % PALETTE.length];
}
function devColor(did) {
  for (const u of users()) {
    const i = u.devices.findIndex(d => d.id === did);
    if (i >= 0) {
      const base = userColor(u.id);
      return i === 0 ? base : shade(base, [-.22, .18, -.38, .3][(i - 1) % 4]);
    }
  }
  return '#666';
}
function shade(hex, f) {
  const n = parseInt(hex.slice(1), 16);
  const c = [n >> 16, (n >> 8) & 255, n & 255].map(v => Math.round(f < 0 ? v * (1 + f) : v + (255 - v) * f));
  return '#' + c.map(v => v.toString(16).padStart(2, '0')).join('');
}
const userName = uid => (users().find(u => u.id === uid) || {}).name || '—';
const devById = id => devices().find(d => d.id === id);

function periodRange() {
  const now = Date.now();
  if (S.period === '24h') return [now - 864e5, now];
  if (S.period === '30d') return [now - 30 * 864e5, now];
  if (S.period === '7d') return [now - 7 * 864e5, now];
  // current 7-day window(s)
  let start = 0;
  for (const s of (S.ov && S.ov.services) || []) {
    if (S.tool && s.id !== S.tool) continue;
    for (const w of s.windows) if (w.kind === '7d' && (!start || w.start < start)) start = w.start;
  }
  return [start || now - 7 * 864e5, now];
}

async function loadOverview() {
  const g = S.me.user.is_admin && S.group ? '?group=' + S.group : '';
  S.ov = await api('/api/overview' + g);
}
async function loadUsage() {
  const [from, to] = periodRange();
  const p = new URLSearchParams({ from, to: to + 60000, tz: -new Date().getTimezoneOffset() });
  if (S.me.user.is_admin && S.group) p.set('group', S.group);
  for (const k of ['tool', 'user', 'device', 'model', 'project']) if (S[k]) p.set(k, S[k]);
  S.usage = await api('/api/usage?' + p);
}

let es, usageTimer;
function connectStream() {
  if (es) es.close();
  const g = S.me.user.is_admin && S.group ? '?group=' + S.group : '';
  es = new EventSource('/api/stream' + g);
  es.onopen = () => { S.live = true; paintLive(); };
  es.onerror = () => { S.live = false; paintLive(); };
  es.onmessage = async () => {
    if (S.route !== 'main') return;
    try { await loadOverview(); renderMain(); } catch (e) {}
    clearTimeout(usageTimer);
    usageTimer = setTimeout(async () => { try { await loadUsage(); renderMain(); } catch (e) {} }, 2500);
  };
}
function paintLive() {
  const el = document.querySelector('.live');
  if (el) { el.classList.toggle('on', S.live); el.setAttribute('data-tip', S.live ? 'обновляется в реальном времени' : 'нет связи с сервером'); }
}

// ---------- shell ----------
const app = document.getElementById('app');

async function boot() {
  try { S.me = await api('/api/me'); } catch (e) { S.me = null; }
  if (!S.me) return render();
  const groups = S.me.groups || [];
  if (S.me.user.is_admin && !groups.some(g => g.id === S.group)) S.group = groups[0] ? groups[0].id : 0;
  await refreshAll();
  connectStream();
  setInterval(() => { if (S.route === 'main') renderMain(); }, 30000); // countdowns
}

async function refreshAll() {
  try {
    if (S.route === 'admin') S.adminGroups = await api('/api/admin/groups');
    else { await loadOverview(); await loadUsage(); }
  } catch (e) { console.error(e); }
  render();
}

function render() {
  app.textContent = '';
  if (!S.me) return app.append(loginView());
  app.append(topBar(), h('main', { id: 'main' }), footer());
  if (S.route === 'admin') renderAdmin(); else renderMain();
}

function logo(size = 14) {
  return svg('svg', { width: size, height: size, viewBox: '0 0 16 16' },
    svg('rect', { x: 4, y: 1, width: 8, height: 14, fill: 'none', stroke: '#e7e7e9', 'stroke-width': 1.5 }),
    svg('rect', { x: 6, y: 8, width: 4, height: 5, fill: '#e7e7e9' }));
}

function topBar() {
  const me = S.me;
  const groups = me.groups || [];
  return h('div', { class: 'top' },
    h('a', { class: 'brand', href: '#', onclick: e => { e.preventDefault(); go('main'); } }, logo(), 'Лимиты'),
    me.user.is_admin && S.route === 'main' && groups.length > 1 ? h('select', {
      onchange: async e => { S.group = +e.target.value; localStorage.setItem('slc.group', S.group); clearFilters(); connectStream(); await refreshAll(); },
    }, groups.map(g => h('option', { value: g.id, selected: g.id === S.group }, g.name))) :
      h('span', { class: 'muted' }, me.user.is_admin ? '' : (groups[0] || {}).name),
    h('span', { class: 'live' + (S.live ? ' on' : '') }),
    h('span', { class: 'sp' }),
    !me.user.is_admin ? h('button', { onclick: installModal }, '+ устройство') : null,
    me.user.is_admin ? h('button', { class: 'ghost', onclick: () => go(S.route === 'admin' ? 'main' : 'admin') }, S.route === 'admin' ? 'мониторинг' : 'управление') : null,
    h('span', { class: 'muted' }, me.user.name),
    h('button', { class: 'ghost', onclick: logout, 'data-tip': 'выйти' }, '⏻'),
  );
}

function footer() {
  return h('footer', {},
    S.me && S.me.source_url ? h('a', { href: S.me.source_url, target: '_blank', rel: 'noopener' }, 'исходный код') : null,
    S.me && S.me.version ? h('span', {}, 'агент ' + S.me.version) : null);
}

function go(route) {
  S.route = route;
  history.replaceState(null, '', route === 'admin' ? '#admin' : location.pathname);
  refreshAll();
}

async function logout() {
  await fetch('/api/session', { method: 'DELETE' });
  S.me = null; if (es) es.close(); render();
}

function loginView() {
  const inp = h('input', { type: 'password', placeholder: 'API-ключ', autocomplete: 'current-password', autofocus: true });
  const err = h('div', { class: 'err' });
  return h('div', { class: 'login' },
    h('div', { class: 'brand' }, logo(16), 'Лимиты'),
    h('form', { onsubmit: async e => {
      e.preventDefault(); err.textContent = '';
      const r = await fetch('/api/session', { method: 'POST', headers: { Authorization: 'Bearer ' + inp.value.trim() } });
      if (!r.ok) { err.textContent = 'Неверный ключ'; return; }
      boot();
    } }, inp, h('button', { class: 'primary' }, 'Войти')),
    err);
}

// ---------- main ----------
function clearFilters() { S.user = S.device = 0; S.model = S.project = ''; }

function setFilter(patch) {
  Object.assign(S, patch);
  loadUsage().then(renderMain).catch(() => {});
  renderMain();
}

function renderMain() {
  const main = document.getElementById('main');
  if (!main) return;
  const y = scrollY;
  main.textContent = '';
  const ov = S.ov;
  if (!ov || ov.empty) {
    main.append(h('div', { class: 'empty' }, S.me.user.is_admin ? 'Групп пока нет.' : 'Нет данных.'),
      S.me.user.is_admin ? h('button', { onclick: () => go('admin') }, 'Создать группу') : null);
    return;
  }
  const svcs = ov.services || [];
  main.append(h('section', {},
    svcs.length ? h('div', { class: 'services' }, svcs.map(serviceCard)) :
      h('div', { class: 'empty' }, ov.provider_error ? 'Провайдер недоступен: ' + ov.provider_error : 'Ждём данные провайдера…')));
  main.append(analytics());
  scrollTo(0, y);
}

function serviceCard(s) {
  const card = h('div', { class: 'svc' },
    h('div', { class: 'svc-head' },
      h('span', { class: 'svc-name' }, SVC[s.id] || s.id),
      h('span', { class: 'svc-plan' }, s.plan || ''),
      h('span', { class: 'sp' }),
      s.status && s.status !== 'active' ? h('span', { class: 'faint' }, s.status) : null),
    s.windows.length ? s.windows.map(w => windowBlock(s, w)) : h('div', { class: 'empty' }, 'нет активных окон'));
  return card;
}

function windowBlock(s, w) {
  // per-user parts
  const byUser = new Map();
  for (const p of w.parts) {
    const u = byUser.get(p.user_id) || { pct: 0, cost: 0, tokens: 0, devs: [] };
    u.pct += p.pct; u.cost += p.cost; u.tokens += p.tokens; u.devs.push(p);
    byUser.set(p.user_id, u);
  }
  const segs = [];
  for (const u of users()) {
    const x = byUser.get(u.id);
    if (!x || x.pct <= 0.01) continue;
    segs.push(h('i', { style: { width: x.pct + '%', background: userColor(u.id) }, 'data-tip': `${u.name}: ${fmtPct(x.pct)} · ≈${fmtUsd(x.cost)}` }));
  }
  if (w.before > 0.01) segs.unshift(h('i', { class: 'before', style: { width: w.before + '%' }, 'data-tip': `до начала мониторинга: ${fmtPct(w.before)}` }));
  if (w.untracked > 0.01) segs.push(h('i', { class: 'untracked', style: { width: w.untracked + '%' }, 'data-tip': `без устройства с мониторингом: ${fmtPct(w.untracked)}` }));

  const rows = [];
  for (const u of users()) {
    const x = byUser.get(u.id) || { pct: 0, cost: 0, tokens: 0, devs: [] };
    const open = S.open.has(u.id);
    const online = u.devices.some(d => d.online);
    rows.push(h('tr', { class: 'u', onclick: () => {
      if (open) S.open.delete(u.id); else S.open.add(u.id);
      setFilter({ user: S.user === u.id && open ? 0 : u.id, device: 0 });
    } },
      h('td', {}, h('span', { class: 'caret' }, u.devices.length ? (open ? '▾' : '▸') : ''),
        h('span', { class: 'sw', style: { background: userColor(u.id) } }), u.name,
        online ? h('span', { class: 'dot on', 'data-tip': 'есть устройства онлайн' }) : null),
      h('td', { class: 'n' }, x.pct > 0 ? fmtPct(x.pct) : h('span', { class: 'faint' }, '0%')),
      h('td', { class: 'n muted' }, x.cost ? '≈' + fmtUsd(x.cost) : '')));
    if (open) {
      for (const d of u.devices.filter(d => !d.revoked || x.devs.some(p => p.device_id === d.id))) {
        const p = x.devs.find(p => p.device_id === d.id) || { pct: 0, cost: 0 };
        rows.push(h('tr', { class: 'd', onclick: e => { e.stopPropagation(); setFilter({ device: S.device === d.id ? 0 : d.id, user: u.id }); } },
          h('td', {}, h('span', { class: 'sw', style: { background: devColor(d.id) } }), d.name,
            h('span', { class: 'dot' + (d.online ? ' on' : ''), 'data-tip': d.online ? 'онлайн' : 'был ' + fmtAgo(d.last_seen) })),
          h('td', { class: 'n' }, fmtPct(p.pct)),
          h('td', { class: 'n' }, p.cost ? '≈' + fmtUsd(p.cost) : '')));
      }
    }
  }
  if (w.before > 0.05) rows.push(h('tr', {}, h('td', { class: 'faint' }, h('span', { class: 'caret' }), h('span', { class: 'sw', style: { background: '#2b2b30' } }), 'до мониторинга'), h('td', { class: 'n faint' }, fmtPct(w.before)), h('td', {})));
  if (w.untracked > 0.05) rows.push(h('tr', {}, h('td', { class: 'faint' }, h('span', { class: 'caret' }), h('span', { class: 'sw', style: { background: '#34343a' } }), 'не отслежено',
    q('Лимит вырос, когда ни одно устройство с мониторингом не тратило токены: устройство без агента или задержка данных провайдера.')), h('td', { class: 'n faint' }, fmtPct(w.untracked)), h('td', {})));

  const resets = (w.resets || []).filter(r => r.reason !== 'planned' && r.ts > w.start - 86400e3);
  return h('div', { class: 'win' },
    h('div', { class: 'win-top' },
      h('div', {},
        h('div', { class: 'win-kind' }, KIND[w.kind] || w.kind),
        h('div', { class: 'big' }, fmtPct(w.remaining, w.remaining < 10 ? 1 : 0), h('small', {}, 'осталось'))),
      h('span', { class: 'sp' }),
      h('div', { class: 'win-meta' },
        w.reset_at ? h('div', { 'data-tip': new Date(w.reset_at).toLocaleString('ru-RU') }, 'сброс через ' + fmtIn(w.reset_at)) : null,
        h('div', { class: 'faint' }, w.reset_at ? fmtWhen(w.reset_at) : ''),
        resets.length ? h('div', { class: 'faint', 'data-tip': resets.map(r => fmtWhen(r.ts) + ' — ' + r.reason).join('\n') }, 'внеплановый сброс') : null)),
    h('div', { class: 'bar' }, segs),
    sparkline(w),
    h('table', { class: 'rows' }, rows));
}

function sparkline(w) {
  const pts = (w.history || []).slice();
  if (pts.length < 2) return null;
  const end = w.reset_at || Date.now();
  const x0 = w.start, W = 400, H = 34;
  pts.push([Date.now(), pts[pts.length - 1][1]]);
  const X = t => ((t - x0) / (end - x0)) * W;
  const Y = v => H - 2 - (v / 100) * (H - 4);
  let d = '';
  pts.forEach(([t, v], i) => { d += (i ? 'L' : 'M') + X(t).toFixed(1) + ' ' + Y(v).toFixed(1); });
  const nowX = X(Date.now());
  // linear projection of the current pace to the reset
  const first = pts[0], last = pts[pts.length - 1];
  let proj = null;
  if (last[0] > first[0] && last[1] > first[1]) {
    const rate = (last[1] - first[1]) / (last[0] - first[0]);
    const atEnd = last[1] + rate * (end - last[0]);
    proj = svg('line', { x1: nowX, y1: Y(last[1]), x2: W, y2: Y(Math.min(atEnd, 110)), stroke: '#55555b', 'stroke-dasharray': '2 3', 'stroke-width': 1 });
  }
  return svg('svg', { class: 'spark', viewBox: `0 0 ${W} ${H}`, preserveAspectRatio: 'none' },
    svg('line', { x1: 0, y1: Y(100), x2: W, y2: Y(100), stroke: '#1f1f22', 'stroke-width': 1 }),
    proj,
    svg('path', { d, fill: 'none', stroke: '#8b8b91', 'stroke-width': 1.2, 'vector-effect': 'non-scaling-stroke' }));
}

// ---------- analytics ----------
function seg(options, value, onpick) {
  return h('div', { class: 'seg' }, options.map(([v, label]) =>
    h('button', { class: v === value ? 'on' : '', onclick: () => onpick(v) }, label)));
}

function analytics() {
  const u = S.usage;
  const sec = h('section', {});
  sec.append(h('h2', {}, 'Расход', h('span', { class: 'sp' }),
    seg([['', 'все'], ['claude', 'Claude'], ['codex', 'Codex']], S.tool, v => setFilter({ tool: v })),
    seg([['window', 'окно'], ['24h', '24 ч'], ['7d', '7 д'], ['30d', '30 д']], S.period, v => { S.period = v; localStorage.setItem('slc.period', v); setFilter({}); })));

  const chips = [];
  const chip = (label, clear) => h('span', { class: 'chip' }, label, h('button', { onclick: clear }, '×'));
  if (S.user) chips.push(chip(userName(S.user), () => setFilter({ user: 0, device: 0 })));
  if (S.device) chips.push(chip((devById(S.device) || {}).name || 'устройство', () => setFilter({ device: 0 })));
  if (S.model) chips.push(chip(S.model, () => setFilter({ model: '' })));
  if (S.project) chips.push(chip(S.project, () => setFilter({ project: '' })));
  if (chips.length) sec.append(h('div', { class: 'filters' }, chips));
  if (S.device && devById(S.device)) sec.append(devicePanel(devById(S.device)));
  if (!u) return sec;

  const t = (u.totals && u.totals[0]) || {};
  const inputAll = (t.in || 0) + (t.cr || 0) + (t.cw || 0) + (t.cw1h || 0);
  const hit = inputAll ? (t.cr || 0) / inputAll * 100 : 0;
  const kpi = (v, label, tip) => h('div', { class: 'kpi' }, h('b', {}, v), h('span', {}, label, tip ? q(tip) : null));
  sec.append(h('div', { class: 'kpis' },
    kpi('≈' + fmtUsd(t.cost), 'по ценам API', 'Оценка по публичным ценам API. Используется как вес, когда рост процента провайдера делится между устройствами.'),
    kpi(fmtInt(t.n), 'запросов'),
    kpi(fmtTok(t.in), 'input'),
    kpi(fmtTok(t.out), 'output'),
    kpi(fmtTok(t.cr), 'cache read'),
    kpi(fmtTok((t.cw || 0) + (t.cw1h || 0)), 'cache write'),
    kpi(fmtPct(hit, 0), 'попаданий в кэш', 'Доля входных токенов, прочитанных из кэша. Чем выше, тем дешевле контекст.'),
    kpi(t.cost ? fmtPct((t.sub_cost || 0) / t.cost * 100, 0) : '—', 'на субагентов')));

  sec.append(chart(u));

  const grid = h('div', { class: 'grid2' });
  grid.append(aggTable('Модели', u.by_model, r => r.key || '—', r => setFilter({ model: S.model === r.key ? '' : r.key })));
  grid.append(aggTable('Проекты', u.by_project, r => r.key || '—', r => setFilter({ project: S.project === r.key ? '' : r.key })));
  if (!S.device) grid.append(aggTable('Устройства', u.by_device, r => { const d = devById(+r.key); return d ? d.name + ' · ' + userName(d.user_id) : '#' + r.key; },
    r => { const d = devById(+r.key); if (d) setFilter({ device: d.id, user: d.user_id }); }));
  grid.append(sessionsTable(u));
  grid.append(callsTable(u.calls || []));
  if ((u.by_effort || []).some(r => r.key)) grid.append(aggTable('Effort', u.by_effort, r => r.key || 'не указан'));
  sec.append(grid);
  return sec;
}

function aggTable(title, rows, label, onclick) {
  rows = rows || [];
  const maxCost = Math.max(...rows.map(r => r.cost), 0.0001);
  return h('div', { class: 'tbl' },
    h('h3', {}, title),
    rows.length ? h('table', {},
      h('tr', {}, h('th', {}, ''), h('th', {}, '≈$'), h('th', {}, 'запр.'), h('th', {}, 'in'), h('th', {}, 'out'), h('th', {}, 'cache r/w')),
      rows.map(r => h('tr', { class: onclick ? 'click' : '', onclick: onclick ? () => onclick(r) : null },
        h('td', { class: 'meter', style: { '--w': (r.cost / maxCost * 100).toFixed(1) + '%' } }, label(r)),
        h('td', {}, fmtUsd(r.cost)), h('td', { class: 'muted' }, fmtInt(r.n)),
        h('td', { class: 'muted' }, fmtTok(r.in)), h('td', { class: 'muted' }, fmtTok(r.out)),
        h('td', { class: 'muted' }, fmtTok(r.cr) + ' / ' + fmtTok(r.cw + r.cw1h))))) :
      h('div', { class: 'empty' }, 'нет данных'));
}

function sessionsTable(u) {
  const rows = u.sessions || [];
  const meta = u.session_meta || {};
  const dur = r => { const m = Math.round((r.last - r.first) / 60000); return m < 60 ? m + ' мин' : (m / 60).toFixed(1) + ' ч'; };
  return h('div', { class: 'tbl' },
    h('h3', {}, 'Дорогие сессии'),
    rows.length ? h('table', {},
      h('tr', {}, h('th', {}, ''), h('th', {}, '≈$'), h('th', {}, 'запр.'), h('th', {}, 'длит.'), h('th', {}, 'кэш')),
      rows.map(r => {
        const m = meta[r.key] || {};
        const d = devById(m.device_id);
        const inAll = r.in + r.cr + r.cw + r.cw1h;
        return h('tr', { 'data-tip': `${r.key}\n${m.model || ''}\n${new Date(r.first).toLocaleString('ru-RU')}` },
          h('td', {}, r.key2 || '—', h('div', { class: 'faint', style: { fontSize: '11px' } }, [SVC[m.tool], d && d.name, m.model].filter(Boolean).join(' · '))),
          h('td', {}, fmtUsd(r.cost)), h('td', { class: 'muted' }, fmtInt(r.n)), h('td', { class: 'muted' }, dur(r)),
          h('td', { class: 'muted' }, inAll ? fmtPct(r.cr / inAll * 100, 0) : '—'));
      })) : h('div', { class: 'empty' }, 'нет данных'));
}

function callsTable(calls) {
  const max = Math.max(...calls.map(c => c.n), 1);
  const isImg = n => /image/i.test(n);
  return h('div', { class: 'tbl' },
    h('h3', {}, 'Инструменты', h('span', { class: 'sp' }),
      calls.some(c => isImg(c.name)) ? h('span', {}, 'изображений: ' + calls.filter(c => isImg(c.name)).reduce((a, c) => a + c.n, 0)) : null),
    calls.length ? h('table', {},
      calls.map(c => h('tr', {},
        h('td', { class: 'meter', style: { '--w': (c.n / max * 100).toFixed(1) + '%' } }, c.name, h('span', { class: 'faint' }, ' · ' + (SVC[c.tool] || c.tool))),
        h('td', {}, fmtInt(c.n))))) :
      h('div', { class: 'empty' }, 'нет данных'));
}

function chart(u) {
  const series = u.series || [];
  const box = h('div', { class: 'chart' });
  if (!series.length) { box.append(h('div', { class: 'empty' }, 'нет данных за период')); return box; }
  const byDevice = !!(S.user || S.device);
  const keyOf = r => byDevice ? +r.key2 : ((devById(+r.key2) || {}).user_id || 0);
  const colorOf = k => byDevice ? devColor(k) : userColor(k);
  const nameOf = k => byDevice ? ((devById(k) || {}).name || '#' + k) : userName(k);
  const buckets = new Map();
  const keys = new Set();
  for (const r of series) {
    const t = +r.key, k = keyOf(r);
    keys.add(k);
    const b = buckets.get(t) || new Map();
    b.set(k, (b.get(k) || 0) + r.cost);
    buckets.set(t, b);
  }
  const step = u.bucket;
  const from = Math.floor(u.from / step) * step;
  const times = [];
  for (let t = Math.min(from, Math.min(...buckets.keys())); t <= u.to; t += step) times.push(t);
  const nearest = t => { for (const k of buckets.keys()) if (Math.abs(k - t) < step / 2) return buckets.get(k); return null; };
  const max = Math.max(...times.map(t => { const b = nearest(t); return b ? [...b.values()].reduce((a, v) => a + v, 0) : 0; }), 1e-6);
  const W = 1000, H = 150, n = times.length, bw = W / n;
  const g = [];
  times.forEach((t, i) => {
    const b = nearest(t);
    let y = H;
    const lines = [];
    if (b) for (const k of keys) {
      const v = b.get(k) || 0;
      if (!v) continue;
      const hh = v / max * (H - 8);
      y -= hh;
      g.push(svg('rect', { x: (i * bw + bw * 0.12).toFixed(1), y: y.toFixed(1), width: Math.max(bw * 0.76, 1).toFixed(1), height: Math.max(hh, 0.5).toFixed(1), fill: colorOf(k) }));
      lines.push(`${nameOf(k)}: ${fmtUsd(v)}`);
    }
    const label = step >= 864e5 ? new Date(t).toLocaleDateString('ru-RU', { day: '2-digit', month: '2-digit' }) :
      new Date(t).toLocaleString('ru-RU', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' });
    const hit = svg('rect', { x: i * bw, y: 0, width: bw, height: H, fill: 'transparent', 'data-tip': label + (lines.length ? '\n' + lines.join('\n') : '\n—') });
    g.push(hit);
  });
  const axis = [];
  const every = Math.ceil(n / 8);
  times.forEach((t, i) => {
    if (i % every) return;
    const label = step >= 864e5 ? new Date(t).toLocaleDateString('ru-RU', { day: '2-digit', month: '2-digit' }) :
      new Date(t).toLocaleTimeString('ru-RU', { hour: '2-digit', minute: '2-digit' });
    axis.push(svg('text', { x: i * bw + 2, y: H + 14, fill: '#55555b', 'font-size': 11 }, label));
  });
  box.append(svg('svg', { viewBox: `0 0 ${W} ${H + 18}`, preserveAspectRatio: 'none', style: 'height:170px' },
    svg('line', { x1: 0, y1: H + 0.5, x2: W, y2: H + 0.5, stroke: '#1f1f22' }), g, axis,
    svg('text', { x: 4, y: 11, fill: '#55555b', 'font-size': 11 }, fmtUsd(max))));
  box.append(h('div', { class: 'legend' }, [...keys].map(k => h('span', {}, h('span', { class: 'sw', style: { background: colorOf(k) } }), nameOf(k)))));
  return box;
}

// ---------- device panel ----------
function canEdit(d) { return S.me.user.is_admin || d.user_id === S.me.user.id; }

function devicePanel(d) {
  const det = d.detect || {};
  const agentLine = (name, r) => {
    if (!r) return h('span', { class: 'faint' }, name + ': не установлен');
    if (r.ours) return h('span', {}, name + ': ', h('span', { class: 'ok' }, 'учитывается'));
    return h('span', {}, name + ': ', h('span', { class: 'bad', 'data-tip': 'Настроен на ' + r.host + '. Эти запросы не относятся к подписке и не учитываются.' }, r.host));
  };
  const props = [
    d.online ? h('span', { class: 'ok' }, 'онлайн') : h('span', {}, 'был ' + fmtAgo(d.last_seen)),
    d.os ? `${d.os}/${d.arch}` : null,
    d.version ? 'агент ' + d.version : null,
    d.paused ? h('span', { class: 'bad' }, 'на паузе') : null,
    d.revoked ? h('span', { class: 'bad' }, 'удалено') : null,
  ].filter(Boolean);
  const acts = [];
  if (canEdit(d) && !d.revoked) {
    acts.push(h('button', { onclick: async () => { const n = prompt('Название устройства', d.name); if (n && n.trim()) { await api('/api/devices/' + d.id, { method: 'PATCH', body: JSON.stringify({ name: n.trim() }) }); } } }, 'переименовать'));
    acts.push(h('button', { onclick: () => api('/api/devices/' + d.id, { method: 'PATCH', body: JSON.stringify({ tray: !d.tray }) }) }, d.tray ? 'скрыть из трея' : 'показать в трее'));
    acts.push(h('button', { onclick: () => api('/api/devices/' + d.id, { method: 'PATCH', body: JSON.stringify({ paused: !d.paused }) }) }, d.paused ? 'возобновить' : 'пауза'));
    acts.push(h('button', { class: 'danger', onclick: async () => { if (confirm(`Отключить «${d.name}»? История сохранится, агент на устройстве удалится из автозапуска.`)) { await api('/api/devices/' + d.id, { method: 'DELETE' }); setFilter({ device: 0 }); } } }, 'отключить'));
  }
  return h('div', { class: 'dev' },
    h('div', {}, h('div', { class: 'name' }, d.name), h('div', { class: 'props' }, props.map(x => h('span', {}, x)))),
    h('div', { class: 'acts' }, acts),
    d.detect ? h('div', { class: 'agents' }, agentLine('Claude Code', det.claude), agentLine('Codex', det.codex)) : null);
}

// ---------- install ----------
function detectOS() {
  const ua = navigator.userAgent;
  if (/Windows/i.test(ua)) return 'windows';
  if (/Mac OS X|Macintosh/i.test(ua)) return 'macos';
  if (/Linux|X11/i.test(ua)) return 'linux';
  return 'windows';
}

function modal(title, body) {
  const bg = h('div', { class: 'modal-bg', onclick: e => { if (e.target === bg) bg.remove(); } },
    h('div', { class: 'modal' }, h('h3', {}, title, h('span', { class: 'sp' }), h('button', { class: 'ghost', onclick: () => bg.remove() }, '×')), body));
  document.body.append(bg);
  const esc = e => { if (e.key === 'Escape') { bg.remove(); removeEventListener('keydown', esc); } };
  addEventListener('keydown', esc);
  return bg;
}

function copyBtn(text) {
  return h('button', { onclick: async e => { await navigator.clipboard.writeText(text); e.target.textContent = 'скопировано'; setTimeout(() => e.target.textContent = 'копировать', 1500); } }, 'копировать');
}

async function installModal() {
  let r;
  try { r = await api('/api/enroll-code', { method: 'POST' }); } catch (e) { alert(e.message); return; }
  let os = detectOS();
  const body = h('div', {});
  const paint = () => {
    body.textContent = '';
    const cmd = os === 'windows' ? r.ps : r.sh;
    body.append(
      seg([['windows', 'Windows'], ['macos', 'macOS'], ['linux', 'Linux']], os, v => { os = v; paint(); }),
      h('div', { class: 'cmd' }, h('code', { class: 'mono' }, cmd), copyBtn(cmd)),
      h('div', { class: 'faint', style: { fontSize: '12px' } },
        os === 'windows' ? 'PowerShell' : 'Терминал', ' · код одноразовый, действует до ',
        new Date(r.expires).toLocaleTimeString('ru-RU', { hour: '2-digit', minute: '2-digit' })));
  };
  paint();
  modal('Новое устройство', body);
}

// ---------- admin ----------
async function renderAdmin() {
  const main = document.getElementById('main');
  if (!main) return;
  main.textContent = '';
  const groups = S.adminGroups || [];
  const reload = async () => { S.adminGroups = await api('/api/admin/groups'); S.me = await api('/api/me'); render(); };
  const showKey = (title, key) => modal(title, h('div', {},
    h('div', { class: 'keybox mono' }, key), copyBtn(key),
    h('div', { class: 'faint', style: { fontSize: '12px', marginTop: '10px' } }, 'Ключ показывается один раз.')));

  for (const g of groups) {
    const uname = h('input', { placeholder: 'имя пользователя' });
    main.append(h('div', { class: 'agroup' },
      h('div', { class: 'agroup-head' },
        h('b', {}, g.name),
        h('span', { class: 'faint mono' }, g.key_hint || 'без ключа провайдера'),
        g.error ? h('span', { class: 'bad', style: { color: 'var(--bad)' } }, g.error) : null,
        h('span', { class: 'sp' }),
        h('button', { class: 'ghost', onclick: async () => { S.group = g.id; localStorage.setItem('slc.group', g.id); connectStream(); go('main'); } }, 'открыть'),
        h('button', { class: 'ghost', onclick: async () => { const n = prompt('Название группы', g.name); if (n) { await api('/api/admin/groups/' + g.id, { method: 'PATCH', body: JSON.stringify({ name: n }) }); reload(); } } }, 'переименовать'),
        h('button', { class: 'ghost', onclick: async () => { const k = prompt('API-ключ провайдера'); if (k != null) { try { await api('/api/admin/groups/' + g.id, { method: 'PATCH', body: JSON.stringify({ provider_key: k }) }); reload(); } catch (e) { alert(e.message); } } } }, 'ключ'),
        h('button', { class: 'ghost danger', onclick: async () => { if (confirm(`Удалить группу «${g.name}» со всеми пользователями?`)) { await api('/api/admin/groups/' + g.id, { method: 'DELETE' }); reload(); } } }, 'удалить')),
      h('table', {}, g.users.map(u => h('tr', {},
        h('td', {}, u.name), h('td', { class: 'muted' }, u.devices + ' устр.'),
        h('td', { class: 'right' },
          h('button', { class: 'ghost', onclick: async () => { const n = prompt('Имя', u.name); if (n) { await api('/api/admin/users/' + u.id, { method: 'PATCH', body: JSON.stringify({ name: n }) }); reload(); } } }, 'переименовать'),
          h('button', { class: 'ghost', onclick: async () => { if (confirm('Выдать новый ключ? Старый перестанет работать.')) { const r = await api('/api/admin/users/' + u.id + '/key', { method: 'POST' }); showKey(u.name, r.key); } } }, 'новый ключ'),
          h('button', { class: 'ghost danger', onclick: async () => { if (confirm(`Удалить «${u.name}»?`)) { await api('/api/admin/users/' + u.id, { method: 'DELETE' }); reload(); } } }, 'удалить'))))),
      h('div', { class: 'foot' }, h('form', { class: 'form', onsubmit: async e => {
        e.preventDefault();
        if (!uname.value.trim()) return;
        try { const r = await api('/api/admin/users', { method: 'POST', body: JSON.stringify({ group_id: g.id, name: uname.value.trim() }) }); await reload(); showKey(uname.value.trim(), r.key); } catch (er) { alert(er.message); }
      } }, uname, h('button', {}, 'добавить пользователя')))));
  }
  const gname = h('input', { placeholder: 'название группы' });
  const gkey = h('input', { placeholder: 'API-ключ провайдера', type: 'password' });
  const err = h('div', { class: 'err' });
  main.append(h('section', {}, h('h2', {}, 'Новая группа'),
    h('form', { class: 'form', onsubmit: async e => {
      e.preventDefault(); err.textContent = '';
      try { await api('/api/admin/groups', { method: 'POST', body: JSON.stringify({ name: gname.value, provider_key: gkey.value }) }); reload(); } catch (er) { err.textContent = er.message; }
    } }, gname, gkey, h('button', {}, 'создать')), err));
}

addEventListener('hashchange', () => { const r = location.hash === '#admin' ? 'admin' : 'main'; if (r !== S.route) { S.route = r; refreshAll(); } });
boot();
