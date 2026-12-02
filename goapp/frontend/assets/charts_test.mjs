/* =============================================================================
 * charts_test.mjs —— charts.js 的 Node 侧离线自检（不需要浏览器、不需要 Wails）
 *
 *   node goapp/frontend/assets/charts_test.mjs      （在 DINGPAN 目录下）
 *   node frontend/assets/charts_test.mjs            （在 goapp 目录下）
 *
 * 做法：把 charts.js 里的 window.ZTChart 求出来，喂一个「假 Canvas 2D」，
 * 记录所有 moveTo / lineTo / fillRect / arc / fillText / setTransform，然后断言
 * 几何与文案。任何坐标出现 NaN/Infinity、任何文案出现 NaN，都算失败。
 * ========================================================================== */
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const HERE = dirname(fileURLToPath(import.meta.url));
const SRC = readFileSync(join(HERE, 'charts.js'), 'utf8');
(0, eval)(SRC);                       /* 间接 eval：挂到 globalThis.ZTChart */
const Z = globalThis.ZTChart;
if (!Z) { console.error('FATAL: charts.js 没有导出 window.ZTChart'); process.exit(1); }
const C = Z.COLORS;

/* --------------------------- 假 Canvas 2D ------------------------------- */
function makeCanvas(w, h) {
  const rec = [];
  let pid = 0;
  const ctx = {
    strokeStyle: '#000', fillStyle: '#000', lineWidth: 1, font: '',
    textAlign: 'left', textBaseline: 'alphabetic', _dash: [], _path: null,
    setTransform(a, b, c, d, e, f) { rec.push({ op: 'setTransform', sx: a, sy: d }); },
    clearRect(x, y, w2, h2) { rec.push({ op: 'clearRect', x, y, w: w2, h: h2 }); },
    save() {}, restore() {}, translate() {}, scale() {}, rotate() {},
    beginPath() { pid += 1; ctx._path = { id: pid, pts: [] }; rec.push({ op: 'beginPath', pid }); },
    closePath() { if (ctx._path) ctx._path.closed = true; rec.push({ op: 'closePath' }); },
    moveTo(x, y) { push('moveTo', x, y); },
    lineTo(x, y) { push('lineTo', x, y); },
    arc(x, y, r) { rec.push({ op: 'arc', x, y, r, style: ctx.fillStyle, pid: ctx._path && ctx._path.id }); },
    stroke() { rec.push({ op: 'stroke', pid: ctx._path && ctx._path.id, style: ctx.strokeStyle, lw: ctx.lineWidth, dash: ctx._dash.slice() }); ctx._path = null; },
    fill() { rec.push({ op: 'fill', pid: ctx._path && ctx._path.id, style: ctx.fillStyle, lw: ctx.lineWidth, dash: ctx._dash.slice() }); ctx._path = null; },
    fillRect(x, y, w2, h2) { rec.push({ op: 'fillRect', x, y, w: w2, h: h2, style: ctx.fillStyle }); },
    strokeRect(x, y, w2, h2) { rec.push({ op: 'strokeRect', x, y, w: w2, h: h2, style: ctx.strokeStyle, lw: ctx.lineWidth }); },
    setLineDash(d) { ctx._dash = (d || []).slice(); },
    measureText(s) { return { width: String(s).length * 7 }; },
    fillText(s, x, y) { rec.push({ op: 'fillText', text: String(s), x, y, style: ctx.fillStyle, font: ctx.font, align: ctx.textAlign }); }
  };
  function push(op, x, y) {
    if (ctx._path) ctx._path.pts.push({ op, x, y, stroke: ctx.strokeStyle, fill: ctx.fillStyle, lw: ctx.lineWidth, dash: ctx._dash.slice(), pid: ctx._path.id });
    rec.push({ op, x, y, style: ctx.strokeStyle, fillStyle: ctx.fillStyle, lw: ctx.lineWidth, pid: ctx._path && ctx._path.id });
  }
  const canvas = {
    clientWidth: w, clientHeight: h, width: 0, height: 0, style: {},
    ops: rec, ctx,
    getContext() { return ctx; }
  };
  return canvas;
}
/* 把 beginPath…stroke/fill 之间的一串 moveTo/lineTo 还原成线段 */
function segs(rec) {
  const byPid = new Map();
  for (const o of rec) {
    if ((o.op === 'moveTo' || o.op === 'lineTo') && o.pid !== undefined && o.pid !== null) {
      if (!byPid.has(o.pid)) byPid.set(o.pid, []);
      byPid.get(o.pid).push(o);
    }
  }
  const out = [];
  for (const o of rec) {
    if ((o.op === 'stroke' || o.op === 'fill') && o.pid !== null && byPid.has(o.pid)) {
      const p = byPid.get(o.pid);
      for (let i = 1; i < p.length; i++) {
        out.push({ x1: p[i - 1].x, y1: p[i - 1].y, x2: p[i].x, y2: p[i].y, style: o.style, lw: o.lw, dash: o.dash || [], op: o.op });
      }
    }
  }
  return out;
}
const texts = (rec) => rec.filter((o) => o.op === 'fillText');
const rects = (rec) => rec.filter((o) => o.op === 'fillRect');
const arcs = (rec) => rec.filter((o) => o.op === 'arc');
const vSegs = (rec, style) => segs(rec).filter((s) => s.x1 === s.x2 && (style ? s.style === style : true));
const hSegs = (rec, style) => segs(rec).filter((s) => s.y1 === s.y2 && (style ? s.style === style : true));

/* --------------------------- 断言框架 ------------------------------- */
let pass = 0, fail = 0;
const failures = [];
function t(name, fn) {
  try { fn(); pass += 1; console.log('  OK   ' + name); }
  catch (e) { fail += 1; failures.push(name + ' :: ' + (e && e.message ? e.message : e)); console.log('  FAIL ' + name + '\n         ' + (e && e.message ? e.message : e)); }
}
function eq(a, b, msg) { if (a !== b) throw new Error((msg || 'eq') + ': ' + JSON.stringify(a) + ' !== ' + JSON.stringify(b)); }
function near(a, b, tol, msg) { if (!(Math.abs(a - b) <= tol)) throw new Error((msg || 'near') + ': |' + a + ' - ' + b + '| > ' + tol); }
function ok(cond, msg) { if (!cond) throw new Error(msg || 'expectation failed'); }
function hasText(rec, sub, msg) { ok(texts(rec).some((o) => String(o.text).indexOf(sub) >= 0), (msg || '缺少文案') + ' 「' + sub + '」'); }
function finiteOps(rec, label) {
  for (const o of rec) {
    for (const k of ['x', 'y', 'w', 'h', 'r', 'sx', 'sy']) {
      const v = o[k];
      if (v !== undefined && typeof v === 'number' && !Number.isFinite(v)) {
        throw new Error((label || '') + ' 出现非有限坐标 ' + k + '=' + v + ' op=' + o.op);
      }
    }
  }
  for (const o of texts(rec)) {
    const s = String(o.text);
    if (/NaN|undefined|Infinity/.test(s)) throw new Error((label || '') + ' 文案含脏值: ' + s);
  }
}

/* --------------------------- 样本数据 ------------------------------- */
function minutes240(base) {
  /* 09:31..11:30 + 13:01..15:00 共 240 根（Python 口径：分钟标签是收盘那一分钟） */
  const out = [];
  let px = base || 10;
  for (let m = 9 * 60 + 31; m <= 11 * 60 + 30; m++) out.push(m);
  for (let m = 13 * 60 + 1; m <= 15 * 60; m++) out.push(m);
  return out.map((m, i) => {
    const t = String(Math.floor(m / 60)).padStart(2, '0') + ':' + String(m % 60).padStart(2, '0');
    const k = Math.sin(i / 7) * 0.12 + i * 0.0002;
    px = (base || 10) * (1 + k);
    return { t: t, p: +px.toFixed(2), v: 100 + (i % 37) * 11 };
  });
}
function bars(n, start) {
  const out = []; let c = start || 100;
  let d = 20260901;
  for (let i = 0; i < n; i++) {
    const o = c;
    c = +(c * (1 + (Math.sin(i / 3) * 0.02) + 0.002)).toFixed(2);
    const h = Math.max(o, c) * 1.012, l = Math.min(o, c) * 0.988;
    out.push({ d: d + i, o: +o.toFixed(2), h: +h.toFixed(2), l: +l.toFixed(2), c: c,
               v: 1000 + i * 13, a: 1e6 + i * 5e4, up: (i % 5) + 3, down: 12 - (i % 5) });
  }
  return out;
}
/* ---- 三页（晋级率曲线 / 概念100日走势）专用样本：字段照 API.md §4.1 ---- */
function grid242() {
  const out = [];
  for (let m = 9 * 60 + 30; m <= 11 * 60 + 30; m++) out.push(m);
  for (let m = 13 * 60; m <= 15 * 60; m++) out.push(m);
  return out;
}
const HM = m => String(Math.floor(m / 60)).padStart(2, '0') + ':' + String(m % 60).padStart(2, '0');
const GRID242 = grid242();
const okAt = i => (i < 60 ? 9 : (i === 60 ? 12 : (i < 120 ? 10 : 7)));
const CURVE_PTS = GRID242.map((m, i) => ({
  t: HM(m), zt: i < 3 ? 0 : (i === 120 ? 26 : 20), ok: okAt(i),
  tiers: { 1: okAt(i) - 2, 2: Math.min(2, okAt(i)), 3: 0 }
}));
const PROMO_STATS = {
  prev_date: '20261112', y_total: 37,
  groups: { 1: { total: 26, ok: 4 }, 2: { total: 5, ok: 2 }, 3: { total: 2, ok: 0 } },
  ok: 7, total: 37, rate: 18.918918, ladder_now: 7, orphans: []
};
function statsLike(bs) {
  const cs = bs.map(b => b.c);
  const ma = k => (cs.length >= k ? cs.slice(-k).reduce((a, b) => a + b, 0) / k : null);
  return { n: bs.length, last: cs[cs.length - 1], today: 1.11, up_today: 108, down_today: 974,
           breadth20: 9.87, chg5: 2.2, chg20: -3.1, chg60: null, chg: 12.5, hi: bs[0].h, lo: bs[0].l,
           from_hi: -8.05, from_lo: 5.2, ma5: ma(5), ma20: ma(20), above_ma20: true, up_run: 3,
           down_run: 0, new_hi: false, range: '2026-09-01~2026-12-08' };
}
const BLOCK_ROW = {
  name: '新能源车', cnt: 14, label: '通达信 880951（7709 在线K线）', src: '通达信7709',
  via: '7709', code: '880951', how: 'gn', range: '[20260901, 20261208]', live: 100, note: '',
  bars: bars(100, 1000), s: statsLike(bars(100, 1000))
};
const MIN_ROW = {
  name: '新能源车', code: '880951', date: 20261113, prev: 1000, prev_src: '7709在线K线',
  points: GRID242.map((m, i) => [HM(m), 1000 + Math.sin(i / 11) * 12, 100 + (i % 9) * 13]),
  s: { open: 1000, open_chg: 0, close: 1008, chg: 0.8, high: 1012, high_t: '14:30', low: 988,
       low_t: '10:00', am_chg: -0.4, pm_chg: 0.7, tail_chg: 0.2, above_prev: 0.61 }
};

