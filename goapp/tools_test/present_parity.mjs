// tools_test/present_parity.mjs —— P2b：界面口径「Go 绑定」与「JS 兜底副本」逐字符串对拍。
//
// 跑法（cwd = goapp；node 不在 PATH 时写全路径）：
//   go test ./internal/api -run TestPresentWireFixture -count=1   // 生成 debug\p2b_wire.json
//   node tools_test\present_parity.mjs
// 夹具缺失时本脚本会自己跑上面那条 go test（stdio 继承，不去抓子进程输出）。
//
// 为什么要两份对拍而不是一份断言：
//   frontend_check.mjs 验的是「JS 那套显示逻辑对不对」（Go 桩里没有口径绑定，
//   走的全是兜底副本那条路）；present 包里的 Go 用例验的是「Go 那套对不对」。
//   两边各自正确 ≠ 两边一致 —— 这个脚本就是补上「一致」这一环：
//   同一批输入（不是人肉复制两份，而是从同一份 JSON 读进来）分别喂给
//   app.js 里的 JS 副本与 Go 绑定的产物，逐字符串比，并把差异打出来。
//
// 比两层：
//   A 纯函数层：JS 副本（__ztPanes.*Local / ztCell / statusBitsLocal …）vs Go 绑定的返回值；
//   B 界面层：跑真 app.js（DOM 垫片 + 带口径绑定的 Go 桩），断言界面最终显示的就是 Go 的句子，
//     最后再用一个「哨兵值」证明值确实是从绑定流进来的，不是 JS 副本恰好一样。
//
// —— 哪些 JS 兜底副本可以删、建议什么时候删（P2b 的判断，写在这儿免得以后翻代码）——
// 现在**一条都还不能删**，分三档：
//   1) 口径副本（等绑定站稳就删）：`ztCell/ztRowDesc/localDescs`、`statusBitsLocal`、
//      `sideText`、`identCardsLocal`、`eventRowsLocal`、`placeholderRowsLocal`、
//      `trendRows/trendNoteText/trendHotKey`、`promoSummaryText/promoNoteText/curveNoteText`。
//      动手条件（三条同时满足）：
//        a. 本脚本连续跑绿（两边逐字符串一致），且 `--dump-view` 与浏览器显示 diff 干净；
//        b. 真机上连续若干交易日（建议 ≥10 个）日志页没出现 `[口径]` 报警
//           （列定义 / 热度指纹 / 占位行不一致都会打），`wireCall` 的 1.2s 超时命中数为 0；
//        c. 先改测试：frontend_check.mjs 里**直接调 JS 副本**的那批断言（状态文案 5 条、
//           promo 摘要与读数、trend 表 14 列、`__ztPanes` 各纯函数）换成「夹具 out 的期望值」，
//           并把本脚本的 A 层从「两边互相」改成「只对 Go 的 out 断言」——
//           否则删副本那一刻这套自检自己先红。
//      删的方式：把 `wireCells/showSideInfo/renderStatus/renderIdentity/…` 里
//      「同步先出副本」那一步改成「绑定在飞时保留上一帧的值」（避免白屏），
//      而不是简单删函数 —— 白屏这条是产品约束，不是代码洁癖。
//   2) 不该删（渲染层，不是口径）：`paintCell`（中性 Cell → 今天这套 DOM）、`identHTML`、
//      `bitHTML`、`shellHTML`。换 UI 时整块换掉，HTML 界面离不开它们。
//   3) 顺带才能删：`table.js` 的 `defFmt` 只在「没有 __d」时兜底（自检里独立 new 的表格
//      走这条路），五张主表永不经过它；等那几条独立表格用例改造完再议。
import fs from 'node:fs';
import path from 'node:path';
import { createRequire } from 'node:module';
import { spawnSync } from 'node:child_process';

const root = path.resolve(process.argv[2] || '.');
const FIX = path.join(root, 'debug', 'p2b_wire.json');
let pass = 0, fail = 0, diffs = [];

function ok(name, cond, extra) {
  if (cond) { pass++; console.log('  OK   ' + name); }
  else { fail++; diffs.push(name + (extra ? ('\n        ' + extra) : '')); console.log('  FAIL ' + name + (extra ? ('\n        ' + extra) : '')); }
}
function eq(name, got, want) {
  ok(name, got === want, '\n        JS: ' + JSON.stringify(got) + '\n        Go: ' + JSON.stringify(want));
}
// 归一化：Go 的 map 经 JSON 回来缺键就是 undefined，跟 JS 侧的 null/undefined 同义
const S = v => (v === null || v === undefined ? '' : String(v));

