// tools_test/frontend_check.mjs —— 前端静态检查 + table.js 增量渲染 + 三个页签
// （晋级率 / 板块热度 / 板块走势）的文案、控件、画图形态、刷新时机离线自检。
//
// 不依赖浏览器：自带 DOM / canvas 垫片 + 一份按 goapp/API.md §4.1 契约写的 Go 桩。
// 跑法（cwd = goapp）：
//   node tools_test\frontend_check.mjs
import fs from 'node:fs';
import path from 'node:path';
import { createRequire } from 'node:module';

const root = path.resolve(process.argv[2] || '.');
let pass = 0, fail = 0;
function ok(name, cond, extra) {
  if (cond) { pass++; console.log('  OK   ' + name); }
  else { fail++; console.log('  FAIL ' + name + (extra ? ('  ← ' + extra) : '')); }
}
function eq(name, got, want) {
  ok(name, got === want, '\n        实际: ' + JSON.stringify(got) + '\n        期望: ' + JSON.stringify(want));
}

/* ---------------- 1. 静态检查 ---------------- */
console.log('[1] 静态检查');
const idx = fs.readFileSync(path.join(root, 'frontend/index.html'), 'utf8');
const app = fs.readFileSync(path.join(root, 'frontend/assets/app.js'), 'utf8');
const charts = fs.readFileSync(path.join(root, 'frontend/assets/charts.js'), 'utf8');
const table = fs.readFileSync(path.join(root, 'frontend/assets/table.js'), 'utf8');
const css = fs.readFileSync(path.join(root, 'frontend/assets/style.css'), 'utf8');

const tabs = ['rows', 'promo', 'heat', 'trend', 'phase', 'ident', 'temp', 'events', 'logs'];
ok('index.html 有 9 个页签', tabs.every(t => idx.includes('data-tab="' + t + '"')));
ok('index.html 引了 charts.js / table.js / app.js',
  idx.includes('assets/charts.js') && idx.includes('assets/table.js') && idx.includes('assets/app.js'));