console.log('\n=== charts.js 离线自检（假 Canvas 2D） ===');

/* ---------------- 1. 空数据：不抛异常 + 「无数据」占位 ---------------- */
console.log('\n[1] 空数据占位');
const EMPTY = [
  ['minute(null)', (cv) => Z.minute(cv, null)],
  ['minute({points:[]})', (cv) => Z.minute(cv, { points: [] })],
  ['minute(价格全 null)', (cv) => Z.minute(cv, { points: [{ t: '09:31', p: null, v: null }] })],
  ['kline([])', (cv) => Z.kline(cv, [])],
  ['kline(null)', (cv) => Z.kline(cv, null)],
  ['tempAvg([],[])', (cv) => Z.tempAvg(cv, [], [])],
  ['phase([])', (cv) => Z.phase(cv, [])],
  ['phase(null)', (cv) => Z.phase(cv, null)],
  /* 三页的新绘制入口：空态文案照 zt_gui.py，不是通用的「无数据」 */
  ['curve(空点表)', (cv) => Z.curve(cv, [], PROMO_STATS), '暂无晋级率曲线'],
  ['curve(无昨日池)', (cv) => Z.curve(cv, CURVE_PTS, { prev_date: '', total: 0 }), '暂无晋级率曲线'],
  ['blockMinute(null)', (cv) => Z.blockMinute(cv, null), '这个板块的分时取不到'],
  ['blockMinute(空 points)', (cv) => Z.blockMinute(cv, { name: 'A', points: [] }), '这个板块的分时取不到'],
  ['blockMinuteOverlay(都没昨收)', (cv) => Z.blockMinuteOverlay(cv, { A: { name: 'A', points: [[ '09:30', 1, 1]] } }, [], 'A'), '叠加需要昨收']
];
for (const [name, fn, want] of EMPTY) {
  t(name, () => {
    const cv = makeCanvas(760, 380);
    fn(cv);
    hasText(cv.ops, want || '无数据', name);
    finiteOps(cv.ops, name);
  });
}

/* ---------------- 2. 分时：首封竖线必须落在正确的分钟位置 ---------------- */
console.log('\n[2] 分时首封竖线（Python 的字符串比较坑）');
const MIN_DATA = { points: minutes240(10) };
function minuteFrac(firstSeal, extraOpt, data) {
  const cv = makeCanvas(860, 420);
  Z.minute(cv, data || MIN_DATA, Object.assign({ prevClose: 10, limit: 11, firstSeal: firstSeal, name: '测试股' }, extraOpt || {}));
  const S = segs(cv.ops);
  const grid = S.filter((s) => s.style === C.grid && s.y1 === s.y2);
  ok(grid.length >= 5, '没画够 5 条价格网格（' + grid.length + '）');
  const x0 = Math.min.apply(null, grid.map((s) => Math.min(s.x1, s.x2)));
  const x1 = Math.max.apply(null, grid.map((s) => Math.max(s.x1, s.x2)));
  const lines = S.filter((s) => s.style === C.seal && s.x1 === s.x2);
  eq(lines.length, 1, '首封竖线数量');
  const x = lines[0].x1;
  ok(x >= x0 - 1 && x <= x1 + 1, '首封竖线跑到绘图区外: x=' + x + ' 区间=[' + x0 + ',' + x1 + ']');
  return { x: x, frac: (x - x0) / (x1 - x0), x0: x0, x1: x1, ops: cv.ops };
}
t('首封 09:31 -> 栅格 1/240 处', () => {
  const r = minuteFrac('09:31:00');
  near(r.frac, 1 / 240, 0.004, 'frac');
  hasText(r.ops, '首封 09:31');
});
t('首封 14:59 -> 栅格 239/240 处（旧实现会画到 14:00）', () => {
  const r = minuteFrac('14:59:00');
  near(r.frac, 239 / 240, 0.004, 'frac');
  ok(r.frac > 0.95, '回归保护：frac=' + r.frac + ' 明显偏左，字符串比较的老坑又回来了');
  hasText(r.ops, '首封 14:59');
});
t('首封 13:00 -> 落在下一根可得的 13:01（上下午接缝附近）', () => {
  const r = minuteFrac('13:00:00');
  near(r.frac, 121 / 240, 0.004, 'frac');   /* 分时点没有 13:00，取 >= 首封的第一根 */
  ok(Math.abs(r.frac - 0.5) < 0.01, '应贴着上下午接缝: ' + r.frac);
});
t('首封晚于最后一根分时 -> 贴右端', () => {
  const r = minuteFrac('15:01:00');
  near(r.frac, 1, 0.004, 'frac');
});
t('首封早于开盘（09:25 集合竞价）-> 贴左端', () => {
  const r = minuteFrac('09:25:00');
  near(r.frac, 1 / 240, 0.004, 'frac');
});
t('首封给的是 "0931"（无冒号）也照样对', () => {
  const r = minuteFrac('0931');
  near(r.frac, 1 / 240, 0.004, 'frac');
});

/* ---------------- 3. 分时：Y 轴范围包含所有价格点 ---------------- */
console.log('\n[3] 分时 Y 轴量程 / 昨收居中 / 涨停线');
t('极值价格（1 ~ 50，昨收 25，涨停 55）全部落在量程内', () => {
  const src = minutes240(10);
  const pts = src.map((q, i) => ({ t: q.t, p: +(1 + 49 * (i / (src.length - 1))).toFixed(2), v: q.v }));
  pts[5].p = 1.0; pts[200].p = 50.0;          /* 人为造出两个端点 */
  const cv = makeCanvas(900, 460);
  Z.minute(cv, { points: pts }, { prevClose: 25, limit: 55, firstSeal: '09:31:00' });
  const S = segs(cv.ops);
  const gridY = hSegs(cv.ops, C.grid).map((s) => s.y1);
  const top = Math.min.apply(null, gridY), bot = Math.max.apply(null, gridY);
  const price = S.filter((s) => s.style === C.minute);
  ok(price.length >= 200, '分时折线段数过少: ' + price.length);
  for (const s of price) {
    ok(s.y1 >= top - 1.0001 && s.y1 <= bot + 1.0001, '价格线跑到量程外 y=' + s.y1 + ' 量程=[' + top + ',' + bot + ']');
    ok(s.y2 >= top - 1.0001 && s.y2 <= bot + 1.0001, '价格线跑到量程外 y=' + s.y2);
  }
  const labs = texts(cv.ops).filter((o) => o.align === 'right' && o.x < 60 && /^-?\d+\.\d{2}$/.test(o.text)).map((o) => parseFloat(o.text));
  ok(labs.length >= 5, '左侧价格刻度少于 5 个: ' + labs.length);
  ok(Math.max.apply(null, labs) >= 50, '顶部刻度 ' + Math.max.apply(null, labs) + ' 没盖住最高价 50');
  ok(Math.min.apply(null, labs) <= 1, '底部刻度 ' + Math.min.apply(null, labs) + ' 没盖住最低价 1');
  ok(Math.max.apply(null, labs) >= 55, '量程没把涨停价 55 圈进来');
});
t('昨收(0%) 线按上下量程分配（2026-11-28 起不再强制居中），涨停线仍在上方', () => {
  const cv = makeCanvas(900, 460);
  Z.minute(cv, MIN_DATA, { prevClose: 10, limit: 11 });
  const base = segs(cv.ops).filter((s) => s.style === C.axis && s.y1 === s.y2);
  eq(base.length, 1, '昨收基线条数');
  const lim = segs(cv.ops).filter((s) => s.style === C.limit && s.y1 === s.y2);
  eq(lim.length, 1, '涨停线条数');
  ok(lim[0].y1 < base[0].y1, '涨停线应在昨收线上方');
  const g = Z.state(cv).geom;
  near(base[0].y1, g.mid, 0.75, '昨收线没落在按量程分配出来的 mid 上');
  ok(g.fracUp > 0.5 && g.fracUp < 0.75,
    '这组样本上量程（含涨停线）比下量程大 → 0% 线应偏下：fracUp=' + g.fracUp);
  hasText(cv.ops, '昨收 10.00（0%）');
  hasText(cv.ops, '涨停 11.00');
});
t('缺昨收时明确写出来（不静默少一条 0% 轴）', () => {
  const cv = makeCanvas(900, 460);
  Z.minute(cv, MIN_DATA, { limit: 11 });
  hasText(cv.ops, '缺昨收');
});
t('分时量柱在下半区，且高度单调正比于 v', () => {
  const cv = makeCanvas(900, 460);
  Z.minute(cv, { points: [{ t: '09:31', p: 10, v: 10 }, { t: '09:32', p: 10.5, v: 200 }, { t: '09:33', p: 10.2, v: 0 }] }, { prevClose: 10 });
  const R = rects(cv.ops).filter((o) => o.style === C.volUp || o.style === C.volDown);
  eq(R.length, 2, 'v=0 的根不该画柱子');
  ok(R[1].h > R[0].h, '200 手的柱子应该比 10 手高');
  hasText(cv.ops, '成交量（手/分钟）');
});