/* ---------------- 0. 夹具 ---------------- */
if (!fs.existsSync(FIX)) {
  console.log('夹具不存在，先跑 go test 生成：debug/p2b_wire.json');
  const r = spawnSync('go', ['test', './internal/api', '-run', 'TestPresentWireFixture', '-count=1'],
    { cwd: root, stdio: 'inherit', env: process.env });
  if (r.error) console.log('  跑 go test 失败：' + r.error.message + '（请手工跑一次再重来）');
}
if (!fs.existsSync(FIX)) {
  console.error('读不到 ' + FIX + '：先跑  go test ./internal/api -run TestPresentWireFixture -count=1');
  process.exit(1);
}
const F = JSON.parse(fs.readFileSync(FIX, 'utf8'));
console.log('[0] 夹具：' + FIX + '  in=' + Object.keys(F.in).join(',') + '  out=' + Object.keys(F.out).join(','));

/* ---------------- 1. DOM / canvas 垫片（照 frontend_check.mjs 那一套精简） ---------------- */
globalThis.window = globalThis;
const TIMERS = [];
(function installDOM() {
  class El {
    constructor(tag) {
      this.tagName = String(tag).toUpperCase();
      this.children = []; this.parentNode = null; this.dataset = {};
      this.style = {}; this._cls = new Set(); this._text = ''; this._html = '';
      this.offsetTop = 0; this.clientHeight = 400; this.clientWidth = 900; this.scrollTop = 0;
      this.scrollHeight = 0; this.value = ''; this.checked = false;
      this.onclick = undefined; this.onchange = undefined; this.ops = null; this._ev = {};
    }
    _detach(c) {
      if (!c.parentNode) return;
      const i = c.parentNode.children.indexOf(c);
      if (i >= 0) c.parentNode.children.splice(i, 1);
    }
    appendChild(c) {
      if (c.tagName === '#FRAGMENT') {
        const kids = c.children.slice(); c.children = [];
        kids.forEach(x => { this._detach(x); x.parentNode = this; this.children.push(x); });
        return c;
      }
      this._detach(c); c.parentNode = this; this.children.push(c); return c;
    }
    insertBefore(c, ref) {
      if (c.tagName === '#FRAGMENT') { c.children.forEach(x => this.appendChild(x)); c.children = []; return c; }
      this._detach(c); c.parentNode = this;
      const i = ref ? this.children.indexOf(ref) : -1;
      if (i < 0) this.children.push(c); else this.children.splice(i, 0, c);
      return c;
    }
    get childNodes() { return this.children; }
    remove() {
      if (!this.parentNode) return;
      const i = this.parentNode.children.indexOf(this);
      if (i >= 0) this.parentNode.children.splice(i, 1);
      this.parentNode = null;
    }
    get nextSibling() {
      if (!this.parentNode) return null;
      return this.parentNode.children[this.parentNode.children.indexOf(this) + 1] || null;
    }
    get firstChild() { return this.children[0] || null; }
    set innerHTML(v) { this._html = v; if (v === '') this.children = []; }
    get innerHTML() { return this._html; }
    set textContent(v) { this._text = String(v); }
    get textContent() { return this._text; }
    get classList() {
      const s = this._cls;
      const tok = x => {
        const t = String(x);
        if (t === '') throw new SyntaxError('The token provided must not be empty.');
        if (/\s/.test(t)) throw new SyntaxError('The token provided contains HTML space characters.');
        return t;
      };
      return {
        add: (...c) => c.forEach(x => s.add(tok(x))),
        remove: (...c) => c.forEach(x => s.delete(tok(x))),
        toggle: (c, on) => { on ? s.add(tok(c)) : s.delete(tok(c)); },
        contains: c => s.has(tok(c))
      };
    }
    set className(v) { this._cls = new Set(String(v).split(/\s+/).filter(Boolean)); }
    get className() { return Array.from(this._cls).join(' '); }
    addEventListener(t, fn) { (this._ev[t] = this._ev[t] || []).push(fn); }
    fire(t, ev) { (this._ev[t] || []).forEach(f => f(ev || {})); }
    click() { this.fire('click'); if (this.onclick) this.onclick({}); }
    dblclick() { this.fire('dblclick'); }
    querySelector(sel) { if (sel === '.ar') { this._ar = this._ar || new El('span'); return this._ar; } return null; }
    querySelectorAll() { return []; }
    getContext() {
      if (this._ctx) return this._ctx;
      const cv = this, ctx = {};
      const push = o => { (cv.ops = cv.ops || []).push(o); };
      ctx.strokeStyle = ''; ctx.fillStyle = ''; ctx.lineWidth = 1;
      ctx.font = ''; ctx.textAlign = 'left'; ctx.textBaseline = 'middle'; ctx._dash = [];
      ctx.setTransform = () => {}; ctx.clearRect = () => push({ op: 'clear' });
      ctx.setLineDash = d => { ctx._dash = (d || []).slice(); };
      ctx.beginPath = () => { ctx._path = []; ctx._arc = null; };
      ctx.moveTo = (x, y) => ctx._path.push([x, y]);
      ctx.lineTo = (x, y) => ctx._path.push([x, y]);
      ctx.closePath = () => {};
      ctx.stroke = () => push({ op: 'path', pts: ctx._path.slice(), color: ctx.strokeStyle, w: ctx.lineWidth, dash: ctx._dash.slice() });
      ctx.arc = (x, y, r) => { ctx._arc = [x, y, r]; };
      ctx.fill = () => ctx._arc ? push({ op: 'dot', x: ctx._arc[0], y: ctx._arc[1], r: ctx._arc[2], fill: ctx.fillStyle })
        : push({ op: 'fillpoly', pts: ctx._path.slice(), fill: ctx.fillStyle });
      ctx.fillRect = (x, y, w, h) => push({ op: 'fillRect', x, y, w, h, fill: ctx.fillStyle });
      ctx.strokeRect = (x, y, w, h) => push({ op: 'strokeRect', x, y, w, h, color: ctx.strokeStyle });
      ctx.fillText = (s, x, y) => push({ op: 'text', s: String(s), x, y, fill: ctx.fillStyle, font: ctx.font, align: ctx.textAlign });
      ctx.measureText = s => ({ width: String(s).length * 7 });
      this._ctx = ctx;
      return ctx;
    }
  }
  globalThis.__El = El;
  const REG = new Map();
  const TABS = ['rows', 'promo', 'heat', 'trend', 'phase', 'ident', 'temp', 'events', 'logs'];
  const TAB_BTNS = TABS.map(t => { const e = new El('button'); e.dataset.tab = t; return e; });
  const PANES = TABS.map(t => { const e = new El('section'); e.classList.add('pane'); REG.set('#pane-' + t, e); return e; });
  const RADIOS = {};
  const radio = (g, v, on) => { const e = new El('input'); e.value = v; e.checked = !!on; (RADIOS[g] = RADIOS[g] || []).push(e); return e; };
  radio('hotKind', 'concept', true); radio('hotKind', 'style', false);
  radio('hotKind', 'industry', false);   // 三档单选：少一档 app.js 的 onEach 就拿不到 industry
  radio('trDays', '100', true);
  radio('trSrc', 'auto', true);
  const CHECKED = { curveZt: true, trOnline: true, curveSmall: false, trOverlay: false };
  function reg(sel, tag) {
    const e = new El(tag || (sel.indexOf('cv') === 1 ? 'canvas' : 'div'));
    if (CHECKED[sel.slice(1)] !== undefined) e.checked = CHECKED[sel.slice(1)];
    if (/^#(mode|cycleDays|filter)$/.test(sel)) e.value = sel === '#cycleDays' ? '20' : '';
    REG.set(sel, e);
    return e;
  }
  ['#status', '#rowsMeta', '#footLeft', '#footRight', '#phaseMeta', '#identBox', '#logBox',
    '#chartTitle', '#chartMeta', '#sideInfo', '#cvMinute', '#cvDay', '#cvPromo', '#side',
    '#tblRows', '#tblPhase', '#tblEvents', '#tblHot', '#tblTrend', '#promoLbl', '#promoNote',
    '#curveSmall', '#curveZt', '#curveNote', '#trendNote', '#hotNote', '#trBusy', '#btnStart', '#btnStop',
    '#mode', '#btnCycle', '#cycleDays', '#btnCharts', '#filter', '#btnCsv', '#trOnline',
    '#trOverlay', '#btnTrend', '#cvTemp'].forEach(s => reg(s));
  globalThis.document = {
    createElement: t => new El(t),
    createDocumentFragment: () => new El('#fragment'),
    querySelector: s => REG.get(s) || (s[0] === '#' ? reg(s) : null),
    querySelectorAll: s => {
      if (s === '#tabs button') return TAB_BTNS;
      if (s === '.pane') return PANES;
      const m = /^input\[name="([^"]+)"\]$/.exec(s);
      if (m) return RADIOS[m[1]] || [];
      return [];
    },
    addEventListener: () => {},
    __REG: REG, __TABS: TAB_BTNS
  };
  globalThis.addEventListener = globalThis.addEventListener || (() => {});
  globalThis.__timers = TIMERS;
  globalThis.setInterval = (fn, ms) => { TIMERS.push({ fn, ms }); return TIMERS.length; };
})();

