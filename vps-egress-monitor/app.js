'use strict';

const $ = (id) => document.getElementById(id);
const SVG_NS = 'http://www.w3.org/2000/svg';
const UNITS = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
const SITE_LIMIT = 200;
const CONN_LIMIT = 200;

// 域名来自对端可控的 SNI / Host 头：所有内容都经 textContent 写入，不拼 HTML
function h(tag, props, ...kids) {
  const node = document.createElement(tag);
  if (props) Object.assign(node, props);
  node.append(...kids);
  return node;
}
function s(tag, attrs, text) {
  const node = document.createElementNS(SVG_NS, tag);
  for (const k in attrs) node.setAttribute(k, attrs[k]);
  if (text !== undefined) node.textContent = text;
  return node;
}

const tzMin = -new Date().getTimezoneOffset();
const state = { preset: '7d', from: 0, to: 0, q: '', overview: null, seq: 0 };

// ---------- 格式化 ----------

function fmtBytes(n) {
  let i = 0;
  while (n >= 1024 && i < UNITS.length - 1) { n /= 1024; i++; }
  return `${n.toFixed(i === 0 ? 0 : n < 10 ? 2 : n < 100 ? 1 : 0)} ${UNITS[i]}`;
}
function fmtTick(n) {
  if (n === 0) return '0';
  let i = 0;
  while (n >= 1024 && i < UNITS.length - 1) { n /= 1024; i++; }
  return `${+n.toFixed(1)} ${UNITS[i]}`;
}
const fmtInt = (n) => n.toLocaleString('zh-CN');
const pad = (n) => String(n).padStart(2, '0');
function fmtDay(ts) {
  const d = new Date(ts * 1000);
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}
function fmtClock(ts, withSeconds) {
  const d = new Date(ts * 1000);
  return `${pad(d.getHours())}:${pad(d.getMinutes())}${withSeconds ? ':' + pad(d.getSeconds()) : ''}`;
}
function fmtDur(sec) {
  if (sec < 60) return `${sec} 秒`;
  if (sec < 3600) return `${Math.floor(sec / 60)} 分 ${sec % 60} 秒`;
  return `${Math.floor(sec / 3600)} 小时 ${Math.floor((sec % 3600) / 60)} 分`;
}
function bucketLabel(t, bucket) {
  return bucket === 'day' ? fmtDay(t) : `${fmtDay(t)} ${fmtClock(t)}–${fmtClock(t + 3600)}`;
}

// ---------- 时间范围 ----------

const now = () => Math.floor(Date.now() / 1000);
function localMidnight(daysAgo) {
  const d = new Date();
  d.setHours(0, 0, 0, 0);
  d.setDate(d.getDate() - daysAgo);
  return Math.floor(d.getTime() / 1000);
}
function applyPreset() {
  const days = { today: 0, '7d': 6, '30d': 29 }[state.preset];
  if (days === undefined) return; // 自定义范围由表单设置
  state.from = localMidnight(days);
  state.to = now() + 60;
}
const rangeQS = () => `from=${state.from}&to=${state.to}&tz=${tzMin}`;
function rangeLabel() {
  const preset = { today: '今天', '7d': '近 7 天', '30d': '近 30 天' }[state.preset];
  return preset || `${fmtDay(state.from)} 到 ${fmtDay(state.to - 1)}`;
}

// 把接口返回的稀疏趋势补成连续的时间桶，没流量的桶为 0
function fillBuckets(trend, bucket) {
  const size = bucket === 'hour' ? 3600 : 86400;
  const off = bucket === 'day' ? tzMin * 60 : 0;
  const start = Math.floor((state.from + off) / size) * size - off;
  const end = Math.min(state.to, now());
  const byT = new Map(trend.map((r) => [r.t, r]));
  const rows = [];
  for (let t = start; t < end; t += size) rows.push(byT.get(t) || { t, up: 0, down: 0 });
  return rows;
}

// ---------- 趋势图 ----------

// 纵轴刻度取整到 1/2/5… 或 256（四分之一个上级单位），保证标签都是整洁的数
function niceScale(max) {
  let unit = 1;
  while (max / unit >= 1024) unit *= 1024;
  for (const m of [1, 2, 5, 10, 20, 50, 100, 200, 256]) {
    if (max / (unit * m) <= 4) return { step: unit * m, top: Math.ceil(max / (unit * m)) * unit * m };
  }
  return { step: unit * 256, top: unit * 1024 };
}