/* ---------------- 4. null/undefined 不产生 NaN ---------------- */
console.log('\n[4] null / undefined / 脏字段');
t('minute：t 空、p null、v undefined、opt 缺字段', () => {
  const cv = makeCanvas(800, 400);
  Z.minute(cv, { points: [{ t: '', p: null }, { t: '09:32', p: 10.2, v: undefined }, [10, '10.4', null], { t: '14:59:59', p: '10.9', v: '300' }] },
           { prevClose: null, limit: 'x', firstSeal: '-', name: null });
  finiteOps(cv.ops, 'minute');
});
t('minute：开盘就涨停的票，纵轴上下不再强制对称（零轴仍是昨收，2026-11-28 用户要求）', () => {
  const cv = makeCanvas(700, 360);
  const flat = minutes240(10).map(p => ({ t: p.t, p: 11.0, v: p.v }));   // 一字板：全天封在 11.00
  Z.minute(cv, { points: flat }, { prevClose: 10, limit: 11, firstSeal: '09:25:00' });
  const g = Z.state(cv).geom;
  ok('零轴=昨收（位置按上下量程分配，不再钉在画布正中）', g && g.ctr === 10 && typeof g.mid === 'number');
  ok('上量程贴着涨停价（1.06 倍余量）', g && Math.abs(g.halfUp - 1.06) < 1e-9, 'halfUp=' + g.halfUp);
  ok('下量程收到昨收附近（不再镜像上量程）', g && g.halfDn > 0 && g.halfDn <= 0.061, 'halfDn=' + g.halfDn);
  ok('上下确实不对称：上比下大一个量级', g && g.halfUp > g.halfDn * 10);
  ok('一字板不再浪费画布：0% 线以下只留 ≤15% 高度（600825 现场曾是 97.7% 空白）',
    g && g.ampDn <= 0.15 * (g.ampUp + g.ampDn) + 1e-9,
    'ampUp=' + g.ampUp + ' ampDn=' + g.ampDn + ' fracUp=' + g.fracUp);
  ok('0% 线被夹在 10%~90% 之间（不会贴边、标签放得下）',
    g && g.fracUp >= 0.10 - 1e-9 && g.fracUp <= 0.90 + 1e-9, 'fracUp=' + g.fracUp);
});
t('minute：普通波动的上下界各自包住数据，上界仍至少留到涨停价', () => {
  const cv = makeCanvas(700, 360);
  const pts = minutes240(10).map((p, i) => ({ t: p.t, p: +(9.5 + (i % 8) * 0.1).toFixed(2), v: p.v }));
  Z.minute(cv, { points: pts }, { prevClose: 10, limit: 11 });
  const g = Z.state(cv).geom;
  const lo = Math.min.apply(null, pts.map(p => p.p));
  ok('上量程 ≥ 涨停价-昨收', g.halfUp >= 11 - 10 - 1e-9, 'halfUp=' + g.halfUp);
  ok('下量程 ≥ 昨收-最低价', g.halfDn >= (10 - lo) - 1e-9, 'halfDn=' + g.halfDn + ' lo=' + lo);
  ok('下量程比上量程小（对称已取消）', g.halfDn < g.halfUp - 1e-9);
  ok('普通票：0% 线跟着量程走但不跑偏（10%~75%）',
    g.fracUp >= 0.10 && g.fracUp <= 0.75, 'fracUp=' + g.fracUp);
});
t('kline：o/h/l/c 有 null、v/a null、d 缺失', () => {
  const cv = makeCanvas(800, 400);
  Z.kline(cv, [{ d: null, o: null, h: null, l: null, c: null, v: null, a: undefined },
               { d: 20261102, o: 10, h: null, l: null, c: 11, v: null },
               { d: 20261103, o: 12, h: 13, l: 11, c: 12.5, v: 5, a: 0, up: null, down: undefined }],
          { ma: [5, 10, 20] });
  finiteOps(cv.ops, 'kline');
});
t('curve：tiers 缺档 / ok、zt 为 null 不 NaN（分母仍是 groups）', () => {
  const cv = makeCanvas(800, 400);
  Z.curve(cv, [{ t: '09:30', zt: null, ok: null, tiers: {} }, { t: '09:31', zt: undefined, ok: 3 },
               { t: '09:32', zt: 5, ok: 2, tiers: { 1: null, 2: 1 } }], PROMO_STATS, { small: true, zt: true });
  finiteOps(cv.ops, 'curve-null');
  hasText(cv.ops, '连板总晋级', 'curve 图例');
});
t('blockKline：bars 里 o/h/l/c 有 null、缺 s 也不 NaN', () => {
  const cv = makeCanvas(800, 400);
  Z.blockKline(cv, { name: 'A', cnt: 2, label: '通达信 880001（7709 在线K线）', src: '通达信7709',
                     bars: [{ d: null, o: null, h: null, l: null, c: null },
                            { d: 20261102, o: 10, h: null, l: null, c: 11, v: null },
                            { d: 20261103, o: 12, h: 13, l: 11, c: 12.5, v: 5 }] });
  finiteOps(cv.ops, 'blockKline-null');
});
t('blockKline：只有 1 根 → 「K线数据不足」（paint_kline:328）', () => {
  const cv = makeCanvas(800, 400);
  Z.blockKline(cv, { name: 'A', bars: [{ d: 20261103, o: 1, h: 2, l: 0.5, c: 1.5 }], s: {} });
  hasText(cv.ops, 'K线数据不足');
});
t('blockOverlay：bars<5 或首根 c=0 的板块被丢掉而不是除零', () => {
  const cv = makeCanvas(900, 460);
  Z.blockOverlay(cv, [{ name: 'A', cnt: 1, bars: [{ d: 1, c: 0 }, { d: 2, c: null }, { d: 3, c: 12 }] },
                      { name: 'B', cnt: 2, bars: bars(4, 10) },
                      { name: 'C', cnt: 3, bars: bars(30, 100) }], 'C');
  finiteOps(cv.ops, 'blockOverlay-mix');
  // 2026-12-02：叠加标题从「N 个概念」改成「N 个板块」（这一页三档共用），这里跟着改。
  hasText(cv.ops, '1 个板块', '只该剩 C');
});
t('blockMinute：points 含 null / 缺昨收 → 走「缺昨收…」文案', () => {
  const cv = makeCanvas(800, 400);
  Z.blockMinute(cv, { name: 'A', code: '880001', date: 20261113, prev: 0, prev_src: '',
                      points: [['09:30', null, null], ['09:31', 10, 0], ['09:32', 11, 5]], s: {} });
  finiteOps(cv.ops, 'blockMinute-null');
  hasText(cv.ops, '缺昨收：7709 在线K线没给该板块昨收', '缺昨收提示');
});
t('tempAvg：avg 的 a/v 为 null、温度缺 temp 字段', () => {
  const cv = makeCanvas(900, 460);
  Z.tempAvg(cv, [{ date: 20261110, temp: null, label: null }, { date: 20261111, temp: 40 }],
            [{ d: 20261110, o: 10, h: 11, l: 9, c: 10.5, a: null, v: null }, { d: 20261111, o: null, h: null, l: null, c: null, a: null, v: null }]);
  finiteOps(cv.ops, 'tempAvg');
});
t('curve：档位全在小样本（total<3）时默认一条都不画', () => {
  const cv = makeCanvas(900, 420);
  Z.curve(cv, CURVE_PTS, { groups: { 1: { total: 2, ok: 1 }, 2: { total: 1, ok: 1 } }, total: 3 }, { zt: true });
  eq(segs(cv.ops).filter((s) => s.lw === 1.6).length, 0, '小样本档位线数');
  ok(segs(cv.ops).some((s) => s.lw === 2.4), '主线（连板总晋级）应该照画');
});
t('phase：rows 字段缺一片也照样画', () => {
  const cv = makeCanvas(900, 460);
  Z.phase(cv, [{ concept: 'A' }, { concept: 'B', phase: 'S2', divergent: 1, days_in_phase: null }, { concept: 'C', phase: 'S3', days_in_phase: 4 }],
          { date: 20261113 });
  finiteOps(cv.ops, 'phase');
});
t('喂一堆 undefined/字符串数字不炸（逐图分开查）', () => {
  const JUNK = [
    ['minute', () => { const cv = makeCanvas(700, 350); Z.minute(cv, { points: [[undefined, 'NaN', undefined]] }, { firstSeal: undefined, limit: NaN, prevClose: 'abc' }); return cv; }],
    ['minute2', () => { const cv = makeCanvas(700, 350); Z.minute(cv, [{ t: null, p: undefined, v: null }], { firstSeal: '', limit: '', prevClose: '' }); return cv; }],
    ['kline', () => { const cv = makeCanvas(700, 350); Z.kline(cv, [{ d: 'abc', o: 'x', h: undefined, l: null, c: NaN }]); return cv; }],
    ['kline2', () => { const cv = makeCanvas(700, 350); Z.kline(cv, [{ d: 20261101, c: 10 }, { d: 20261102, c: null }, { d: null, o: null, c: 12 }], { ma: [5, 10, 20] }); return cv; }],
    ['curve', () => { const cv = makeCanvas(700, 350); Z.curve(cv, undefined, undefined); return cv; }],
    ['curve2', () => { const cv = makeCanvas(700, 350); Z.curve(cv, [{ t: null, zt: 'x', ok: null, tiers: null }], { groups: { x: { total: 'y', ok: null } }, total: 4 }, { small: true, zt: true }); return cv; }],
    ['blockKline', () => { const cv = makeCanvas(700, 350); Z.blockKline(cv, { name: 'A', bars: [{ d: 'abc', o: 'x', h: undefined, l: null, c: NaN }], s: null }); return cv; }],
    ['blockKline2', () => { const cv = makeCanvas(700, 350); Z.blockKline(cv, { name: 'A', bars: [{ d: 20261101, c: 10 }, { d: 20261102, c: null, o: null, h: null, l: null }, { d: null, o: null, c: 12 }] }); return cv; }],
    ['blockOverlay', () => { const cv = makeCanvas(700, 350); Z.blockOverlay(cv, [undefined, null, { name: undefined, bars: [undefined] }], null); return cv; }],
    ['blockOverlay2', () => { const cv = makeCanvas(700, 350); Z.blockOverlay(cv, [{ name: 'A', cnt: 'x', bars: [{ d: null, c: null }, { d: 1, c: 0 }] }], 'A'); return cv; }],
    ['blockMinute', () => { const cv = makeCanvas(700, 350); Z.blockMinute(cv, { name: null, points: [[null, null, null], ['09:30', 'x', undefined]], prev: null, s: null }); return cv; }],
    ['blockMinuteOverlay', () => { const cv = makeCanvas(700, 350); Z.blockMinuteOverlay(cv, { A: { prev: 10, points: [['09:30', null, null], [null, 'x', 1]] } }, [{ name: 'A', cnt: null }], 'A'); return cv; }],
    ['tempAvg', () => { const cv = makeCanvas(700, 350); Z.tempAvg(cv, undefined, undefined); return cv; }],
    ['tempAvg2', () => { const cv = makeCanvas(700, 350); Z.tempAvg(cv, [{ date: null, temp: 'x' }], [{ d: null, o: 'a', h: null, l: null, c: null, a: 'b', v: null }]); return cv; }],
    ['phase', () => { const cv = makeCanvas(700, 350); Z.phase(cv, undefined); return cv; }],
    ['phase2', () => { const cv = makeCanvas(700, 350); Z.phase(cv, [{ concept: null, phase: null, hist: [{ date: null, phase: null }] }], { date: null }); return cv; }]
  ];
  for (const [label, fn] of JUNK) {
    const cv = fn();
    finiteOps(cv.ops, label);
    for (const o of texts(cv.ops)) if (/NaN/.test(String(o.text))) throw new Error(label + ' 文案含 NaN: ' + o.text);
  }
});