/* ---------------- 2. Go 桩：数据接口吃夹具 in，口径接口原样回夹具 out ---------------- */
const require = createRequire(import.meta.url);
const CALLS = [];
const OUT = F.out, IN = F.in;
const APP = {};
function stub(name, fn) {
  APP[name] = function () {
    const args = Array.prototype.slice.call(arguments);
    CALLS.push({ name, args });
    return Promise.resolve(fn.apply(null, args));
  };
}
const callsOf = n => CALLS.filter(c => c.name === n);
const tick = () => TIMERS.filter(t => t.ms === 1000).forEach(t => t.fn());   // RENDER_TICK_MS 那一帧
const sleep = ms => new Promise(r => setTimeout(r, ms));
async function settle(n = 8) { for (let i = 0; i < n; i++) await sleep(0); }

let PROBE = null;    // 哨兵：非空时 ViewCells('row') 故意回一个只有 Go 会给的文本
stub('Status', () => IN.status);
stub('Rows', () => IN.row);
stub('TopMovers', () => []);                  // 占位行那条路单独在纯函数层比（见 3.8）
stub('Pull', () => ({ cursor: 0, events: [] }));
stub('Log', () => null);
stub('StartScan', () => null); stub('StopScan', () => null); stub('SetMode', () => null);
stub('CycleSnapshot', () => ({ error: 'stub' }));
stub('ChartMinute', () => ({ points: [] }));
stub('ChartDay', () => ({ bars: [] }));
stub('Promotion', () => IN.promo);
stub('PromoCurve', () => ({ points: IN.curve }));
// 三档分开给：夹具里只有一份榜（IN.hot，按概念档喂），style/industry 给空表；
// 未知 kind 也给空表 —— 后端 App.HotBlocks 就是这么回的（不再「非 style 即 concept」顶成概念榜）。
stub('HotBlocks', kind => (kind === 'concept' ? IN.hot : []));
stub('BlockTrend', () => IN.trend);
stub('BlockMinute', () => null);
// —— P2b 的九个口径绑定：直接把 Go 跑出来的那一份回给前端 ——
stub('ViewColumns', t => (OUT.view_columns || {})[t] || null);
stub('ViewCells', (t, rows) => {
  const want = (OUT.view_cells || {})[t];
  if (!Array.isArray(want) || !Array.isArray(rows) || rows.length !== want.length) return null;
  if (t === 'row' && PROBE) {
    const copy = JSON.parse(JSON.stringify(want));
    copy[0].cells[0].text = PROBE;
    return copy;
  }
  return want;
});
stub('PromoText', () => OUT.promo_text);
stub('StatusBits', () => OUT.status_bits);
stub('TrendView', list => {
  const isHot = Array.isArray(list) && list.length && list[0] && list[0].codes !== undefined;
  return isHot ? OUT.trend_hot_key : OUT.trend_view;
});
stub('SideInfo', kind => (OUT.side_info || {})[kind] || null);
stub('IdentCards', () => OUT.ident_cards);
stub('EventRows', () => OUT.event_rows);
stub('PlaceholderRows', () => OUT.placeholder_rows);
globalThis.go = { api: { App: APP } };
const EVH = {};
globalThis.runtime = { EventsOn: (n, cb) => { EVH[n] = cb; } };