// 顶端 4px 圆角、基线一端保持方角
function columnPath(x, top, w, height, round) {
  const r = round ? Math.min(4, w / 2, height) : 0;
  const bottom = top + height;
  return `M${x},${bottom}V${top + r}Q${x},${top} ${x + r},${top}H${x + w - r}Q${x + w},${top} ${x + w},${top + r}V${bottom}Z`;
}

function drawChart(box, rows, bucket) {
  box.replaceChildren();
  const max = Math.max(0, ...rows.map((r) => r.up + r.down));
  if (max === 0) {
    box.append(h('p', { className: 'empty', textContent: '这段时间没有记录到出站流量。' }));
    return;
  }
  const W = Math.max(box.clientWidth, 280);
  const H = box.classList.contains('small') ? 150 : 230;
  const m = { l: 58, r: 6, t: 10, b: 22 };
  const pw = W - m.l - m.r;
  const ph = H - m.t - m.b;
  const y0 = m.t + ph;
  const { step, top } = niceScale(max);
  const svg = s('svg', { viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': '下行与上行流量随时间的变化，数值见下方表格' });

  for (let v = 0; v <= top; v += step) {
    const y = y0 - (v / top) * ph;
    svg.append(s('line', { class: v ? 'grid' : 'base', x1: m.l, x2: W - m.r, y1: y, y2: y }));
    svg.append(s('text', { x: m.l - 8, y: y + 4, 'text-anchor': 'end' }, fmtTick(v)));
  }

  const band = pw / rows.length;
  const bw = Math.max(1, Math.min(24, band - 2));
  const labelEvery = Math.ceil(rows.length / Math.max(2, Math.floor(pw / 64)));
  const tip = h('div', { className: 'tip', hidden: true });
  const hits = [];

  rows.forEach((r, i) => {
    const cx = m.l + band * i + band / 2;
    const x = cx - bw / 2;
    const hd = r.down ? Math.max(1, (r.down / top) * ph) : 0;
    const hu = r.up ? Math.max(1, (r.up / top) * ph) : 0;
    const gap = hd && hu > 3 ? 2 : 0; // 两段之间留 2px 底色间隙
    if (hd) svg.append(s('path', { class: 'down', d: columnPath(x, y0 - hd, bw, hd, !hu) }));
    if (hu) svg.append(s('path', { class: 'up', d: columnPath(x, y0 - hd - hu, bw, hu - gap, true) }));

    if (i % labelEvery === 0) {
      const midnight = bucket === 'hour' && new Date(r.t * 1000).getHours() === 0;
      const label = bucket === 'day' || midnight ? fmtDay(r.t) : fmtClock(r.t);
      svg.append(s('text', { x: cx, y: H - 6, 'text-anchor': 'middle' }, label));
    }

    // 命中区是整条时间带，比柱子本身大得多
    const hit = s('rect', { class: 'hit', x: m.l + band * i, y: m.t, width: band, height: ph });
    const show = () => {
      hits.forEach((n) => n.classList.remove('on'));
      hit.classList.add('on');
      tip.replaceChildren(
        h('strong', { textContent: bucketLabel(r.t, bucket) }),
        h('div', null, h('i', { className: 'key down' }), h('span', { textContent: '下行' }), h('span', { textContent: fmtBytes(r.down) })),
        h('div', null, h('i', { className: 'key up' }), h('span', { textContent: '上行' }), h('span', { textContent: fmtBytes(r.up) })),
        h('div', null, h('span', { textContent: '合计' }), h('span', { textContent: fmtBytes(r.up + r.down) })));
      tip.hidden = false;
      const scale = box.clientWidth / W;
      const left = cx * scale + 14;
      tip.style.left = `${left + tip.offsetWidth > box.clientWidth ? cx * scale - 14 - tip.offsetWidth : left}px`;
      tip.style.top = `${m.t}px`;
    };
    hit.addEventListener('pointerenter', show);
    hit.addEventListener('pointerdown', show);
    hits.push(hit);
  });
  svg.append(...hits);
  svg.addEventListener('pointerleave', () => {
    tip.hidden = true;
    hits.forEach((n) => n.classList.remove('on'));
  });
  box.append(svg, tip);
}

// ---------- 表格 ----------

function fillTable(table, head, rows) {
  table.replaceChildren(
    h('thead', null, h('tr', null, ...head.map(([text, cls]) => h('th', { textContent: text, className: cls || '' })))),
    h('tbody', null, ...rows));
}
const td = (text, cls) => h('td', { textContent: text, className: cls || '' });

function renderOverview() {
  const d = state.overview;
  const t = d.totals;
  $('total').textContent = fmtBytes(t.up + t.down);
  $('total-note').textContent = `${rangeLabel()}的出站流量`;
  $('s-down').textContent = fmtBytes(t.down);
  $('s-up').textContent = fmtBytes(t.up);
  $('s-conns').textContent = fmtInt(t.conns);
  $('s-domains').textContent = fmtInt(t.domains);

  const rows = fillBuckets(d.trend, d.bucket);
  drawChart($('chart'), rows, d.bucket);
  fillTable($('trend-table'), [['时间'], ['下行', 'num'], ['上行', 'num'], ['合计', 'num']],
    rows.slice().reverse().map((r) => h('tr', null,
      td(bucketLabel(r.t, d.bucket)), td(fmtBytes(r.down), 'num'), td(fmtBytes(r.up), 'num'),
      td(fmtBytes(r.up + r.down), 'num'))));

  const biggest = Math.max(1, ...d.sites.map((r) => r.up + r.down));
  fillTable($('sites'), [['', 'rank'], ['站点'], ['', 'share'], ['下行', 'num'], ['上行', 'num'], ['连接数', 'num conns']],
    d.sites.map((r, i) => {
      const bar = h('div', { className: 'bar' });
      for (const [cls, v] of [['down', r.down], ['up', r.up]]) {
        if (!v) continue;
        const seg = h('i', { className: cls });
        seg.style.width = `${(v / biggest) * 100}%`;
        bar.append(seg);
      }
      const row = h('tr', null,
        td(String(i + 1), 'rank'),
        h('td', { className: 'site' }, h('button', { type: 'button', textContent: r.domain, title: r.domain })),
        h('td', { className: 'share' }, bar),
        td(fmtBytes(r.down), 'num'), td(fmtBytes(r.up), 'num'), td(fmtInt(r.conns), 'num conns'));
      row.addEventListener('click', () => openSite(r.domain));
      return row;
    }));
  const empty = $('sites-empty');
  empty.hidden = d.sites.length > 0 && d.sites.length < SITE_LIMIT;
  $('sites').hidden = d.sites.length === 0;
  if (d.sites.length === 0) {
    empty.textContent = state.q ? `没有匹配「${state.q}」的站点。` : '这段时间没有记录到出站连接。';
  } else if (d.sites.length >= SITE_LIMIT) {
    empty.textContent = `只列出流量最大的 ${SITE_LIMIT} 个站点，其余的用搜索找。`;
  }
  $('latest').textContent = d.latest
    ? `最新一条记录：${fmtDay(d.latest)} ${fmtClock(d.latest)}。流量在连接关闭时才计入，长连接会晚一些出现。`
    : '还没有任何记录。';
}

// ---------- 站点详情 ----------

async function openSite(domain) {
  let d;
  try {
    d = await getJSON(`/api/site?domain=${encodeURIComponent(domain)}&${rangeQS()}`);
  } catch (e) {
    return notice(`打不开 ${domain} 的详情：${e.message}`);
  }
  if (!d) return;
  $('d-title').textContent = domain;
  const rows = fillBuckets(d.trend, d.bucket);
  const total = rows.reduce((sum, r) => sum + r.up + r.down, 0);
  $('d-note').textContent = `${rangeLabel()}共 ${fmtBytes(total)}`
    + (state.from < d.detail_since ? '。子域名和连接明细只保留最近 7 天，更早的部分只体现在趋势里。' : '');

  fillTable($('d-hosts'), [['子域名'], ['下行', 'num'], ['上行', 'num'], ['连接数', 'num']],
    d.hosts.map((r) => h('tr', null, td(r.host), td(fmtBytes(r.down), 'num'), td(fmtBytes(r.up), 'num'),
      td(fmtInt(r.conns), 'num'))));
  fillTable($('d-conns'), [['关闭时间'], ['子域名'], ['目的地址'], ['协议'], ['时长', 'num'], ['下行', 'num'], ['上行', 'num']],
    d.conns.map((c) => h('tr', null,
      td(`${fmtDay(c.ts)} ${fmtClock(c.ts, true)}`), td(c.host),
      td(`${c.ip.includes(':') ? `[${c.ip}]` : c.ip}:${c.port}`, 'dim'),
      td(c.app ? `${c.proto} ${c.app}` : c.proto, 'dim'),
      td(fmtDur(c.dur), 'num'), td(fmtBytes(c.down), 'num'), td(fmtBytes(c.up), 'num'))));
  $('d-conns-note').textContent = d.conns.length === 0 ? '这段时间没有连接明细。'
    : d.conns.length >= CONN_LIMIT ? `只列出最近 ${CONN_LIMIT} 条。` : `共 ${d.conns.length} 条。`;

  $('detail').showModal();
  drawChart($('d-chart'), rows, d.bucket); // 打开后才有宽度
}

// ---------- 加载与登录 ----------

function notice(text) {
  $('notice').textContent = text;
  $('notice').hidden = !text;
}
function showLogin() {
  if ($('detail').open) $('detail').close();
  $('app').hidden = true;
  $('login').hidden = false;
  $('password').focus();
}
function showApp() {
  $('login').hidden = true;
  $('app').hidden = false;
  for (const b of document.querySelectorAll('.ranges button')) {
    b.setAttribute('aria-pressed', String(b.dataset.preset === state.preset));
  }
  $('custom').hidden = state.preset !== 'custom';
}

async function getJSON(path) {
  const r = await fetch(path);
  if (r.status === 401) {
    showLogin();
    return null;
  }
  if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error || `服务器返回 ${r.status}`);
  return r.json();
}

async function load() {
  applyPreset();
  const seq = ++state.seq;
  try {
    const d = await getJSON(`/api/overview?${rangeQS()}&q=${encodeURIComponent(state.q)}`);
    if (!d || seq !== state.seq) return; // 有更新的请求在路上，丢掉这次的结果
    state.overview = d;
    showApp();
    notice('');
    renderOverview();
  } catch (e) {
    showApp();
    notice(`数据没有加载出来（${e.message}），一分钟后自动重试。`);
  }
}

$('login-form').addEventListener('submit', async (e) => {
  e.preventDefault();
  const error = $('login-error');
  error.textContent = '';
  try {
    const r = await fetch('/api/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ password: $('password').value }),
    });
    if (r.ok) {
      $('password').value = '';
      return load();
    }
    error.textContent = r.status === 429 ? '尝试次数过多，15 分钟后再试。'
      : r.status === 401 ? '密码不对，再试一次。' : `登录失败（服务器返回 ${r.status}）。`;
  } catch {
    error.textContent = '连不上服务器，检查网络后再试。';
  }
});