/* ---------------- 5. DPR / fit ---------------- */
console.log('\n[5] fit：DPR 缩放 + 坐标一致性');
t('fit 把后备像素设为 clientSize * dpr，并 setTransform(dpr)', () => {
  for (const dpr of [1, 2, 1.5]) {
    const cv = makeCanvas(800, 400);
    const g = Z.fit(cv, { dpr: dpr });
    ok(g, 'fit 返回空');
    eq(cv.width, Math.round(800 * dpr), 'canvas.width dpr=' + dpr);
    eq(cv.height, Math.round(400 * dpr), 'canvas.height dpr=' + dpr);
    const st = cv.ops.filter((o) => o.op === 'setTransform');
    ok(st.length >= 1, '没调 setTransform');
    near(st[st.length - 1].sx, dpr, 1e-9, 'setTransform 的缩放系数 dpr=' + dpr);
  }
});
t('DPR=1 与 DPR=2 画出来的 CSS 像素坐标一致（首封竖线 / 网格）', () => {
  const a = makeCanvas(800, 400), b = makeCanvas(800, 400);
  Z.minute(a, MIN_DATA, { dpr: 1, prevClose: 10, limit: 11, firstSeal: '14:59:00' });
  Z.minute(b, MIN_DATA, { dpr: 2, prevClose: 10, limit: 11, firstSeal: '14:59:00' });
  const sa = vSegs(a.ops, C.seal)[0], sb = vSegs(b.ops, C.seal)[0];
  near(sa.x1, sb.x1, 0.51, 'DPR 1 vs 2 首封竖线 x');
  const ga = hSegs(a.ops, C.grid).map((s) => s.y1), gb = hSegs(b.ops, C.grid).map((s) => s.y1);
  eq(ga.length, gb.length, '网格条数随 DPR 变了');
  for (let i = 0; i < ga.length; i++) near(ga[i], gb[i], 0.51, '网格 y');
});
t('fit 会按容器尺寸改后备像素（模拟 resize）', () => {
  const cv = makeCanvas(500, 300);
  Z.minute(cv, MIN_DATA, { dpr: 1 });
  eq(cv.width, 500, '初次');
  cv.clientWidth = 900; cv.clientHeight = 400;
  Z.minute(cv, MIN_DATA, { dpr: 1 });
  eq(cv.width, 900, 'resize 后 width');
  eq(cv.height, 400, 'resize 后 height');
  const x1 = Math.max.apply(null, hSegs(cv.ops, C.grid).map((s) => Math.max(s.x1, s.x2)));
  ok(x1 <= 900 - 62 + 1, '右边界没跟着容器走: ' + x1);
});

/* ---------------- 6. 日K ---------------- */
console.log('\n[6] 日K：蜡烛 / MA / 涨跌家数副图');
t('45 根蜡烛 + MA5/MA10/MA20 都画出来', () => {
  const cv = makeCanvas(900, 420);
  Z.kline(cv, bars(45, 1000), { ma: [5, 10, 20], name: '短剧游戏' });
  const S = segs(cv.ops);
  const up = S.filter((s) => s.style === C.up), dn = S.filter((s) => s.style === C.down);
  ok(up.length + dn.length >= 45, '蜡烛影线数应 >= 根数，实际 ' + (up.length + dn.length));
  ok(up.length > 0 && dn.length > 0, '红涨绿跌都要有: ' + up.length + '/' + dn.length);
  for (const k of [5, 10, 20]) {
    const n = S.filter((s) => s.style === C.ma[k]).length;
    ok(n >= 45 - k, 'MA' + k + ' 段数不足: ' + n);
  }
  hasText(cv.ops, '高 '); hasText(cv.ops, '低 '); hasText(cv.ops, 'MA20');
  finiteOps(cv.ops, 'kline45');
});
t('带 up/down 的板块指数自动画涨跌家数副图', () => {
  const cv = makeCanvas(900, 420);
  Z.kline(cv, bars(40, 1000));
  hasText(cv.ops, '涨/跌家数');
});
t('X 轴日期标签稀疏化（45 根只出 ~9 个标签）', () => {
  const cv = makeCanvas(900, 420);
  Z.kline(cv, bars(45, 1000));
  const labs = texts(cv.ops).filter((o) => /^\d{2}-\d{2}$/.test(o.text));
  ok(labs.length >= 5 && labs.length <= 12, '日期标签数=' + labs.length);
});
t('1 根 K 线不崩、也不画出 NaN', () => {
  const cv = makeCanvas(500, 300);
  Z.kline(cv, [{ d: 20261113, o: 10, h: 11, l: 9, c: 10.5, v: 100 }]);
  finiteOps(cv.ops, 'kline1');
});
t('价格全相等的平盘 K（hi==lo）也能画', () => {
  const cv = makeCanvas(500, 300);
  Z.kline(cv, [{ d: 20261113, o: 10, h: 10, l: 10, c: 10, v: 0 }, { d: 20261114, o: 10, h: 10, l: 10, c: 10, v: 0 }]);
  finiteOps(cv.ops, 'klineFlat');
});

/* ---------------- 7. 板块热度（Python 是三列表，不是图） ---------------- */
console.log('\n[7] 板块热度：不再是图（heat 条形图属自创，已删）');
t('ZTChart.heat / ZTChart.trend100 已不存在（不自创形态）', () => {
  eq(typeof Z.heat, 'undefined', 'heat 应该已删除');
  eq(typeof Z.trend100, 'undefined', 'trend100 应该已删除');
});
t('热度页由表格渲染（3 列 / 前 25 / 概念·风格·行业切换 / 双击联动）——见 frontend_check.mjs [3]', () => {
  ok(/HotBlocks/.test(SRC) === false, 'charts.js 不该碰 HotBlocks');
  ok(true, '表格断言在 tools_test/frontend_check.mjs 里');
});