require(path.join(root, 'frontend/assets/table.js'));   // 挂 window.Table
require(path.join(root, 'frontend/assets/charts.js'));
require(path.join(root, 'frontend/assets/app.js'));
const P = globalThis.__ztPanes;
ok('app.js 起来了（__ztPanes 有 P2b 的切口）', !!P && typeof P.ztRowDesc === 'function' && typeof P.wireCells === 'function');

/* ---------------- 3. A 层：JS 兜底副本 vs Go 绑定产物 ---------------- */
const cellStr = c => S(c.text) + '\u0001' + S(c.class) + '\u0001' + S(c.title) + '\u0001' + S(c.mark) + '\u0001' + (c.empty ? 'E' : '-');
const rowStr = d => S(d.key) + 'ʹ' + S(d.row_class) + 'ʹ' + S(d.side_info) + 'ʹ' + (d.cells || []).map(cellStr).join('\u0001');
function cmpRows(name, jsRows, goRows, label) {
  const t = P.ZT_TABLES[label || name] || {};
  if (!Array.isArray(jsRows) || !Array.isArray(goRows)) { ok(name + ' 两侧都应是数组', false, 'JS=' + typeof jsRows + ' Go=' + typeof goRows); return; }
  let bad = [];
  if (jsRows.length !== goRows.length) bad.push('行数 ' + jsRows.length + '≠' + goRows.length);
  for (let i = 0; i < Math.min(jsRows.length, goRows.length); i++) {
    const a = rowStr(jsRows[i]), b = rowStr(goRows[i]);
    if (a !== b) bad.push('第 ' + i + ' 行\n          JS: ' + a + '\n          Go: ' + b);
  }
  ok(name + '（' + jsRows.length + ' 行 × ' + ((t.cols || []).length) + ' 列）',
    bad.length === 0, bad.slice(0, 6).join('\n        '));
}