$('logout').addEventListener('click', async () => {
  await fetch('/api/logout', { method: 'POST' }).catch(() => {});
  showLogin();
});

for (const b of document.querySelectorAll('.ranges button')) {
  b.addEventListener('click', () => {
    state.preset = b.dataset.preset;
    showApp();
    if (state.preset !== 'custom') load();
  });
}

$('custom').addEventListener('submit', (e) => {
  e.preventDefault();
  const from = new Date(`${$('date-from').value}T00:00:00`);
  const to = new Date(`${$('date-to').value}T00:00:00`);
  to.setDate(to.getDate() + 1); // 结束日期当天也算在内
  if (!(from < to)) return notice('结束日期不能早于开始日期。');
  state.from = Math.floor(from.getTime() / 1000);
  state.to = Math.floor(to.getTime() / 1000);
  load();
});

let searchTimer;
$('search').addEventListener('input', () => {
  clearTimeout(searchTimer);
  searchTimer = setTimeout(() => {
    state.q = $('search').value.trim();
    load();
  }, 250);
});

$('d-close').addEventListener('click', () => $('detail').close());
$('detail').addEventListener('click', (e) => {
  if (e.target === $('detail')) $('detail').close(); // 点在遮罩上
});

let resizeTimer;
window.addEventListener('resize', () => {
  clearTimeout(resizeTimer);
  resizeTimer = setTimeout(() => {
    if (state.overview && !$('app').hidden) renderOverview();
  }, 150);
});

setInterval(() => {
  const idle = !$('app').hidden && !$('detail').open && document.visibilityState === 'visible';
  if (idle && state.preset !== 'custom') load();
}, 60000);

load();