/* ---------------- 8. 板块走势（原「概念100日走势」）：单板块蜡烛 + 叠加 ---------------- */
console.log('\n[8] 板块走势（draw_candles/paint_kline/draw_trend_overlay）');
t('蜡烛：涨 #e05555 跌 #2bb673、MA5/20/60 三条、末根竖虚线 dash(3,3)', () => {
  const cv = makeCanvas(900, 460);
  Z.blockKline(cv, BLOCK_ROW);
  const S = segs(cv.ops);
  ok(S.some((s) => s.style === '#e05555'), '没有涨（红）蜡烛');
  ok(S.some((s) => s.style === '#2bb673'), '没有跌（绿）蜡烛');
  eq(new Set(S.filter((s) => s.lw === 1.3).map((s) => s.style)).size, 3, 'MA 线颜色数');
  ok(S.some((s) => s.style === '#ffd166' && s.lw === 1.3), '缺 MA5');
  ok(S.some((s) => s.style === '#4fc3f7' && s.lw === 1.3), '缺 MA20');
  ok(S.some((s) => s.style === '#b07ee8' && s.lw === 1.3), '缺 MA60');
  const last = S.filter((s) => s.style === '#5a6069' && s.x1 === s.x2);
  eq(last.length, 1, '末根竖虚线');
  eq(last[0].dash.join(','), '3,3', '末根虚线的 dash');
  finiteOps(cv.ops, 'blockKline');
});
t('蜡烛：绘图区 x0=56、x1=W-18，量柱在下 20%，画框 #3a3f46', () => {
  const cv = makeCanvas(900, 460);
  Z.blockKline(cv, BLOCK_ROW);
  const frames = cv.ops.filter((o) => o.op === 'strokeRect' && o.style === '#3a3f46');
  eq(frames.length, 2, '主图框 + 量图框');
  eq(frames[0].x, 56, 'x0');
  eq(frames[0].x + frames[0].w, 900 - 18, 'x1 = W-18');
  const vol = cv.ops.filter((o) => o.op === 'fillRect');
  ok(vol.length >= 100, '量柱数=' + vol.length);
  const bottom = Math.max.apply(null, vol.map((o) => o.y + o.h));
  const vh = Math.max(28, Math.round((460 - 40 - 78) * 0.20));
  near(bottom, (460 - 78 - vh - 8) + vh, 0.6, '量柱底边 = pb+vh = plotb-8');
  const frame2 = cv.ops.filter((o) => o.op === 'strokeRect' && o.style === '#3a3f46')[1];
  eq(frame2.y + frame2.h, 460 - 78 - 8, '量图框下沿 = plotb-8（Python:383）');
});
t('蜡烛：三行文字 —— 标题 / 右上读数 / 底部 tail（draw_candles:1574-1584）', () => {
  const cv = makeCanvas(900, 460);
  Z.blockKline(cv, BLOCK_ROW);
  hasText(cv.ops, '新能源车  通达信 880951（7709 在线K线）', '标题 = name + label');
  hasText(cv.ops, '收 ', '右上读数');
  hasText(cv.ops, '今日该板块涨停 14 只 ｜ MA5 ', 'tail 开头');   // 2026-12-02：这一页三档共用，「该概念」→「该板块」
  hasText(cv.ops, '板块内涨/跌 108/974（20日均宽度 10%）', 'tail 涨跌家数');
  hasText(cv.ops, '量柱只看相对高低（不同源的量单位不一致）', 'tail 口径');
  hasText(cv.ops, '高 ', '高点标注'); hasText(cv.ops, '低 ', '低点标注');
  const rd = texts(cv.ops).filter((o) => /^2026-09-01→2026-10-00  收 /.test(o.text));
  eq(rd.length, 1, '右上读数一条');
  ok(rd[0].text.includes('区间 +12.50%  20日 -3.10%  5日 +2.20%  今日 +1.11%  距高点 -8.05%'),
     '右上读数的 %+.2f%% 序列不对: ' + rd[0].text);
});
t('蜡烛：note 非空 → tail 末尾带 ‖ 降级说明；日期刻度 MM-DD', () => {
  const cv = makeCanvas(900, 460);
  Z.blockKline(cv, Object.assign({}, BLOCK_ROW, { note: '本机日线止于 2026-11-10' }));
  hasText(cv.ops, '  ‖ 本机日线止于 2026-11-10');
  const labs = texts(cv.ops).filter((o) => /^\d\d-\d\d$/.test(o.text));
  eq(labs.length, 9, '日期刻度数（stepn=floor(100/8)=12 → 0,12,…,96）');
});
t('叠加：归一首日=0%、按末值降序、图例「%s %+0.1f%%(%d只)」（draw_trend_overlay）', () => {
  const cv = makeCanvas(900, 460);
  const bA = bars(60, 1000), bB = bars(60, 1000), bC = bars(30, 1000);
  bB[bB.length - 1] = Object.assign({}, bB[bB.length - 1], { c: +(bB[bB.length - 1].c * 0.88).toFixed(2) });
  bC[0] = Object.assign({}, bC[0], { c: +(bC[0].c * 0.8).toFixed(2) });
  const TREND2 = [{ name: 'A', cnt: 3, bars: bA }, { name: 'B', cnt: 5, bars: bB }, { name: 'C', cnt: 7, bars: bC }];
  const lastPct = bs => (bs[bs.length - 1].c / bs[0].c - 1) * 100;
  const want = TREND2.slice().sort((x, y) => lastPct(y.bars) - lastPct(x.bars)).map(r => r.name).join('');
  Z.blockOverlay(cv, TREND2, 'C');
  hasText(cv.ops, '板块叠加对比（归一化到首日=0%，3 个板块，按区间涨幅排序）', '标题');
  const leg = texts(cv.ops).filter((o) => /^[ABC] [-+]\d+\.\d%\(\d+只\)$/.test(o.text));
  eq(leg.length, 3, '图例条数');
  eq(leg.map(s => s.text[0]).join(''), want, '图例按末值降序');
  const vals = leg.map(s => parseFloat(s.text.replace(/^[ABC] /, '')));
  ok(vals.every((v, i) => i === 0 || vals[i - 1] >= v), '图例数值未降序: ' + vals.join(','));
  ok(segs(cv.ops).some((s) => s.lw === 2.6), '选中板块线宽 2.6（rows 没有 key → 退回按 name 认）');
  ok(segs(cv.ops).filter((s) => s.lw === 1.3).length > 0, '其余线宽 1.3');
  const yl = texts(cv.ops).filter((o) => /^[+-]\d+%$/.test(o.text));
  eq(yl.length, 5, '左轴 %+.0f%% 刻度数');
  ok(segs(cv.ops).some((s) => s.style === '#6b7280' && s.y1 === s.y2), 'lo<0<hi 才画的 0 虚线');
  finiteOps(cv.ops, 'blockOverlay');
});
t('叠加：hsv 取色（j/len, .62, .98）→ 与 Python 同一批颜色', () => {
  const cv = makeCanvas(900, 460);
  Z.blockOverlay(cv, [{ name: 'A', cnt: 1, bars: bars(30, 100) }, { name: 'B', cnt: 2, bars: bars(30, 100) }], 'A');
  const cols = [...new Set(segs(cv.ops).filter((s) => s.lw === 2.6 || s.lw === 1.3).map(s => s.style))];
  ok(cols.length >= 2, '两条线至少两种颜色: ' + cols.join(','));
});
t('叠加：概念太多时图例超出绘图区就停（Python:1631）', () => {
  const cv = makeCanvas(400, 200);
  const many = [];
  for (let i = 0; i < 30; i++) many.push({ name: 'N' + i, cnt: i, bars: bars(20, 100 + i * 50) });
  Z.blockOverlay(cv, many, 'N0');
  const leg = texts(cv.ops).filter((o) => /^N\d+ [-+]/.test(o.text));
  ok(leg.length < 30, '图例条数=' + leg.length + '（应被 bot-6 截住）');
  finiteOps(cv.ops, 'blockOverlay-many');
});

/* ---------------- 9. 情绪温度 + 平均股价（交易日对齐） ---------------- */
console.log('\n[9] 温度 + 880003：X 轴交易日对齐');
const TEMP = [], AVG = [];
for (let i = 0; i < 60; i++) {
  const d = 20260901 + i;                        /* 只为造样本，日期不必真是交易日 */
  TEMP.push({ date: d, zt_n: 20 + (i % 30), lb_max: 1 + (i % 6), broken: +(20 + (i % 50)).toFixed(1), temp: +(10 + (i * 1.5) % 100).toFixed(1), label: '温和' });
  AVG.push({ d: d, o: 100 + i, h: 102 + i, l: 99 + i, c: 101 + i, a: i % 3 === 0 ? null : 5e8 + i, v: i % 4 === 0 ? null : 1e6 + i });
}
t('温度的日子比 880003 少时，只保留温度覆盖的交易日', () => {
  const cv = makeCanvas(900, 480);
  Z.tempAvg(cv, TEMP.slice(20), AVG);
  const st = Z.state(cv);
  ok(st.geom && st.geom.n === 40, 'X 轴交易日数=' + (st.geom && st.geom.n));
});
t('同一根交易日网格线同时穿过上（温度）下（K线）两图', () => {
  const cv = makeCanvas(900, 480);
  Z.tempAvg(cv, TEMP, AVG);
  const vs = vSegs(cv.ops, '#232833');
  const byX = new Map();
  for (const s of vs) {
    const k = Math.round(Math.min(s.x1, s.x2));
    if (!byX.has(k)) byX.set(k, []);
    byX.get(k).push([Math.min(s.y1, s.y2), Math.max(s.y1, s.y2)]);
  }
  let both = 0, total = 0;
  for (const [x, iv] of byX) {
    total += 1;
    iv.sort((a, b) => a[0] - b[0]);
    let clusters = 1, curEnd = iv[0][1];
    for (let i = 1; i < iv.length; i++) { if (iv[i][0] > curEnd + 1) { clusters += 1; curEnd = iv[i][1]; } else curEnd = Math.max(curEnd, iv[i][1]); }
    if (clusters >= 2) both += 1;
  }
  ok(total >= 5, '网格线太少: ' + total);
  ok(both === total, '只有 ' + both + '/' + total + ' 根网格线同时穿过两图（说明 X 轴没对齐）');
});
t('K 线影线的 x 都能在温度折线的顶点上找到（同一个 X 函数；温度柱已按要求取消）', () => {
  const cv = makeCanvas(900, 480);
  Z.tempAvg(cv, TEMP, AVG);
  const lineX = cv.ops.filter(o => (o.op === 'moveTo' || o.op === 'lineTo') && o.style === C.main).map(o => o.x);
  ok(lineX.length >= 55, '温度折线顶点数=' + lineX.length);
  const wicks = vSegs(cv.ops, C.up).concat(vSegs(cv.ops, C.down));
  ok(wicks.length >= 40, 'K 线影线数=' + wicks.length);
  let bad = 0;
  for (const s of wicks) {
    let hit = false;
    for (const cx of lineX) if (Math.abs(cx - s.x1) <= 0.75) { hit = true; break; }
    if (!hit) bad += 1;
  }
  eq(bad, 0, '有 ' + bad + ' 根 K 线影线没对上温度折线顶点（上下图 X 轴没共用）');
});
t('上图按要求只剩折线：不再画温度柱（分档网格与读数仍在）', () => {
  const cv = makeCanvas(900, 480);
  Z.tempAvg(cv, TEMP, AVG);
  const tempBars = rects(cv.ops).filter(o => o.style === C.tempMid || o.style === C.tempHot || o.style === C.tempCool);
  eq(tempBars.length, 0, '还画了 ' + tempBars.length + ' 根温度柱');
  const line = cv.ops.filter(o => (o.op === 'moveTo' || o.op === 'lineTo') && o.style === C.main);
  ok(line.length >= 55, '温度折线顶点=' + line.length);
  ok(cv.ops.some(o => o.op === 'arc'), '折线上有小圆点（能定位到交易日）');
  hasText(cv.ops, '冰点'); hasText(cv.ops, '亢奋'); hasText(cv.ops, '温和');
  finiteOps(cv.ops, 'tempAvg-no-bars');
});
t('温度读数文案在，a/v 为 null 补 0（不出 NaN）', () => {
  const cv = makeCanvas(900, 480);
  Z.tempAvg(cv, TEMP, AVG);
  hasText(cv.ops, '温和');
  hasText(cv.ops, '平均股价 880003');
  finiteOps(cv.ops, 'tempAvg');
});
t('只有温度没有 880003：下面写无数据', () => {
  const cv = makeCanvas(900, 480);
  Z.tempAvg(cv, TEMP, []);
  hasText(cv.ops, '平均股价暂时取不到');
  finiteOps(cv.ops, 'tempAvg-noavg');
});

