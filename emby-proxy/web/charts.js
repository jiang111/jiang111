// 面板和大屏共用的图表：全部手写 SVG / CSS，不依赖任何库。
// 依赖页面里有 .chart / .heat / .heatleg / .bars / .chips 的样式（index.html 与 dashboard.html 各自带）。
const escHtml = s => String(s ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));

// 每日折线：days 为 YYYY-MM-DD，vals 对应数值；showX=false 不画横轴标签
function lineChart(days, vals, label = '次播放', showX = true) {
  const W = 720, H = 200, pl = 34, pr = 10, pt = 14, pb = 26, max = Math.max(1, ...vals);
  const x = i => pl + (days.length < 2 ? 0 : i * (W - pl - pr) / (days.length - 1)), y = v => pt + (H - pt - pb) * (1 - v / max);
  const pts = vals.map((v, i) => [x(i), y(v)]);
  const d = pts.map((p, i) => (i ? 'L' : 'M') + p[0].toFixed(1) + ' ' + p[1].toFixed(1)).join(' ');
  const step = Math.ceil(days.length / 8);
  return `<svg class="chart" viewBox="0 0 ${W} ${H}" role="img" aria-label="每日${label}"><defs><linearGradient id="gStat" x1="0" y1="0" x2="0" y2="1"><stop offset="0" style="stop-color:var(--teal)"/><stop offset="1" style="stop-color:var(--teal);stop-opacity:0"/></linearGradient></defs>
    ${[0, .5, 1].map(f => `<line class="gd" x1="${pl}" x2="${W - pr}" y1="${y(max * f)}" y2="${y(max * f)}"/><text x="${pl - 6}" y="${y(max * f) + 3}" text-anchor="end">${Math.round(max * f)}</text>`).join('')}
    <path class="ar" d="${d} L${x(vals.length - 1)} ${H - pb} L${pl} ${H - pb} Z"/><path class="ln" d="${d}"/>
    ${pts.map((p, i) => `<circle cx="${p[0]}" cy="${p[1]}" r="3"><title>${days[i]}：${vals[i]} ${label}</title></circle>`).join('')}
    ${showX ? days.map((dd, i) => i % step === 0 || i === days.length - 1 ? `<text x="${x(i)}" y="${H - 8}" text-anchor="${i === days.length - 1 ? 'end' : i === 0 ? 'start' : 'middle'}">${dd.slice(5)}</text>` : '').join('') : ''}</svg>`;
}

const HEAT_WEEK = ['日', '一', '二', '三', '四', '五', '六'];
// 日期 × 24 小时热力图。days: YYYY-MM-DD 数组；rows: 每天 24 个数；totals: 可选 [{name, v}]，显示在上方
// opts.now = {row, h}：给「现在」这一格加 now 类（大屏高亮当前小时）；opts.chipClass 给站点 chip 附加类名（按站点上色）
function heatMap(days, rows, totals, opts = {}) {
  const max = Math.max(1, ...rows.flat());
  const dow = d => HEAT_WEEK[new Date(d + 'T12:00:00').getDay()];
  const chips = totals && totals.length ? `<div class="chips" style="margin-bottom:10px">${totals.map(t => `<span class="chip ${t.cls || ''}">${escHtml(t.name)} ${t.v}</span>`).join('')}</div>` : '';
  const now = opts.now || {};
  return `${chips}<div class="heat"><span></span>${[...Array(24)].map((_, h) => `<span style="text-align:center" class="${h === now.h ? 'nowh' : ''}">${h % 3 ? '' : h}</span>`).join('')}
    ${days.map((x, i) => `<span>${x.slice(5)} ${dow(x)}</span>` + rows[i].map((v, h) => `<i class="${v ? '' : 'z'}${i === now.row && h === now.h ? ' now' : ''}" style="${v ? `opacity:${(.18 + .82 * v / max).toFixed(2)}` : ''}" title="${x} 周${dow(x)} ${h}:00 开始播放 ${v} 次"></i>`).join('')).join('')}</div>
    <div class="heatleg"><span>少</span>${[.18, .4, .6, .8, 1].map(o => `<i style="opacity:${o}"></i>`).join('')}<span>多</span></div>`;
}

function barList(rows, fmt) {
  const max = Math.max(1, ...rows.map(r => r.v));
  return rows.length ? `<div class="bars">${rows.map(r => `<div class="b"><span title="${escHtml(r.name)}">${escHtml(r.name)}</span><span><i style="width:${(r.v / max * 100).toFixed(1)}%"></i></span><span>${fmt(r.v)}</span></div>`).join('')}</div>` : '<div class="kv">还没有数据</div>';
}

// ---- 面板与大屏共用：数字补间与就地更新（从 index.html 抽出）----
// 数字：data-n 是原始值，刷新后从上次显示的值补间到新值；切换到页面时汇总数字从 0 数上来
const FMT = {i: v => String(Math.round(v)), b: v => fmtBytes(v), r: v => fmtBytes(v) + '/s'};
const num = (k, v, f = 'i') => `<span data-k="${escHtml(k)}" data-n="${v}" data-f="${f}">${FMT[f](v)}</span>`;
const numPrev = new Map(), numRAF = new Map();
function tweenNums(root, fromZero) {
  root.querySelectorAll('[data-n]').forEach(el => {
    const k = el.dataset.k, to = +el.dataset.n, fmt = FMT[el.dataset.f];
    const from = fromZero ? (el.closest('.totals') ? 0 : to) : numPrev.has(k) ? numPrev.get(k) : to;
    numPrev.set(k, to);
    cancelAnimationFrame(numRAF.get(k));
    if (from === to || matchMedia('(prefers-reduced-motion: reduce)').matches) return;
    const t0 = performance.now(), dur = fromZero ? 1200 : 600;
    el.textContent = fmt(from);
    const step = now => {
      const p = Math.min(1, (now - t0) / dur), e = 1 - Math.pow(1 - p, 4);
      el.textContent = fmt(from + (to - from) * e);
      if (p < 1) numRAF.set(k, requestAnimationFrame(step));
    };
    numRAF.set(k, requestAnimationFrame(step));
  });
}

// 就地更新 DOM：只改有变化的节点和属性。定时刷新用它代替 innerHTML，悬停、选中的文字、进行中的过渡都不会被打断，
// 数值和柱状图也能平滑过渡。带 data-keep 的节点（如正在显示「已复制」的按钮）这一轮不动。
function morph(el, html) {
  const t = document.createElement('template');
  t.innerHTML = html;
  patch(el, t.content);
}
function patch(a, b) {
  const an = [...a.childNodes], bn = [...b.childNodes];
  bn.forEach((y, i) => {
    const x = an[i];
    if (!x) return a.appendChild(y);
    if (x.nodeType !== y.nodeType || x.nodeName !== y.nodeName || (x.nodeType === 1 && x.dataset.id !== y.dataset.id)) return a.replaceChild(y, x);
    if (x.nodeType !== 1) { if (x.nodeValue !== y.nodeValue) x.nodeValue = y.nodeValue; return; }
    if (x.hasAttribute('data-keep')) return;
    for (const {name} of [...x.attributes]) if (!y.hasAttribute(name)) x.removeAttribute(name);
    for (const {name, value} of y.attributes) if (x.getAttribute(name) !== value) x.setAttribute(name, value);
    if (x.type === 'checkbox') x.checked = y.checked;
    patch(x, y);
  });
  for (let i = an.length - 1; i >= bn.length; i--) an[i].remove();
}