console.log('\n[3] A 层：逐字符串对比（同一批输入来自夹具 in）');
// 3.1 五张表的单元格（row/phase/hot/trend/event）
cmpRows('row', IN.row.map(r => P.ztRowDesc('row', r)), OUT.view_cells.row);
cmpRows('phase', IN.phase.map(r => P.ztRowDesc('phase', r)), OUT.view_cells.phase);
cmpRows('hot', IN.hot.map(r => P.ztRowDesc('hot', r)), OUT.view_cells.hot);
const jsTrend = P.trendRows(IN.trend);
cmpRows('trend', jsTrend.map(r => P.ztRowDesc('trend', r)), OUT.view_cells.trend);
cmpRows('event', P.eventRowsLocal(IN.event).map(r => P.ztRowDesc('event', r)), OUT.view_cells.event);
// 3.2 trend 的行映射本身（14 列，2026-12-02 加「类型」列；行主键换成 key=kind|name）
let tb = [];
(OUT.trend_view.rows || []).forEach((r, i) => {
  const keys = P.ZT_TABLES.trend.cols.map(c => c.k);
  keys.forEach(k => { if (S(r[k]) !== S(jsTrend[i] && jsTrend[i][k])) tb.push((i || 0) + '.' + k + ' JS=' + S(jsTrend[i] && jsTrend[i][k]) + ' Go=' + S(r[k])); });
});
ok('TrendView.rows vs trendRows()（14 列 × ' + jsTrend.length + ' 行）', tb.length === 0, tb.slice(0, 6).join('\n        '));
// 行主键：合并三档后 name 不唯一，key 必须是 kind|name（两边同一种拼法）
eq('TrendView.rows 的 key/kind（主键 kind|name + 类型列口径码）',
  jsTrend.map(r => S(r.key) + '=' + S(r.kind)).join(','),
  (OUT.trend_view.rows || []).map(r => S(r.key) + '=' + S(r.kind)).join(','));