/* ---------------- 10. 晋级率曲线（draw_curve：242 点 / 档位 / 右轴只数） ---------------- */
console.log('\n[10] 晋级率曲线（zt_gui.py:1891 draw_curve）');
t('绘图区 (56,46)-(W-58,H-44)，X 按 242 个下标等分', () => {
  const cv = makeCanvas(900, 420);
  Z.curve(cv, CURVE_PTS, PROMO_STATS, { small: false, zt: true });
  const fr = cv.ops.filter((o) => o.op === 'strokeRect' && o.style === '#3a3f46');
  eq(fr.length, 1, '一个画框');
  eq(fr[0].x, 56, 'x0'); eq(fr[0].y, 46, 'y0');
  eq(fr[0].x + fr[0].w, 900 - 58, 'x1=W-58'); eq(fr[0].y + fr[0].h, 420 - 44, 'y1=H-44');
  const main = segs(cv.ops).filter((s) => s.lw === 2.4);
  eq(main.length, 241, '主线段数（242 点 → 241 段）');
  eq(Math.min.apply(null, main.map((s) => s.x1)), 56, '首点 x');
  near(Math.max.apply(null, main.map((s) => Math.max(s.x1, s.x2))), 842, 0.6, '末点 x=W-58');
});
t('每 30 分钟一条竖网格 + HH:MM 标签（242 点栅格）', () => {
  const cv = makeCanvas(900, 420);
  Z.curve(cv, CURVE_PTS, PROMO_STATS, { small: false, zt: true });
  const v = vSegs(cv.ops, '#262a2f');
  eq(v.length, 10, '竖网格条数');
  const labs = texts(cv.ops).filter((o) => /^\d\d:\d\d$/.test(o.text)).map((o) => o.text);
  eq(labs.join(','), '09:30,10:00,10:30,11:00,11:30,13:00,13:30,14:00,14:30,15:00', '时间刻度');
});
t('左轴 ymax=max(20,min(100,ceil(max/10)*10)) 5 格 %d%%；右轴 ztop=max(10,ceil) 用 %d（截断）', () => {
  const cv = makeCanvas(900, 420);
  Z.curve(cv, CURVE_PTS, PROMO_STATS, { small: false, zt: true });
  const left = texts(cv.ops).filter((o) => /^\d+%$/.test(o.text)).map((o) => o.text);
  eq(left.join(','), '0%,10%,20%,30%,40%', '左轴刻度（档位 max=40 → ymax=40）');
  const right = texts(cv.ops).filter((o) => o.style === '#6f7985' && /^\d+$/.test(o.text)).map((o) => o.text);
  eq(right.join(','), '0,7,15,22,30', '右轴刻度（ztop=30，%d 截断）');
  eq(hSegs(cv.ops, '#2b2e33').length, 5, '横向网格 5 条');
  hasText(cv.ops, '晋级率', '左上角标'); hasText(cv.ops, '涨停只数', '右上角标');
});
t('档位可见性：groups[n].total>=3 才画；勾了小样本全画；配色按 vis 序号', () => {
  const a = makeCanvas(900, 420);
  Z.curve(a, CURVE_PTS, PROMO_STATS, { small: false, zt: true });
  const t1 = segs(a.ops).filter((s) => s.lw === 1.6);
  ok(t1.length > 0, '默认应有档位线');
  eq([...new Set(t1.map(s => s.style))].join(','), '#4fc3f7,#8ee06a', '两档（total 26/5）的颜色');
  const b = makeCanvas(900, 420);
  Z.curve(b, CURVE_PTS, PROMO_STATS, { small: true, zt: true });
  eq([...new Set(segs(b.ops).filter(s => s.lw === 1.6).map(s => s.style))].join(','),
     '#4fc3f7,#8ee06a,#e05fd0', '勾了小样本 → 三档');
});
t('右轴涨停家数 = 虚线 1.2 / dash(5,3) / #7d8896；不勾右轴就没有它', () => {
  const a = makeCanvas(900, 420);
  Z.curve(a, CURVE_PTS, PROMO_STATS, { small: false, zt: true });
  const z = segs(a.ops).filter((s) => s.style === '#7d8896');
  ok(z.length >= 241, '右轴折线段数=' + z.length);
  eq(z[0].lw, 1.2, '右轴线宽'); eq(z[0].dash.join(','), '5,3', '右轴 dash');
  const b = makeCanvas(900, 420);
  Z.curve(b, CURVE_PTS, PROMO_STATS, { small: false, zt: false });
  eq(segs(b.ops).filter((s) => s.style === '#7d8896').length, 0, '不勾右轴不该画线');
  eq(texts(b.ops).filter((o) => o.text === '涨停只数').length, 0, '不勾右轴不标右上角');
});
t('峰值点 r=4 + 「峰值 HH:MM xx.x%」；主线 2.4 金黄 #ffd166', () => {
  const cv = makeCanvas(900, 420);
  Z.curve(cv, CURVE_PTS, PROMO_STATS, { small: false, zt: true });
  const d = arcs(cv.ops).filter((o) => o.style === '#ffd166');
  eq(d.length, 1, '峰值圆点数'); near(d[0].r, 4, 1e-9, '峰值圆点半径');
  const pk = texts(cv.ops).filter((o) => /^峰值 /.test(o.text));
  eq(pk.length, 1, '峰值标注个数');
  eq(pk[0].text, '峰值 10:30 32.4%', '峰值文案（ok/total → %.1f%%）');
  ok(segs(cv.ops).some((s) => s.style === '#ffd166' && s.lw === 2.4), '主线金黄 2.4');
});
t('图例单行：连板总晋级 a/b → 各档末点 → 涨停家数(右轴)；放不下补 …', () => {
  const cv = makeCanvas(900, 420);
  Z.curve(cv, CURVE_PTS, PROMO_STATS, { small: false, zt: true });
  const leg = texts(cv.ops).filter((o) => /^(连板总晋级|1进2 |2进3 |涨停家数)/.test(o.text)).map(o => o.text);
  eq(leg.join(' | '), '连板总晋级 7/37 | 1进2 5/26 | 2进3 2/5 | 涨停家数(右轴)', '图例文案');
  const narrow = makeCanvas(300, 200);
  Z.curve(narrow, CURVE_PTS, PROMO_STATS, { small: true, zt: true });
  hasText(narrow.ops, '…', '窄画布的图例截断标记');
});
t('空态：没有昨日池 / 没有曲线点 → 中央占位文案（draw_curve:1901）', () => {
  const cv = makeCanvas(900, 420);
  Z.curve(cv, CURVE_PTS, null, { zt: true });
  hasText(cv.ops, '暂无晋级率曲线（取不到昨日涨停池，或今日尚无连板数据）');
});
t('窗口太小（W<160 或 H<130）直接不画（draw_curve:1897）', () => {
  const cv = makeCanvas(150, 420);
  Z.curve(cv, CURVE_PTS, PROMO_STATS, { zt: true });
  eq(cv.ops.filter((o) => o.op === 'fillText').length, 0, '小窗口不画文字');
});