ok('没有外链资源（http/https/CDN）',
  !/src=["']https?:|href=["']https?:/.test(idx) && !/@import|fetch\(['"]https?:/.test(charts + app));
ok('没有外部字体（@font-face / url(）', !/@font-face|url\(/.test(css));
for (const ev of ['rows:delta', 'rows:full', 'status', 'cycle:snapshot', 'alert:seal', 'log:line']) {
  ok('事件名 ' + ev, app.includes("'" + ev + "'") || app.includes('"' + ev + '"'));
}
for (const m of ['StartScan', 'StopScan', 'SetMode', 'Status', 'Rows', 'Pull',
  'ChartMinute', 'ChartDay', 'CycleSnapshot',
  'Promotion', 'PromoCurve', 'HotBlocks', 'BlockTrend', 'BlockMinute']) {
  ok('调用 Go 方法 ' + m, new RegExp("call\\('" + m + "'").test(app));
}
// API.md §4.1 作废的旧口径（多日 r1/r2/r3 晋级率、ChartHeat/ChartConcept）一律不许再出现
ok('没有作废调用 Promo(days)/ChartHeat/ChartConcept/ChartPromo',
  !/call\('Promo'/.test(app) && !/ChartHeat|ChartConcept|ChartPromo/.test(app));
ok('没有自创图：app.js 不调 heat / trend100', !/ZTChart\.(heat|trend100)\s*\(/.test(app));
ok('没有自创图：index.html 里 #cvHeat 已删', !idx.includes('cvHeat'));
ok('旧 caption 已删（三页不再有说明性 cap）',
  !idx.includes('1进2 / 2进3 晋级率（近 20 个交易日）') &&
  !idx.includes('概念热度（当日涨停共现）') &&
  !idx.includes('概念指数 100 日归一走势'));
ok('Pull 兜底通道存在', /usePull/.test(app) && /Pull\(/.test(app));
ok('渲染节流 1000ms', /RENDER_TICK_MS\s*=\s*1000/.test(app));
ok('分时 5s / 日K 30s TTL', /MINUTE_TTL\s*=\s*5000/.test(app) && /KLINE_TTL\s*=\s*30000/.test(app));
// 真机踩过：分时与日K 共用一个 CH.seq 竞态守卫，日K 分支再 ++ 之后，
// 分时的响应回来时 my !== CH.seq 恒成立 → 每次都被丢弃 → 「当日分时」永远空白。
ok('分时/日K 各自独立竞态守卫',
  /CH\.seqMin\+\+/.test(app) && /CH\.seqDay\+\+/.test(app) &&
  !/var my = CH\.seq;/.test(app) && !/var my2 = CH\.seq;/.test(app));
ok('首轮自动选中第一行（否则分时/日K 面板空着）', /maybeAutoSelect\(\)/.test(app));
ok('概念类列排在风格板块之前（2026-11-28 起概念列显示 concept_hot=最热概念）',
  app.indexOf("k: 'concept_hot'") > 0 && app.indexOf("k: 'concept_hot'") < app.indexOf("k: 'style_blocks'"));
ok('事件/渲染异常有兜底与上报', /safeEvent/.test(app) && /unhandledrejection/.test(app) && /renderSentinel/.test(app));
ok('charts.js 导出 ZTChart 的绘制项（三页已换成 Python 形态）',
  ['minute', 'kline', 'curve', 'promo', 'blockKline', 'blockOverlay', 'blockMinute',
    'blockMinuteOverlay', 'tempAvg', 'phase', 'fit']
    .every(n => new RegExp('\\b' + n + '\\s*:').test(charts)));
ok('charts.js 里 heat 条形图 / trend100 归一多线已删',
  !/function heatInner/.test(charts) && !/function trend100Inner/.test(charts));

/* ---- 三页的控件与文案（照 zt_gui.py 字面） ---- */
console.log('[1b] 三页控件/文案（静态）');
// 页签名照 Python 的 notebook（zt_gui.py:700 / 721 / 743；Tk 的空格 padding 不带过来）
ok('页签「晋级率曲线」照 zt_gui.py:700（旧「晋级率」已改）',
  idx.includes('<button data-tab="promo">晋级率曲线</button>') &&
  !idx.includes('<button data-tab="promo">晋级率</button>'));
ok('页签「板块热度」照 zt_gui.py:721',
  idx.includes('<button data-tab="heat">板块热度</button>'));
// 页签名 2026-12-02：这一页的行集合是概念/风格/行业三档各前 25 合并，「概念」不再覆盖整页
// ⇒ 白名单换成「板块走势」，旧的「概念100日走势」进黑名单（data-tab="trend" 这些键没动）。
ok('页签「板块走势」（旧「概念100日走势」已改名）',
  idx.includes('<button data-tab="trend">板块走势</button>') &&
  !idx.includes('<button data-tab="trend">概念100日走势</button>'));
// 顶部统计条第二行（zt_gui.py:663-669）
ok('有 #promoLbl / #promoNote', idx.includes('id="promoLbl"') && idx.includes('id="promoNote"'));
ok('#promoLbl 初始文案「晋级率：计算中…」', idx.includes('晋级率：计算中…'));
ok('#promoLbl 前景 #ffd166 / #promoNote 前景 #9aa3ad',
  /#promoLbl\{[^}]*color:#ffd166/.test(css) && /#promoNote\{[^}]*color:#9aa3ad/.test(css));
// 曲线页（zt_gui.py:698-717）
ok('曲线页两个复选：小样本 / 右轴涨停家数',
  idx.includes('显示小样本档位(昨日<3只)') && idx.includes('右轴：当日涨停家数'));
ok('曲线页默认：小样本不勾、右轴勾',
  /id="curveSmall" type="checkbox">/.test(idx) && /id="curveZt" type="checkbox" checked>/.test(idx));
ok('曲线页口径说明',
  idx.includes('口径：某分钟仍封在涨停上的昨日 n 板只数 ÷ 昨日 n 板只数（分母固定）'));
ok('曲线页 #curveNote', idx.includes('id="curveNote"'));
// 热度页（zt_gui.py:720-739；2026-12-02 加第三档「行业板块」+ 页内口径小字 #hotNote）
ok('热度页 概念/风格/行业 三档单选（checked 仍留在 concept）',
  /name="hotKind" value="concept" checked/.test(idx) &&
  /name="hotKind" value="style"/.test(idx) &&
  /name="hotKind" value="industry"/.test(idx) &&
  !/name="hotKind" value="style"[^>]*checked/.test(idx) &&
  !/name="hotKind" value="industry"[^>]*checked/.test(idx));
ok('热度页三档的中文标签（概念板块/风格板块/行业板块）',
  ['>概念板块<', '>风格板块<', '>行业板块<'].every(t => idx.includes(t)));
ok('热度页有 #hotNote（单选下面那行页内口径小字，文案归 present.HotKindNote）',
  idx.includes('id="hotNote"'));
ok('热度页提示文案', idx.includes('双击某个板块 → 看它的 100 日日K走势'));
ok('热度页只有 #tblHot（无 canvas）', idx.includes('id="tblHot"') && !/<canvas id="cvHeat"/.test(idx));
// 走势页（zt_gui.py:741-799）
ok('走势页 回看 60/100/180/250（默认 100）',
  ['60', '100', '180', '250'].every(v => /name="trDays" value="100"|name="trDays" value="60"|name="trDays" value="180"|name="trDays" value="250"/.test(idx)) &&
  /name="trDays" value="100" checked/.test(idx) && idx.includes('60日') && idx.includes('250日'));
ok('走势页 数据源 auto/tdx7709/em（默认 auto；本机离线档已随取数清理删掉）',
  ['auto', 'tdx7709', 'em'].every(v => idx.includes('name="trSrc" value="' + v + '"')) &&
  /name="trSrc" value="auto" checked/.test(idx) &&
  !idx.includes('name="trSrc" value="tdx"') &&
  ['自动', '只走7709在线', '东财'].every(t => idx.includes('>' + t + '<')));
ok('联网复选文案说清楚：日K/分时昨收都走 7709 在线，本机 vipdoc 不再读',
  /id="trOnline" type="checkbox" checked/.test(idx) &&
  idx.includes('板块日K / 分时昨收都走 7709 在线') && idx.includes('本机 vipdoc 已不再读'));
ok('走势页「看 日K/分时」单选已按要求删掉（右侧两张图同时显示，没得切）',
  !idx.includes('name="trView"') && !app.includes("input[name=\"trView\"]"));
ok('走势页 叠加对比全部（默认不勾）+ 重新取数',
  /id="trOverlay" type="checkbox">/.test(idx) && idx.includes('叠加对比全部') &&
  idx.includes('<button id="btnTrend">重新取数</button>'));
ok('走势页只剩 #tblTrend（页面中间的 #cvTrend 已删）+ #trBusy / #trendNote',
  ['trBusy', 'tblTrend', 'trendNote'].every(i => idx.includes('id="' + i + '"')) &&
  !idx.includes('id="cvTrend"') && !idx.includes('class="split"'));
ok('板块图的落点换成右侧两张：分时→#cvMinute、日K→#cvDay（drawTrend 里都在）',
  (function () {
    const m = app.match(/function drawTrend\(\)\s*\{[\s\S]*?\n  \}/);
    return !!m && m[0].includes("$('#cvMinute')") && m[0].includes("$('#cvDay')") &&
      !m[0].includes('cvTrend');
  })());
ok('走势页初始 note 文案：一律在线（不再写「优先本机通达信板块指数」）',
  idx.includes('数据一律走 7709 在线（与列表同口径，本机 vipdoc 已不再读）') &&
  !idx.includes('默认优先本机通达信板块指数'));
ok('走势页初始 note 说「该板块当日分时」（这一页三档共用，不再写「该概念」）',
  idx.includes('右侧上图=该板块当日分时（7709）') &&
  !idx.includes('右侧上图=该概念当日分时'));
// 三页不许出现 Python 没有的控件
ok('三页没有日期选择控件 / 额外按钮',
  !/id="hotDate"|type="date"|id="btnHot"|id="btnPromo"/.test(idx));

/* ---- 画图口径：颜色必须取 Python 原值 ---- */
console.log('[1c] 画图配色/坐标照 Python 字面值');
ok('CURVE_COLORS 六色 = zt_gui.py:50',
  /CURVE_COLORS = \['#4fc3f7', '#8ee06a', '#e05fd0', '#ff8a5c', '#9aa7ff', '#c8b46a'\]/.test(charts));
ok("CURVE_MAIN '#ffd166' / CURVE_ZT '#7d8896' = zt_gui.py:51-52",
  /CURVE_MAIN = '#ffd166'/.test(charts) && /CURVE_ZT = '#7d8896'/.test(charts));
ok('蜡烛涨 #e05555 跌 #2bb673（paint_kline:361）', /up: '#e05555', down: '#2bb673'/.test(charts));
ok('MA5/20/60 = #ffd166/#4fc3f7/#b07ee8（paint_kline:371）',
  /\[\[5, '#ffd166'\], \[20, '#4fc3f7'\], \[60, '#b07ee8'\]\]/.test(charts));
ok('画框 #3a3f46 / 网格 #2b2e33 / 竖网格 #23262b、#262a2f',
  /frame: '#3a3f46'/.test(charts) && /grid: '#2b2e33'/.test(charts) &&
  /grid3: '#23262b'/.test(charts) && /grid2: '#262a2f'/.test(charts));
ok('高/低标注 #ff9c9c/#8ee06a、末根竖虚线 #5a6069',
  /hi: '#ff9c9c', lo: '#8ee06a'/.test(charts) && /lastBar: '#5a6069'/.test(charts));
ok('分时量柱 #7a5a2a/#2f6b52、昨收填充带 #3d1f1f/#1f3a2a',
  /'#7a5a2a' : '#2f6b52'/.test(charts) && /'#3d1f1f' : '#1f3a2a'/.test(charts));
ok('文字四色 #8a8f98/#9aa3ad/#c9d0d8/#6f7985',
  /axis: '#8a8f98'/.test(charts) && /note: '#9aa3ad'/.test(charts) &&
  /txt: '#c9d0d8'/.test(charts) && /axis2: '#6f7985'/.test(charts));
ok('draw_curve 绘图区 (56,46)-(W-58,H-44)', /x0 = 56, y0 = 46, x1 = W - 58, y1 = H - 44/.test(charts));
ok('paint_kline 绘图区 x0=56,x1=W-18,top=40,plotb=H-78',
  /x0 = 56, x1 = W - 18, top = 40, plotb = H - 78/.test(charts));
ok('draw_minute 绘图区 x0=62,x1=W-68,top=42,plotb=H-74',
  /x0 = 62, x1 = W - 68, top = 42, plotb = H - 74/.test(charts));
ok('draw_trend_overlay 绘图区 x0=56,x1=W-170,top=34,bot=H-40',
  /x0 = 56, x1 = W - 170, top = 34, bot = H - 40/.test(charts));
ok('图例按字符数推进 lx += 26 + 9*len（draw_curve:1976）', /lx \+= 26 \+ 9 \* items\[i\]\.t\.length/.test(charts));

/* ---------------- 2. table.js 增量逻辑（最小 DOM 垫片） ---------------- */
console.log('[2] table.js 增量渲染');
globalThis.window = globalThis;
(function installDOM() {
  class El {
    constructor(tag) {
      this.tagName = String(tag).toUpperCase();
      this.children = []; this.parentNode = null; this.dataset = {};
      this.style = {}; this._cls = new Set(); this._text = ''; this._html = '';
      this.offsetTop = 0; this.clientHeight = 400; this.clientWidth = 900; this.scrollTop = 0;
      this.value = ''; this.checked = false; this.onclick = undefined; this.onchange = undefined;
      this.width = 0; this.height = 0; this.ops = null;
      this._ev = {};
    }
    _detach(c) {
      if (c.parentNode) {
        const i = c.parentNode.children.indexOf(c);
        if (i >= 0) c.parentNode.children.splice(i, 1);
      }
    }
    appendChild(c) {
      if (c.tagName === '#FRAGMENT') {          // 真 DOM 里 appendChild(fragment) 会搬走子节点
        const kids = c.children.slice(); c.children = [];
        kids.forEach(x => { this._detach(x); x.parentNode = this; this.children.push(x); });
        return c;
      }
      this._detach(c);
      c.parentNode = this; this.children.push(c); return c;
    }
    insertBefore(c, ref) {
      if (c.tagName === '#FRAGMENT') {
        c.children.forEach(x => this.appendChild(x));
        c.children = [];
        return c;
      }
      this._detach(c);
      c.parentNode = this;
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
      const i = this.parentNode.children.indexOf(this);
      return this.parentNode.children[i + 1] || null;
    }
    get firstChild() { return this.children[0] || null; }
    set innerHTML(v) {
      this._html = v;
      if (v === '') this.children = [];
    }
    get innerHTML() { return this._html; }
    set textContent(v) { this._text = String(v); }
    get textContent() { return this._text; }
    get classList() {
      const s = this._cls;
      // 浏览器对空 token 抛 SyntaxError（DOMException）。垫片必须一样严：
      // 否则 classList.remove('') 这类「真机必炸」的点子在这套自检里永远暴露不出来
      // （界面「所有行情都不显示」就是这么漏过去的）。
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
    querySelector(sel) {
      if (sel === '.ar') { this._ar = this._ar || new El('span'); return this._ar; }
      return null;
    }
    querySelectorAll() { return []; }
    // canvas：记录所有绘制调用，供「画图形态」断言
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
      ctx.stroke = () => push({
        op: 'path', pts: ctx._path.slice(), color: ctx.strokeStyle,
        w: ctx.lineWidth, dash: ctx._dash.slice()
      });
      ctx.arc = (x, y, r) => { ctx._arc = [x, y, r]; };
      ctx.fill = () => ctx._arc
        ? push({ op: 'dot', x: ctx._arc[0], y: ctx._arc[1], r: ctx._arc[2], fill: ctx.fillStyle })
        : push({ op: 'fillpoly', pts: ctx._path.slice(), fill: ctx.fillStyle });
      ctx.fillRect = (x, y, w, h) => push({ op: 'fillRect', x, y, w, h, fill: ctx.fillStyle });
      ctx.strokeRect = (x, y, w, h) => push({ op: 'strokeRect', x, y, w, h, color: ctx.strokeStyle });
      ctx.fillText = (s, x, y) => push({
        op: 'text', s: String(s), x, y, fill: ctx.fillStyle, font: ctx.font, align: ctx.textAlign
      });
      ctx.measureText = s => ({ width: String(s).length * 7 });
      this._ctx = ctx;
      return ctx;
    }
  }
  globalThis.__El = El;
  const REG = new Map();          // '#id' -> El（同一个 id 永远同一个对象）
  const TABS = ['rows', 'promo', 'heat', 'trend', 'phase', 'ident', 'temp', 'events', 'logs'];
  const TAB_BTNS = TABS.map(t => { const e = new El('button'); e.dataset.tab = t; return e; });
  const PANES = TABS.map(t => { const e = new El('section'); e.classList.add('pane'); REG.set('#pane-' + t, e); return e; });
  const RADIOS = {};
  function radio(group, value, checked) {
    const e = new El('input');
    e.value = value; e.checked = !!checked;
    (RADIOS[group] = RADIOS[group] || []).push(e);
    return e;
  }
  // 三档单选：少了第三档，onEach('input[name="hotKind"]') 就拿不到 industry（切档的 onchange 也永远不会被挂上）
  radio('hotKind', 'concept', true); radio('hotKind', 'style', false);
  radio('hotKind', 'industry', false);
  radio('trDays', '60', false); radio('trDays', '100', true);
  radio('trDays', '180', false); radio('trDays', '250', false);
  radio('trSrc', 'auto', true); radio('trSrc', 'tdx7709', false);
  radio('trSrc', 'em', false);   // 'tdx'（只走本机 vipdoc）已随取数清理删除
  // trView 单选按要求删了（右侧分时+日K 同时显示）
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
    '#trOverlay', '#btnTrend'].forEach(s => reg(s));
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
    __REG: REG, __TABS: TAB_BTNS, __PANES: PANES, __RADIOS: RADIOS
  };
  globalThis.addEventListener = globalThis.addEventListener || (() => {});
  // app.js 的心跳是 setInterval：垫片里只登记不跑，测试自己按步驱动（否则时间闸门不可控）
  const TIMERS = [];
  globalThis.__timers = TIMERS;
  globalThis.setInterval = (fn, ms) => { TIMERS.push({ fn, ms }); return TIMERS.length; };
})();

const require = createRequire(import.meta.url);
const T = require(path.join(root, 'frontend/assets/table.js'));
const Table = T.Table;
ok('table.js 导出 Table', typeof Table === 'function');

const cols = [{ k: 'code', t: '代码' }, { k: 'price', t: '价', num: true },
{ k: 'seal_amount', t: '封单', num: true }, { k: 'status', t: '状态' }];
const mount = new (globalThis.document.createElement('div').constructor)('div');
let selected = null;
const tb = new Table(mount, cols, { key: 'code', onSelect: r => { selected = r; } });

const rows = [
  { code: '000001', price: 10, seal_amount: 300, status: 'sealed' },
  { code: '000002', price: 11, seal_amount: 900, status: 'sealed' },
  { code: '000003', price: 12, seal_amount: 100, status: 'fall' }
];
tb.setAll(rows);
const tbody = mount.children[0].children[1];
ok('setAll 建了 3 行', tbody && tbody.children.length === 3,
  'tbody=' + (tbody ? tbody.children.length : 'null') + ' table.children=' +
  mount.children[0].children.map(c => c.tagName).join(','));
ok('单元格文本正确', tbody.children[0].children[0].textContent === '' ||
  tbody.children[0].children[0].innerHTML.includes('000001'));

// 增量：只变一行 → 只有那一行被重画（靠 sig 比对）
let repaints = 0;
const origPaint = Table.prototype._paintRow;
Table.prototype._paintRow = function (tr, r) { repaints++; return origPaint.call(this, tr, r); };
tb.upsert([{ code: '000002', price: 11.5, seal_amount: 900, status: 'sealed' }], ['000002', '000001', '000003']);
ok('只重画变化的 1 行', repaints === 1, 'repaints=' + repaints);
ok('顺序按 order 重排', tbody.children[0].dataset.k === '000002');
repaints = 0;
tb.upsert([{ code: '000002', price: 11.5, seal_amount: 900, status: 'sealed' }], ['000002', '000001', '000003']);
ok('内容没变不重画', repaints === 0, 'repaints=' + repaints);

// 删除：order 里不再包含的行要移除
tb.upsert([], ['000002', '000001']);
ok('消失的行被删除', tbody.children.length === 2);

// 选中 + CSV
tb.select('000001', true);
ok('onSelect 回调拿到行', selected && selected.code === '000001');
const csv = tb.csv();
ok('CSV 有表头 + 2 行', csv.split('\r\n').length === 3 && csv.includes('"代码"'));

// 过滤
const tb2 = new Table(globalThis.document.createElement('div'), cols, {
  key: 'code', filter: r => String(r.code).endsWith('1')
});
tb2.setAll(rows);
ok('过滤后只剩 1 行', tb2.count() === 1);

// 排序
tb.sort('seal_amount');
const order = tbody.children.map(c => c.dataset.k);
ok('按封单降序', order[0] === '000002', order.join(','));
tb.sort('seal_amount');
ok('再点一次变升序（最小封单在前）', tbody.children[0].dataset.k === '000001',
  tbody.children.map(c => c.dataset.k + ':' + c.children[2].innerHTML).join(','));

// —— 真机踩过的两个坑：cls 带多个 token、以及没有 rowClass 时 classList.remove('')
const realCols = [
  { k: 'code', t: '代码', cls: 'mono' },
  { k: 'price', t: '现价', num: true },
  { k: 'obs_time', t: '观察时间', cls: 'mono dim' },   // 两个 token：classList.add 会抛 InvalidCharacterError
  { k: 'concept_blocks', t: '概念', cls: 'wrap' }
];
let renderErr = null;
const tb3 = new Table(globalThis.document.createElement('div'), realCols, { key: 'code' }); // 故意不给 rowClass
try {
  tb3.setAll(rows);
  tb3.upsert([{ code: '000001', price: 9.9, obs_time: '09:31:00', concept_blocks: 'X' }],
    ['000001', '000002', '000003']);
} catch (e) { renderErr = e; }
ok('多 token cls + 无 rowClass 不抛异常', !renderErr, renderErr && String(renderErr.message));
const tb3body = tb3.tb;
ok('这种配置下 3 行都渲染出来', tb3.count() === 3 && tb3body.children.length === 3,
  'count=' + tb3.count() + ' tr=' + tb3body.children.length);
const td3 = tb3body.children[0].children[2];
ok('两个 token 的 cls 都留在 className 上',
  td3.classList.contains('mono') && td3.classList.contains('dim'),
  'className=' + td3.className);

// —— 2026-11-28 修复：用户点列头排序后，后端每轮推来的 order 不能再把排序冲掉 ——
// 现场：点「连板/代码/现价」任何一列，1~5 秒后又被刷回「封板 → 按封单金额」的默认序。
// 根因：upsert(list, order) 里无条件 applyOrder(order)，把 sort 的结果覆盖了。
{
  const sCols = [{ k: 'code', t: '代码' }, { k: 'seal_amount', t: '封单金额', num: true },
    { k: 'lianban', t: '连板', num: true }];
  const rowsS = [
    { code: '000001', seal_amount: 10, lianban: 1 },
    { code: '000002', seal_amount: 90, lianban: 3 },
    { code: '000003', seal_amount: 40, lianban: 2 }
  ];
  const domKeys = (t) => Array.from(t.tb.children).map(tr => tr.dataset.k).join(',');
  const tbS = new Table(globalThis.document.createElement('div'), sCols, { key: 'code' });
  tbS.setAll(rowsS);
  ok('未点列头时按插入序', domKeys(tbS) === '000001,000002,000003', domKeys(tbS));
  tbS.sort('lianban');                       // 点「连板」→ 降序
  eq('点列头后按该列降序', domKeys(tbS), '000002,000003,000001');
  tbS.upsert([{ code: '000001', seal_amount: 999, lianban: 1 }],
    ['000001', '000002', '000003']);         // 后端下一轮：order 是它自己的口径
  eq('后端 order 不能冲掉用户排序', domKeys(tbS), '000002,000003,000001');
  tbS.upsert([{ code: '000004', seal_amount: 5, lianban: 9 }],
    ['000001', '000002', '000003', '000004']);
  eq('本轮新增的行也按用户的排序列落位', domKeys(tbS), '000004,000002,000003,000001');
  tbS.upsert([], ['000002', '000003', '000004']);   // 后端说 000001 没了
  eq('后端 order 仍然负责「哪些行消失」', domKeys(tbS), '000004,000002,000003');
  tbS.setAll([{ code: '000001', seal_amount: 1, lianban: 1 },
    { code: '000005', seal_amount: 2, lianban: 7 }]);
  eq('全量刷新（rows:full）之后仍保持用户排序', domKeys(tbS), '000005,000001');
  tbS.sort('lianban');                       // 再点一次 → 升序
  eq('再点同一列翻向（升序）', domKeys(tbS), '000001,000005');
  const tbD = new Table(globalThis.document.createElement('div'), sCols, { key: 'code' });
  tbD.setAll(rowsS);
  tbD.upsert([{ code: '000003', seal_amount: 41, lianban: 2 }], ['000002', '000003', '000001']);
  eq('没点过列头时，后端的 order 依旧说话（默认封单金额序不受影响）',
    domKeys(tbD), '000002,000003,000001');
}

// 新增：sortable:false（Python 的热度/走势表列头没绑 command）+ 居中锚点 + 双击
const tbNo = new Table(globalThis.document.createElement('div'),
  [{ k: 'name', t: '板块', align: 'left' }, { k: 'cnt', t: '涨停家数', align: 'right' },
    { k: 'x', t: '来源', align: 'center' }], { key: 'name', sortable: false });
tbNo.setAll([{ name: 'A', cnt: 3, x: '通达信7709' }]);
ok('sortable:false 时列头不绑 onclick', tbNo.headCells[0].onclick === undefined);
ok('align:center 落到 td.ctr', tbNo.tb.children[0].children[2].className === 'ctr',
  'cls=' + tbNo.tb.children[0].children[2].className);
ok('align:right 落到 td.num', tbNo.tb.children[0].children[1].className === 'num');
let dbl = null;
const tbDbl = new Table(globalThis.document.createElement('div'), [{ k: 'name', t: '板块' }],
  { key: 'name', onDblClick: r => { dbl = r.name; } });
tbDbl.setAll([{ name: 'A' }, { name: 'B' }]);
tbDbl.tb.children[1].dblclick();
ok('双击行回调拿到该行', dbl === 'B', 'dbl=' + dbl);
ok('双击同时把行选中', tbDbl.selKey === 'B', 'sel=' + tbDbl.selKey);

/* ---------------- 3. 三页：跑 app.js（DOM 垫片 + Go 桩） ---------------- */
console.log('[3] 三页行为（跑 app.js，桩数据按 API.md §4.1）');

/* ---- 桩数据：字段名与 API.md §4.1 逐键一致 ---- */
function gridMinutes() {
  const out = [];
  for (let m = 9 * 60 + 30; m <= 11 * 60 + 30; m++) out.push(m);
  for (let m = 13 * 60; m <= 15 * 60; m++) out.push(m);
  return out;
}
const GRID = gridMinutes();
const hhmmOf = m => String(Math.floor(m / 60)).padStart(2, '0') + ':' + String(m % 60).padStart(2, '0');
ok('栅格 242 点（09:30-11:30 + 13:00-15:00）', GRID.length === 242, 'len=' + GRID.length);

const STUB_PROMO = {
  prev_date: '20261112', y_total: 37,
  lines: ['1进2 4/26=15.4%', '2进3 2/5=40.0%', '3进4 0/2=0.0%'],   // 命令行口径：GUI 不该用它
  groups: {
    '1': { total: 26, ok: 4, fails: [['甲', 0]] },
    '2': { total: 5, ok: 2, fails: [] },
    '3': { total: 2, ok: 0, fails: [] }                            // 小样本：默认不画线
  },
  ok: 7, total: 37, rate: 100.0 * 7 / 37, ladder_now: 7,
  orphans: [['600000', '某股份', 3]], tier_of: { '002593': 2 }, src: '7709日线'
};
const STUB_CURVE = GRID.map((m, i) => ({
  t: hhmmOf(m),
  zt: i < 3 ? 0 : (i === 120 ? 26 : 20),
  ok: i < 60 ? 9 : (i === 60 ? 12 : (i < 120 ? 10 : 7)),
  tiers: { '1': okOf(i) - 2, '2': Math.min(2, okOf(i)), '3': 0 }
}));
function okOf(i) { return i < 60 ? 9 : (i === 60 ? 12 : (i < 120 ? 10 : 7)); }

// 热度榜三档。TREND_NAMES 里特意放一个「聚氨酯」：三级口径那天的真站点上它**同时**是概念板块名和
// 行业板块名（还有 跨境电商 / 燃料电池），三档合并进一张走势表之后 name 就不唯一了 ——
// 走势表的主键因此从 name 换成 kind|name（api.TrendRowKey），下面 TREND_ROWS 也成对放着它。
const TREND_NAMES = ['新能源车', '短剧游戏', 'AI应用', '聚氨酯'];
const HOT_CONCEPT = TREND_NAMES.map((n, i) => ({
  name: n, cnt: 25 - i, codes: '甲股(5257万) 乙股(4726万)'
})).concat(Array.from({ length: 21 }, (_, i) => ({
  name: '概念' + String(i + 5).padStart(2, '0'), cnt: 21 - i,
  codes: i === 0 ? '' : '丙股(123万)'                      // codes 可能为空（截断列匹配不上）
})));
const HOT_STYLE = Array.from({ length: 25 }, (_, i) => ({
  name: '风格' + String(i + 1).padStart(2, '0'), cnt: 25 - i, codes: '丁股(50万)'
}));
// 行业档：榜首放「聚氨酯」（与概念档同名），用来验「同名跨档不顶包」这条路。
const HOT_INDUSTRY = [{ name: '聚氨酯', cnt: 25, codes: '万华化学(1.2亿) 红宝丽(2100万)' }]
  .concat(Array.from({ length: 24 }, (_, i) => ({
    name: '行业' + String(i + 1).padStart(2, '0'), cnt: 24 - i, codes: '戊股(80万)'
  })));
function barsOf(n, base, step) {
  const out = [];
  for (let i = 0; i < n; i++) {
    const c = base + step * i;
    out.push({
      d: 20260901 + i, o: c - 1, h: c + 2, l: c - 3, c: c,
      v: 1000 + i, a: 1e6 + i, up: 100 + i, down: 900 - i, net: 1
    });
  }
  return out;
}
// trendStub：一条「通达信 7709 在线」走势行的公共骨架（只为少写重复字段；口径字段一个没省）。
function trendStub(o) {
  const base = 600 + (String(o.code).charCodeAt(6) || 0);
  return Object.assign({
    cnt: 10, label: '通达信 ' + o.code + '（7709 在线K线）', src: '通达信7709', via: '7709',
    how: 'gn', range: '[20260901, 20261020]', live: 50, note: '', bars: barsOf(50, base, 1),
    s: {
      n: 50, last: base + 49, today: o.today, up_today: 60, down_today: 20, breadth20: 30,
      chg5: 1.0, chg20: -2.0, chg60: null, chg: 5.0, hi: base + 60, lo: base - 10,
      from_hi: -1.5, from_lo: 5.0, ma5: base + 40, ma20: base + 30, above_ma20: true,
      up_run: 1, down_run: 0, new_hi: false, range: '2026-09-01~2026-10-20'
    }
  }, o);
}
// 走势页的行 = BlockTrend 的原样返回（wire 结构没动）。2026-12-02 起后端每行带
// kind（口径码）与 key（= api.TrendRowKey(kind,name)）；这里**故意**三种写法都留一份：
//   ① kind+key 都给（新能源车 / concept|聚氨酯）
//   ② 只给 kind，key 由 trendRows() 兜出来（行业聚氨酯 / theme 那行）
//   ③ 两个都不给（短剧游戏 / AI应用，模拟旧夹具）→ 必须兜成 concept 档 + kind|name
// 这样「兜底副本与后端拼的是同一个值」才算被钉住。
const TREND_ROWS = [
  {
    name: '新能源车', kind: 'concept', key: 'concept|新能源车',
    cnt: 25, label: '通达信 880951（7709 在线K线）', src: '通达信7709',
    via: '7709', code: '880951', how: 'gn', range: '[20260901, 20261020]', live: 50, note: '',
    bars: barsOf(50, 1000, 1),
    s: {
      n: 50, last: 1049, today: 1.111, up_today: 108, down_today: 974, breadth20: 9.87,
      chg5: 0.0, chg20: -3.25, chg60: null, chg: 12.5, hi: 1051, lo: 997, from_hi: -8.05,
      from_lo: 5.2, ma5: 1044.0, ma20: 1030.5, above_ma20: true, up_run: 3, down_run: 0,
      new_hi: false, range: '2026-09-01~2026-10-20'
    }
  },
  {
    // ③ 没有 kind / key：trendRows() 要兜成 kind='concept'、key='concept|短剧游戏'
    name: '短剧游戏', cnt: 24, label: '通达信 880553（本机日线+7709在线补）', src: '通达信+7709',
    via: 'vipdoc+fill', code: '880553', how: 'gn', range: '[20260901, 20261018]', live: 2,
    note: '最近 2 根由 7709 分笔在线补出（OHLC 已核对，量额未取）',
    bars: barsOf(50, 800, -1),
    s: {
      n: 50, last: 751, today: -0.5, up_today: 40, down_today: 30, breadth20: 57.1,
      chg5: 1.0, chg20: -2.0, chg60: null, chg: -6.0, hi: 810, lo: 745, from_hi: -7.28,
      from_lo: 0.8, ma5: 752.5, ma20: 760.0, above_ma20: false, up_run: 0, down_run: 2,
      new_hi: false, range: '2026-09-01~2026-10-18'
    }
  },
  {
    // ③ 没有 kind / key：兜成 concept 档（东财那条退路本来就只对概念有效）
    name: 'AI应用', cnt: 23, label: '东财 BK1000 人工智能', src: '东财', via: 'em',
    code: 'BK1000', how: 'stem', range: '[20260901, 20261020]', live: 0, note: '',
    bars: barsOf(50, 500, 2),
    s: {
      n: 50, last: 598, today: 0.2, up_today: null, down_today: null, breadth20: null,
      chg5: 1.0, chg20: 2.0, chg60: null, chg: 20.0, hi: 600, lo: 498, from_hi: -0.33,
      from_lo: 20.0, ma5: 590.0, ma20: 570.0, above_ma20: null, up_run: 1, down_run: 0,
      new_hi: false, range: '2026-09-01~2026-10-20'
    }
  },
  trendStub({
    // ② 只给 kind：key 由 trendRows() 兜出 industry|聚氨酯 —— 与上面概念档的同名行**并存**
    name: '聚氨酯', kind: 'industry', code: '881056', how: 'hy', cnt: 12, today: 3.0,
    label: '通达信 881056（7709 在线K线）'
  }),
  {
    // ① kind + key 都给：同名的另一档（概念）。两行的 name 一样、key 不一样，
    //    老代码用 name 当主键时这两行会互相顶掉（表里只剩一行、选中还会串）。
    name: '聚氨酯', kind: 'concept', key: 'concept|聚氨酯',
    cnt: 25, label: '通达信 880551（7709 在线K线）', src: '通达信7709',
    via: '7709', code: '880551', how: 'gn', range: '[20260901, 20261020]', live: 50, note: '',
    bars: barsOf(50, 700, 1),
    s: {
      n: 50, last: 749, today: 1.0, up_today: 66, down_today: 54, breadth20: 55,
      chg5: 1.0, chg20: -2.0, chg60: null, chg: 7.0, hi: 760, lo: 690, from_hi: -1.5,
      from_lo: 5, ma5: 740, ma20: 730, above_ma20: true, up_run: 1, down_run: 0,
      new_hi: false, range: '2026-09-01~2026-10-20'
    }
  },
  trendStub({
    // 未知口径码：类型列**原样显示**（不许静默变成「概念」），key 兜成 theme|储能
    name: '储能', kind: 'theme', code: '880730', cnt: 9, today: -1.25,
    label: '通达信 880730（7709 在线K线）'
  })
];
const MINUTE = {
  name: '新能源车', code: '880951', date: 20261113, prev: 1000, prev_src: '本机日线',
  points: GRID.map((m, i) => [hhmmOf(m), 1000 + Math.sin(i / 12) * 12, 100 + (i % 7) * 10]),
  s: {
    open: 1000, open_chg: 0.0, close: 1012, chg: 1.2, high: 1012, high_t: '14:30',
    low: 988, low_t: '10:00', am_chg: -0.5, pm_chg: 0.8, tail_chg: 0.3, above_prev: 0.62
  }
};

/* ---- Go 桩：记录每次调用 ---- */
const CALLS = [];
const BUSY_AT_CALL = {};
const STUB = {
  Status: () => ({ running: true, mode: 'full', round: 1, date: 20261113, site: '116.128.203.70:7709' }),
  Rows: () => [{ code: '002131', name: '欧菲光', status: 'sealed', lianban: 2, limit_up: 11, prev_close: 10 }],
  TopMovers: () => [],
  Pull: () => ({ cursor: 0, events: [] }),
  Log: () => null,
  StartScan: () => null, StopScan: () => null, SetMode: () => null,
  CycleSnapshot: () => ({ error: 'stub' }),
  ChartMinute: () => ({ points: [] }),
  ChartDay: () => ({ bars: [] }),
  Promotion: () => STUB_PROMO,
  PromoCurve: () => ({ points: STUB_CURVE }),
  // 三档分开给：**不能**再写「非 style 即 concept」——那正是本次要消灭的坑
  // （后端 HotBlocks 对未知 kind 返回空表，桩要是替它兜成概念榜，这条就永远暴露不出来）。
  HotBlocks: kind => (kind === 'style' ? HOT_STYLE : (kind === 'industry' ? HOT_INDUSTRY : (kind === 'concept' ? HOT_CONCEPT : []))),
  BlockTrend: (days, src, online) => {
    BUSY_AT_CALL.BlockTrend = document.querySelector('#trBusy').textContent;
    STUB.__args.BlockTrend = { days, src, online };
    return TREND_ROWS;
  },
  BlockMinute: (name, date, kind) => {
    STUB.__args.minNames = (STUB.__args.minNames || []).concat([name]);
    STUB.__args.minCalls = (STUB.__args.minCalls || []).concat([{ name, date, kind }]);
    // 只认 (板块名, 档)：把 kind|name 整串当 name 传进来、或者档传错，这里就拿不到分时。
    return (name === '新能源车' && kind === 'concept') ? MINUTE : null;
  },
  __args: {}
};
CALLS.push = CALLS.push.bind(CALLS);
function wrap(name, fn) {
  return function () {
    const args = Array.prototype.slice.call(arguments);
    CALLS.push({ name, args });
    const out = fn.apply(null, args);
    return Promise.resolve(out);
  };
}
const APP = {};
Object.keys(STUB).forEach(k => { if (k !== '__args') APP[k] = wrap(k, STUB[k]); });
globalThis.go = { api: { App: APP } };
const EVH = {};
globalThis.runtime = { EventsOn: (n, cb) => { EVH[n] = cb; } };
const callsOf = n => CALLS.filter(c => c.name === n);
const lastCall = n => { const a = callsOf(n); return a.length ? a[a.length - 1] : null; };

require(path.join(root, 'frontend/assets/charts.js'));
ok('charts.js 导出 ZTChart', !!globalThis.ZTChart);
require(path.join(root, 'frontend/assets/app.js'));
const P = globalThis.__ztPanes;
ok('app.js 导出 __ztPanes（自检入口）', !!P);

const sleep = ms => new Promise(r => setTimeout(r, ms));
async function settle(n = 6) { for (let i = 0; i < n; i++) await sleep(0); }
await settle();

/* ---- 2026-11-28 用户要求的涨停列表调整：删三列 + 按状态给整行着色 ---- */
{
  const ts = P && P.tblRows ? P.tblRows.cols.map(c => c.t) : [];
  ok('涨停列表已删「开板」「首封来源」「观察时间」',
    ts.length > 0 && !ts.includes('开板') && !ts.includes('首封来源') && !ts.includes('观察时间'),
    '列=' + ts.join(','));
  ok('涨停列表保留「开板(逐笔)」，首封/末封仍在（末封改了口径、列不删）',
    ts.includes('开板(逐笔)') && ts.includes('首封') && ts.includes('末封'), '列=' + ts.join(','));
  const rc = P && P.tblRows ? P.tblRows.rowClass : null;
  ok('rowClass：封板/炸板/炸板未回封 各给一个整行 class',
    typeof rc === 'function' && rc({ status: 'sealed' }) === 'rk-sealed' &&
    rc({ status: 'touch' }) === 'rk-touch' && rc({ status: 'fall' }) === 'rk-fall');
  ok('style.css 里三档整行底色 + hover + 左色条都在',
    ['tbody tr.rk-sealed{', 'tbody tr.rk-touch{', 'tbody tr.rk-fall{',
     'tbody tr.rk-sealed:hover{', 'tbody tr.rk-touch:hover{', 'tbody tr.rk-fall:hover{',
     'td:first-child{box-shadow:inset 3px 0 0'].every(s => css.includes(s)));
  ok('选中行的蓝底写在状态底色之后（同特异度下压得住）',
    css.lastIndexOf('tbody tr.sel{') > css.lastIndexOf('tbody tr.rk-fall{'));
  const seenCls = P && P.tblRows ? Array.from(P.tblRows.nodes.values()).map(tr => tr.className) : [];
  if (seenCls.length) {
    ok('渲染出来的行真的挂上 rk-* class',
      seenCls.every(c => /rk-(sealed|touch|fall)/.test(c)), 'samples=' + seenCls.slice(0, 3).join('|'));
  } else {
    ok('（涨停表这一轮没喂行：整行 class 由 rowClass 用例覆盖）', true);
  }
}

// —— 2026-11-28 长文本列的显示优化：行高恒定 + 一行省略 + 悬浮全文 + 概念列改「最热概念」——
{
  ok('CSS：table-layout:fixed（列宽我们说了算，行高恒定的前提）',
    /table\{[^}]*table-layout:fixed/.test(css));
  ok('CSS：tbody td 固定 height + line-height（各行等高）',
    /tbody td\{[^}]*height:28px[^}]*line-height:16px/.test(css));
  ok('CSS：td.wrap 不换行 + 溢出省略（长概念/风格不再把行拉高）',
    /td\.wrap\{white-space:nowrap;overflow:hidden;text-overflow:ellipsis\}/.test(css));
  const tR = P.tblRows;
  const cc = tR.cols.filter(c => c.k === 'concept_hot')[0];
  ok('概念列显示「最热概念」(concept_hot)，titleOf 给全部概念',
    !!cc && cc.t === '最热概念' && typeof cc.titleOf === 'function' &&
    cc.titleOf({ concept_blocks_full: '芯片、人工智能' }) === '芯片、人工智能',
    cc ? '列=' + cc.t : '没有 concept_hot 列');
  const sv = tR.cols.filter(c => c.k === 'style_blocks')[0];
  ok('风格列 title 给全部风格（显示截断了也不丢信息）',
    !!sv && sv.titleOf({ style_blocks_full: '连续亏损、活跃股' }) === '连续亏损、活跃股');
  ok('涨停表不再显示 concept_blocks 列（换成带当日热度的短列）',
    !tR.cols.some(c => c.k === 'concept_blocks'));
  const tbW = new Table(globalThis.document.createElement('div'),
    [{ k: 'code', t: '代码' },
     { k: 'concept_hot', t: '最热概念', cls: 'wrap', titleOf: r => r.concept_blocks_full }],
    { key: 'code' });
  tbW.setAll([{ code: '000001', concept_hot: '芯片(191)、人工智能(120)',
    concept_blocks_full: '芯片、人工智能、数据中心、算力租赁、机器人概念…(+17)' }]);
  const tdW = tbW.tb.children[0].children[1];
  ok('wrap 单元格的 title = 完整清单（悬浮可见）',
    tdW.title === '芯片、人工智能、数据中心、算力租赁、机器人概念…(+17)', 'title=' + tdW.title);
  ok('单元格文本里没有换行符（不会把行高拉开）', !/[\r\n]/.test(tdW.innerHTML), tdW.innerHTML);
  tbW.upsert([{ code: '000001', concept_hot: '芯片(192)',
    concept_blocks_full: '芯片、人工智能、数据中心…(+17)' }], ['000001']);
  ok('增量刷新后 title 也跟着更新（不是第一次的旧全文）',
    tbW.tb.children[0].children[1].title === '芯片、人工智能、数据中心…(+17)',
    tbW.tb.children[0].children[1].title);
  ok('详情区承接完整清单（表格省略的字段在 #sideInfo 里给全）',
    /concept_blocks_full/.test(app) && /style_blocks_full/.test(app));
  ok('#sideInfo 允许换行 + 滚动（长清单不会被 max-height 裁掉）',
    (function () { var m = css.match(/\.sideinfo\{[^}]*\}/); return !!m &&
      ['white-space:normal', 'overflow:auto', 'word-break:break-word'].every(s => m[0].indexOf(s) >= 0); })());
}

// —— 2026-11-28 状态文案：002614 标成「炸板」却既无首封也无末封（它从没封住过）——
// status 字段仍只有 sealed/touch/fall（与 Python 一致），改的只是中文文案。
{
  const sc = P.tblRows.cols.filter(c => c.k === 'status')[0];
  const txt = h => String(h).replace(/<[^>]*>/g, '');
  ok('状态列有自定义 html（文案要按「封住过没有」区分）', !!sc && typeof sc.html === 'function');
  eq('封住 → 封板', txt(sc.html('sealed', {})), '封板');
  eq('touch 且从未封住 → 触板（002614 这种）',
    txt(sc.html('touch', { first_seal: '-', open_times: 0, tick_opens: 0 })), '触板');
  eq('touch 且曾封过 → 炸板', txt(sc.html('touch', { first_seal: '09:31:00' })), '炸板');
  eq('fall 且曾封过 → 跌回', txt(sc.html('fall', { first_seal: '09:31:00', tick_opens: 2 })), '跌回');
  eq('fall 且从未封住 → 触板回落',
    txt(sc.html('fall', { first_seal: '-', open_times: 0, tick_opens: 0 })), '触板回落');
  ok('图例跟着文案改了（index.html 里三种颜色都有说明）',
    idx.includes('触板/炸板') && idx.includes('跌回') && idx.includes('从未封住=触板'));
}

/* ---- 顶部晋级率摘要 ---- */
const WANT_SUMMARY = '晋级率（昨日 20261112 涨停 37 只）：1进2 4/26=15%  2进3 2/5=40%  3进4 0/2=0%' +
  ' ｜ 连板总晋级 7/37=18.9% ｜ 今日连板 7 只';
eq('#promoLbl 摘要文案（render_promo:1853）', document.querySelector('#promoLbl').textContent, WANT_SUMMARY);
eq('#promoNote 口径差异文案（render_promo:1858）',
  document.querySelector('#promoNote').textContent, '口径差异：600000 某股份(3板) 不在昨日池');
eq('无池 → 「取不到上一交易日涨停池」', P.promoSummaryText({ prev_date: '', total: 0 }),
  '晋级率：取不到上一交易日涨停池');
ok('groups 升序 + 两个空格连接（不拿后端 lines 的 %.1f%% 显示）',
  P.promoSummaryText(STUB_PROMO).includes('1进2 4/26=15%  2进3 2/5=40%  3进4 0/2=0%') &&
  !P.promoSummaryText(STUB_PROMO).includes('15.4%'));
eq('orphans 为空 → note 置空', P.promoNoteText({ orphans: [] }), '');
ok('每轮都调 Promotion / PromoCurve', callsOf('Promotion').length >= 1 && callsOf('PromoCurve').length >= 1);

/* ---- 曲线读数 ---- */
const WANT_NOTE = '读数：连板晋级 峰值 10:30 12/37=32.4% ｜ 末点 15:00 7/37=18.9% ｜ 全天退潮（9→7）' +
  '  ‖  尾盘回落：10:30 的 12 只到收盘只剩 7 只（高位股开始松）' +
  '  ‖  涨停家数 峰值 26 只 @ 11:30，末点 20 只' +
  '  ‖  午后仍上行＝情绪未退潮；拐头向下＝高位股开始出货' +
  '  ‖  分子按逐笔「价格在涨停价上」统计，炸板未回封的个股段尾截到 14:56（避开收盘集合竞价），故末点与列表晋级率一致';
eq('#curveNote 读数文案（render_curve:1880-1889）', document.querySelector('#curveNote').textContent, WANT_NOTE);
eq('无池 → 曲线空态文案', P.curveNoteText(null, STUB_CURVE),
  '晋级率曲线：需要上一交易日涨停池做分母（引擎每轮自动取）');
eq('无曲线点 → 同样的空态文案', P.curveNoteText(STUB_PROMO, []),
  '晋级率曲线：需要上一交易日涨停池做分母（引擎每轮自动取）');
ok('峰值-末点差 <2 时不出现「尾盘回落」',
  !P.curveNoteText(STUB_PROMO, [{ t: '09:30', zt: 1, ok: 9, tiers: {} }, { t: '15:00', zt: 1, ok: 8, tiers: {} }])
    .includes('尾盘回落'));
ok('first = 第一个 zt>0 的点（不是 pts[0]）',
  P.curveNoteText(STUB_PROMO, STUB_CURVE).includes('全天退潮（9→7）'));

/* ---- 曲线画图：242 点 / 30 分钟网格 / 档位可见性 ---- */
const cv = new globalThis.__El('canvas');
cv.clientWidth = 900; cv.clientHeight = 420;
function opsOf(c) { c.ops = []; globalThis.ZTChart.curve(c, STUB_CURVE, STUB_PROMO, { small: false, zt: true }); return c.ops; }
let ops = opsOf(cv);
const texts = ops.filter(o => o.op === 'text').map(o => o.s);
const paths = ops.filter(o => o.op === 'path');
ok('占位文案未出现（有数据）', !texts.some(s => s.includes('暂无晋级率曲线')));
const timeTicks = texts.filter(s => /^\d\d:\d\d$/.test(s));
eq('每 30 分钟一个时间刻度 = 10 个', timeTicks.length, 10);
eq('时间刻度取值对（09:30…15:00）', timeTicks.join(','),
  '09:30,10:00,10:30,11:00,11:30,13:00,13:30,14:00,14:30,15:00');
eq('竖网格也是 10 条（#262a2f）', ops.filter(o => o.op === 'path' && o.color === '#262a2f').length, 10);
const mainPath = paths.find(p => p.w === 2.4 && p.color === '#ffd166') || { pts: [] };
eq('X 按下标等分：首点 56、末点 W-58', (() => {
  return mainPath.pts.length > 1 && mainPath.pts[0][0] === 56 &&
    Math.round(mainPath.pts[mainPath.pts.length - 1][0]) === 842;
})(), true);
eq('主线 242 个点（242 点栅格）', mainPath.pts.length, 242);
eq('档位可见性：groups[n].total>=3 → 只画 1进2、2进3',
  paths.filter(p => p.w === 1.6).length, 2);
eq('档位配色按 vis 序号取 CURVE_COLORS[k%6]',
  paths.filter(p => p.w === 1.6).map(p => p.color).join(','), '#4fc3f7,#8ee06a');
const ztp = paths.find(p => p.w === 1.2);
ok('右轴涨停家数=虚线 1.2 / dash(5,3) / #7d8896',
  ztp && ztp.color === '#7d8896' && ztp.dash.join(',') === '5,3', ztp && (ztp.color + ' dash=' + ztp.dash));
const dot = ops.find(o => o.op === 'dot');
ok('峰值点半径 4、金黄', dot && dot.r === 4 && dot.fill === '#ffd166', dot && JSON.stringify(dot));
ok('峰值文本「峰值 10:30 32.4%」', texts.includes('峰值 10:30 32.4%'), texts.filter(t => t.startsWith('峰值')).join('|'));
eq('左轴 5 格刻度 %d%%（ymax=40）',
  texts.filter(s => /^\d+%$/.test(s)).join(','), '0%,10%,20%,30%,40%');
eq('右轴 5 格刻度用 %d（ztop=30 → 7/22 截断）',
  ops.filter(o => o.op === 'text' && o.fill === '#6f7985' && /^\d+$/.test(o.s)).map(o => o.s).join(','),
  '0,7,15,22,30');
ok('左上「晋级率」/ 右上「涨停只数」', texts.includes('晋级率') && texts.includes('涨停只数'));
eq('图例文案（末点 ok/tiers）',
  texts.filter(s => /^(连板总晋级|1进2|2进3|涨停家数)/.test(s)).join(' | '),
  '连板总晋级 7/37 | 1进2 5/26 | 2进3 2/5 | 涨停家数(右轴)');
// 勾了「显示小样本档位」→ 3进4（total=2）也画
cv.ops = [];
globalThis.ZTChart.curve(cv, STUB_CURVE, STUB_PROMO, { small: true, zt: true });
ops = cv.ops;
eq('勾了小样本 → 3 条档位线', ops.filter(o => o.op === 'path' && o.w === 1.6).length, 3);
ok('第三档颜色 = CURVE_COLORS[2] #e05fd0',
  ops.filter(o => o.op === 'path' && o.w === 1.6)[2].color === '#e05fd0');
// 取消右轴 → 没有虚线、没有「涨停只数」
cv.ops = []; globalThis.ZTChart.curve(cv, STUB_CURVE, STUB_PROMO, { small: false, zt: false });
const opsNoZt = cv.ops;
ok('不勾右轴 → 无 #7d8896 虚线、无「涨停只数」',
  !opsNoZt.some(o => o.op === 'path' && o.color === '#7d8896') &&
  !opsNoZt.some(o => o.op === 'text' && o.s === '涨停只数'));
// 放不下 → 图例补 '…'（窄画布）
const cvN = new globalThis.__El('canvas');
cvN.clientWidth = 300; cvN.clientHeight = 200;
globalThis.ZTChart.curve(cvN, STUB_CURVE, STUB_PROMO, { small: false, zt: true });
ok('画布窄时图例用 … 截断（draw_curve:1970）', cvN.ops.some(o => o.op === 'text' && o.s === '…'));
// 无数据 → 中央占位文案
const cvE = new globalThis.__El('canvas');
cvE.clientWidth = 900; cvE.clientHeight = 420;
globalThis.ZTChart.curve(cvE, [], STUB_PROMO, { small: false, zt: true });
ok('无曲线点 → 中央占位「暂无晋级率曲线…」',
  cvE.ops.some(o => o.op === 'text' &&
    o.s === '暂无晋级率曲线（取不到昨日涨停池，或今日尚无连板数据）'));

/* ---- 热度页 ---- */
P.syncPanes(true);
await settle();
P.selectTab('heat');
const hotBody = P.tblHot.tb;
eq('热度表 3 列', P.tblHot.cols.length, 3);
eq('热度表列名', P.tblHot.cols.map(c => c.t).join(','), '板块,涨停家数,代表个股(按封单)');
eq('热度表列宽 180/80/720', P.tblHot.cols.map(c => c.w).join(','), '180px,80px,720px');
eq('热度表行数 = 前 25（后端排好序，前端不再排）', P.tblHot.count(), 25);
eq('热度表顺序保持后端顺序', hotBody.children[0].dataset.k, '新能源车');
ok('热度表列头不可点排序（Python 没绑 command）', P.tblHot.headCells[0].onclick === undefined);
ok('涨停家数列右对齐；codes 列左对齐/720px/不换行（Tk 只裁剪不折行）',
  hotBody.children[0].children[1].className === 'num' &&
  P.tblHot.cols[2].align === 'left' && P.tblHot.cols[2].w === '720px' &&
  !P.tblHot.cols[2].cls && hotBody.children[0].children[2].className === '');
eq('codes 为空就留空（不自己补占位符）',
  hotBody.children[4].children[2].innerHTML, '');      // 第 5 行才是那份 codes:'' 的填充行
eq('默认档仍是概念（三档单选里 checked 留在 concept）', P.HOT.kind, 'concept');
// 一次取三档（Wails 口的节奏：切档只重渲染；MyGo 口是按档取、切档立刻重取——两边差异故意保留）
eq('每窗口取三档 HotBlocks：boot 一轮 + syncPanes(true) 一轮',
  CALLS.filter(c => c.name === 'HotBlocks').map(c => c.args[0]).join(','),
  'concept,style,industry,concept,style,industry');
const concept0 = document.__RADIOS.hotKind[0];
ok('HotBlocks 对未知 kind 给空表（不再「非 style 即 concept」）',
  (STUB.HotBlocks('bogus') || []).length === 0 && (STUB.HotBlocks('') || []).length === 0);
const hotCallsBefore = callsOf('HotBlocks').length;
const styleRadio = document.__RADIOS.hotKind[1];
const industryRadio = document.__RADIOS.hotKind[2];
styleRadio.checked = true; styleRadio.onchange();
eq('切到风格后重渲染', P.tblHot.count(), 25);
eq('风格榜第一行是 风格01', P.tblHot.tb.children[0].dataset.k, '风格01');
ok('切换 kind 只重渲染，不再请求（Python 的 render_hot 读缓存）',
  callsOf('HotBlocks').length === hotCallsBefore, 'before=' + hotCallsBefore + ' after=' + callsOf('HotBlocks').length);
industryRadio.checked = true; industryRadio.onchange();
eq('切到行业后重渲染（第三档拿得到自己的榜，不是概念榜）', P.tblHot.count(), 25);
eq('行业榜第一行是 聚氨酯（行业档自己的榜首）', P.tblHot.tb.children[0].dataset.k, '聚氨酯');
ok('行业档不是概念榜的顶包（第一行名字与只数都来自 industry）',
  P.tblHot.rows()[0].codes === '万华化学(1.2亿) 红宝丽(2100万)' && P.tblHot.rows()[0].cnt === 25,
  JSON.stringify(P.tblHot.rows()[0]));
// 页内口径小字 #hotNote：文案与 present.HotKindNote 逐字一致（Go 侧 present.TestHotKindNote 钉另一半）
const NOTE_INDUSTRY = '行业互斥：同一只股票只归一个行业，各组相加=当日封板只数；与概念/风格榜不可横比';
const NOTE_OVERLAP = '板块可重叠：一只涨停股会同时算进多个板块，各组相加会超过当日封板只数';
eq('#hotNote = present.HotKindNote(industry)', document.querySelector('#hotNote').textContent, NOTE_INDUSTRY);
styleRadio.checked = true; P.HOT.kind = 'style'; P.renderHot();
eq('#hotNote = present.HotKindNote(style)', document.querySelector('#hotNote').textContent, NOTE_OVERLAP);
concept0.checked = true; P.HOT.kind = 'concept'; P.renderHot();
eq('#hotNote = present.HotKindNote(concept)', document.querySelector('#hotNote').textContent, NOTE_OVERLAP);
eq('hotKindNote(未知档) 给空串（不硬选一句顶上）', P.hotKindNote('bogus'), '');
eq('#hotNote 空串时不占行（textContent 空 + hidden）', (function () {
  const keep = P.HOT.kind;
  P.HOT.kind = 'bogus'; P.renderHot();
  const el = document.querySelector('#hotNote');
  const got = (el.textContent || '') + '|hidden=' + (el.hidden === true);
  P.HOT.kind = keep; P.renderHot();
  return got;
})(), '|hidden=true');
eq('hotKindNote(三档) 逐字对账', [P.hotKindNote('concept'), P.hotKindNote('style'), P.hotKindNote('industry')].join('#'),
  NOTE_OVERLAP + '#' + NOTE_OVERLAP + '#' + NOTE_INDUSTRY);

/* ---- 板块走势：懒加载 + 14 列 + 行主键 kind|name ---- */
eq('进走势页之前不调 BlockTrend（懒加载）', callsOf('BlockTrend').length, 0);
P.selectTab('trend');
eq('进入该页才调 BlockTrend', callsOf('BlockTrend').length, 1);
eq('取数中 busy 文案（reload_trend:1271）', BUSY_AT_CALL.BlockTrend, '板块日K取数中…');
await settle();
eq('完成后 busy 清空', document.querySelector('#trBusy').textContent, '');
const cargs = STUB.__args.BlockTrend;
ok('BlockTrend 参数 = (回看天数, 数据源, 联网)',
  cargs.days === 100 && cargs.src === 'auto' && cargs.online === true, JSON.stringify(cargs));
// 列集合是界面契约：逐列对齐 present.TrendColumns（列宽也在那儿，别在这儿随手改）
eq('走势表 14 列表头（第一列「板块」、第二列「类型」）', P.tblTrend.cols.map(c => c.t).join(','),
  '板块,类型,涨停,来源,指数,区间,区间%,20日%,5日%,今日%,距高点%,MA20,涨/跌,宽度20d');
eq('走势表列宽照 present.TrendColumns', P.tblTrend.cols.map(c => c.w).join(','),
  '96px,48px,36px,60px,72px,104px,56px,52px,52px,52px,58px,40px,60px,52px'); // 指数 54→72：要能整串读出 880xxx/881xxx
eq('走势表锚点（类型列居中）', P.tblTrend.cols.map(c => c.align).join(','),
  'left,center,right,center,left,left,right,right,right,right,right,center,right,right');
eq('走势表主键 = key（不是 name）', P.ZT_TABLES.trend.key, 'key');
eq('走势表列 key', P.tblTrend.cols.map(c => c.k).join(','),
  'name,kind,cnt,src,code,rng,chg,c20,c5,td,hi,ma,br,bw');
ok('走势表列头仍不可点（Python 没绑 command；加列也没顺手开排序）', P.tblTrend.headCells[0].onclick === undefined);
eq('走势表行数（三档合并后同名两行都在：用 name 当主键时只剩 5 行）', P.tblTrend.count(), 6);
// 主键就是 kind|name：三处缺 kind/缺 key 的桩行必须兜出与后端**同一个值**
eq('走势表行主键（含兜底：缺 kind→concept、缺 key→kind|name）',
  P.tblTrend.rows().map(r => r.key).join(','),
  'concept|新能源车,concept|短剧游戏,concept|AI应用,industry|聚氨酯,concept|聚氨酯,theme|储能');
eq('类型列：行业档', P.tblTrend.tb.children[3].children[1].innerHTML, '行业');
eq('类型列：未知码原样显示（不静默变「概念」）', P.tblTrend.tb.children[5].children[1].innerHTML, 'theme');
eq('类型列：缺 kind 的桩行兜成 概念', P.tblTrend.tb.children[1].children[1].innerHTML, '概念');
eq('类型列文案与 present.KindLabel 逐字对账',
  ['concept', 'style', 'industry', 'theme', ''].map(k => P.ztCell({ k: 'kind', sem: 'kind' }, { kind: k }).text).join('|'),
  '概念|风格|行业|theme|-');
const tr1 = P.tblTrend.tb.children[0].children;
eq("区间% 用 '%+.2f'", tr1[6].innerHTML, '+12.50');
eq('20日% 负数', tr1[7].innerHTML, '-3.25');
eq('5日% 零也带 +', tr1[8].innerHTML, '+0.00');
eq('距高点%', tr1[10].innerHTML, '-8.05');
eq('MA20 列 上/下', tr1[11].innerHTML, '上');
eq('涨/跌 = up_today/down_today', tr1[12].innerHTML, '108/974');
eq('宽度20d = %.0f%%', tr1[13].innerHTML, '10%');
eq('第 2 行 MA20=下', P.tblTrend.tb.children[1].children[11].innerHTML, '下');
eq('第 3 行 涨/跌 缺字段 → -', P.tblTrend.tb.children[2].children[12].innerHTML, '-');
eq('第 3 行 宽度20d 缺字段 → -', P.tblTrend.tb.children[2].children[13].innerHTML, '-');
eq('区间列取 s.range', tr1[5].innerHTML, '2026-09-01~2026-10-20');
eq('第一列还是板块名（不是 kind|name）', tr1[0].innerHTML, '新能源车');
// 2026-11-28 取数清理：note 里不再有「本机 vipdoc N 个」与「本机日线 + 7709 分笔逐日补根」两句话
// 2026-12-02：这一页三档共用 ⇒ 句子换成 present.TrendNoteText 的新版（880xxx+881xxx、东财只对概念有效、「板块」口径）
const WANT_TREND_NOTE = '口径：通达信板块指数 880xxx（概念/风格）+ 881xxx（行业）共 5 个（7709 在线K线 4 个：含当天那根、每根带板块涨/跌家数）；' +
  '东财 BKxxxx（联网，只对概念档有效，是东财自己的概念口径）1 个。' +
  '同名板块两家的成分股并不完全一致，表里的来源列就是当前用的那家。' +
  '  另有 1 个板块走了降级/近似（7709 当日无数据或东财近似名）：短剧游戏。';
eq('#trendNote 完成文案（present.TrendNoteText 逐字）',
  document.querySelector('#trendNote').textContent, WANT_TREND_NOTE);
eq('trendNoteText() 副本与 #trendNote 同源', P.trendNoteText(P.TR.rows), WANT_TREND_NOTE);
eq('三档热度榜都空 → note 文案（且不发 BlockTrend）', (function () {
  const keep = { concept: P.HOT.data.concept, style: P.HOT.data.style, industry: P.HOT.data.industry };
  const n = callsOf('BlockTrend').length;
  P.HOT.data.concept = []; P.HOT.data.style = []; P.HOT.data.industry = [];
  P.reloadTrend();
  const t = document.querySelector('#trendNote').textContent;
  P.HOT.data.concept = keep.concept; P.HOT.data.style = keep.style; P.HOT.data.industry = keep.industry;
  return t + '|' + (callsOf('BlockTrend').length === n);
})(), '板块日K：还没有热度榜数据（等一轮行情或切到复盘）|true');
ok('默认选中第一行（选中驱动右图）', P.tblTrend.selected() && P.tblTrend.selected().name === '新能源车',
  'sel=' + (P.tblTrend.selected() && P.tblTrend.selected().name));
ok('下图（#cvDay）走 blockKline：蜡烛用 #e05555/#2bb673',
  document.querySelector('#cvDay').ops.some(o => o.op === 'path' && (o.color === '#e05555' || o.color === '#2bb673')));
ok('日K标题 = 「板块名  通达信 880xxx（…）」',
  document.querySelector('#cvDay').ops.some(o => o.op === 'text' &&
    o.s === '新能源车  通达信 880951（7709 在线K线）'));
ok('右侧标题 = present.ChartTitleTrend「板块指数 880xxx 板块名」（指数码取 tr.code，不是不存在的 tr.index）',
  document.querySelector('#chartTitle').textContent === '板块指数 880951 新能源车',
  'chartTitle=' + document.querySelector('#chartTitle').textContent);
ok('蜡烛底部读数含「量柱只看相对高低」（这一页三档共用：该概念→该板块）',
  document.querySelector('#cvDay').ops.some(o => o.op === 'text' &&
    o.s.indexOf('今日该板块涨停 25 只 ｜ MA5 ') === 0 && o.s.includes('量柱只看相对高低')));
P.tblTrend.select('concept|短剧游戏', false);
ok('note 非空 → 蜡烛底部读数带 ‖ 降级说明（draw_candles:1583）',
  document.querySelector('#cvDay').ops.some(o => o.op === 'text' &&
    o.s.indexOf('今日该板块涨停 24 只') === 0 && o.s.includes('  ‖ 最近 2 根由 7709 分笔在线补出')));
P.tblTrend.select('concept|新能源车', false);
// 同名跨档不能互相顶掉：选 industry|聚氨酯 时，同名的概念那一行不该跟着被选中
P.tblTrend.select('industry|聚氨酯', false);
eq('选中 industry|聚氨酯 → selKey 就是它', P.tblTrend.selKey, 'industry|聚氨酯');
eq('选中行的 name 仍是板块名（不是 kind|name）', P.tblTrend.selected().name, '聚氨酯');
eq('DOM 里打勾的是第 4 行（industry），不是第 5 行（concept）',
  P.tblTrend.tb.children.map((tr, i) => tr.classList.contains('sel') ? i : -1).filter(i => i >= 0).join(','), '3');
P.tblTrend.select('concept|聚氨酯', false);
eq('切选 concept|聚氨酯 → DOM 打勾挪到第 5 行',
  P.tblTrend.tb.children.map((tr, i) => tr.classList.contains('sel') ? i : -1).filter(i => i >= 0).join(','), '4');
P.tblTrend.select('concept|新能源车', false);

/* ---- 60 秒闸门 + 热度榜变化才重取（_tick_refresh:1023-1030） ---- */
P.trendTick();                                  // 第一次心跳：hotKey 从 null 变有值 → Python 也会重取一次
await settle();
const afterFirstTick = callsOf('BlockTrend').length;
P.trendTick(); P.trendTick();
eq('60 秒闸门内不重取', callsOf('BlockTrend').length, afterFirstTick);
P.TR.hotCheckAt = 0;
P.trendTick();
eq('过了闸门但热度榜没变 → 不重取', callsOf('BlockTrend').length, afterFirstTick);
P.TR.hotCheckAt = 0;
P.HOT.data.concept = HOT_CONCEPT.slice(0, 3);
P.trendTick();
await settle();
eq('热度榜变了 + 过闸门 → 重取一次', callsOf('BlockTrend').length, afterFirstTick + 1);
// 指纹吃的是**三档合并**后的名单（hotKeyRows），不是只有概念榜：
// 只动 industry 档的名次/只数也必须让闸门重取一轮，否则行业/风格榜换了走势页永远不重取。
P.TR.hotCheckAt = 0;
const beforeInd = callsOf('BlockTrend').length;
P.HOT.data.industry = HOT_INDUSTRY.slice(0, 3);
P.trendTick();
await settle();
eq('只换 industry 档的名次/只数 → 指纹变 → 触发一次 BlockTrend',
  callsOf('BlockTrend').length, beforeInd + 1);
eq('trendHotKey 的入参 = 三档依次拼接的名单（concept+style+industry）',
  P.trendHotKey(P.hotKeyRows()),
  [P.HOT.data.concept, P.HOT.data.style, P.HOT.data.industry].map(l => P.trendHotKey(l)).join(','));
const beforeBtn = callsOf('BlockTrend').length;
document.querySelector('#btnTrend').onclick();
await settle();
eq('点「重新取数」立刻重取', callsOf('BlockTrend').length, beforeBtn + 1);
P.TR.busy = true;
document.querySelector('#btnTrend').onclick();
eq('已在取数 → busy 显示「取数中…」且不再发请求',
  document.querySelector('#trBusy').textContent, '取数中…');
P.TR.busy = false;

/* ---- 换参数：回看/数据源/联网 → 重新取数并清分时；看/叠加 → 只重画 ---- */
const d180 = document.__RADIOS.trDays[2];
d180.checked = true; document.__RADIOS.trDays[1].checked = false; d180.onchange();
await settle();
eq('换回看 → BlockTrend(days=180)', STUB.__args.BlockTrend.days, 180);
const em = document.__RADIOS.trSrc[2];
em.checked = true; document.__RADIOS.trSrc[0].checked = false; em.onchange();
await settle();
eq('换数据源 → src=em', STUB.__args.BlockTrend.src, 'em');
const trOn = document.querySelector('#trOnline');
trOn.checked = false; trOn.onchange();
await settle();
eq('取消联网 → online=false', STUB.__args.BlockTrend.online, false);
trOn.checked = true; trOn.onchange();
eq('换参数会清空分时缓存（Python:1266）', Object.keys(P.TR.mins).length, 0);
await settle();
// 2026-11-28：右侧上=分时、下=日K **同时显示**（「看 日K/分时」单选已按要求删掉，重画靠叠加/选中触发）
const ov0 = document.querySelector('#trOverlay');
const callsBeforeRedraw = callsOf('BlockTrend').length;
ov0.checked = false; ov0.onchange();                       // 取消叠加 → 只重画，不重取
eq('重画不重取日K', callsOf('BlockTrend').length, callsBeforeRedraw);
ok('上图（#cvMinute）取分时期间画占位「正在取板块分时（7709，每板块 1 个请求）…」',
  document.querySelector('#cvMinute').ops.some(o => o.op === 'text' &&
    o.s === '正在取板块分时（7709，每板块 1 个请求）…'));
await settle();
ok('板块分时的日期不自己猜「今天」：没 status.date 就传 0，让后端按最近交易日回退（2026-11-28 周六现场）',
  /var date = Number\(\(M\.status && M\.status\.date\) \|\| 0\);/.test(app) &&
  (app.match(/ymdToday\(\)/g) || []).length === 3,   // 只剩：个股分时、导出文件名、ymdToday 自身定义
  'ymdToday 出现 ' + (app.match(/ymdToday\(\)/g) || []).length + ' 次');
ok('分时走 BlockMinute(板块名, 日期, 档)：按行还原出 (name, kind)，不是把缓存键当 name 传',
  callsOf('BlockMinute').length >= 1 &&
  callsOf('BlockMinute')[0].args[0] === '新能源车' &&
  callsOf('BlockMinute')[0].args[1] === 20261113 &&
  callsOf('BlockMinute')[0].args[2] === 'concept',
  JSON.stringify(lastCall('BlockMinute') && lastCall('BlockMinute').args));
ok('分时取数绝不把 kind|name 塞进后端当板块名（同名跨档也不串：档都按行取）',
  (STUB.__args.minCalls || []).every(c => String(c.name).indexOf('|') < 0 && typeof c.kind === 'string' && c.kind !== ''),
  JSON.stringify((STUB.__args.minCalls || []).slice(0, 3).map(c => c.name + '@' + c.kind)));
ok('TR.mins 的缓存键是 kind|name（不是 name）——同名两行不会共用一份分时',
  Object.keys(P.TR.mins).indexOf('concept|新能源车') >= 0 &&
  Object.keys(P.TR.mins).indexOf('新能源车') < 0,
  JSON.stringify(Object.keys(P.TR.mins)));
await settle();
let mops = document.querySelector('#cvMinute').ops;
ok('板块分时标题含「分时（7709 0x0fb4）」',
  mops.some(o => o.op === 'text' && o.s === '新能源车  880951  分时（7709 0x0fb4）'),
  JSON.stringify(mops.filter(o => o.op === 'text').slice(0, 3)));
ok('分时读数：上午/下午均值…（长文案不截断，和 Tk 一样溢出画布）',
  mops.some(o => o.op === 'text' && o.s.indexOf('上午均值 ') === 0 &&
    o.s.includes('横轴 09:30-11:30/13:00-15:00 连续 240 分钟（午休不占位）') &&
    o.s.includes('昨收 1000.00（来源：本机日线）')));
ok('分时昨收(0%) 轴 + 高/低标注',
  mops.some(o => o.op === 'text' && o.s === '昨收 0%') &&
  mops.some(o => o.op === 'text' && /^高 /.test(o.s)) &&
  mops.some(o => o.op === 'text' && /^低 /.test(o.s)));
ok('分时量能柱用 #7a5a2a/#2f6b52',
  mops.some(o => o.op === 'fillRect' && (o.fill === '#7a5a2a' || o.fill === '#2f6b52')));
// 取不到的板块 → 空态文案（上图）
P.tblTrend.select('concept|短剧游戏', false);
await settle();
ok('分时空态文案照 Python:1425（画在上图 #cvMinute；行业档指数码是 881xxx，一并写进去）',
  document.querySelector('#cvMinute').ops.some(o => o.op === 'text' &&
    o.s === '这个板块的分时取不到（无 880xxx/881xxx 代码 / 非交易日 / 站点不通）'));
ok('同一时刻日K仍在下图（不再需要切「看=日K」）',
  document.querySelector('#cvDay').ops.some(o => o.op === 'text' &&
    o.s.indexOf('今日该板块涨停') === 0),
  JSON.stringify(document.querySelector('#cvDay').ops.filter(o => o.op === 'text').slice(-2)));
// 叠加对比全部：两张图各自叠加（日K叠加在下图、分时叠加在上图）
const ovCalls = callsOf('BlockTrend').length;
const ov = document.querySelector('#trOverlay');
ov.checked = true; ov.onchange();                                         // 勾选只重画
let cops = document.querySelector('#cvDay').ops;
ok('日K叠加标题（这一页三档共用：概念→板块，6 行都在）',
  cops.some(o => o.op === 'text' &&
    o.s === '板块叠加对比（归一化到首日=0%，6 个板块，按区间涨幅排序）'),
  JSON.stringify(cops.filter(o => o.op === 'text').slice(-3)));
ok('日K叠加图例「%s %+0.1f%%(%d只)」给的是板块名（不是 kind|name）',
  cops.some(o => o.op === 'text' && /^[^ ]+ [-+]\d+\.\d%\(\d+只\)$/.test(o.s)) &&
  cops.filter(o => o.op === 'text' && /\(\d+只\)$/.test(o.s)).every(o => o.s.indexOf('|') < 0),
  JSON.stringify(cops.filter(o => o.op === 'text' && o.s.includes('只)')).slice(0, 3)));
eq('勾选叠加也不重取日K', callsOf('BlockTrend').length, ovCalls);
ok('日K叠加：选中那条线加粗到 2.6（sel 传的是 key；这一行 wire 里没带 key → 现拼 kind|name 也能认上）',
  cops.filter(o => o.op === 'path').some(o => o.w === 2.6),
  JSON.stringify(cops.filter(o => o.op === 'path').map(o => o.w).slice(0, 8)));
await settle(8);
const mops2 = document.querySelector('#cvMinute').ops;
ok('分时叠加标题照 Python:1565',
  mops2.some(o => o.op === 'text' &&
    /^板块分时叠加（相对各自昨收的涨幅%，\d+ 个板块，按收盘涨幅排序）$/.test(o.s)),
  JSON.stringify(mops2.filter(o => o.op === 'text').slice(-3)));
ok('分时叠加图例「%s %+0.2f%%(%d只)」给的是板块名（不是缓存键 kind|name）',
  mops2.some(o => o.op === 'text' && /^[^ ]+ [-+]\d+\.\d\d%\(\d+只\)$/.test(o.s)) &&
  mops2.filter(o => o.op === 'text' && /\(\d+只\)$/.test(o.s)).every(o => o.s.indexOf('|') < 0),
  JSON.stringify(mops2.filter(o => o.op === 'text' && o.s.includes('只)')).slice(0, 3)));
ok('叠加按板块各自昨收归一 → 每个板块各调一次 BlockMinute（六行 = 六次）',
  callsOf('BlockMinute').length >= 6, 'calls=' + callsOf('BlockMinute').length);
// 同名跨档：两行 聚氨酯 各自取自己的分时（档不一样，缓存也不一样）
const indCalls = (STUB.__args.minCalls || []).filter(c => c.name === '聚氨酯');
ok('同名跨档各取各的：聚氨酯 出现 concept 与 industry 两种档、key 也两条',
  indCalls.some(c => c.kind === 'concept') && indCalls.some(c => c.kind === 'industry') &&
  Object.keys(P.TR.mins).filter(k => /聚氨酯$/.test(k)).length === 2,
  JSON.stringify({ calls: indCalls.map(c => c.name + '@' + c.kind), keys: Object.keys(P.TR.mins) }));

/* ---- 双击联动：热度 → 走势并选中**同一档的同一个板块**（jump_trend:1330） ---- */
const conceptRadio = document.__RADIOS.hotKind[0];
conceptRadio.checked = true; styleRadio.checked = false; industryRadio.checked = false;
conceptRadio.onchange();                                          // 切回概念榜
P.HOT.data.concept = HOT_CONCEPT; P.HOT.data.industry = HOT_INDUSTRY;   // 闸门那两轮把榜裁短了，这里补回整榜
P.renderHot();
P.TR.rows = []; P.TR.mins = {}; P.tblTrend.setAll([]); P.tblTrend.selKey = null;
P.selectTab('heat');
const beforeJump = callsOf('BlockTrend').length;
// 「聚氨酯」是概念档与行业档共用的名字：先按概念档跳，选中必须是 concept|聚氨酯
const rowConceptPoly = P.tblHot.rows().findIndex(r => r.name === '聚氨酯');
P.tblHot.tb.children[rowConceptPoly].dblclick();
eq('双击 → 切到板块走势页（页签文字改了，data-tab 仍是 trend）', document.__TABS.filter(b => b.classList.contains('on')).map(b => b.dataset.tab).join(','), 'trend');
eq('该页还没取数 → 先取数（jump_trend:1338）', callsOf('BlockTrend').length, beforeJump + 1);
await settle();
eq('双击（概念档）→ 走势页按 concept|聚氨酯 选中', P.tblTrend.selKey, 'concept|聚氨酯');
eq('选中行的 name 是板块名（不是 kind|name）', P.tblTrend.selected() && P.tblTrend.selected().name, '聚氨酯');
// 同一个名字、换一档再跳：必须选到行业档那一行（只按 name 选就会停在概念档那行上）
P.selectTab('heat');
industryRadio.checked = true; conceptRadio.checked = false; industryRadio.onchange();   // 行业榜
const rowIndPoly = P.tblHot.rows().findIndex(r => r.name === '聚氨酯');
const beforeIndJump = callsOf('BlockTrend').length;
P.tblHot.tb.children[rowIndPoly].dblclick();
eq('行业档双击也能跳（三档都能跳）', document.__TABS.filter(b => b.classList.contains('on')).map(b => b.dataset.tab).join(','), 'trend');
eq('走势页已有数据 → 这一跳不再取数', callsOf('BlockTrend').length, beforeIndJump);
eq('双击（行业档）→ 走势页按 industry|聚氨酯 选中（不是同名那行概念）', P.tblTrend.selKey, 'industry|聚氨酯');
ok('跳过去之后右图跟着这一行（标题里的指数码是 881xxx）',
  document.querySelector('#chartTitle').textContent === '板块指数 881056 聚氨酯',
  'chartTitle=' + document.querySelector('#chartTitle').textContent);
// 短剧游戏那条老断言（只有概念榜里有它）照旧能跳
P.selectTab('heat');
conceptRadio.checked = true; industryRadio.checked = false; conceptRadio.onchange();
const rowOfName = P.tblHot.rows().findIndex(r => r.name === '短剧游戏');
P.tblHot.tb.children[rowOfName].dblclick();
await settle();
eq('双击 → 走势页选中同名板块（concept|短剧游戏）', P.tblTrend.selected() && P.tblTrend.selected().name, '短剧游戏');
ok('热度页导出 CSV 的文件名带档名（heat_<日期>_<kind>.csv）',
  /a\.download = \(M\.tab === 'heat' \? 'heat_' \+ HOT\.kind : \(M\.tab \|\| 'zt'\)\) \+ '_' \+ ymdToday\(\) \+ '\.csv';/.test(app));

/* ---- 2026-11-28 按要求：右侧的股票分时/日K 只在「涨停列表」和「板块走势」两页显示 ---- */
{
  const sideEl = document.querySelector('#side');
  const hidden = () => sideEl.classList.contains('hide');
  const go = t => { P.selectTab(t); return hidden(); };
  ok('晋级率曲线页：右侧分时/日K 隐藏', go('promo'));
  ok('板块热度页：右侧隐藏', go('heat'));
  ok('周期相位页：右侧隐藏', go('phase'));
  ok('辨识度·信号页：右侧隐藏', go('ident'));
  ok('情绪温度页：右侧隐藏', go('temp'));
  ok('事件流页：右侧隐藏', go('events'));
  ok('日志页：右侧隐藏', go('logs'));
  ok('板块走势页：右侧显示（分时+日K 跟左侧选中的板块指数联动）', !go('trend'));
  ok('涨停列表页：右侧显示（个股分时+日K）', !go('rows'));
  ok('CSS 里有 #side.hide{display:none}（旧的 .split 规则也一并删了）',
    css.includes('#side.hide{display:none}') && !css.includes('.split{') && !css.includes('.split>'));
  ok('phase 页不再顺手去取图表（右侧都隐藏了）', !/tab === 'phase' \|\| tab === 'rows'/.test(app));
  ok('板块走势页不蹭个股的 ChartMinute/ChartDay（loadCharts 与 renderCharts 都会让路）',
    /function loadCharts\([\s\S]{0,200}M\.tab === 'trend'/.test(app) &&
    /function renderCharts\(\)[\s\S]{0,200}M\.tab === 'trend'/.test(app));
}

/* ---- 别的页不受影响 ---- */
ok('情绪温度仍走 tempAvg（没被顺手改）', /ZTChart\.tempAvg\(/.test(app));
ok('周期相位表仍在（phase 页没动）', idx.includes('id="tblPhase"') && /tblPhase\.setAll/.test(app));
eq('BlockTrend 只在一个地方调（reloadTrend），右侧联动没蹭它',
  (app.match(/call\('BlockTrend'/g) || []).length, 1);
ok('右侧联动仍走 ChartMinute / ChartDay',
  /call\('ChartMinute'/.test(app) && /call\('ChartDay'/.test(app));

console.log('\n结果：' + pass + ' 通过 / ' + fail + ' 失败');
process.exit(fail ? 1 : 0);