// 3.3 句子
eq('PromoText.summary vs promoSummaryText', P.promoSummaryText(IN.promo), OUT.promo_text.summary);
eq('PromoText.note vs promoNoteText', P.promoNoteText(IN.promo), OUT.promo_text.note);
eq('PromoText.curve_note vs curveNoteText', P.curveNoteText(IN.promo, IN.curve), OUT.promo_text.curve_note);
eq('TrendView.note vs trendNoteText', P.trendNoteText(IN.trend), OUT.trend_view.note);
eq('TrendView.hot_key vs trendHotKey(热度榜)', P.trendHotKey(IN.hot), OUT.trend_hot_key.hot_key);
eq('SideInfo(stock) vs sideText', P.sideText('stock', IN.row[0]), OUT.side_info.stock);
eq('SideInfo(concept) vs sideText', P.sideText('concept', IN.phase[0]), OUT.side_info.concept);
// 3.4 状态条：十段的 text / pre / bold / post 两段都要一致，且渲染出的 HTML 也一样
{
  const js = P.statusBitsLocal(IN.status, IN.rowCount, IN.cycleDate, IN.lastCycleAtMillis, IN.usePull);
  const go = OUT.status_bits;
  let bad = [];
  if (js.length !== go.length) bad.push('段数 ' + js.length + '≠' + go.length);
  for (let i = 0; i < Math.min(js.length, go.length); i++) {
    ['text', 'class', 'pre', 'post'].forEach(k => { if (S(js[i][k]) !== S(go[i][k])) bad.push('#' + i + '.' + k + ' JS=' + S(js[i][k]) + ' Go=' + S(go[i][k])); });
    const a = js[i].bold === null || js[i].bold === undefined ? null : S(js[i].bold);
    const b = go[i].bold === null || go[i].bold === undefined ? null : S(go[i].bold);
    if (a !== b) bad.push('#' + i + '.bold JS=' + a + ' Go=' + b);
    if (P.bitHTML(js[i]) !== P.bitHTML(go[i])) bad.push('#' + i + ' 的 <b> 位置不同：JS=' + P.bitHTML(js[i]) + ' Go=' + P.bitHTML(go[i]));
  }
  ok('StatusBits（' + js.length + ' 段）', bad.length === 0, bad.slice(0, 6).join('\n        '));
  eq('状态条整行文本（· 连接）', js.map(b => S(b.text)).join(' · '), go.map(b => S(b.text)).join(' · '));
}
// 3.5 辨识度卡片：结构 + 最终 DOM
{
  const js = P.identCardsLocal(IN.identity);
  const go = OUT.ident_cards;
  eq('IdentCards 概念顺序', js.map(c => S(c.concept)).join(','), go.map(c => S(c.concept)).join(','));
  eq('IdentCards 组顺序', js.map(c => (c.groups || []).map(g => S(g.key)).join('+')).join(','),
    go.map(c => (c.groups || []).map(g => S(g.key)).join('+')).join(','));
  const flat = cs => (cs || []).map(c => (c.groups || []).map(g => g.key + ':' + (g.items || []).map(x => [x.score, x.code, x.name, x.text].map(S).join('/')).join(';')).join('|')).join('\u0001');
  eq('IdentCards 候选内容', flat(js), flat(go));
  eq('辨识度卡片 DOM', P.identHTML(js), P.identHTML(go));
}
// 3.6 事件行（__k 是主键，必须逐字符相同）
{
  const js = P.eventRowsLocal(IN.event), go = OUT.event_rows;
  eq('EventRows.__k', js.map(r => S(r.__k)).join(','), go.map(r => S(r.__k)).join(','));
  eq('EventRows 其余字段原样', JSON.stringify(js.map(r => ({ t: r.time, c: r.code, e: r.event }))),
    JSON.stringify(go.map(r => ({ t: r.time, c: r.code, e: r.event }))));
}
// 3.7 列定义
Object.keys(P.ZT_TABLES).forEach(name => {
  const mine = P.ZT_TABLES[name].cols || [], go = (OUT.view_columns || {})[name] || [];
  let bad = [];
  if (mine.length !== go.length) bad.push('列数 ' + mine.length + '≠' + go.length);
  for (let i = 0; i < Math.min(mine.length, go.length); i++) {
    const a = mine[i], b = go[i];
    if (a.k !== S(b.key)) bad.push('#' + i + ' key ' + a.k + '≠' + S(b.key));
    if (S(a.t) !== S(b.title)) bad.push(S(a.k) + '.title');
    if (S(a.w) !== S(b.w)) bad.push(S(a.k) + '.w');
    if (S(a.cls) !== S(b.cls)) bad.push(S(a.k) + '.cls');
    if (S(a.align) !== S(b.align)) bad.push(S(a.k) + '.align');
    if (!!a.num !== !!b.num) bad.push(S(a.k) + '.num');
    if (S(a.sem) !== S(b.sem)) bad.push(S(a.k) + '.sem');
    if (!!a.titleOf !== (S(b.title_of) !== '')) bad.push(S(a.k) + '.titleOf');
    if (!!P.ZT_TABLES[name].t.sortable !== !!b.sortable) bad.push(S(a.k) + '.sortable');
  }
  ok('ViewColumns(' + name + ') 列定义', bad.length === 0, bad.slice(0, 8).join(' '));
});
// 3.8 占位行（字段名与默认值也是口径：会进表格与「导出 CSV」）
{
  const js = P.placeholderRowsLocal(IN.movers), go = OUT.placeholder_rows;
  let bad = [];
  if (js.length !== go.length) bad.push('行数 ' + js.length + '≠' + go.length);
  for (let i = 0; i < Math.min(js.length, go.length); i++) {
    const keys = Array.from(new Set(Object.keys(js[i]).concat(Object.keys(go[i])))).sort();
    keys.forEach(k => { if (S(js[i][k]) !== S(go[i][k])) bad.push(i + '.' + k + ' JS=' + S(js[i][k]) + ' Go=' + S(go[i][k])); });
  }
  ok('PlaceholderRows 字段与默认值', bad.length === 0, bad.slice(0, 8).join('\n        '));
  // 占位行进表格后的单元格也要一致（这才是「显示口径」，字段本身是数据口径）
  cmpRows('placeholder 两套行集显示口径相同', js.map(r => P.ztRowDesc('row', r)), go.map(r => P.ztRowDesc('row', r)), 'row');
}

