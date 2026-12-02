/* app.js —— 界面控制器（对应 zt_gui.py 的主循环 + 8 个页签 + 联动图表）
 *
 * 数据流（推送式）：
 *   Go 每轮扫描 → hub → {rows:delta | status | alert:seal | cycle:snapshot | log:line}
 *   前端：事件只写 model，不直接改 DOM；DOM 每 RENDER_TICK_MS(1000ms) 渲一次（增量 diff）。
 *   window.runtime 不可用时自动切 Pull(cursor) 长轮询兜底。
 */
(function () {
  'use strict';

  var RENDER_TICK_MS = 1000;   // 与 zt_gui 的 RENDER_TICK_MS 一致
  var MINUTE_TTL = 5000;       // 分时 5 秒
  var KLINE_TTL = 30000;       // 日K 30 秒
  var CYCLE_EVERY = 300000;    // 周期 5 分钟
  var MAX_LOG = 5000;

  var $ = function (s) { return document.querySelector(s); };
  function esc(s) {
    return String(s === null || s === undefined ? '' : s)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
  }
  function num(v) { return typeof v === 'number' && isFinite(v) ? v : null; }
  function f2(v) { var n = num(v); return n === null ? '-' : n.toFixed(2); }
  function wan(v) {
    var n = num(v);
    if (n === null) return '-';
    if (Math.abs(n) >= 1e8) return (n / 1e8).toFixed(2) + '亿';
    if (Math.abs(n) >= 1e4) return (n / 1e4).toFixed(0) + '万';
    return String(Math.round(n));
  }
  function pct(v, sign) {
    var n = num(v);
    if (n === null) return '-';
    return (sign && n > 0 ? '+' : '') + n.toFixed(2) + '%';
  }

  /* ---------------- Go 绑定 ---------------- */
  var G = null;
  function go() {
    if (G) return G;
    try { G = (window.go && window.go.api && window.go.api.App) || null; } catch (e) { G = null; }
    return G;
  }
  function call(name) {
    var g = go();
    if (!g || typeof g[name] !== 'function') {
      return Promise.resolve(null);
    }
    var args = Array.prototype.slice.call(arguments, 1);
    return new Promise(function (res) {
      try {
        var p = g[name].apply(g, args);
        if (p && p.then) p.then(function (v) { res(v === undefined ? null : v); },
                                 function (e) { res({ __err: String(e) }); });
        else res(p);
      } catch (e) { res({ __err: String(e) }); }
    });
  }

  /* ================================================================
   * P2b：界面口径绑定（Go 的 internal/present 是显示口径的唯一来源）
   *
   * 规矩（写在这儿，改前端时别绕过）：
   *   - 界面每处口径都问 Go 一次，**批量、低频**：一张表一次 ViewCells、
   *     一轮一次 PromoText、状态变了才 StatusBits、取数完成才 TrendView/IdentCards/
   *    EventRows，绝不逐格调；
   *   - **同步先用本地副本出结果**（下面标了「兜底副本（P2b）」的那批函数），
   *     绑定没注入 / 报错 / 超时都退回副本，界面不白屏；
   *   - Go 的答案回来后再覆盖：两边逐字符串一致时 DOM diff 不动（零抖动），
   *     不一致时以 Go 为准，说明 JS 副本过期了 —— 由 tools_test\present_parity.mjs 钉着。
   *   - 排序 / 过滤 / CSV / 行签名**仍用原始字段**（table.js 的语义），绑定只管「显示成什么」。
   * ================================================================ */
  var WIRE_TIMEOUT_MS = 1200;    // 绑定应答超时：超了就继续用本地副本，界面不等后端

  function hasBinding(name) {
    var g = go();
    return !!(g && typeof g[name] === 'function');
  }
  // wireCall：永不 reject；绑定不在 / 抛异常 / 超时都回 null（调用处用 wireOk 判）
  function wireCall(name, args) {
    var g = go();
    if (!g || typeof g[name] !== 'function') return Promise.resolve(null);
    return new Promise(function (res) {
      var done = false;
      var timer = setTimeout(function () { if (!done) { done = true; res(null); } }, WIRE_TIMEOUT_MS);
      var p = null;
      try { p = g[name].apply(g, args || []); }
      catch (e) { done = true; clearTimeout(timer); res({ __err: String(e) }); return; }
      if (!p || !p.then) { done = true; clearTimeout(timer); res(p === undefined ? null : p); return; }
      p.then(function (v) { if (!done) { done = true; clearTimeout(timer); res(v === undefined ? null : v); } },
             function (e) { if (!done) { done = true; clearTimeout(timer); res({ __err: String(e) }); } });
    });
  }
  function wireOk(v) { return v !== null && v !== undefined && !v.__err; }

  /* ---------------- model ---------------- */
  var M = {
    rows: [], rowById: new Map(), order: [],
    status: {}, cycle: null, events: [], logs: [],
    sel: null, selKind: null,     // 选中：stock 行 或 concept 行
    lastCycleAt: 0, seq: 0, dirty: true,
    lastEvAt: 0,           // 最后一次收到带序号事件的时刻；用于「事件通道哑了就转 Pull」
    tab: 'rows',
    filter: ''
  };
  var CH = { minute: { at: 0, data: null }, day: { at: 0, data: null }, seq: 0, seqMin: 0, seqDay: 0 };

  /* ---------------- 自检：让界面能把问题说回后端（进 ztgui.log + 日志页） ---------------- */
  window.__ztDiag = function () {
    return JSON.stringify({
      go: !!(window.go && window.go.api && window.go.api.App),
      runtime: !!(window.runtime && window.runtime.EventsOn),
      rows: M.rows.length, order: M.order.length, seq: M.seq, cursor: cursor,
      usePull: usePull, pullBusy: pullBusy, evAgoMs: Math.round(Date.now() - M.lastEvAt),
      running: !!(M.status && M.status.running), cycle: !!(M.cycle && M.cycle.rows),
      events: M.events.length, logs: M.logs.length, tab: M.tab,
      domTr: document.querySelectorAll('tbody tr').length,
      tRows: (window.__ztDbg && window.__ztDbg.tblRows) ? {
        nodes: window.__ztDbg.tblRows.nodes.size,
        data: window.__ztDbg.tblRows.data.size,
        tbKids: window.__ztDbg.tblRows.tb.childNodes.length,
        table: !!window.__ztDbg.tblRows.table,
        cols: window.__ztDbg.tblRows.cols.length,
        key: window.__ztDbg.tblRows.key,
        filtered: window.__ztDbg.tblRows.filter ? 1 : 0
      } : 'no tblRows',
      logsTail: M.logs.slice(-5)
    });
  };
  window.addEventListener('error', function (e) {
    try {
      call('Log', 'err', 'JS ' + (e.message || 'error') + ' @' + (e.filename || '?') + ':' + (e.lineno || 0));
    } catch (_) { /* 再炸也别把自己带沟里 */ }
  });
  // promise 里的异常不会触发 window.onerror —— 这次就是被它藏起来的
  window.addEventListener('unhandledrejection', function (e) {
    var r = e && e.reason;
    try { call('Log', 'err', 'promise ' + (r && r.message ? r.message : String(r))); } catch (_) {}
  });
  var renderSentinel = false;   // 「模型有行但表格没渲染」只报一次

  /* ================================================================
   * 兜底副本（P2b）：绑定接通稳定后删；present 有对应用例钉着两边一致
   *
   * 下面这一整块是 goapp\internal\present（table.go / sem.go / text.go / fmt.go）的 JS 镜像。
   * 它只在「绑定没注入 / 调用失败 / 超时」时兜底，正常情况下界面吃的是绑定回来的值。
   * 每条都注明了抄 present 的哪个函数，改这里必须同时改 present（否则
   * tools_test\present_parity.mjs 会红），别把口径逻辑重新写散。
   * ================================================================ */

  // ztColCls = present.colCls / table.js `_colCls`（num/右对齐 → num，居中 → ctr，再拼 cls）
  function ztColCls(c) {
    var cn = '';
    if (c.num || c.align === 'right') cn += 'num ';
    if (c.align === 'center') cn += 'ctr ';
    if (c.cls) cn += c.cls;
    return cn.trim();
  }
  // ztTruthy = present.truthy（字符串 "0"/"false"/"" 都算假，数字看是不是 0）
  function ztTruthy(v) {
    if (v === null || v === undefined) return false;
    if (typeof v === 'boolean') return v;
    if (typeof v === 'string') return v !== '' && v !== '0' && v !== 'false';
    return num(v) !== null;
  }
  // ztStr = present.Str（缺值给空串，不是 "undefined"）
  function ztStr(v) { return (v === null || v === undefined) ? '' : String(v); }
  // ztNum0 = present.orNum(v, 0)（JS 里 `(v || 0)` 的算术口径）
  function ztNum0(v) { var n = num(v); return n === null ? 0 : n; }
  // orStr = present.orStr（取不到 / 空串都给默认值）；orStr2 = present.orStr2（a || b）
  function orStr(v, def) { var s = ztStr(v); return s === '' ? def : s; }
  function orStr2(a, b) { return ztStr(a) !== '' ? a : b; }
  // ztDefFmt = table.js `defFmt` / present.DefFmt（这三张表没有列用 dec，所以不接 dec）
  function ztDefFmt(v) {
    if (v === null || v === undefined || v === '') return '-';
    if (typeof v === 'number') {
      if (Math.abs(v) >= 10000) return Math.round(v).toLocaleString('en-US');
      return String(Math.round(v * 100) / 100);
    }
    return String(v);
  }
  // ztRoundInt = present.RoundIntStr（相位表「强度」列）
  function ztRoundInt(v) { var n = num(v); return n === null ? '-' : String(Math.round(n)); }

  // statusOpened / statusText = present.openedBefore + present.StatusLabel（002614 那次的文案口径：
  // 「今天到底封住过没有」决定是 炸板/跌回 还是 触板/触板回落）。status 字段本身只有
  // sealed/touch/fall 三个值（与 Python 一致），这里改的只是显示文案。
  function statusOpened(r) {
    return num(r.open_times) > 0 || num(r.tick_opens) > 0 || (!!r.first_seal && r.first_seal !== '-');
  }
  function statusText(v, r) {
    var opened = statusOpened(r);
    if (v === 'sealed') return '封板';
    if (v === 'touch') return opened ? '炸板' : '触板';
    if (v === 'fall') return opened ? '跌回' : '触板回落';
    return v || '-';
  }
  // pctCls = present.PctClass（现价/涨幅列的 up/down）
  function pctCls(v) { var n = num(v); return n === null ? '' : (n > 0 ? 'up' : n < 0 ? 'down' : ''); }
  // rowCls = present.RowClass（整行按状态着色，只有涨停列表用）
  function rowCls(r) {
    var s = r && r.status;
    return s === 'sealed' ? 'rk-sealed' : (s === 'touch' ? 'rk-touch' : 'rk-fall');
  }
  // ztTitleOf = table.js `_titleOf` / present.titleOf（显式 titleOf 优先，wrap 列给本列全文）
  function ztTitleOf(c, r, v) {
    if (c.titleOf) { var x = c.titleOf(r); return (x === null || x === undefined) ? '' : String(x); }
    if (c.cls && String(c.cls).indexOf('wrap') >= 0) return (v === null || v === undefined) ? '' : String(v);
    return '';
  }

  // ztKindLabel = present.KindLabel：板块口径码 → 中文。
  // 未知码**原样显示**（至少说实话，别把它静默变成「概念」——2026-12-02 加行业档之前，
  // 「非 style 即 concept」就是这么把行业榜顶成概念榜的），空给 '-'。
  function ztKindLabel(code) {
    if (code === 'concept') return '概念';
    if (code === 'style') return '风格';
    if (code === 'industry') return '行业';
    if (code === '') return '-';
    return code;
  }

  /* ztCell = present.Grid.Cell：一格的中性显示意图 {text,class,title,mark,empty}。
   * HTML（<span class=badge>…）不在这儿，在 paintCell —— 换 UI 时只有 paintCell 要重写。
   * 注意：语义列取的是**列值 v**（调用方给的就是 r[c.k]），present 取的是 r["status"] 这类字段名；
   * 表格里两者恒等（列值就是按列名取的），自检直接调 col.html(v, r) 时才看得出差别。 */
  function ztCell(c, r, v) {
    if (v === undefined) v = r[c.k];
    var d = { text: '', class: '', title: '', mark: '', empty: false };
    var vc = '';
    switch (c.sem || '') {
      case 'status': d.mark = statusCls({ status: v }); d.text = statusText(v, r); break;
      case 'price': d.text = f2(v); vc = pctCls(r.chg_pct); break;   // 现价着色看的是涨幅
      case 'chg': d.text = pct(v, true); vc = pctCls(v); break;
      case 'divergent': if (ztTruthy(v)) { d.mark = '!'; d.text = '!'; } else { d.empty = true; } break;
      case 'reason':
        d.text = ztStr(v);
        if (ztStr(r.qtext) !== '') d.title = d.text + ' ｜ ' + ztStr(r.qtext);
        break;
      case 'phase': d.mark = ztStr(v); d.text = ztStr(v); break;
      case 'kind': d.text = ztKindLabel(ztStr(v)); break;   // 走势表「类型」列：口径码→人话（present.KindLabel）
      case 'heat': {
        // 走势表「今日%」（present 的 Sem:"heat"，2026-12-01 加的；JS 这份副本当时没跟上，
        // 直到 present_parity 把 class 差异打出来：Go 给 "num up"、这边只给 "num"）。
        // 这一层的口径只有两件事：文本照旧（值多半已经是 trendRows 里 PYSIGN 过的带符号串，
        // 不再二次格式化）、class 给方向；送进来的是**数**就补成同样的带符号口径；空/缺给 '-' 且不给方向。
        if (v === null || v === undefined) { d.text = '-'; break; }
        var hn = num(v);                                   // 严格：只有真数才当数（present.Num）
        if (hn !== null) { d.text = PYSIGN(hn, 2); vc = pctCls(hn); break; }
        var hs = ztStr(v);
        if (hs === '') { d.text = '-'; break; }
        d.text = hs;
        var cn = Number(hs);                               // present.Coerce：数字串认成数，认不出就不给方向
        if (!isNaN(cn) && isFinite(cn)) vc = pctCls(cn);
        break;
      }
      case 'wan': d.text = wan(v); break;
      case 'f2': d.text = f2(v); break;
      case 'pct': d.text = pct(v, true); break;    // 相位表的 chg/chg5/dd5 没有 up/down 着色
      case 'round': d.text = ztRoundInt(v); break;
      case 'raw': d.text = ztStr(v); break;        // 热度表 codes：空值显示空串而不是 '-'
      default: d.text = ztDefFmt(v);
    }
    d.class = (ztColCls(c) + ' ' + vc).trim();
    if (!d.title) d.title = ztTitleOf(c, r, v);
    return d;
  }

  /* paintCell：中性意图 → 今天这套 DOM（类名、<span> 结构一字没改，CSS 照旧） */
  function paintCell(c, d) {
    var s = c.sem || '';
    if (s === 'status') return '<span class="' + esc(d.mark) + '">' + esc(d.text) + '</span>';
    if (s === 'phase') return '<span class="badge ' + esc(d.mark) + '">' + esc(d.text) + '</span>';
    if (s === 'divergent') return d.empty ? '' : '<span class="divmk">' + esc(d.text) + '</span>';
    if (s === 'reason') return '<span title="' + esc(d.title) + '">' + esc(d.text) + '</span>';
    if (s === 'price' || s === 'chg') {
      // 非数 → 裸 '-'（今天的写法），有值才套 up/down 的着色 span
      if (d.text === '-') return '-';
      return '<span class="' + esc(ztValueCls(c, d)) + '">' + esc(d.text) + '</span>';
    }
    return esc(d.text);
  }
  // ztValueCls：从合并好的 class 里摘掉「列自带的类」，剩下的就是值着色（up/down）
  function ztValueCls(c, d) {
    var own = ' ' + ztColCls(c) + ' ', out = [];
    String(d.class || '').split(/\s+/).forEach(function (t) {
      if (t && own.indexOf(' ' + t + ' ') < 0) out.push(t);
    });
    return out.join(' ');
  }
  // shellHTML：列定义里的薄壳。r.__d 有就用（Go 或本地副本都塞这儿），没有就现算一份副本。
  // 之所以挂在 html: 上，是因为自检会绕过表格直接调 col.html(v, r)（frontend_check.mjs:697-706）。
  function shellHTML(v, r) {
    var c = this, i = c.__i;
    var d = (i >= 0 && r && r.__d && r.__d.cells) ? r.__d.cells[i] : null;
    if (!d || typeof d.text !== 'string') d = ztCell(c, r, v);   // 兜底副本（P2b）
    return paintCell(c, d);
  }

  /* ztRowDesc = present 的 gridCells（key + 整行 class + 详情句 + 逐格）。
   * 列顺序 = ZT_COLS[table] 的顺序，与 ViewColumns(table) 一致。 */
  function ztRowDesc(table, r) {
    var t = ZT_TABLES[table], cells = [];
    for (var i = 0; i < t.cols.length; i++) cells.push(ztCell(t.cols[i], r));
    var k = r[t.key];
    return {
      key: String(k === null || k === undefined ? '' : k),   // table.js 的 String(r[key]) 口径
      row_class: table === 'row' ? rowCls(r) : '',            // 只有涨停表有整行状态底色
      side_info: sideText(t.side, r),                        // 只有 row/phase 会驱动详情区
      cells: cells
    };
  }
  // localDescs：同步挂本地副本（绑定不通也不白屏）
  function localDescs(table, rows) {
    if (!rows || !ZT_TABLES[table]) return rows || [];
    for (var i = 0; i < rows.length; i++) {
      if (rows[i]) rows[i].__d = ztRowDesc(table, rows[i]);
    }
    return rows;
  }

  /* wireCells：一次渲染最多一张表一次。绑定回的是**与入参 1:1 的行**（不排序不过滤），
   * 按下标覆盖 __d，再让表格只重写这些行的单元格（sig/顺序/选中/滚动照旧用原始字段）。
   * 为什么不「只在行数变化时调」：rows:delta 里内容变了但行数没变的行是最常见的一档，
   * 那种时候不覆盖就等于让 JS 副本长期当口径 —— 所以按「每次数据到手」调一次，
   * 并用每表一个 req 计数器做竞态守卫（与 CH.seqMin / PROMO.req 同一种写法）。 */
  var WREQ = { row: 0, phase: 0, hot: 0, trend: 0, event: 0 };
  function wireCells(table, rows) {
    if (!rows || !rows.length || !ZT_TABLES[table]) return;
    // 先问 Go 再挂副本：这样回灌给后端的 payload 不带 __d（少一半字节）
    if (!hasBinding('ViewCells')) { localDescs(table, rows); return; }
    wireCheckColumns();                     // 绑定第一次可用时顺手做一次列定义对账（只跑一次）
    var my = ++WREQ[table];
    var ncol = ZT_TABLES[table].cols.length;
    wireCall('ViewCells', [table, rows]).then(function (out) {
      if (my !== WREQ[table]) return;                       // 期间又推了一轮：这份应答过期
      if (!Array.isArray(out) || out.length !== rows.length) { localDescs(table, rows); return; }
      for (var j = 0; j < out.length; j++) {
        var d = out[j];
        if (!d || !Array.isArray(d.cells) || d.cells.length !== ncol) {
          localDescs(table, rows);                          // 形状不对：整份丢掉，继续用副本
          return;
        }
      }
      for (var i = 0; i < rows.length; i++) rows[i].__d = out[i];
      ZT_TABLES[table].t.refreshCells(rows);                // 只重写单元格，别碰别的
    });
  }

  // 五张表的注册表：列定义 + 主键 + 详情区口径 + Table 实例（表格实例晚点填进来）
  // trend 的主键 2026-12-02 从 'name' 换成 'key'（= kind + '|' + name，见 api.TrendRowKey）：
  // 这一页的行集合是概念/风格/行业三档热度榜各前 25 合并，name **不再唯一** ——
  // 三级口径下实测「聚氨酯」「跨境电商」「燃料电池」同时是概念板块名和行业板块名（改二级后实测同名 0 个），
  // 用 name 当主键时两张表里同名的两行会互相顶掉（Table.data/order 按 key 索引，
  // 后写入的那行覆盖前一行，选中/增量刷新都会串到另一档上去）。
  var ZT_TABLES = {
    row: { cols: null, key: 'code', side: 'stock', t: null },
    phase: { cols: null, key: 'concept', side: 'concept', t: null },
    hot: { cols: null, key: 'name', side: '', t: null },
    trend: { cols: null, key: 'key', side: '', t: null },
    event: { cols: null, key: '__k', side: '', t: null }
  };
  function regCols(table, cols) {
    for (var i = 0; i < cols.length; i++) cols[i].__i = i;
    ZT_TABLES[table].cols = cols;
    return cols;
  }

  /* ---------------- 表格 ---------------- */
  var statusCls = function (r) { return r.status === 'sealed' ? 'sealed' : (r.status === 'touch' ? 'touch' : 'fall'); };
  // 列定义 = 显示口径的一部分：sem 与 present.RowColumns() 的 Sem 一一对应，
  // 单元格的文本/类名/title 一律走 shellHTML（吃 r.__d，即 ViewCells 回来的值；兜底副本现算）。
  var rowCols = regCols('row', [
    { k: 'code', t: '代码', w: '78px', cls: 'mono', html: shellHTML },
    { k: 'name', t: '名称', w: '92px', html: shellHTML },
    // 状态列文案按「封住过没有」区分（002614 那次：既无首封也无末封 → 触板，不是炸板），
    // 规则在 statusText / present.StatusLabel，徽章类名在 statusCls / present.StatusClass。
    { k: 'status', t: '状态', w: '76px', sem: 'status', html: shellHTML },
    { k: 'first_seal', t: '首封', w: '82px', cls: 'mono', html: shellHTML },
    { k: 'last_seal', t: '末封', w: '82px', cls: 'mono', html: shellHTML },
    // 「开板」列已按要求删除（poll 口径的计数噪声大），只留逐笔口径这一列
    { k: 'tick_opens', t: '开板(逐笔)', w: '78px', num: true, html: shellHTML },
    { k: 'board_type', t: '板型', w: '66px', html: shellHTML },
    { k: 'lianban', t: '连板', w: '52px', num: true, html: shellHTML },
    { k: 'n_day_n_board', t: 'N天M板', w: '78px', html: shellHTML },
    { k: 'price', t: '现价', w: '72px', num: true, sem: 'price', html: shellHTML },
    { k: 'chg_pct', t: '涨幅%', w: '72px', num: true, sem: 'chg', html: shellHTML },
    { k: 'seal_amount', t: '封单金额', w: '96px', num: true, sem: 'wan', html: shellHTML },
    { k: 'seal_pct_floatmv', t: '封成比%', w: '78px', num: true, sem: 'f2', html: shellHTML },
    { k: 'turnover_pct', t: '换手%', w: '70px', num: true, sem: 'f2', html: shellHTML },
    { k: 'float_mv', t: '流通市值', w: '96px', num: true, sem: 'wan', html: shellHTML },
    // 长文本两列：一行装不下就省略号（行高恒定，低分辨率不再把行拉高）。
    // 概念列显示「最热概念」（带当日涨停家数，短、信息量更大），完整清单挂到悬浮 title；
    // 风格列同理（title = 全部风格）。数据字段一个都没少，41 列 CSV 与对拍不受影响。
    {
      k: 'concept_hot', t: '最热概念', w: '230px', cls: 'wrap', html: shellHTML,
      titleOf: function (r) { return r.concept_blocks_full; }
    },
    {
      k: 'style_blocks', t: '所属风格板块', w: '190px', cls: 'wrap', html: shellHTML,
      titleOf: function (r) { return r.style_blocks_full; }
    }
    // 「首封来源」「观察时间」两列已按要求取消（后端字段仍在，CSV/对拍不受影响）
  ]);
  var tblRows = new Table('#tblRows', rowCols, {
    key: 'code', followSel: true,
    // 整行按状态着色：封死涨停（红底 + 红色左条）/ 触板未封（琥珀）/ 炸板未回封（灰蓝）
    rowClass: function (r) { return (r && r.__d && r.__d.row_class) || rowCls(r); },
    filter: function (r) { return matchF([r.code, r.name, r.concept_blocks, r.style_blocks]); },
    onSelect: function (r) { if (r) { M.sel = r.code; M.selKind = 'stock'; M.selRow = r; loadCharts(true); showSideInfo(r); } }
  });

  var phaseCols = regCols('phase', [
    { k: 'concept', t: '概念', w: '130px', html: shellHTML },
    { k: 'index', t: '指数', w: '72px', cls: 'mono dim', html: shellHTML },
    { k: 'phase', t: '相位', w: '86px', sem: 'phase', html: shellHTML },
    { k: 'strength', t: '强度', w: '62px', num: true, sem: 'round', html: shellHTML },
    { k: 'days_in_phase', t: '天数', w: '54px', num: true, html: shellHTML },
    { k: 'zt_n', t: '涨停', w: '54px', num: true, html: shellHTML },
    { k: 'lb_max', t: '最高板', w: '62px', num: true, html: shellHTML },
    { k: 'up_ratio', t: '宽度%', w: '68px', num: true, sem: 'f2', html: shellHTML },
    { k: 'zt_density', t: '密度%', w: '66px', num: true, sem: 'f2', html: shellHTML },
    { k: 'divergent', t: '背离', w: '48px', sem: 'divergent', html: shellHTML },
    { k: 'chg', t: '今日%', w: '70px', num: true, sem: 'pct', html: shellHTML },
    { k: 'chg5', t: '5日%', w: '70px', num: true, sem: 'pct', html: shellHTML },
    { k: 'dd5', t: '回撤%', w: '70px', num: true, sem: 'pct', html: shellHTML },
    { k: 'vol_ratio', t: '量比', w: '62px', num: true, sem: 'f2', html: shellHTML },
    { k: 'broken', t: '断板率%', w: '74px', num: true, sem: 'f2', html: shellHTML },
    { k: 'qscore', t: '承接分', w: '66px', num: true, html: shellHTML },
    { k: 'leader_name', t: '龙头', w: '92px', html: shellHTML },
    { k: 'members', t: '成分', w: '58px', num: true, html: shellHTML },
    { k: 'reason', t: '判定理由', w: '320px', cls: 'wrap', sem: 'reason', html: shellHTML }
  ]);
  var tblPhase = new Table('#tblPhase', phaseCols, {
    key: 'concept', followSel: true,
    filter: function (r) { return matchF([r.concept, r.phase, r.leader, r.leader_name]); },
    onSelect: function (r) {
      if (!r) return;
      M.sel = r.concept; M.selKind = 'concept'; M.selIdx = r.index;
      loadCharts(true, r);
      showSideInfo(r);
    }
  });

  var evCols = regCols('event', [
    { k: 'time', t: '时间', w: '92px', cls: 'mono', html: shellHTML },
    { k: 'code', t: '代码', w: '82px', cls: 'mono', html: shellHTML },
    { k: 'name', t: '名称', w: '100px', html: shellHTML },
    { k: 'event', t: '事件', w: '96px', html: shellHTML },
    { k: 'price', t: '价格', w: '80px', num: true, sem: 'f2', html: shellHTML },
    { k: 'seal_amount', t: '封单', w: '110px', num: true, sem: 'wan', html: shellHTML },
    { k: 'note', t: '备注', w: '300px', cls: 'wrap', html: shellHTML }
  ]);
  var tblEvents = new Table('#tblEvents', evCols, { key: '__k' });

  // 自检用：控制台里 __ztDbg.tblRows.count() / nodes.size 能直接看到表格内部状态
  window.__ztDbg = { M: M, tblRows: tblRows, tblPhase: tblPhase, tblEvents: tblEvents, CH: CH };
  // 表格实例进注册表：绑定回来的 __d 要靠它只重写单元格（不碰顺序/选中/滚动）
  ZT_TABLES.row.t = tblRows; ZT_TABLES.phase.t = tblPhase; ZT_TABLES.event.t = tblEvents;

  function matchF(fields) {
    if (!M.filter) return true;
    var f = M.filter.toLowerCase();
    for (var i = 0; i < fields.length; i++) {
      if (fields[i] && String(fields[i]).toLowerCase().indexOf(f) >= 0) return true;
    }
    return false;
  }

  /* ---------------- 事件接入 ---------------- */
  var usePull = false, cursor = 0, pullBusy = false;
  function onEvent(ev) {
    if (!ev) return;
    var name = ev.name, p = ev.payload;
    M.lastEvAt = Date.now();
    if (ev.seq) { if (ev.seq <= M.seq) return; M.seq = ev.seq; cursor = ev.seq; }
    if (name === 'rows:delta') {
      M.rowsUp = (p && p.upsert) || [];
      if (p && p.order) M.order = p.order;
      mergeRows(M.rowsUp, p.order);
      M.dirty = true;
    } else if (name === 'rows:full') {
      setRows((p && p.rows) || []);
      M.dirty = true;
    } else if (name === 'status') { M.status = p || {}; M.dirty = true; }
    else if (name === 'cycle:snapshot') {
      M.cycle = p || {}; M.lastCycleAt = Date.now();
      feedPhase(M.cycle.rows);       // 相位表的口径：一份快照挂一次副本 + 问一次绑定（不是每秒）
      M.dirty = true;
    }
    else if (name === 'alert:seal') {
      if (p) { M.events.push(p); if (M.events.length > MAX_LOG) M.events.splice(0, M.events.length - MAX_LOG); }
      M.dirty = true;
    } else if (name === 'log:line') {
      if (p) M.logs.push('[' + (p.ts || '') + '] ' + (p.level === 'err' ? '×' : p.level === 'warn' ? '!' : ' ') + ' ' + (p.text || ''));
      if (M.logs.length > MAX_LOG) M.logs.splice(0, M.logs.length - MAX_LOG);
      M.dirty = true;
    }
  }

  function hookRuntime() {
    if (!window.runtime || !window.runtime.EventsOn) return false;
    ['rows:delta', 'rows:full', 'status', 'cycle:snapshot', 'alert:seal', 'log:line', 'pool:meta'].forEach(function (n) {
      try {
        window.runtime.EventsOn(n, function (ev) {
          // 事件通道恢复就撤掉 Pull 轮询（两条通道都按 seq 去重，重复无害）
          if (usePull) {
            usePull = false;
            M.logs.push('[通道] 事件通道恢复 → 停止 Pull 轮询');
            M.dirty = true;
          }
          safeEvent(ev);
        });
      } catch (e) { }
    });
    return true;
  }

  // safeEvent：一条事件处理炸了不能把整条通道带走（本次「表格一行都不显示」就是
  // 渲染异常顺着 promise 冒上去，连 Pull 兜底循环都停摆了）。
  var evErrs = 0;
  function safeEvent(ev) {
    try { onEvent(ev); } catch (e) {
      evErrs++;
      if (evErrs <= 5) {
        M.logs.push('[事件] 处理异常#' + evErrs + '：' + (e && e.message ? e.message : e));
        M.dirty = true;
      }
      try { call('Log', 'err', 'onEvent ' + (ev && ev.name ? ev.name : '?') + ' -> ' + (e && e.message ? e.message : e)); } catch (_) {}
    }
  }

  function pullLoop() {
    if (pullBusy) return;
    pullBusy = true;
    call('Pull', cursor, 900).then(function (r) {
      pullBusy = false;
      if (!r || r.__err) { setTimeout(pullLoop, 1500); return; }
      cursor = r.cursor || cursor;
      var evs = r.events || [];
      for (var i = 0; i < evs.length; i++) safeEvent(evs[i]);
      setTimeout(pullLoop, 0);
    }, function (e) {              // 上一版没有拒绝分支：一次异常就永久停摆
      pullBusy = false;
      if (evErrs++ < 3) {
        M.logs.push('[Pull] 请求失败：' + (e && e.message ? e.message : e));
        M.dirty = true;
      }
      setTimeout(pullLoop, 1500);
    });
  }

  /* ---------------- model 写入 ---------------- */
  // 没选中任何行时分时/日K 面板是空的（Python 版会默认看第一只）。首轮数据一到就自动选第一行。
  function maybeAutoSelect() {
    if (M.sel || !M.rows.length) return;
    try { tblRows.select(String(M.rows[0].code), true); } catch (e) { }
  }
  function setRows(list) {
    M.rowById.clear();
    M.rows = list || [];
    M.rows.forEach(function (r) { if (r && r.code) M.rowById.set(r.code, r); });
    M.order = M.rows.map(function (r) { return r.code; });
    wireCells('row', M.rows);        // 先问 Go（payload 不带 __d），再挂本地副本兜底
    tblRows.setAll(M.rows);
    maybeAutoSelect();
  }
  function mergeRows(upsert, order) {
    var list = upsert || [];
    var merged = [];
    list.forEach(function (r) {
      if (!r || !r.code) return;
      var old = M.rowById.get(r.code);
      if (old) { Object.keys(r).forEach(function (k) { old[k] = r[k]; }); }
      else { M.rows.push(r); M.rowById.set(r.code, r); }
      merged.push(old || r);
    });
    if (order && order.length) {
      var next = [];
      order.forEach(function (c) { var r = M.rowById.get(c); if (r) next.push(r); });
      M.rows = next;
    }
    wireCells('row', list);          // 增量也只问一次（本批变化行），不是每格一次
    tblRows.upsert(list, order);
    // M.rows 里是**合并后**的对象（过滤框一改就 setAll(M.rows) 重画），副本要挂在它们身上
    localDescs('row', merged);
    maybeAutoSelect();
  }
  // 相位表：一份快照只挂一次（renderCyclePanels 每秒都会 setAll，别每秒重算一遍口径）
  function feedPhase(rows) {
    if (!rows || !rows.length) return;
    wireCells('phase', rows);
  }

  /* ---------------- 渲染 ---------------- */
  function render() {
    if (!M.dirty) return;
    M.dirty = false;
    // 哨兵：数据到了模型但表格没渲染出来 —— 这类「静默全空」必须自己喊出来
    if (M.rows.length && tblRows.count() === 0) {
      if (!renderSentinel) {
        renderSentinel = true;
        M.logs.push('[渲染] 模型里有 ' + M.rows.length + ' 行但表格 0 行：前端渲染出错（日志页 / ztgui.log 有细节）');
        call('Log', 'err', 'sentinel: model rows=' + M.rows.length + ' but table rendered 0');
      }
    } else if (M.rows.length && tblRows.count() > 0) {
      renderSentinel = false;
    }
    renderStatus();
    renderCharts();
    renderCyclePanels();
    renderEvents();
    renderLogs();
  }

  function renderStatus() {
    var s = M.status || {};
    var cd = (M.cycle && M.cycle.date) || '';
    var n = tblRows.count();
    // 状态条的十段从 present.StatusBits 拿（输入没变就用上次绑定回来的那一份）
    var key = JSON.stringify([s, n, cd, M.lastCycleAt || 0, usePull]);
    var bits = (ST.key === key && ST.bits) ? ST.bits
      : statusBitsLocal(s, n, cd, M.lastCycleAt || 0, usePull);   // 兜底副本（P2b）
    var el = $('#status');
    if (el) el.innerHTML = bits.map(bitHTML).join(' · ');
    if (ST.key !== key) { ST.key = key; wireStatusBits(s, n, cd, key); }
    $('#rowsMeta').textContent = n + ' 只';            // 计数模板：present.RowsMeta（没有绑定，值在本地）
    $('#footLeft').textContent = '窗口就绪';            // present.FootLeftReady
    $('#footRight').textContent = '行 ' + n + ' / 相位 ' + tblPhase.count() +   // present.FootRight
      ' / 事件 ' + M.events.length + ' / 日志 ' + M.logs.length;
  }

  /* ---- 状态条：兜底副本（P2b）：绑定接通稳定后删；present 有对应用例钉着两边一致 ----
   * = present.StatusBits + 本文件绑定层 statusBitMap 的切分（哪一段套 <b>）。
   * 每段 {text,class,pre,bold,post}：text 是纯文本（与 Go 逐字符串对拍的口径），
   * bold=null 表示整段不加粗（错误段套 <span class="err">、通道段是裸文本）。 */
  var ST = { req: 0, key: '', bits: null };
  function ztJSNum(v) { var n = num(v); return n === null ? '0' : String(n); }
  function hmsOf(ms) {   // present.StatusBits 的 ' @15:04:05'（= toLocaleTimeString('zh-CN',{hour12:false})）
    var d = new Date(ms), p = function (x) { return (x < 10 ? '0' : '') + x; };
    return p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds());
  }
  function statusBitsLocal(s, rowCount, cycleDate, lastCycleAt, pull) {
    var b = [];
    var plain = function (text, cls) { b.push({ text: text, class: cls || '', pre: text, bold: null, post: '' }); };
    var bold = function (pre, val, post, cls) {
      var v = (val === null || val === undefined) ? '' : String(val);
      var p = post || '';
      b.push({ text: pre + v + p, class: cls || '', pre: pre, bold: v, post: p });
    };
    bold('站点 ', s.site || '-', '');
    if (ztStr(s.date) !== '') bold('日期 ', s.date, '');
    // 轮：round 是 0/缺 时退到 round_no（JS 的 `s.round || s.round_no || 0`），两个都拿不到就是 0
    var rnd = s.round;
    if (ztNum0(rnd) === 0 && ztNum0(s.round_no) !== 0) rnd = s.round_no;
    bold('轮 ', ztJSNum(rnd), '');
    if (Object.prototype.hasOwnProperty.call(s, 'scan_ms')) bold('扫描 ', ztJSNum(s.scan_ms), 'ms');
    bold('行 ', String(rowCount), '');
    if (Object.prototype.hasOwnProperty.call(s, 'tracked')) bold('跟踪 ', ztJSNum(s.tracked), '');
    if (ztStr(s.phase) !== '') bold('时段 ', s.phase, '');
    if (ztStr(cycleDate) !== '') bold('周期 ', cycleDate, lastCycleAt > 0 ? ' @' + hmsOf(lastCycleAt) : '');
    if (ztStr(s.err) !== '') plain('错误 ' + s.err, 'err');
    plain(pull ? '通道 Pull' : '通道 Events');   // present.ChannelPull / ChannelEvents
    return b;
  }
  // bitHTML：Go 的 StatusBits 回来也是这个形状，所以两条路共用同一个渲染
  function bitHTML(b) {
    if (!b) return '';
    if (b.class === 'err') return '<span class="err">' + esc(b.text) + '</span>';
    if (b.bold === null || b.bold === undefined) return esc(b.text);
    return esc(b.pre) + '<b>' + esc(b.bold) + '</b>' + esc(b.post || '');
  }
  function wireStatusBits(s, rowCount, cycleDate, key) {
    if (!hasBinding('StatusBits')) return;
    var my = ++ST.req;
    wireCall('StatusBits', [s, rowCount, cycleDate, M.lastCycleAt || 0, usePull]).then(function (out) {
      if (my !== ST.req || !Array.isArray(out)) return;
      if (ST.key !== key) return;            // 期间状态又变了：这份应答过期，下一轮再对
      ST.bits = out;
      var el = $('#status');
      if (el) el.innerHTML = out.map(bitHTML).join(' · ');
    });
  }

  function renderCyclePanels() {
    var c = M.cycle;
    if (!c) return;
    if (c.rows) {
      tblPhase.setAll(c.rows);
      // 计数模板（present.PhaseMeta）：日期/天数/概念数都在本地已知，没做成绑定
      $('#phaseMeta').textContent = '周期 ' + (c.date || '') + '（' + (c.days || 0) + ' 个交易日）· ' + c.rows.length + ' 个概念';
      if (!tblPhase.selected() && tblPhase.firstKey()) tblPhase.select(tblPhase.firstKey(), false);
    }
    if (c.temp) ZTChart.tempAvg($('#cvTemp'), c.temp, c.avg || [], {});
    // 板块热度页不再是条形图（Python 就是一张三列表）：见 renderHot / HotBlocks
    renderIdentity(c.identity);
  }

  /* ---- 辨识度卡片：兜底副本（P2b）：绑定接通稳定后删；present 有对应用例钉着两边一致 ----
   * = present.IdentCards（概念名字典序、两组固定顺序、缺 score 给 '-'、text 退到 dims.join('、')）。
   * 「无候选」这句是 DOM 层的话（present.IdentNoCand），卡片内容从绑定拿。 */
  var IDENT_SUB = '二阶段龙头 / 新卡位（rank-1 计数模型）';   // present.IdentSub
  var IDENT_EMPTY = '还没有辨识度候选：周期快照里的 obs（S2/S3）为空，或还没刷新过周期。点「刷新周期」。'; // present.IdentEmptyCopy
  var IDENT_NO_CAND = '无候选';                              // present.IdentNoCand
  var IDENT_GROUPS = [['leader2', '二阶段龙头'], ['newlead', '新卡位']];  // present.IdentGroups
  function identCardsLocal(ident) {
    if (!ident) return [];
    var names = Object.keys(ident);
    names.sort();          // present.IdentCards 按字典序（Go map JSON 化本来就是字典序）
    return names.map(function (name) {
      var e = ident[name] || {};
      return {
        concept: name, sub: IDENT_SUB,
        groups: IDENT_GROUPS.map(function (pair) {
          var list = e[pair[0]];
          return {
            key: pair[0], label: pair[1],
            items: (Array.isArray(list) ? list : []).map(function (raw) {
              var x = raw || {};
              var dims = Array.isArray(x.dims) ? x.dims : [];
              var text = ztStr(x.text);
              if (text === '') text = dims.map(ztStr).join('、');
              return {
                code: ztStr(x.code), name: ztStr(x.name),
                score: (x.score === undefined || x.score === null) ? '-' : ztStr(x.score),
                text: text
              };
            })
          };
        })
      };
    });
  }
  // identHTML：中性卡片 → 今天这套 DOM（.card/.sub/.cand/.sc/.dims 一个类名都没改）
  function identHTML(cards) {
    var html = '';
    (cards || []).forEach(function (card) {
      html += '<div class="card"><h4>' + esc(card.concept) +
        '<span class="sub">' + esc(card.sub) + '</span></h4>';
      (card.groups || []).forEach(function (g) {
        html += '<div class="sub" style="margin-top:6px">' + esc(g.label) + '（' + esc(g.key) + '）</div>';
        if (!g.items || !g.items.length) { html += '<div class="cand dim">' + esc(IDENT_NO_CAND) + '</div>'; return; }
        g.items.forEach(function (x) {
          html += '<div class="cand"><span class="sc">' + esc(x.score) + '</span>' +
            '<span class="mono">' + esc(x.code) + '</span><span>' + esc(x.name) + '</span>' +
            '<span class="dims">' + esc(x.text) + '</span></div>';
        });
      });
      html += '</div>';
    });
    return html;
  }
  var IDC = { req: 0, src: null, last: '' };
  function renderIdentity(ident) {
    var box = $('#identBox');
    function paint(html) { if (html !== IDC.last) { IDC.last = html; box.innerHTML = html; } }
    if (!ident || !Object.keys(ident).length) {
      if (box.dataset.k !== String((M.cycle && M.cycle.date) || '')) {
        IDC.src = null;
        paint('<div class="empty">' + esc(IDENT_EMPTY) + '</div>');
        box.dataset.k = String((M.cycle && M.cycle.date) || '');
      }
      return;
    }
    paint(identHTML(identCardsLocal(ident)));   // 同步：兜底副本先顶上（绑定没注入也不白屏）
    if (IDC.src !== ident) {                    // 一份快照只问一次绑定（本函数每秒都会被调）
      IDC.src = ident;
      var my = ++IDC.req;
      wireCall('IdentCards', [ident]).then(function (cards) {
        if (my !== IDC.req || IDC.src !== ident || !Array.isArray(cards)) return;
        paint(identHTML(cards));                // 两边一致时 paint 自己跳过，不动 DOM
      });
    }
  }

  /* ---- 事件流：兜底副本（P2b）：绑定接通稳定后删；present 有对应用例钉着两边一致 ----
   * = present.EventRows（尾部 EventTail=800 条 + 复合主键 __k）。__k 必须带下标：
   * 同一秒同一只票同一事件会出现两次，不带下标就会被表格合并成一行。
   * 下标口径照搬：len(events)-800+i（不足 800 条时是负数，但一样唯一）。 */
  var EVENT_TAIL = 800;              // present.EventTail
  function eventRowsLocal(events) {
    var start = events.length - EVENT_TAIL;
    if (start < 0) start = 0;
    var out = [];
    for (var i = start; i < events.length; i++) {
      var e = events[i], o = {};
      Object.keys(e).forEach(function (k) { o[k] = e[k]; });
      o.__k = orStr(e.time, '') + '|' + orStr(e.code, '') + '|' + orStr(e.event, '') +
        '|' + (events.length - EVENT_TAIL + (i - start));
      out.push(o);
    }
    return out;
  }
  var EV = { req: 0, fp: '', list: null };
  // 事件数组是「追加 + 截到 MAX_LOG」的，所以指纹要带上最后一条，不能只看条数
  function eventsFp() {
    var n = M.events.length, last = M.events[n - 1] || {};
    return n + '\u0001' + ztStr(last.time) + '\u0001' + ztStr(last.code) + '\u0001' + ztStr(last.event);
  }
  function renderEvents() {
    if (!M.events.length) return;
    var fp = eventsFp();
    if (EV.fp !== fp) {                 // 只有真的来了新事件才重挂口径副本 / 问绑定（本函数每秒都会被调）
      EV.fp = fp;
      EV.list = localDescs('event', eventRowsLocal(M.events));
      wireEvents(fp);
    }
    tblEvents.setAll(EV.list);
  }
  function wireEvents(fp) {
    if (!hasBinding('EventRows')) return;
    var my = ++EV.req;
    // 必须喂整个数组：__k 的下标是 len(events)-800+i，切片会让编号算歪（与 app.js 以前一致）
    wireCall('EventRows', [M.events]).then(function (rows) {
      if (my !== EV.req || !Array.isArray(rows)) return;
      if (EV.fp !== fp) return;          // 期间又来事件了：这份应答过期，下一轮再对
      EV.list = localDescs('event', rows);
      wireCells('event', rows);          // 单元格文本再问一次 ViewCells
      M.dirty = true;                    // 下一帧（RENDER_TICK_MS）重画，别在 tick 外直接动 DOM
    });
  }

  function renderLogs() {
    if (!M.logs.length) return;
    $('#logBox').textContent = M.logs.slice(-1500).join('\n');
    var box = $('#logBox');
    box.scrollTop = box.scrollHeight;
  }

  /* ---------------- 图表 ---------------- */
  function curStock() {
    if (M.selKind === 'stock') return M.rowById.get(M.sel) || M.selRow;
    return null;
  }
  function loadCharts(force, conceptRow) {
    // 板块走势页：右侧两张图的数据走 BlockTrend / BlockMinute，
    // 这里别再发 ChartMinute / ChartDay（那是个股的口子）。
    if (M.tab === 'trend') { drawTrend(); return; }
    var now = Date.now();
    var isStock = M.selKind === 'stock';
    var code = isStock ? M.sel : (conceptRow && conceptRow.index) || M.selIdx;
    if (!code) return;
    var market = isStock ? marketOf(M.sel) : 1;
    if (isStock && (force || now - CH.minute.at > MINUTE_TTL)) {
      // 竞态守卫必须**分通道各一个计数器**：以前分钟/日K 共用 CH.seq，
      // 下面日K 分支又 CH.seq++，导致分时的响应回来时 my !== CH.seq 恒成立
      // —— 每次响应都被当成过期丢掉，所以「当日分时」永远空白。
      CH.seqMin++;
      var my = CH.seqMin;
      CH.minReq = my;                                  // 诊断：请求已发出
      var date = Number((M.status && M.status.date) || ymdToday());
      CH.minReqDate = date;
      call('ChartMinute', market, code, date).then(function (d) {
        CH.minSeen = my;                               // 诊断：响应已回来
        if (d && d.__err) { CH.minErr = String(d.__err); }
        if (my !== CH.seqMin) return;
        CH.minute = { at: Date.now(), data: d };
        renderCharts();
      });
    }
    if (force || now - CH.day.at > KLINE_TTL) {
      CH.seqDay++;
      var my2 = CH.seqDay;
      call('ChartDay', market, code, isStock ? 45 : 100).then(function (d) {
        if (my2 !== CH.seqDay) return;
        CH.day = { at: Date.now(), data: d };
        renderCharts();
      });
    }
  }
  function marketOf(code) {
    if (!code) return 1;
    var p = code.slice(0, 2);
    if (p === '00' || p === '30' || p === '20') return 0;
    return 1;
  }
  function ymdToday() {
    var d = new Date();
    return String(d.getFullYear()) + ('0' + (d.getMonth() + 1)).slice(-2) + ('0' + d.getDate()).slice(-2);
  }

  function renderCharts() {
    // 「板块走势」页的右侧两张图由 drawTrend 负责（数据来自 BlockTrend / BlockMinute），
    // 这里别再拿个股的 ChartMinute/ChartDay 去覆盖它们。
    if (M.tab === 'trend') { drawTrend(); return; }
    var isStock = M.selKind === 'stock';
    var r = curStock();
    $('#chartTitle').textContent = isStock && r ? (r.code + ' ' + (r.name || '')) :
      (M.selKind === 'concept' ? ('概念指数 ' + (M.selIdx || M.sel)) : '选中一行看分时 / 日K');
    if (isStock) {
      var d = CH.minute.data || {};
      // 后端会告诉我们分时实际画的是哪一天（周末/节假日 0x0fb4 用今天必然是 0 点，
      // 它会自动回退到上一个交易日）——日期必须标出来，不能悄悄换一天。
      var ds = String(d.date || '');
      var dayStr = ds.length === 8 ? (ds.slice(0, 4) + '-' + ds.slice(4, 6) + '-' + ds.slice(6)) : '';
      var who = r ? (r.code + ' ' + (r.name || '')) : '';
      $('#chartTitle').textContent = who + (dayStr ? ' · 分时 ' + dayStr : '');
      ZTChart.minute($('#cvMinute'), d, {
        limit: r ? r.limit_up : 0,
        prevClose: r ? r.prev_close : 0,
        name: who + (dayStr ? '（分时 ' + dayStr + '）' : ''),
        firstSeal: r ? r.first_seal : '',
        firstTouch: r ? r.first_touch : '',
        emptyText: d.err || '该日无分时数据'
      });
    } else {
      ZTChart.minute($('#cvMinute'), {}, { emptyText: M.selKind === 'concept' ? '板块指数没有分时，看下面的日K' : '选中一行看分时' });
    }
    var bd = (CH.day.data || {});
    var bars = bd.bars || [];
    var opt = { ma: [5, 10, 20] };
    if (!isStock) {
      opt.title = (M.selIdx || '') + ' ' + (M.sel || '');
      opt.breadth = true;
    }
    ZTChart.kline($('#cvDay'), bars, opt);
    $('#chartMeta').textContent = (bd.src || '') + (bars.length ? (' 日K ' + bars.length + ' 根') : '');
    // 「板块走势」页不再蹭这里的 ChartDay(…,100)：它自己走 BlockTrend（懒加载，见 reloadTrend）
  }

  /* ================================================================
   * 三个页签：晋级率曲线 / 板块热度 / 板块走势
   *
   * 逐元素照搬 Python（控件、列、文案、口径、刷新时机、交互）：
   *   _statbar:655-669      -> 顶部 #promoLbl / #promoNote
   *   render_promo:1842     -> promoSummaryText / promoNoteText
   *   _tabs:698-717         -> 曲线页两个勾选 + 口径说明 + #curveNote
   *   render_curve:1863     -> curveNoteText（读数）
   *   draw_curve:1891       -> ZTChart.curve（画图，见 charts.js）
   *   _tabs:720-739         -> 热度页 概念/风格/行业 单选 + 三列表 + #hotNote + 双击
   *   render_hot:1983       -> renderHot（不重排、不画图）
   *   jump_trend:1330       -> jumpTrend（切页 + 缺数先取 + 记住待选中的**身份 kind|name**）
   *   _tabs:741-799         -> 走势页工具条 + 14 列表 + #trendNote + busy
   *   reload_trend:1255 / render_trend:1295 / draw_trend:1392 /
   *   ensure_minute:1366    -> reloadTrend / renderTrend / drawTrend / ensureMinute
   *   on_tab_changed:1236 / _tick_refresh:1023-1030 -> 懒加载 + 60 秒闸门
   * ================================================================ */
  function fbx(v, d) {                    // 退路（charts.js 不在时）：口径可能有半偶舍入差异
    var n = Number(v);
    return isFinite(n) ? n.toFixed(d || 0) : '-';
  }
  var PYFIX = (window.ZTChart && window.ZTChart.pyFix) || fbx;      // Python '%.df'
  var PYSIGN = (window.ZTChart && window.ZTChart.pySigned) ||       // Python '%+.df'
    function (v, d) { var n = Number(v); return isFinite(n) ? (n < 0 ? '-' : '+') + fbx(Math.abs(n), d) : '-'; };
  var PYINT = (window.ZTChart && window.ZTChart.pyTrunc) ||         // Python '%d'（截断）
    function (v) { var n = Number(v); return isFinite(n) ? String(n < 0 ? Math.ceil(n) : Math.floor(n)) : '-'; };
  function chk(id) {                              // 复选框：id 可以不带 '#'
    var el = $(id.charAt(0) === '#' || id.charAt(0) === '.' ? id : '#' + id);
    return !!(el && el.checked);
  }
  function radioVal(name, dflt) {
    var list = [];
    try { list = document.querySelectorAll('input[name="' + name + '"]'); } catch (e) { list = []; }
    for (var i = 0; i < list.length; i++) if (list[i].checked) return list[i].value;
    return dflt || '';
  }
  function onEach(sel, fn) {
    var list = [];
    try { list = document.querySelectorAll(sel); } catch (e) { return; }
    for (var i = 0; i < list.length; i++) fn(list[i]);
  }

  /* ---------------- 顶部晋级率摘要 + 曲线（render_promo:1842 / render_curve:1863）
   * 下面三个 *Text 是兜底副本（P2b）：绑定接通稳定后删；present 有对应用例钉着两边一致
   * （present.PromoSummaryText / PromoNoteText / CurveNoteText，桩数据与期望句子在
   * internal\present\parity_frontend_test.go 与本文件的 frontend_check.mjs 用例里）。
   * 正常路径是 fetchPromo 拿到数据后调一次 PromoText，用 Go 回的三句覆盖。 ---------------- */
  var PROMO = { data: null, curve: [], at: 0, round: null, fetched: false, req: 0, got: 0 };
  var STATS_EVERY = 20000;      // Python：每轮 stats 推一次（盯盘轮询默认 20 秒）→ 跟着重画

  function promoSummaryText(p) {
    if (!p || !p.prev_date || !num(p.total, 0)) return '晋级率：取不到上一交易日涨停池';
    var gs = [];
    for (var k in (p.groups || {})) if (Object.prototype.hasOwnProperty.call(p.groups, k)) {
      var n = Number(k);
      if (isFinite(n)) gs.push(n);
    }
    gs.sort(function (a, b) { return a - b; });          // 档位升序
    var parts = [];
    for (var i = 0; i < gs.length; i++) {
      var g = p.groups[gs[i]] || p.groups[String(gs[i])] || {};
      var tot = num(g.total, 0), okv = num(g.ok, 0);
      // '%d进%d %d/%d=%.0f%%'（GUI 自算，不用后端的 lines）
      parts.push(gs[i] + '进' + (gs[i] + 1) + ' ' + PYINT(okv) + '/' + PYINT(tot) +
                 '=' + PYFIX(tot ? 100.0 * okv / tot : 0.0, 0) + '%');
    }
    return '晋级率（昨日 ' + p.prev_date + ' 涨停 ' + PYINT(p.y_total) + ' 只）：' +
      parts.join('  ') +                                            // 两个空格（Python '  '.join）
      ' ｜ 连板总晋级 ' + PYINT(p.ok) + '/' + PYINT(p.total) + '=' + PYFIX(p.rate, 1) + '%' +
      ' ｜ 今日连板 ' + PYINT(p.ladder_now) + ' 只';
  }
  function promoNoteText(p) {
    if (!p || !p.orphans || !p.orphans.length) return '';
    var bits = [];
    for (var i = 0; i < p.orphans.length; i++) {
      var o = p.orphans[i] || [];
      bits.push(String(o[0]) + ' ' + String(o[1] === undefined ? '' : o[1]) + '(' + PYINT(o[2]) + '板)');
    }
    return '口径差异：' + bits.join('、') + ' 不在昨日池';
  }
  function curveNoteText(p, pts) {
    pts = pts || [];
    if (!p || !p.total || !pts.length) {
      return '晋级率曲线：需要上一交易日涨停池做分母（引擎每轮自动取）';
    }
    var pk = pts[0], zpk = pts[0], nz0 = null, i;
    for (i = 0; i < pts.length; i++) {
      if (num(pts[i].ok, 0) > num(pk.ok, 0)) pk = pts[i];
      if (num(pts[i].zt, 0) > num(zpk.zt, 0)) zpk = pts[i];
      if (nz0 === null && num(pts[i].zt, 0) > 0) nz0 = pts[i];
    }
    var first = nz0 || pts[0];
    var last = pts[pts.length - 1];
    var tr = num(last.ok, 0) - num(first.ok, 0);
    var fade = '';
    if (num(pk.ok, 0) - num(last.ok, 0) >= 2) {          // render_curve:1877-1879
      fade = '  ‖  尾盘回落：' + pk.t + ' 的 ' + PYINT(pk.ok) + ' 只到收盘只剩 ' +
             PYINT(last.ok) + ' 只（高位股开始松）';
    }
    return '读数：连板晋级 峰值 ' + pk.t + ' ' + PYINT(pk.ok) + '/' + PYINT(p.total) +
      '=' + PYFIX(100.0 * num(pk.ok, 0) / p.total, 1) + '%' +
      ' ｜ 末点 ' + last.t + ' ' + PYINT(last.ok) + '/' + PYINT(p.total) +
      '=' + PYFIX(100.0 * num(last.ok, 0) / p.total, 1) + '%' +
      ' ｜ 全天' + (tr < 0 ? '退潮' : (tr > 0 ? '升温' : '持平')) +
      '（' + PYINT(first.ok) + '→' + PYINT(last.ok) + '）' + fade +
      '  ‖  涨停家数 峰值 ' + PYINT(zpk.zt) + ' 只 @ ' + zpk.t + '，末点 ' + PYINT(last.zt) + ' 只' +
      '  ‖  午后仍上行＝情绪未退潮；拐头向下＝高位股开始出货' +
      '  ‖  分子按逐笔「价格在涨停价上」统计，炸板未回封的个股段尾截到 14:56（避开收盘集合竞价），故末点与列表晋级率一致';
  }

  // wirePromoText：一轮一次（Promotion + PromoCurve 都到手之后问一次），不是每格一次
  var PTXT = { req: 0 };
  function wirePromoText() {
    if (!hasBinding('PromoText')) return;
    var my = ++PTXT.req, data = PROMO.data, curve = PROMO.curve;
    wireCall('PromoText', [data || {}, curve || []]).then(function (v) {
      if (my !== PTXT.req || !wireOk(v) || typeof v !== 'object') return;
      if (PROMO.data !== data || PROMO.curve !== curve) return;   // 期间又取了一轮：应答过期
      var el;
      if (PROMO.fetched && typeof v.summary === 'string') {
        el = $('#promoLbl'); if (el) el.textContent = v.summary;
      }
      if (typeof v.note === 'string') { el = $('#promoNote'); if (el) el.textContent = v.note; }
      if (typeof v.curve_note === 'string') { el = $('#curveNote'); if (el) el.textContent = v.curve_note; }
    });
  }
  function renderPromoBar() {
    var el = $('#promoLbl'), note = $('#promoNote');
    if (el) el.textContent = PROMO.fetched ? promoSummaryText(PROMO.data) : '晋级率：计算中…';
    if (note) note.textContent = promoNoteText(PROMO.data);
  }
  function drawCurve() {
    var cv = $('#cvPromo');
    if (!cv || !window.ZTChart) return;
    ZTChart.curve(cv, PROMO.curve, PROMO.data, { small: chk('curveSmall'), zt: chk('curveZt') });
  }
  function renderCurve() {                                  // render_curve:1863-1869
    drawCurve();
    var el = $('#curveNote');
    if (el) el.textContent = curveNoteText(PROMO.data, PROMO.curve);
  }
  function fetchPromo() {
    var my = ++PROMO.req;
    PROMO.at = Date.now();
    PROMO.got = 0;
    call('Promotion').then(function (p) {
      if (my !== PROMO.req) return;
      if (p && !p.__err) PROMO.data = p;
      PROMO.fetched = true;
      renderPromoBar();
      renderCurve();
      if (++PROMO.got >= 2) wirePromoText();     // 两个响应都落地再问口径：每轮一次
    });
    call('PromoCurve').then(function (c) {
      if (my !== PROMO.req) return;
      PROMO.curve = (c && c.points) ? c.points : (Array.isArray(c) ? c : []);
      renderCurve();
      if (++PROMO.got >= 2) wirePromoText();
    });
  }
  function promoSync(force) {
    var now = Date.now();
    var rnd = num(M.status && (M.status.round !== undefined ? M.status.round : M.status.round_no), null);
    if (force || !PROMO.at || now - PROMO.at >= STATS_EVERY ||
        (rnd !== null && rnd !== PROMO.round && now - PROMO.at >= 3000)) {
      if (rnd !== null) PROMO.round = rnd;
      fetchPromo();
    }
  }

  /* ---------------- 板块热度（render_hot:1983；三列，不重排、不画图）
   * 2026-12-02：两档（concept/style）变三档（+industry=通达信行业，指数码 881xxx；层级=二级）。
   * 这一页仍然读后端每轮算好的榜，前端只做「切档重渲染」——
   * 与 MyGo 口**故意不一样**（那边按档取、切档立刻重取），别顺手统一。 */
  var HOT = {
    kind: 'concept',
    data: { concept: null, style: null, industry: null },
    at: 0, round: null, req: 0
  };
  var HOT_KINDS = ['concept', 'style', 'industry'];   // 固定顺序（= api.hotKinds），指纹也按这个顺序拼
  var hotCols = regCols('hot', [
    { k: 'name', t: '板块', w: '180px', align: 'left', html: shellHTML },
    { k: 'cnt', t: '涨停家数', w: '80px', align: 'right', headAlign: 'right', num: true, html: shellHTML },
    // codes 的口径是 String(v ?? '')：空值显示空串而不是 '-'（与 defFmt 不同，见 present Sem:"raw"）
    { k: 'codes', t: '代表个股(按封单)', w: '720px', align: 'left', sem: 'raw', html: shellHTML }
  ]);
  var tblHot = new Table('#tblHot', hotCols, {
    key: 'name', sortable: false,
    // 三档都能跳：走势页的名单就是这三档各前 25，行业/风格行也取得到日K。
    // 热度行只有 name，所以跳过去要按**当前档**拼成走势行的身份（见 jumpTrend）。
    onDblClick: function (r) { jumpTrend(r ? String(r.name) : null); }
  });
  ZT_TABLES.hot.t = tblHot;
  // hotKindNote = present.HotKindNote（这一条没有绑定，只有 Go 用例 TestHotKindNote 与
  // frontend_check.mjs 钉着两边逐字一致）。
  // 三档放同一张表里最容易犯的错是拿行业的只数去和概念的只数比：行业是**一对一**
  // （各组相加=当日封板只数），概念/风格是**多对多**（相加会远超封板只数）。
  function hotKindNote(kind) {
    if (kind === 'industry') {
      return '行业互斥：同一只股票只归一个行业，各组相加=当日封板只数；与概念/风格榜不可横比';
    }
    if (kind === 'concept' || kind === 'style') {
      return '板块可重叠：一只涨停股会同时算进多个板块，各组相加会超过当日封板只数';
    }
    return '';
  }
  function renderHot() {
    var list = HOT.data[HOT.kind] || [];
    tblHot.setAll(list);                       // 后端已排好序、已取前 25：前端不再排、不再画条形
    var el = $('#hotNote');
    if (el) {
      var txt = hotKindNote(HOT.kind);
      el.textContent = txt;
      el.hidden = !txt;                        // 空串就不占那一行（靠 UA 的 [hidden]{display:none}，不改 CSS）
    }
  }
  function fetchHot(force) {
    var now = Date.now();
    var rnd = num(M.status && (M.status.round !== undefined ? M.status.round : M.status.round_no), null);
    if (!force && now - HOT.at < STATS_EVERY &&
        !(rnd !== null && rnd !== HOT.round && now - HOT.at >= 3000)) return Promise.resolve();
    if (rnd !== null) HOT.round = rnd;
    HOT.at = now;
    var my = ++HOT.req;
    // 每窗口取三档（原来是两档）。返回 Promise：reloadTrend 在「榜还没到手」时靠它续跑。
    return Promise.all(HOT_KINDS.map(function (kind) {
      call('HotBlocks', kind).then(function (list) {
        if (my !== HOT.req) return;
        HOT.data[kind] = (list && !list.__err && list.length !== undefined) ? list : (HOT.data[kind] || []);
        wireCells('hot', HOT.data[kind]);        // 数据到手处问一次口径（切换 kind 不再问）
        if (kind === HOT.kind) renderHot();
      });
    }));
  }
  // hotReady：三档都到手（每档都是数组）才算「热度榜有了」。少一档就不能拼走势名单 ——
  // 拼一份缺档的名单，60 秒闸门的指纹会比真名单少一段，等于白取一轮最多 75 行的日K。
  function hotReady() {
    for (var i = 0; i < HOT_KINDS.length; i++) {
      if (!Array.isArray(HOT.data[HOT_KINDS[i]])) return false;
    }
    return true;
  }
  // hotKeyRows：三档热度榜拼成一份（concept→style→industry，与后端 api.hotKinds 同序）。
  // 走势页 60 秒闸门的指纹吃它；present.TrendHotKey 只吃「一份名单」，拼是谁的活儿归界面。
  function hotKeyRows() {
    var out = [];
    for (var i = 0; i < HOT_KINDS.length; i++) {
      var list = HOT.data[HOT_KINDS[i]];
      if (Array.isArray(list)) out = out.concat(list);
    }
    return out;
  }

  /* ---------------- 板块走势（reload_trend:1255 / render_trend:1295 / draw_trend:1392）
   * 页签名 2026-12-02 从「概念100日走势」改成「板块走势」：行集合是概念/风格/行业三档
   * 热度榜各前 25 合并（最多 75 行，名单在后端拼，见 api.App.BlockTrend）。
   * 13 列 → 14 列：name 之后插「类型」。行主键 name → key（kind|name，见 api.TrendRowKey）。 */
  var TR = {
    days: '100', src: 'auto', online: true, view: 'day', overlay: false,
    rows: [], mins: {}, busy: false, minBusy: false, at: 0,
    hotKey: null, hotCheckAt: 0, pendingSel: null, req: 0, minReq: 0, hotTried: false
  };
  var trendCols = regCols('trend', [
    // 第一列从「概念」改名「板块」：这一页三档共用，"概念"只是其中一档
    { k: 'name', t: '板块', w: '96px', align: 'left', html: shellHTML },
    // 「类型」列：三档并进一张表之后，只有这一列能看懂一行是哪类板块
    // （指数码 880xxx 同时是概念和风格、881xxx 是行业，光看码不直观）。
    // 行里给的是口径码（concept/style/industry），显示文案走 sem:'kind'（present.KindLabel）。
    { k: 'kind', t: '类型', w: '48px', align: 'center', sem: 'kind', html: shellHTML },
    { k: 'cnt', t: '涨停', w: '36px', align: 'right', num: true, html: shellHTML },
    { k: 'src', t: '来源', w: '60px', align: 'center', html: shellHTML },
    { k: 'code', t: '指数', w: '72px', align: 'left', html: shellHTML },
    { k: 'rng', t: '区间', w: '104px', align: 'left', html: shellHTML },
    { k: 'chg', t: '区间%', w: '56px', align: 'right', num: true, html: shellHTML },
    { k: 'c20', t: '20日%', w: '52px', align: 'right', num: true, html: shellHTML },
    { k: 'c5', t: '5日%', w: '52px', align: 'right', num: true, html: shellHTML },
    { k: 'td', t: '今日%', w: '52px', align: 'right', num: true, sem: 'heat', html: shellHTML },
    { k: 'hi', t: '距高点%', w: '58px', align: 'right', num: true, html: shellHTML },
    { k: 'ma', t: 'MA20', w: '40px', align: 'center', html: shellHTML },
    { k: 'br', t: '涨/跌', w: '60px', align: 'right', num: true, html: shellHTML },
    { k: 'bw', t: '宽度20d', w: '52px', align: 'right', num: true, html: shellHTML }
  ]);
  var tblTrend = new Table('#tblTrend', trendCols, {
    key: 'key', sortable: false, followSel: true,
    onSelect: function () { drawTrend(); }      // <<TreeviewSelect>> -> draw_trend
  });
  ZT_TABLES.trend.t = tblTrend;
  // trendRows = present.TrendRows：BlockTrend 原始行 → 走势表 14 列。
  // 兜底副本（P2b）：绑定接通稳定后删；present 有对应用例钉着两边一致。
  // 身份键：后端每行都带 key（api.TrendRowKey）；这里兜一层是为了旧夹具/手工喂进来的行
  // 也能落地 —— 缺 kind 按概念档算（与 trend.BlockKline 的默认一致），缺 key 按 kind|name 拼。
  function trendRows(list) {
    return (list || []).map(function (r) {
      var s = r.s || {};
      var br = (s.up_today === null || s.up_today === undefined) ? '-'
        : (PYINT(s.up_today) + '/' + PYINT(s.down_today));
      var bw = (s.breadth20 === null || s.breadth20 === undefined) ? '-' : PYFIX(s.breadth20, 0) + '%';
      var ma = (s.above_ma20 === null || s.above_ma20 === undefined) ? '-' : (s.above_ma20 ? '上' : '下');
      var kind = trendRowKind(r);
      return {
        key: trendRowKey(r, kind), kind: kind,
        name: String(r.name), cnt: r.cnt, src: r.src, code: r.code,
        rng: (s.range === undefined || s.range === null) ? '-' : s.range,
        chg: PYSIGN(s.chg, 2), c20: PYSIGN(s.chg20, 2), c5: PYSIGN(s.chg5, 2),
        td: PYSIGN(s.today, 2), hi: PYSIGN(s.from_hi, 2),
        ma: ma, br: br, bw: bw
      };
    });
  }
  /* ---- 走势行的身份（kind / key）：三档合并之后 name 不再唯一，这两条是**所有**
   * 按行取数、选中、缓存的地方（TR.mins 的键、双击跳转、分时绑定）共用的口径。
   * 缺 kind 一律按 concept 算，缺 key 一律按 kind|name 拼 —— 与 present.TrendRows /
   * api.TrendRowKey 完全一致，谁先跑谁后跑出来的值都一样。 */
  function trendRowKind(r) {
    var k = ztStr(r && r.kind);
    return k === '' ? 'concept' : k;
  }
  function trendRowKey(r, kind) {
    var k = ztStr(r && r.key);
    if (k !== '') return k;
    return (kind || trendRowKind(r)) + '|' + ztStr(r && r.name);
  }

  /* ---- 右侧详情区：兜底副本（P2b）：绑定接通稳定后删；present 有对应用例钉着两边一致 ----
   * sideText = present.SideInfoConcept / SideInfoStock（详情区承接表格里被省略的长文本：
   * 概念/风格给**全部**，表格列只显示最热前几 + 悬浮 title）。
   * 正常路径是选中一行时调一次 SideInfo(kind, row)，用 Go 回的句子覆盖。 */
  var SIDE = { req: 0 };
  function sideText(kind, r) {
    if (!r) return '';
    if (kind === 'concept') {      // 强度：present 的口径是「键不存在才给 '-'」，取到了就走 Math.round（Coerce 失败当 0）
      var strength = '-';
      if (r.strength !== undefined) {
        var sn = Number(r.strength);
        strength = String(Math.round(isFinite(sn) ? sn : 0));
      }
      return '相位 ' + orStr(r.phase, '') + ' · 强度 ' + strength +
        ' · 涨停 ' + String(ztNum0(r.zt_n)) + '/' + String(ztNum0(r.members)) + ' 成分 · 最高 ' +
        String(ztNum0(r.lb_max)) + ' 板' + (ztTruthy(r.divergent) ? ' · 背离!' : '') +
        ' · 理由: ' + orStr(r.reason, '');
    }
    if (kind !== 'stock') return '';   // 热度/走势/事件三张表的选中不驱动详情区（Go 的 ViewCells 也给空串）
    return '涨停价 ' + f2(r.limit_up) + ' · 昨收 ' + f2(r.prev_close) +
      ' · 首封 ' + orStr(r.first_seal, '-') + '（' + orStr(r.first_seal_src, '-') + '）' +
      ' · 逐笔首封 ' + orStr(r.tick_first_seal, '-') + ' · 开板(逐笔) ' + String(ztNum0(r.tick_opens)) +
      ' · 封板 ' + String(ztNum0(r.seal_minutes)) + ' 分钟' +
      ' · 概念 ' + orStr(orStr2(r.concept_blocks_full, r.concept_blocks), '-') +
      ' · 风格 ' + orStr(orStr2(r.style_blocks_full, r.style_blocks), '-');
  }
  function showSideInfo(r) {
    var el = $('#sideInfo');
    if (!el) return;
    if (!r) { SIDE.req++; el.textContent = ''; return; }
    var kind = M.selKind === 'concept' ? 'concept' : 'stock';
    var txt = sideText(kind, r);            // 兜底副本（P2b）：先同步出结果
    el.textContent = txt;
    var my = ++SIDE.req;
    wireCall('SideInfo', [kind, r]).then(function (v) {
      if (my !== SIDE.req) return;          // 期间又选了别的行
      if (!wireOk(v) || typeof v !== 'string' || !v) return;
      if (v !== txt) el.textContent = v;    // 以 Go 为准（两边一致时不动 DOM）
    });
  }

  // trendNoteText = present.TrendNoteText（兜底副本（P2b）：绑定接通稳定后删；present 有对应用例钉着两边一致）
  function trendNoteText(list) {                 // render_trend:1308-1323 的统计文案
    list = list || [];
    var n709 = 0, ntdx = 0, stale = [];
    for (var i = 0; i < list.length; i++) {
      var r = list[i];
      if (r.via === '7709') n709++;
      if (String(r.src || '').indexOf('通达信') === 0) ntdx++;
      if (r.note) stale.push(String(r.name));
    }
    var nem = list.length - ntdx;
    // 2026-11-28 取数清理：只有在线两档（7709 / 东财），不再有「本机 vipdoc」这一档
    // 2026-12-02：这一页不再只有概念，指数码从「880xxx 一种」变成「概念/风格 880xxx + 行业 881xxx」，
    // 而东财那条退路**只对概念有效** —— 说明文案必须说实话，否则风格/行业行缺失会让人以为坏了。
    var base = '口径：通达信板块指数 880xxx（概念/风格）+ 881xxx（行业）共 ' + ntdx + ' 个（7709 在线K线 ' + n709 +
      ' 个：含当天那根、每根带板块涨/跌家数）；东财 BKxxxx（联网，只对概念档有效，是东财自己的概念口径）' + nem +
      ' 个。同名板块两家的成分股并不完全一致，表里的来源列就是当前用的那家。';
    if (stale.length) {
      base += '  另有 ' + stale.length + ' 个板块走了降级/近似（7709 当日无数据或东财近似名）：' +
        stale.slice(0, 8).join('、') + (stale.length > 8 ? '…' : '') + '。';
    }
    return base;
  }
  // trendHotKey = present.TrendHotKey（兜底副本（P2b）：绑定接通稳定后删；present 有对应用例钉着两边一致）
  // 入参是**一份名单**：调用方给的是三档合并后的 hotKeyRows()（2026-12-02），不再只有概念榜。
  function trendHotKey(list) {                   // _tick_refresh:1027 的 hot 榜指纹
    return (list || []).map(function (x) { return String(x.name) + ':' + num(x.cnt, 0); }).join(',');
  }
  function trendRowByKey(key) {                   // 按**身份**找行（2026-12-02 主键换成 kind|name）
    for (var i = 0; i < TR.rows.length; i++) {
      if (trendRowKey(TR.rows[i]) === String(key)) return TR.rows[i];
    }
    return null;
  }
  // selectedTrendKey / trendNameOf：选中行的身份（kind|name）与给人看的名字。
  // 取数、缓存、图例高亮一律用 key；只有标题与图例文字用 name（不能把 kind|name 印给人看）。
  function selectedTrendKey() {
    var r = tblTrend.selected();
    if (r) return trendRowKey(r);
    return TR.rows.length ? trendRowKey(TR.rows[0]) : null;   // selected_name:1360
  }
  function trendNameOf(r) {
    if (!r) return '';
    var nm = ztStr(r.name);
    if (nm !== '') return nm;
    var k = trendRowKey(r);
    var p = k.indexOf('|');
    return p >= 0 ? k.slice(p + 1) : k;
  }
  function applyTrendSel() {                      // apply_trend_sel:1345
    var key = TR.pendingSel;
    if (!key) return;
    if (tblTrend.data.has(key)) {                 // data 的键 = 表格主键（现在就是 kind|name）
      tblTrend.select(key, false);
      TR.pendingSel = null;
    }
  }
  function setBusy(txt) {
    var el = $('#trBusy');
    if (el) el.textContent = txt || '';
  }
  function reloadTrend() {                        // reload_trend:1255-1293
    if (!hotReady()) {                            // 三档里有哪档还没到手：先取一轮（Python 由 stats 带着）
      // 只补一轮：真取不到（后端还没跑过行情）就往下走，让「还没有热度榜数据」那句出来，
      // 不能在 fetchHot ↔ reloadTrend 之间打转（旧口径是只补 concept 一档，现在名单是三档拼的）。
      if (!TR.hotTried) {
        TR.hotTried = true;
        fetchHot(true).then(function () { reloadTrend(); }, function () { reloadTrend(); });
        return;
      }
    } else {
      TR.hotTried = false;                        // 榜到手就把这扇门重新开（下轮取数还能这么兜一次）
    }
    if (!hotKeyRows().length) {                   // 名单 = 三档各前 25 合并（最多 75 行），在后端拼
      var note = $('#trendNote');
      if (note) note.textContent = '板块日K：还没有热度榜数据（等一轮行情或切到复盘）';
      return;
    }
    if (TR.busy) { setBusy('取数中…'); return; }   // :1260-1262
    TR.days = radioVal('trDays', TR.days);
    TR.src = radioVal('trSrc', TR.src);
    TR.online = chk('trOnline');
    TR.mins = {};                                 // :1266 换参数后分时也重新取
    TR.busy = true;
    setBusy('板块日K取数中…');                      // :1271
    var req = ++TR.req;
    var days = Number(TR.days) || 100, src = TR.src, online = TR.online;
    call('BlockTrend', days, src, online).then(function (list) {
      if (req !== TR.req) return;
      TR.busy = false;
      TR.rows = (list && !list.__err && list.length !== undefined) ? list : [];
      TR.at = Date.now();
      M.logs.push('板块日K完成：' + TR.rows.length + ' 个板块（' + days + ' 日，源=' + src +
                  '，联网补=' + online + '）');
      M.dirty = true;
      renderTrend();
    });
  }
  function renderTrend() {                        // render_trend:1295-1328
    setBusy('');
    var mapped = trendRows(TR.rows);
    localDescs('trend', mapped);                  // 兜底副本（P2b）：先同步出单元格
    tblTrend.setAll(mapped);
    var note = $('#trendNote');
    if (note) note.textContent = trendNoteText(TR.rows);
    applyTrendSel();
    if (!tblTrend.selected() && mapped.length) tblTrend.select(trendRowKey(mapped[0]), false);
    drawTrend();
    wireTrendView(mapped);                        // 取数完成才问一次口径（不是每帧）
  }
  /* ---- 板块走势口径：兜底副本（P2b）：绑定接通稳定后删；present 有对应用例钉着两边一致 ----
   * TrendView(list) 回 {rows, note, hot_key}：
   *   rows/note 在取数完成后覆盖；hot_key 是热度榜指纹（present.TrendHotKey），
   *   60 秒闸门（TR.hotCheckAt）的比较**仍在本地同步做**——绑定是异步的，
   *   把闸门改成异步就会改变刷新节奏（frontend_check.mjs:889-901 钉着这条）。
   *   Go 回的指纹只用来「发现两边不一致 + 下一轮起以 Go 为准」，并写一行日志。 */
  var TRW = { req: 0, keyReq: 0 };
  function wireTrendView(mapped) {
    if (!hasBinding('TrendView')) return;
    var my = ++TRW.req, list = TR.rows;
    wireCall('TrendView', [list]).then(function (v) {
      if (my !== TRW.req || !wireOk(v) || list !== TR.rows) return;   // 期间又取了一轮：应答过期
      var el = $('#trendNote');
      if (el && typeof v.note === 'string') el.textContent = v.note;
      var rows = Array.isArray(v.rows) ? v.rows : null;
      if (!rows || rows.length !== mapped.length) return;
      // 行映射不一致（口径漂了）就以 Go 为准重建这张表；一致时不重建，只覆盖单元格
      if (!sameMappedRows(rows, mapped, ZT_TABLES.trend.cols)) {
        localDescs('trend', rows);
        tblTrend.setAll(rows);
        applyTrendSel();
        drawTrend();
        wireCells('trend', rows);
        return;
      }
      wireCells('trend', mapped);
    });
  }
  function wireTrendHotKey() {
    if (!hasBinding('TrendView')) return;
    var my = ++TRW.keyReq, list = hotKeyRows();     // 三档合并后的名单（2026-12-02），不是只有概念榜
    var localKey = trendHotKey(list);
    wireCall('TrendView', [list]).then(function (v) {
      if (my !== TRW.keyReq || !wireOk(v) || typeof v.hot_key !== 'string') return;
      if (v.hot_key === localKey) return;
      M.logs.push('[口径] 热度榜指纹与 Go 层不一致（JS 副本该更新了）：' + localKey + ' ≠ ' + v.hot_key);
      M.dirty = true;
      TR.hotKey = v.hot_key;            // 以 Go 为准，下一轮闸门用它比
    });
  }
  function drawTrend() {                          // draw_trend:1392-1420（2026-11-28 改：画到右侧两张图）
    // 页面中间那块图按要求删了；右侧上=该板块的当日分时（7709 0x0fb4），下=它的 100 日K，
    // 都跟着左侧选中的板块指数联动。「叠加对比全部」两张图各自叠加。
    var cvMin = $('#cvMinute'), cvDay = $('#cvDay');
    if (!window.ZTChart || !cvMin || !cvDay) return;
    if (!TR.rows.length) return;                  // :1398 没有数据直接返回（不画空图）
    // sel = 选中行的**身份**（kind|name）：缓存键、取数、图上线条高亮都用它；
    // selName = 给人看的板块名（标题/详情里绝不能印 "concept|新能源车"）。
    var sel = selectedTrendKey();
    var tr = trendRowByKey(sel);
    var selName = trendNameOf(tr);
    // names 喂给分时的是**缓存键**（TR.mins 按 key 缓存），charts.js 里显示时才换回板块名。
    var names = TR.overlay ? TR.rows.map(function (r) { return trendRowKey(r); }) : (sel ? [sel] : []);
    // 标题 = present.ChartTitleTrend（'板块指数 ' + 指数码 + ' ' + 板块名）。
    // 顺手修掉一处老错：以前这句取的是 `tr.index` —— 走势行**没有 index 字段**
    // （那是周期相位表里「指数」那一列的名字），BlockTrend wire 上真实字段是 `tr.code`
    // （概念/风格 880xxx、行业 881xxx），所以这句里的指数码一直是在蹭相位页留下的 M.selIdx。
    $('#chartTitle').textContent = '板块指数 ' + ((tr && tr.code) || M.selIdx || '') + ' ' + (selName || M.sel || '');
    $('#chartMeta').textContent = ((tr && tr.src) || '') +
      (tr && tr.bars && tr.bars.length ? (' 日K ' + tr.bars.length + ' 根') : '');
    /* 上：当日板块分时 */
    if (ensureMinute(names)) {                    // :1404-1408 取数中就画一行提示
      ZTChart.blockMinute(cvMin, null, { busyText: '正在取板块分时（7709，每板块 1 个请求）…' });
    } else if (TR.overlay) {
      ZTChart.blockMinuteOverlay(cvMin, TR.mins, TR.rows, sel, { names: names });
    } else {
      ZTChart.blockMinute(cvMin, TR.mins[sel] || null, {});   // 空态由 blockMinute 自己写（照 Python draw_minute）
    }
    /* 下：板块日K / 归一叠加 */
    if (TR.overlay) { ZTChart.blockOverlay(cvDay, TR.rows, sel); return; }   // draw_trend_overlay
    if (!tr || !tr.bars || !tr.bars.length) {
      ZTChart.kline(cvDay, [], { emptyText: '还没有该板块的日K（点「重新取数」）' });
      return;
    }
    ZTChart.blockKline(cvDay, tr);                 // draw_candles + paint_kline
  }
  function hasMin(key) { return Object.prototype.hasOwnProperty.call(TR.mins, key); }
  function ensureMinute(keys) {                    // ensure_minute:1366-1390
    var need = (keys || []).filter(function (k) { return k && !hasMin(k); });
    if (!need.length) return false;
    if (TR.minBusy) return true;                   // 已在取：本轮先画「取数中」
    TR.minBusy = true;
    var req = ++TR.minReq;
    // 状态里没日期时**别自己猜今天**：周末/节假日猜出来的日期站点没有分时（0x0fb4 只认交易日），
    // 整片板块分时都会画「取不到」。传 0 让后端按最近交易日对齐（trend.BlockMinute 会回退并在 label 写清楚）。
    var date = Number((M.status && M.status.date) || 0);
    TR.minReqDate = date;
    var jobs = need.map(function (kk) {
      // 分时绑定的签名是 BlockMinute(板块名, 日期, 档)（2026-12-02 起带档），
      // 而这里的入参是**缓存键 kind|name**：必须先按行还原出 (name, kind) 再调。
      // 直接把键当 name 传 → 后端查不到板块；只按 name 传 → 同名跨档顶包
      // （「聚氨酯」既是概念也是行业，两行会共用同一份分时）。
      var r = trendRowByKey(kk);
      var nm = r ? ztStr(r.name) : '';
      var kd = r ? trendRowKind(r) : '';
      if (nm === '' || kd === '') {                 // 行不在表里（异常路径）：从键里拆，别把整键当板块名
        var s = String(kk), p = s.indexOf('|');
        if (p >= 0) {
          if (kd === '') kd = s.slice(0, p);
          if (nm === '') nm = s.slice(p + 1);
        }
      }
      if (kd === '') kd = 'concept';
      return call('BlockMinute', nm, date, kd).then(function (d) {
        return { key: kk, name: nm, data: (d && !d.__err) ? d : null };
      }, function () { return { key: kk, name: nm, data: null }; });
    });
    Promise.all(jobs).then(function (got) {
      TR.minBusy = false;
      if (req !== TR.minReq) return;               // 参数换了，旧响应丢掉
      var okN = 0;
      for (var i = 0; i < got.length; i++) {
        TR.mins[got[i].key] = got[i].data;         // 缓存键 = kind|name（不是 name）
        if (got[i].data) okN++;
      }
      M.logs.push('板块分时完成：' + okN + '/' + got.length + '（7709 0x0fb4，date=' + date + '）');
      M.dirty = true;
      drawTrend();
    });
    return true;
  }
  function jumpTrend(name) {                        // jump_trend:1330-1343
    selectTab('trend');
    if (!TR.rows.length) reloadTrend();
    // 热度行只有 name，走势行按 kind|name 认身份 → 用**当前档**拼键（= api.TrendRowKey）。
    // 不拼档就会选到另一档：「聚氨酯」同时是概念板块名和行业板块名。
    if (name) { TR.pendingSel = HOT.kind + '|' + String(name); applyTrendSel(); }
  }
  function trendTick() {                            // on_tab_changed:1241 + _tick_refresh:1023-1030
    if (M.tab !== 'trend') return;
    var now = Date.now();
    if (now - TR.hotCheckAt < 60000) return;        // 60 秒闸门
    TR.hotCheckAt = now;
    var key = trendHotKey(hotKeyRows());            // 三档合并后的名单（只换 industry 档也会变）
    if (key !== TR.hotKey) { TR.hotKey = key; reloadTrend(); }
    wireTrendHotKey();                              // 顺手与 Go 比一遍指纹（只在真的过了闸门时）
  }
  function syncPanes(force) {                       // Python：每轮 stats 推 → render_promo/render_curve/render_hot
    promoSync(force);
    fetchHot(force);
  }

  function wirePaneControls() {
    onEach('input[name="hotKind"]', function (el) {
      el.onchange = function () { HOT.kind = el.value; renderHot(); };   // 切了就重渲染（Python render_hot）
    });
    $('#curveSmall').onchange = drawCurve;          // 勾选即时重画
    $('#curveZt').onchange = drawCurve;
    onEach('input[name="trDays"]', function (el) {
      el.onchange = function () { TR.days = el.value; reloadTrend(); };  // 换回看 → 重新取数
    });
    onEach('input[name="trSrc"]', function (el) {
      el.onchange = function () { TR.src = el.value; reloadTrend(); };   // 换数据源 → 重新取数
    });
    // 「看 日K/分时」单选按要求删了：右侧上=分时、下=日K 同时显示，没得切
    $('#trOnline').onchange = function () { TR.online = this.checked; reloadTrend(); };
    $('#trOverlay').onchange = function () { TR.overlay = this.checked; drawTrend(); };
    $('#btnTrend').onclick = function () { reloadTrend(); };
  }

  /* ---------------- 控件 ---------------- */
  function ymdInt(v) { return Number(String(v).replace(/-/g, '')); }

  function onTabChanged(tab) {
    if (tab === 'promo') drawCurve();                        // 画布可见了才画得准（Python 靠 <Configure>）
    if (tab === 'heat') renderHot();
    if (tab === 'trend') {                                   // on_tab_changed:1236-1242 懒加载
      if (!TR.rows.length) reloadTrend();
      else drawTrend();
    }
    if (tab === 'temp') renderCyclePanels();
    // 2026-11-28：右侧的分时/日K 只在「涨停列表」（个股）和「板块走势」（板块指数）两页显示，
    // 其它页（晋级率曲线/板块热度/周期相位/辨识度/情绪温度/事件流/日志）整块隐藏，不再蹭这两张图。
    if (tab === 'rows') loadCharts(true);
  }
  var SIDE_TABS = { rows: 1, trend: 1 };
  function selectTab(tab) {                                  // = ttk.Notebook.select(t)
    var btns = [];
    try { btns = document.querySelectorAll('#tabs button'); } catch (e) { btns = []; }
    for (var i = 0; i < btns.length; i++) {
      if (btns[i].dataset && btns[i].dataset.tab === tab) {
        for (var j = 0; j < btns.length; j++) btns[j].classList.remove('on');
        btns[i].classList.add('on');
        break;
      }
    }
    M.tab = tab;
    var panes = [];
    try { panes = document.querySelectorAll('.pane'); } catch (e) { panes = []; }
    for (i = 0; i < panes.length; i++) panes[i].classList.remove('on');
    var el = document.querySelector('#pane-' + tab);
    if (el) el.classList.add('on');
    var side = document.querySelector('#side');
    if (side) {
      if (SIDE_TABS[tab]) side.classList.remove('hide');
      else side.classList.add('hide');
    }
    onTabChanged(tab);
  }

  onEach('#tabs button', function (b) {
    b.onclick = function () { selectTab(b.dataset.tab); };
  });
  wirePaneControls();

  $('#btnStart').onclick = function () {
    call('SetMode', $('#mode').value === 'off' ? 'full' : $('#mode').value);
    call('StartScan').then(function (e) {
      if (e) M.logs.push('[启动失败] ' + e);
      M.dirty = true;
    });
  };
  $('#btnStop').onclick = function () { call('StopScan'); };
  $('#mode').onchange = function () { call('SetMode', $('#mode').value); };
  $('#btnCycle').onclick = function () {
    var days = Number($('#cycleDays').value) || 20;
    M.logs.push('[周期] 正在重算板块情绪周期（' + days + ' 日，可能要几十秒）…');
    M.dirty = true;
    call('CycleSnapshot', days, 0).then(function (r) {
      if (r && !r.error) { onEvent({ name: 'cycle:snapshot', payload: r, seq: ++M.seq }); }
      else if (r && r.error) { M.logs.push('[周期] ' + r.error); M.dirty = true; }
      // 周期快照不再喂「晋级率」页：那页只走 Promotion / PromoCurve（Python 的 stats 推送口径）
    });
  };
  // 「重取图表」只作用于右侧联动图（分时/日K）；三个页签各有自己的取数节奏
  $('#btnCharts').onclick = function () { loadCharts(true); };
  $('#filter').oninput = function () {
    M.filter = this.value.trim();
    tblRows.setAll(M.rows);
    if (M.cycle && M.cycle.rows) tblPhase.setAll(M.cycle.rows);
  };
  $('#btnCsv').onclick = function () {
    var t = tblRows;
    if (M.tab === 'phase') t = tblPhase;
    else if (M.tab === 'events') t = tblEvents;
    else if (M.tab === 'heat') t = tblHot;
    else if (M.tab === 'trend') t = tblTrend;
    var csv = t.csv();
    var blob = new Blob(['\ufeff' + csv], { type: 'text/csv;charset=utf-8' });
    var a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    // 热度页三档共用一张 hot 表：文件名不带档就会导出三个都叫 heat_20261113.csv 的文件，
    // 现场拿两份根本分不出谁是谁（2026-12-02 加行业档时一并改掉；其它页照旧）。
    a.download = (M.tab === 'heat' ? 'heat_' + HOT.kind : (M.tab || 'zt')) + '_' + ymdToday() + '.csv';
    a.click();
    setTimeout(function () { URL.revokeObjectURL(a.href); }, 3000);
  };
  document.addEventListener('keydown', function (e) {
    if (e.key === 'F5') { e.preventDefault(); location.reload(); }
  });

  // 只比列字段（Go 的 map 键序与 JS 的字面量顺序不同，不能直接 JSON.stringify）
  function sameMappedRows(a, b, cols) {
    if (!Array.isArray(a) || !Array.isArray(b) || a.length !== b.length) return false;
    for (var i = 0; i < a.length; i++) {
      for (var j = 0; j < cols.length; j++) {
        var k = cols[j].k, x = a[i][k], y = b[i][k];
        if (x === null || x === undefined) x = '';
        if (y === null || y === undefined) y = '';
        if (String(x) !== String(y)) return false;
      }
    }
    return true;
  }

  /* ---- 涨幅榜占位行：兜底副本（P2b）：绑定接通稳定后删；present 有对应用例钉着两边一致 ----
   * = present.PlaceholderRows：字段名与默认值必须照抄，这些行会进表格、也会进「导出 CSV」。 */
  var PH = { req: 0, src: null };
  function placeholderRowsLocal(list) {
    return (list || []).map(function (x) {
      return {
        code: x.code, name: x.name, status: 'touch', price: x.price, chg_pct: x.chg_pct,
        prev_close: x.prev_close, limit_up: x.limit_up, seal_amount: 0, first_seal: '-',
        last_seal: '-', open_times: 0, board_type: '-', lianban: '', style_blocks: '-',
        concept_blocks: '-', first_seal_src: '涨幅榜占位', obs_time: x.obs_time
      };
    });
  }

  /* ---- 列定义对账：ViewColumns 到手就与本地列定义比一遍（只在绑定可用时跑一次） ----
   * 不一致不改渲染（渲染照样吃自己的列 + 绑定回的单元格），只写一行日志：
   * 「Go 改了列、前端没跟上」这类事故以前只能靠肉眼发现。 */
  var COLS_CHECKED = false;
  function wireCheckColumns() {
    if (COLS_CHECKED || !hasBinding('ViewColumns')) return;
    COLS_CHECKED = true;
    Object.keys(ZT_TABLES).forEach(function (name) {
      var mine = ZT_TABLES[name].cols || [], tbl = ZT_TABLES[name].t;
      wireCall('ViewColumns', [name]).then(function (cols) {
        if (!Array.isArray(cols)) return;
        ZT_TABLES[name].goCols = cols;
        var diff = [];
        if (mine.length !== cols.length) diff.push('列数 ' + mine.length + '≠' + cols.length);
        for (var i = 0; i < Math.min(mine.length, cols.length); i++) {
          var a = mine[i], b = cols[i];
          if (a.k !== b.key) { diff.push('#' + i + ' ' + a.k + '≠' + b.key); continue; }
          if (ztStr(a.t) !== ztStr(b.title)) diff.push(a.k + '.title');
          if (ztStr(a.w) !== ztStr(b.w)) diff.push(a.k + '.w');
          if (ztStr(a.cls) !== ztStr(b.cls)) diff.push(a.k + '.cls');
          if (ztStr(a.align) !== ztStr(b.align)) diff.push(a.k + '.align');
          if (!!a.num !== !!b.num) diff.push(a.k + '.num');
          if (ztStr(a.sem) !== ztStr(b.sem)) diff.push(a.k + '.sem');
          if (tbl && !!tbl.sortable !== !!b.sortable) diff.push(a.k + '.sortable');
        }
        if (diff.length) call('Log', 'warn', '[口径] ' + name + ' 表列定义与 Go 层不一致：' + diff.join(' '));
      });
    });
  }

  /* ---------------- 启动 ---------------- */
  function boot() {
    var ok = hookRuntime();
    usePull = !ok;
    M.lastEvAt = Date.now();
    if (!go()) {
      M.logs.push('[绑定] window.go.api.App 未就绪：界面会先空着，每 2s 重试（若长期这样说明绑定没注入）');
      M.dirty = true;
      setInterval(function () { if (go()) { M.logs.push('[绑定] 绑定已就绪'); M.dirty = true; } }, 2000);
    }
    call('Status').then(function (s) { if (s && !s.__err) { M.status = s; M.dirty = true; } });
    wireCheckColumns();   // 五张表的列定义与 Go 对一遍（不一致只写日志，不改渲染）
    // 首轮全市场扫描约 1s，启动瞬间 Rows() 很可能还是空的 —— 必须重试，不能一次拉空就算了。
    var tries = 0;
    (function fetchRows() {
      call('Rows').then(function (rows) {
        if (rows && rows.length) { setRows(rows); M.dirty = true; return; }
        if (++tries < 8) setTimeout(fetchRows, 1500);
        else { M.logs.push('[数据] 连续 8 次 Rows() 为空：看“日志”页有没有扫描相关的报错'); M.dirty = true; }
      });
    })();
    call('TopMovers', 30).then(function (list) {
      if (!list || !list.length) return;
      if (!M.rows.length) {
        $('#sideInfo').textContent = '当前非交易时段/尚未扫到涨停，显示本轮涨幅前 30（点“启动”开始盯盘）';
        var asRows = placeholderRowsLocal(list);   // 兜底副本（P2b）：先同步出占位行
        PH.src = list;
        setRows(asRows);
        M.dirty = true;
        // 占位行的字段名与默认值也是口径（会进表格，也会进「导出 CSV」）。
        // 这里不再整表换掉：Go 回的占位行只与当前这批比对，不一致就按 key 覆盖单元格
        // （wireCells 干的事），换 UI 时那份完整定义照抄 present.PlaceholderRows 即可。
        var my = ++PH.req, src = list;
        wireCall('PlaceholderRows', [list]).then(function (rows) {
          if (my !== PH.req || PH.src !== src) return;   // 期间真行已经进来了：占位行不作数
          if (!Array.isArray(rows)) return;
          // 只验口径、不换行集：行集由前端掌管（排序/过滤/CSV 都按原始字段）
          if (sameMappedRows(rows, M.rows, ZT_TABLES.row.cols)) wireCells('row', M.rows);
          else call('Log', 'warn', '[口径] 占位行字段与 Go 层不一致（JS 副本该更新了）');
        });
      }
    });
    setInterval(function () {
      render();
      // Python 里 stats 每轮推一次 → render_promo/render_curve/render_hot；
      // 这里按「轮次变了 / 20 秒」拉一次 Promotion+PromoCurve+HotBlocks，再按 60 秒闸门看要不要重取板块日K。
      syncPanes();
      trendTick();
    }, RENDER_TICK_MS);
    // 主通道 = Wails 事件；兜底通道 = App.Pull(cursor) 长轮询（onEvent 按 seq 去重，双通道安全）。
    // 以前只在 hookRuntime 失败时才 Pull：一旦「事件没送达 + 首轮全市场扫描还没跑完」，
    // 界面就永远空白（用户看到的「所有行情都不显示」）。3s 无动静就自动转 Pull。
    setInterval(function () {
      if (pullBusy) return;
      if (Date.now() - M.lastEvAt < 3000) return;
      if (!usePull) {
        usePull = true;
        M.logs.push('[通道] 事件通道 3s 无动静 → 改用 Pull 长轮询兜底');
        M.dirty = true;
      }
      pullLoop();
    }, 1000);
    // 后端每 5 分钟会自动推一次 cycle:snapshot；这里只是「有过快照但 8 分钟没再更新」的兜底
    setInterval(function () {
      if (M.cycle && Date.now() - M.lastCycleAt > 8 * 60000) $('#btnCycle').click();
    }, 30000);
    if (usePull) pullLoop();
    // 三个页的初始态：顶部 label 保持「晋级率：计算中…」（Python _statbar:665），
    // curve_note 空、trend_note 用 HTML 里那句初始文案；第一轮数据到位后再刷。
    renderPromoBar();
    renderCurve();
    renderHot();
    syncPanes(true);
  }
  boot();

  // 自检用：三个页的纯函数 + 状态，tools_test/frontend_check.mjs 直接调
  window.__ztPanes = {
    PROMO: PROMO, HOT: HOT, TR: TR,
    tblHot: tblHot, tblTrend: tblTrend, tblRows: tblRows, rowCols: rowCols,
    promoSummaryText: promoSummaryText, promoNoteText: promoNoteText,
    curveNoteText: curveNoteText, trendNoteText: trendNoteText,
    trendRows: trendRows, reloadTrend: reloadTrend, renderHot: renderHot,
    hotKindNote: hotKindNote, hotKeyRows: hotKeyRows, hotReady: hotReady,
    HOT_KINDS: HOT_KINDS, trendRowKey: trendRowKey, trendRowKind: trendRowKind,
    jumpTrend: jumpTrend, selectTab: selectTab, syncPanes: syncPanes, trendTick: trendTick,
    // P2b：口径接线（tools_test/present_parity.mjs 用：把同一批桩数据分别喂给
    // 「JS 兜底副本」与「Go 绑定回来的值」，逐字符串对比）
    ZT_TABLES: ZT_TABLES, statusCls: statusCls, rowCls: rowCls, sideText: sideText,
    showSideInfo: showSideInfo, trendHotKey: trendHotKey,
    ztCell: ztCell, ztRowDesc: ztRowDesc, localDescs: localDescs, paintCell: paintCell,
    statusBitsLocal: statusBitsLocal, bitHTML: bitHTML, identCardsLocal: identCardsLocal,
    identHTML: identHTML, eventRowsLocal: eventRowsLocal, placeholderRowsLocal: placeholderRowsLocal,
    wireCells: wireCells, wireTrendView: wireTrendView, wireStatusBits: wireStatusBits,
    wirePromoText: wirePromoText, wireEvents: wireEvents, WREQ: WREQ, ST: ST, EV: EV,
    IDC: IDC, PTXT: PTXT, TRW: TRW, PH: PH, wireOk: wireOk
  };
})();