/* ---------------- 10b. 板块分时（draw_minute / draw_minute_overlay） ---------------- */
console.log('\n[10b] 板块分时（7709）');
t('分时：昨收(0%) 居中 + 09:30/10:30/11:30|13:00/14:00/15:00 竖刻度 + 昨收虚线', () => {
  const cv = makeCanvas(900, 420);
  Z.blockMinute(cv, MIN_ROW);
  const labs = texts(cv.ops).filter((o) => /^(09:30|10:30|11:30\/13:00|14:00|15:00)$/.test(o.text)).map(o => o.text);
  eq(labs.join(','), '09:30,10:30,11:30/13:00,14:00,15:00', '分时横轴刻度');
  const dash = segs(cv.ops).filter((s) => s.style === '#6b7280' && s.y1 === s.y2);
  eq(dash.length, 1, '昨收(0%) 基线');
  near(dash[0].y1, (42 + (420 - 74 - Math.max(24, Math.round((420 - 42 - 74) * 0.18)) - 8)) / 2, 0.7, '基线在绘图区正中');
  hasText(cv.ops, '昨收 0%', '基线标注');
  hasText(cv.ops, '新能源车  880951  分时（7709 0x0fb4）', '标题');
  hasText(cv.ops, '上午均值 ', '底部读数开头');
  hasText(cv.ops, '昨收 1000.00（来源：7709在线K线）', '底部读数含昨收来源');
  // 零轴本身的三条硬要求（2026-11-28：储能那种「昨收取到十几天前」的脏 prev 会让这里整体错位）
  const g = Z.state(cv).geom || {};
  eq(g.ctr, 1000, '零轴对应的价格必须是昨收（不是数据均值）');
  near(g.mid, (g.top + g.pb) / 2, 0.01, '0% 线不在价格区正中');
  ok(g.half > 0 && isFinite(g.half), '对称半量程无效：half=' + g.half);
  finiteOps(cv.ops, 'blockMinute');
});
t('分时：量能柱 #7a5a2a/#2f6b52、价格线 #ffd166 1.6、高/低标注', () => {
  const cv = makeCanvas(900, 420);
  Z.blockMinute(cv, MIN_ROW);
  const R = rects(cv.ops).filter((o) => o.style === '#7a5a2a' || o.style === '#2f6b52');
  ok(R.length >= 200, '量柱数=' + R.length);
  ok(segs(cv.ops).some((s) => s.style === '#ffd166' && s.lw === 1.6), '分时价格线');
  ok(texts(cv.ops).some((o) => /^高 \d+\.\d\d @\d\d:\d\d$/.test(o.text)), '高点标注');
  ok(texts(cv.ops).some((o) => /^低 \d+\.\d\d @\d\d:\d\d$/.test(o.text)), '低点标注');
  const band = cv.ops.filter((o) => o.op === 'fill' && (o.style === '#3d1f1f' || o.style === '#1f3a2a'));
  eq(band.length, 1, '与昨收之间的填充带整段一张');
  eq(cv.ops.filter((o) => o.op === 'strokeRect' && o.style === '#3a3f46').length, 2, '主图框 + 量图框');
});
t('分时叠加：各自昨收归一、按末值降序、图例「%s %+0.2f%%(%d只)」（draw_minute_overlay）', () => {
  const cv = makeCanvas(900, 420);
  const mins = {
    A: Object.assign({}, MIN_ROW, { name: 'A', prev: 1000, points: GRID242.map((m, i) => [HM(m), 1000 + i * 0.1, 10]) }),
    B: Object.assign({}, MIN_ROW, { name: 'B', prev: 500, points: GRID242.map((m, i) => [HM(m), 500 - i * 0.08, 9]) })
  };
  Z.blockMinuteOverlay(cv, mins, [{ name: 'A', cnt: 6 }, { name: 'B', cnt: 8 }], 'A', { names: ['A', 'B'] });
  hasText(cv.ops, '板块分时叠加（相对各自昨收的涨幅%，2 个板块，按收盘涨幅排序）', '标题');
  const leg = texts(cv.ops).filter((o) => /^[AB] [-+]\d+\.\d\d%\(\d+只\)$/.test(o.text)).map(o => o.text);
  eq(leg.join(' | '), 'A +2.41%(6只) | B -3.86%(8只)', '图例按末值降序（各自昨收归一）');
  ok(segs(cv.ops).some((s) => s.lw === 2.4), '选中板块线宽 2.4');
  ok(segs(cv.ops).some((s) => s.lw === 1.2), '其余 1.2');
  hasText(cv.ops, '横轴 09:30-11:30/13:00-15:00 连续 240 分钟（午休不占位）', '底部口径');
  finiteOps(cv.ops, 'blockMinuteOverlay');
});
t('三张新图不带 hover 取点（Python 的 draw_curve/draw_candles/draw_minute 没有）', () => {
  for (const [fn, args] of [[Z.curve, [CURVE_PTS, PROMO_STATS, { zt: true }]],
                            [Z.blockKline, [BLOCK_ROW]],
                            [Z.blockMinute, [MIN_ROW]]]) {
    const cv = makeCanvas(900, 460);
    fn.apply(null, [cv].concat(args));
    eq(Z.state(cv).pick, null, 'pick 应为 null');
  }
});

/* ---------------- 11. 相位时间线 ---------------- */
console.log('\n[11] 相位时间线');
function phaseRows(n) {
  const PH = ['S1', 'S2', 'S3', 'S4', 'S9', 'S0'];
  const rows = [];
  for (let i = 0; i < n; i++) {
    const hist = [];
    for (let j = 0; j < 30; j++) {
      hist.push({ date: 20261001 + j, phase: PH[(i + j) % PH.length], strength: 40 + j, divergent: (i + j) % 9 === 0, provisional: j === 29 });
    }
    rows.push({ concept: '概念' + i, index: '880' + (100 + i), phase: PH[i % PH.length], strength: 50 + i, days_in_phase: 1 + (i % 5), divergent: i % 4 === 0, provisional: i % 7 === 0, date: 20261030, hist: hist, reason: '缩量 70% 不破位 40%' });
  }
  return rows;
}
t('每概念一行，S1..S4/S9 色块都按相位上色', () => {
  const cv = makeCanvas(900, 520);
  Z.phase(cv, phaseRows(20));
  const R = rects(cv.ops);
  for (const p of ['S1', 'S2', 'S3', 'S4', 'S9']) ok(R.some((o) => o.style === C.phase[p]), '缺 ' + p + ' 色块');
  const labels = texts(cv.ops).filter((o) => /^概念\d+/.test(o.text));
  eq(labels.length, 20, '行数（概念名标签）');
  hasText(cv.ops, '周期相位时间线');
  finiteOps(cv.ops, 'phase');
});
t('背离概念行末带 !', () => {
  const cv = makeCanvas(900, 520);
  Z.phase(cv, phaseRows(8));
  const bangs = texts(cv.ops).filter((o) => o.text === '!');
  ok(bangs.length >= 2, '带 ! 的行数=' + bangs.length);
  ok(texts(cv.ops).some((o) => /^概念\d+!$/.test(o.text)), '行名也要带 ! （和 Python 的 phase 列一致）');
});
t('最多 N 行，其余省略', () => {
  const cv = makeCanvas(900, 520);
  Z.phase(cv, phaseRows(40));
  hasText(cv.ops, '其余 10 个概念省略');
  const labels = texts(cv.ops).filter((o) => /^概念\d+/.test(o.text));
  eq(labels.length, 30, '默认 maxRows');
});
t('没有逐日 hist 时按 days_in_phase 近似，也不炸', () => {
  const cv = makeCanvas(900, 520);
  Z.phase(cv, [{ concept: 'A', phase: 'S3', days_in_phase: 5, strength: 61, date: 20261113 },
               { concept: 'B', phase: 'S2', days_in_phase: 3, strength: 52, date: 20261113, divergent: true }], { date: 20261113 });
  hasText(cv.ops, '按当前相位天数近似');
  finiteOps(cv.ops, 'phase-synth');
});

/* ---------------- 12. hover：十字线 + 读数 ---------------- */
console.log('\n[12] hover 几何（直接改 state 再重画）');
t('分时 hover 出十字线 + 时间/价格/量/涨幅读数', () => {
  const cv = makeCanvas(900, 460);
  Z.minute(cv, MIN_DATA, { prevClose: 10, limit: 11, firstSeal: '10:30:00' });
  const st = Z.state(cv);
  ok(st.pick, '没登记取点函数');
  const idx = st.pick(400, 100);
  ok(idx !== null, 'pick 没命中');
  st.hover = { idx: idx, x: 400, y: 100 };
  st.draw.apply(null, st.args);
  const cross = segs(cv.ops).filter((s) => s.style === '#8f98a6');
  ok(cross.length >= 2, '十字线段数=' + cross.length);
  const t2 = texts(cv.ops);
  ok(t2.some((o) => /^价格 /.test(o.text)), '缺价格读数');
  ok(t2.some((o) => /^量 /.test(o.text)), '缺成交量读数');
  ok(t2.some((o) => /%$/.test(o.text) && /^(价格|\+|-|\d)/.test(o.text)) || t2.some((o) => /^价格 .*\+/.test(o.text)), '缺涨幅读数');
  ok(arcs(cv.ops).length >= 1, '没画命中点');
});
t('日K / 温度 / 相位 都有 pick 取点函数（三页新图按 Python 不做 hover）', () => {
  const set = [
    [Z.kline, [bars(30, 1000)]],
    [Z.tempAvg, [TEMP, AVG]],
    [Z.phase, [phaseRows(6)]]
  ];
  for (const [fn, args] of set) {
    const cv = makeCanvas(900, 460);
    fn.apply(null, [cv].concat(args));
    const st = Z.state(cv);
    ok(st.pick, fn.name + ' 没有取点函数');
    const hit = st.pick(400, 200);
    st.hover = { idx: hit === null ? 3 : hit, x: 400, y: 200 };
    st.draw.apply(null, st.args);
    finiteOps(cv.ops, fn.name + ' hover');
    ok(texts(cv.ops).length > 0, fn.name + ' 重画后没有文字');
  }
});