/* ---------------- 4. B 层：真 app.js 显示的就是 Go 的那一份 ---------------- */
console.log('\n[4] B 层：跑真 app.js（带口径绑定的 Go 桩），看界面最终显示');
await settle();
if (EVH['cycle:snapshot']) EVH['cycle:snapshot']({ seq: 1, name: 'cycle:snapshot', payload: { date: IN.cycleDate, days: 20, rows: IN.phase, identity: IN.identity, temp: [], avg: [] } });
if (EVH['alert:seal']) IN.event.forEach(e => EVH['alert:seal']({ seq: 100 + IN.event.indexOf(e), name: 'alert:seal', payload: e }));
for (let i = 0; i < 4; i++) { tick(); await settle(); }   // 渲几帧：绑定应答在 settle 里落地
P.selectTab('trend');                                     // 走势页是懒加载：进页才取数 + 问口径
await settle();
for (let i = 0; i < 3; i++) { tick(); await settle(); }
P.tblRows.select(String(IN.row[0].code), true);           // 选中个股行 → 详情区走 stock 口径
await settle();

ok('口径绑定真的被调了（ViewCells / StatusBits / PromoText / TrendView / IdentCards / EventRows / SideInfo / ViewColumns）',
  callsOf('ViewCells').length >= 4 && callsOf('StatusBits').length >= 1 && callsOf('PromoText').length >= 1 &&
  callsOf('TrendView').length >= 1 && callsOf('IdentCards').length >= 1 && callsOf('EventRows').length >= 1 &&
  callsOf('SideInfo').length >= 1 && callsOf('ViewColumns').length === 5,
  CALLS.map(c => c.name).join(','));
{
  const el = document.querySelector('#status');
  eq('#status 显示的是 Go 的状态条', el.innerHTML, OUT.status_bits.map(b => P.bitHTML(b)).join(' · '));
  ok('#status 里有 <b>（加粗仍由前端加）', /<b>[^<]+<\/b>/.test(el.innerHTML), el.innerHTML);
  eq('#promoLbl', document.querySelector('#promoLbl').textContent, OUT.promo_text.summary);
  eq('#promoNote', document.querySelector('#promoNote').textContent, OUT.promo_text.note);
  eq('#curveNote', document.querySelector('#curveNote').textContent, OUT.promo_text.curve_note);
  eq('#identBox 卡片', document.querySelector('#identBox').innerHTML, P.identHTML(OUT.ident_cards));
  eq('#sideInfo（选中第一行=个股）', document.querySelector('#sideInfo').textContent, OUT.side_info.stock);
}
{
  // 五张表的 DOM：每格 innerHTML / class / title 都应是 Go 那份画出来的
  const tables = ['row', 'phase', 'hot', 'trend', 'event'];
  tables.forEach(name => {
    const t = P.ZT_TABLES[name].t, cols = P.ZT_TABLES[name].cols;
    const go = (OUT.view_cells || {})[name] || [];
    let bad = [];
    for (let i = 0; i < Math.min(go.length, t.tb.children.length); i++) {
      const tr = t.tb.children[i];
      for (let j = 0; j < cols.length; j++) {
        const want = P.paintCell(cols[j], go[i].cells[j]);
        if (tr.children[j].innerHTML !== want) bad.push(go[i].key + '.' + cols[j].k + ' DOM=' + tr.children[j].innerHTML + ' Go=' + want);
        if (tr.children[j].title !== S(go[i].cells[j].title)) bad.push(go[i].key + '.' + cols[j].k + '.title');
      }
      if (cols.length && S(go[i].row_class) !== '' && !tr.classList.contains(S(go[i].row_class))) {
        bad.push(go[i].key + ' 缺 row_class=' + S(go[i].row_class));
      }
    }
    ok(name + ' 表 DOM = Go 单元格（' + Math.min(go.length, t.tb.children.length) + ' 行）',
      bad.length === 0, bad.slice(0, 6).join('\n        '));
  });
}
// 哨兵：让「绑定」故意回一个 JS 副本不可能产出的文本 → DOM 必须跟着变（证明值来自 Go）
{
  PROBE = '@@GO@@';
  const before = callsOf('ViewCells').length;
  let painted = 0;
  const Tbl = require(path.join(root, 'frontend/assets/table.js')).Table;
  const origPaint = Tbl.prototype._paintRow;
  Tbl.prototype._paintRow = function (tr, r) { painted++; return origPaint.call(this, tr, r); };
  if (EVH['rows:delta']) EVH['rows:delta']({ seq: 999, name: 'rows:delta', payload: { upsert: IN.row, order: IN.row.map(r => r.code) } });
  await settle();
  const first = P.ZT_TABLES.row.t.tb.children[0].children[0].innerHTML;
  const T0 = P.ZT_TABLES.row.t;
  const tr0 = T0.nodes.get(String(IN.row[0].code));
  ok('哨兵：绑定回的值覆盖了 JS 副本（口径以 Go 为准）', first === '@@GO@@',
    'td=' + JSON.stringify(first) + ' 调用次数 ' + before + '→' + callsOf('ViewCells').length +
    ' painted=' + painted + ' tr在DOM=' + (tr0 === T0.tb.children[0]) +
    ' tr.dataset.h=' + JSON.stringify(tr0 && tr0.dataset.h) + ' tr.children[0].h=' + JSON.stringify(tr0 && tr0.children[0].dataset.h) +
    ' shell=' + JSON.stringify(P.paintCell(P.ZT_TABLES.row.cols[0], T0.data.get(String(IN.row[0].code)).__d.cells[0])) +
    ' __i=' + P.ZT_TABLES.row.cols[0].__i +
    ' html=' + JSON.stringify(P.ZT_TABLES.row.cols[0].html(String(IN.row[0].code), T0.data.get(String(IN.row[0].code)))));
  Tbl.prototype._paintRow = origPaint;
  PROBE = null;
}
// 绑定不可用时必须退回副本（不能白屏）：把九个绑定从桩里摘掉再喂一轮
{
  Object.keys(APP).forEach(k => { if (['ViewCells', 'StatusBits', 'PromoText', 'TrendView', 'IdentCards', 'EventRows', 'SideInfo', 'PlaceholderRows', 'ViewColumns'].indexOf(k) >= 0) delete APP[k]; });
  const n = callsOf('ViewCells').length;
  if (EVH['rows:delta']) EVH['rows:delta']({ seq: 1000, name: 'rows:delta', payload: { upsert: [Object.assign({}, IN.row[0], { price: 3.5, chg_pct: 9.99 })], order: IN.row.map(r => r.code) } });
  await settle();
  tick();
  await settle();
  ok('没有口径绑定时不再调它们（走兜底副本）', callsOf('ViewCells').length === n);
  const tr = P.ZT_TABLES.row.t.tb.children[0];
  eq('兜底副本仍然把价格列显示出来', tr.children[9].innerHTML, '<span class="up">3.50</span>');
  ok('兜底副本仍在（状态条非空）', document.querySelector('#status').innerHTML.length > 0);
}

console.log('\n================ 对拍结果 ================');
console.log('通过 ' + pass + ' 项 / 失败 ' + fail + ' 项');
if (diffs.length) { console.log('\n不一致的列出来：'); diffs.forEach(d => console.log('  ' + d)); }
else console.log('JS 兜底副本与 Go 绑定：逐字符串一致（含 5 张表全部单元格、状态条 10 段、三页文案、卡片 DOM、事件 __k、占位行字段）');
process.exit(fail ? 1 : 0);
