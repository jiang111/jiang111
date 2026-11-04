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
function heatMap(days, rows, totals) {
  const max = Math.max(1, ...rows.flat());
  const dow = d => HEAT_WEEK[new Date(d + 'T12:00:00').getDay()];
  const chips = totals && totals.length ? `<div class="chips" style="margin-bottom:10px">${totals.map(t => `<span class="chip">${escHtml(t.name)} ${t.v}</span>`).join('')}</div>` : '';
  return `${chips}<div class="heat"><span></span>${[...Array(24)].map((_, h) => `<span style="text-align:center">${h % 3 ? '' : h}</span>`).join('')}
    ${days.map((x, i) => `<span>${x.slice(5)} ${dow(x)}</span>` + rows[i].map((v, h) => `<i class="${v ? '' : 'z'}" style="${v ? `opacity:${(.18 + .82 * v / max).toFixed(2)}` : ''}" title="${x} 周${dow(x)} ${h}:00 开始播放 ${v} 次"></i>`).join('')).join('')}</div>
    <div class="heatleg"><span>少</span>${[.18, .4, .6, .8, 1].map(o => `<i style="opacity:${o}"></i>`).join('')}<span>多</span></div>`;
}

function barList(rows, fmt) {
  const max = Math.max(1, ...rows.map(r => r.v));
  return rows.length ? `<div class="bars">${rows.map(r => `<div class="b"><span title="${escHtml(r.name)}">${escHtml(r.name)}</span><span><i style="width:${(r.v / max * 100).toFixed(1)}%"></i></span><span>${fmt(r.v)}</span></div>`).join('')}</div>` : '<div class="kv">还没有数据</div>';
}