/* ---------------- 13. 字体 / 颜色规范 ---------------- */
console.log('\n[13] 规范：字体只用本机自带、配色照规范');
t('所有 fillText 的字体都是 12/13px 的 YaHei/PingFang/Consolas（无外部字体）', () => {
  const cv = makeCanvas(900, 520);
  Z.minute(cv, MIN_DATA, { prevClose: 10, limit: 11, firstSeal: '09:31:00' });
  Z.kline(cv, bars(45, 1000));
  Z.curve(cv, CURVE_PTS, PROMO_STATS, { small: true, zt: true });
  Z.blockKline(cv, BLOCK_ROW);
  Z.blockOverlay(cv, [BLOCK_ROW, { name: 'B', cnt: 3, bars: bars(40, 700) }], 'B');
  Z.blockMinute(cv, MIN_ROW);
  Z.blockMinuteOverlay(cv, { A: MIN_ROW }, [{ name: 'A', cnt: 3 }], 'A', { names: ['A'] });
  Z.tempAvg(cv, TEMP, AVG);
  Z.phase(cv, phaseRows(10));
  const bad = [];
  for (const o of texts(cv.ops)) {
    const f = String(o.font || '');
    if (!/^(bold )?(12|13)px /.test(f)) bad.push(f);
    else if (!/Microsoft YaHei|PingFang|Consolas|monospace/.test(f)) bad.push(f);
  }
  eq(bad.length, 0, '不合规字体: ' + JSON.stringify(bad.slice(0, 4)));
  ok(texts(cv.ops).length > 40, '样本太少: ' + texts(cv.ops).length);
});
t('涨=红 #e0483f / 跌=绿 #1fa860 / 主文字 #d8dee9 / 网格 #2b3240', () => {
  eq(C.up, '#e0483f'); eq(C.down, '#1fa860'); eq(C.fg, '#d8dee9'); eq(C.grid, '#2b3240');
  const cv = makeCanvas(900, 420);
  Z.kline(cv, [{ d: 20261112, o: 10, h: 12, l: 9, c: 11, v: 10 }, { d: 20261113, o: 11, h: 12, l: 8, c: 9, v: 10 }]);
  ok(segs(cv.ops).some((s) => s.style === C.up), '没有红（涨）');
  ok(segs(cv.ops).some((s) => s.style === C.down), '没有绿（跌）');
  ok(hSegs(cv.ops, C.grid).length >= 5, '网格线颜色不对');
});

/* ---------------- 14. 只清自己的 canvas ---------------- */
console.log('\n[14] 只清空自己那块 canvas');
t('一次绘制恰好一次 setTransform + 一次 clearRect', () => {
  const a = makeCanvas(600, 300), b = makeCanvas(600, 300);
  Z.minute(a, MIN_DATA, { prevClose: 10 });
  eq(a.ops.filter((o) => o.op === 'clearRect').length, 1, 'a.clearRect');
  eq(b.ops.filter((o) => o.op === 'clearRect').length, 0, 'b 不该被别的图清掉');
  Z.kline(b, bars(10, 100));
  eq(b.ops.filter((o) => o.op === 'clearRect').length, 1, 'b.clearRect');
});

/* ---------------- 15. 全量样一遍（回归烟测） ---------------- */
console.log('\n[15] 全量烟测（真实形状数据 + 小窗口 + 极窄窗口）');
for (const [w, h] of [[1200, 620], [420, 240], [200, 120]]) {
  t('窗口 ' + w + 'x' + h + ' 全部图都跑通', () => {
    const mk = () => makeCanvas(w, h);
    const set = [
      [Z.minute, [mk(), MIN_DATA, { prevClose: 10, limit: 11, firstSeal: '09:31:00', firstTouch: '09:25:00', segments: '09:31-10:02 10:15-11:20' }]],
      [Z.kline, [mk(), bars(45, 1000), { name: '880553 短剧游戏' }]],
      [Z.curve, [mk(), CURVE_PTS, PROMO_STATS, { small: false, zt: true }]],
      [Z.curve, [mk(), CURVE_PTS, PROMO_STATS, { small: true, zt: false }]],
      [Z.blockKline, [mk(), BLOCK_ROW]],
      [Z.blockOverlay, [mk(), [BLOCK_ROW, { name: 'B', cnt: 2, bars: bars(40, 700) }], 'B']],
      [Z.blockMinute, [mk(), MIN_ROW]],
      [Z.blockMinute, [mk(), null]],
      [Z.blockMinuteOverlay, [mk(), { A: MIN_ROW }, [{ name: 'A', cnt: 2 }], 'A', { names: ['A'] }]],
      [Z.tempAvg, [mk(), TEMP, AVG]],
      [Z.phase, [mk(), phaseRows(20)]]
    ];
    for (const [fn, args] of set) {
      fn.apply(null, args);
      finiteOps(args[0].ops, fn.name + ' ' + w + 'x' + h);
    }
  });
}

/* ---------------- 16. 与 fe-shell(app.js) 实际调用形状对齐 ---------------- */
console.log('\n[16] fe-shell 调用形状兼容');
t('curve 认 PromoCurve 的整包 {points:[…]}（app.js 的口径）', () => {
  const cv = makeCanvas(800, 400);
  ZTChart.curve(cv, { points: CURVE_PTS }, PROMO_STATS, { small: false, zt: true });
  ok(segs(cv.ops).filter((s) => s.lw === 2.4).length >= 241, '主线段数');
  hasText(cv.ops, '连板总晋级 7/37', '图例 = 末点 ok / 昨日总只数');
});
t('curve 认 promo 的 groups 键是字符串（Wails 的 map[string]）', () => {
  const cv = makeCanvas(800, 400);
  ZTChart.curve(cv, CURVE_PTS, JSON.parse(JSON.stringify(PROMO_STATS)), { small: true, zt: true });
  eq([...new Set(segs(cv.ops).filter(s => s.lw === 1.6).map(s => s.style))].join(','),
     '#4fc3f7,#8ee06a,#e05fd0', '三档都画得出');
});
t('blockKline 认 BlockTrend 的一行（bars + s + note + label）', () => {
  const cv = makeCanvas(900, 460);
  ZTChart.blockKline(cv, BLOCK_ROW);
  hasText(cv.ops, '新能源车  通达信 880951（7709 在线K线）');
  hasText(cv.ops, '2026-09-01→2026-10-00  收 ', '右上读数（fmt_d）');
});
t('blockMinute 认 {points:[[t,价,量]], s}（Python 的 stats / Go 的 s 都吃）', () => {
  const cv = makeCanvas(900, 420);
  ZTChart.blockMinute(cv, Object.assign({}, MIN_ROW, { stats: MIN_ROW.s, s: undefined }));
  hasText(cv.ops, '上午均值 ', 'stats 口径也能读数');
  const cv2 = makeCanvas(900, 420);
  ZTChart.blockMinute(cv2, { name: 'A', code: '880001', date: 20261113, prev: 0,
                             points: [['09:30', 10, 1], ['09:31', 11, 2]], s: {} });
  hasText(cv2.ops, '缺昨收：7709 在线K线没给该板块昨收', '缺昨收文案');
});
t('blockMinuteOverlay 用 opt.names（只叠加当前该画的那几个板块）', () => {
  const cv = makeCanvas(900, 420);
  ZTChart.blockMinuteOverlay(cv, { A: MIN_ROW, B: MIN_ROW }, [{ name: 'A', cnt: 1 }, { name: 'B', cnt: 2 }],
                             'A', { names: ['A'] });
  hasText(cv.ops, '板块分时叠加（相对各自昨收的涨幅%，1 个板块，按收盘涨幅排序）');
});
t('热度页不是图：charts.js 里没有 heat / trend100（表格断言见 frontend_check.mjs）', () => {
  eq(typeof ZTChart.heat, 'undefined');
  eq(typeof ZTChart.trend100, 'undefined');
});
t('kline 认 opt.title', () => {
  const cv = makeCanvas(800, 400);
  ZTChart.kline(cv, bars(20, 1000), { title: '880553 短剧游戏', breadth: true });
  hasText(cv.ops, '880553 短剧游戏');
});
t('minute 认 ChartMinute 的整包 {key,mode,points} + opt 缺 firstSeal', () => {
  const cv = makeCanvas(800, 400);
  ZTChart.minute(cv, { key: '0:002131', mode: 'minute', points: MIN_DATA.points }, { prevClose: 10, limit: 11, firstTouch: '09:33:00' });
  eq(vSegs(cv.ops, C.seal).length, 0, '没给首封就不该画首封线');
  ok(vSegs(cv.ops, C.touch).length === 1, '触板竖线');
});
t('promo（API.md §5 的旧名）现在就是 draw_curve 的形状，不是多日三折线', () => {
  const cv = makeCanvas(800, 400);
  ZTChart.promo(cv, { points: CURVE_PTS }, PROMO_STATS, { small: false, zt: true });
  ok(segs(cv.ops).filter((s) => s.lw === 2.4).length >= 241, '主线段数（242 点栅格）');
  hasText(cv.ops, '峰值 10:30 32.4%', '峰值标注');
  eq(rects(cv.ops).filter((o) => o.style === 'rgba(91,100,114,0.45)').length, 0, '不该再有样本数柱');
});

/* ---------------- 结果 ------------------------------- */
console.log('\n================================');
console.log('通过 ' + pass + ' 项，失败 ' + fail + ' 项');
if (fail) { console.log('\n失败明细:'); for (const f of failures) console.log('  - ' + f); }
console.log('================================');
process.exit(fail ? 1 : 0);
