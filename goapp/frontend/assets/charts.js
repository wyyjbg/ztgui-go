/* =============================================================================
 * charts.js —— 涨停盯盘（Go/Wails）前端的 Canvas 2D 图表库
 *
 * 从 Python Tkinter 版 zt_gui.py 的绘制原语逐条移植：
 *   paint_stock_minute / draw_minute  ->  ZTChart.minute
 *   paint_kline / draw_candles        ->  ZTChart.kline
 *   render_hot（表格 -> 条形图）        ->  ZTChart.heat
 *   draw_trend_overlay                ->  ZTChart.trend100
 *   draw_temp + draw_avg              ->  ZTChart.tempAvg（上下叠加、交易日对齐）
 *   draw_curve                        ->  ZTChart.promo
 *   render_cycle（相位表 -> 时间线）    ->  ZTChart.phase
 *
 * 数据字段名严格照 goapp/API.md §4 / §3（与 Python 侧一致），对外签名照 §5。
 * 只画自己那块 canvas；空数据画「无数据」占位；字体只用本机自带的中文字体。
 * ============================================================================= */
(function (root) {
  'use strict';

  /* ------------------------------------------------------------------
   * 0. 配色 / 字体（深色主题，和 fe-shell 的底色一致）
   * ------------------------------------------------------------------ */
  var C = {
    up: '#e0483f',            // 涨 / 红（Python 里是 #e05555，按新规范统一）
    down: '#1fa860',          // 跌 / 绿
    fg: '#d8dee9',            // 主文字
    grid: '#2b3240',          // 网格
    border: '#39414f',        // 画框（Python #3a3f46）
    axis: '#6b7280',          // 昨收(0%) 基线
    muted: '#8a93a2',         // 轴标签
    faint: '#5b6472',
    bg: '#15181d',            // canvas 底色（容器 CSS 也写一份，防止闪白）
    panel: 'rgba(10,12,16,0.92)',
    bandUp: '#42211f',        // 分时线在昨收上方时的填充带
    bandDown: '#1c3b2c',
    volUp: 'rgba(224,72,63,0.72)',
    volDown: 'rgba(31,168,96,0.66)',
    minute: '#ffd166',        // 分时价格线（同 Python）
    vwap: '#7fb0d0',          // 分时均价线（蓝虚线）
    seal: '#ff6b6b',          // 首封竖线
    sealText: '#ff9c9c',
    touch: '#c8863a',         // 首次触板竖线
    limit: '#e0483f',         // 涨停价横线
    main: '#ffd166',          // 主线（总晋级率 / 温度线）
    ma: { 5: '#ffd166', 10: '#4fc3f7', 20: '#b07ee8', 60: '#8ee06a' },
    series: ['#4fc3f7', '#8ee06a', '#e05fd0', '#ff8a5c', '#9aa7ff', '#c8b46a',
             '#ffd166', '#7fb0d0', '#e0483f', '#1fa860', '#b07ee8', '#6fd0c0'],
    phase: { S0: '#3d4653', S1: '#e0483f', S2: '#d78f3a', S3: '#1fa860', S4: '#4fc3f7', S9: '#7a5f96' },
    phaseName: { S0: '观察', S1: '一致主升', S2: '分歧', S3: '承接修复', S4: '二阶段', S9: '退潮' },
    tempHot: '#ff6b6b', tempMid: '#ffd166', tempCool: '#7fb0d0',
  };

  /* 中文标签：12/13px 系统字体；数字仍走等宽（Consolas 是 Windows 自带，不引外部） */
  var FAMILY = '"Microsoft YaHei", "PingFang SC", sans-serif';
  var MONOF = 'Consolas, Menlo, "Microsoft YaHei", monospace';
  var FONT = {
    t12: '12px ' + FAMILY,
    t13: '13px ' + FAMILY,
    t12b: 'bold 12px ' + FAMILY,
    t13b: 'bold 13px ' + FAMILY,
    n12: '12px ' + MONOF,
    n13: '13px ' + MONOF
  };

  /* 分时横轴：连续竞价 240 分钟栅格（午休不占位），纵轴以昨收(0%) 居中 —— 同 Python */
  var AM_OPEN = 9 * 60 + 30, AM_CLOSE = 11 * 60 + 30;
  var PM_OPEN = 13 * 60, PM_CLOSE = 15 * 60;
  var SESS_SPAN = 240.0, SESS_MID = 120.0;
  var SESS_TICKS = [[9, 30, '09:30'], [10, 30, '10:30'], [11, 30, '11:30/13:00'],
                    [14, 0, '14:00'], [15, 0, '15:00']];

  /* ------------------------------------------------------------------
   * 1. 小工具（数值安全 / 时间换算 / 文本）
   * ------------------------------------------------------------------ */
  function isNum(v) { return typeof v === 'number' && isFinite(v); }

  /* 任何 null/undefined/''/NaN 一律落到默认值，绝不让 NaN 进到坐标里 */
  function num(v, dflt) {
    if (v === null || v === undefined || v === '' || v === false) return dflt === undefined ? NaN : dflt;
    var n = (typeof v === 'number') ? v : Number(v);
    return isFinite(n) ? n : (dflt === undefined ? NaN : dflt);
  }
  function nz(v) { var n = num(v, NaN); return isFinite(n) ? n : 0; }
  function clamp(v, lo, hi) { return v < lo ? lo : (v > hi ? hi : v); }

  function mmOf(label) {                       /* '0931'/'09:31'/'14:13:03' -> 当天分钟数 */
    var s = String(label === null || label === undefined ? '' : label).trim().replace(/:/g, '');
    if (s.length < 4 || !/^\d/.test(s.slice(0, 4))) {
      if (!/^\d{4}/.test(s.slice(0, 4))) return null;
    }
    var hh = parseInt(s.slice(0, 2), 10), mm = parseInt(s.slice(2, 4), 10);
    if (!isFinite(hh) || !isFinite(mm)) return null;
    return hh * 60 + mm;
  }
  function hhmm(label) {                        /* -> 'HH:MM'（显示用） */
    var s = String(label === null || label === undefined ? '' : label).trim().replace(/:/g, '');
    return s.length >= 4 ? (s.slice(0, 2) + ':' + s.slice(2, 4)) : String(label || '');
  }
  function sessGridFrac(hh, mm) {               /* (时,分) -> 0..1 */
    var m = hh * 60 + mm;
    var x = (m <= AM_CLOSE) ? (m - AM_OPEN) : (SESS_MID + Math.max(0, m - PM_OPEN));
    return clamp(x / SESS_SPAN, 0, 1);
  }
  function sessFrac(label) {                    /* 时间 -> 0..1（午休不占位） */
    var m = mmOf(label);
    if (m === null) return null;
    var x = (m <= AM_CLOSE) ? (m - AM_OPEN) : (SESS_MID + Math.max(0, m - PM_OPEN));
    return clamp(x / SESS_SPAN, 0, 1);
  }
  function sessX(x0, x1, label) {               /* 解析不了退回 x0 */
    var f = sessFrac(label);
    return f === null ? x0 : x0 + (x1 - x0) * f;
  }
  function symHalf(center, lo, hi, pad, floor) { /* 对称半量程：昨收(0%) 正好居中 */
    var h = Math.max(Math.abs(hi - center), Math.abs(center - lo)) * (pad || 1.07);
    return Math.max(h, floor || 0);
  }

  function fmtDay(d) { var s = String(d === null || d === undefined ? '' : d); return s.length >= 8 ? s.slice(4, 6) + '-' + s.slice(6, 8) : s; }
  function fmtDayFull(d) { var s = String(d === null || d === undefined ? '' : d); return s.length === 8 ? s.slice(0, 4) + '-' + s.slice(4, 6) + '-' + s.slice(6, 8) : s; }
  function fixed(v, n) { return isNum(v) ? v.toFixed(n === undefined ? 2 : n) : '-'; }
  function signed(v, n) { return isNum(v) ? (v >= 0 ? '+' : '') + v.toFixed(n === undefined ? 2 : n) : '-'; }
  function pct(v, n) { return isNum(v) ? signed(v, n === undefined ? 2 : n) + '%' : '-'; }
  function amtShort(v) {
    var a = nz(v);
    if (Math.abs(a) >= 1e8) return (a / 1e8).toFixed(2) + '亿';
    if (Math.abs(a) >= 1e4) return (a / 1e4).toFixed(0) + '万';
    return String(Math.round(a));
  }
  function volShort(v) {
    var a = nz(v);
    if (!a) return '0';
    return a >= 1e4 ? (a / 1e4).toFixed(0) + '万手' : (Math.round(a) + '手');
  }
  function priceDigits(lo, hi) {
    var r = Math.abs(hi - lo);
    if (r >= 2000) return 0;
    if (r >= 200) return 1;
    return 2;
  }
  function niceStep(range, want) {
    if (!(range > 0)) return 1;
    var raw = range / Math.max(1, want);
    var mag = Math.pow(10, Math.floor(Math.log(raw) / Math.LN10));
    var cand = [1, 2, 2.5, 5, 10], best = mag;
    for (var i = 0; i < cand.length; i++) { if (cand[i] * mag >= raw) { best = cand[i] * mag; break; } }
    return best;
  }
  function tempColor(v) {
    var t = nz(v);
    return t >= 80 ? C.tempHot : (t < 40 ? C.tempCool : C.tempMid);
  }
  function tempBand(v) {                        /* 分档文案（同 draw_temp 的刻度语义） */
    var t = nz(v);
    if (t >= 80) return '亢奋';
    if (t >= 60) return '温和偏热';
    if (t >= 40) return '温和';
    if (t >= 20) return '退潮';
    return '冰点';
  }

  /* ------------------------------------------------------------------
   * 2. canvas 适配（DPR + resize）与交互状态
   * ------------------------------------------------------------------ */
  var STATES = new Map();
  var CUR_DPR = 1;

  function cssSize(canvas, key) {
    var v = 0;
    try { v = canvas['client' + key]; } catch (e) { v = 0; }
    if (!(v > 0) && canvas.style) {
      var s = parseFloat(canvas.style[key === 'Width' ? 'width' : 'height']);
      if (isFinite(s) && s > 0) v = s;
    }
    if (!(v > 0)) {
      var a = key === 'Width' ? 'width' : 'height';
      if (isNum(canvas[a]) && canvas[a] > 0 && (canvas['client' + key] === undefined)) v = canvas[a];
    }
    return v > 0 ? v : (key === 'Width' ? 320 : 200);
  }

  function stateOf(canvas) {
    var st = STATES.get(canvas);
    if (!st) {
      st = {
        canvas: canvas, w: 0, h: 0, dpr: 0, name: '', args: null, draw: null,
        hidden: {}, hover: null, pick: null, legend: [], bound: false, ro: null,
        lastCss: '', geom: null
      };
      STATES.set(canvas, st);
    }
    return st;
  }

  /* fit：DPR 缩放 + 清屏，返回绘图上下文包。所有绘制函数第一件事就是调它。 */
  function fit(canvas, opt) {
    if (!canvas) return null;
    opt = opt || {};
    var st = stateOf(canvas);
    var dpr = num(opt.dpr, 0) || num(root.devicePixelRatio, 1) || 1;
    if (dpr < 1) dpr = 1;
    var cw = Math.max(1, Math.round(cssSize(canvas, 'Width')));
    var chh = Math.max(1, Math.round(cssSize(canvas, 'Height')));
    var bw = Math.max(1, Math.round(cw * dpr)), bh = Math.max(1, Math.round(chh * dpr));
    if (canvas.width !== bw) canvas.width = bw;
    if (canvas.height !== bh) canvas.height = bh;
    var ctx = (canvas.getContext && canvas.getContext('2d')) || null;
    if (!ctx) return null;
    if (ctx.setTransform) ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    if (ctx.clearRect) ctx.clearRect(0, 0, cw, chh);
    st.w = cw; st.h = chh; st.dpr = dpr; st.ctx = ctx; st.lastCss = cw + 'x' + chh;
    CUR_DPR = dpr;
    return { ctx: ctx, W: cw, H: chh, dpr: dpr, st: st };
  }

  function snap(g, v) { return Math.round(v * g.dpr) / g.dpr; }
  function snapHalf(g, v) { return (Math.round(v * g.dpr - 0.5) + 0.5) / g.dpr; }

  /* 图元：每个都显式设颜色，方便离线自检（也方便假 2D 上下文记录） */
  function gLine(g, x1, y1, x2, y2, color, width, dash) {
    var ctx = g.ctx;
    ctx.strokeStyle = color;
    ctx.lineWidth = width === undefined ? 1 : width;
    if (ctx.setLineDash) ctx.setLineDash(dash && dash.length ? dash : []);
    ctx.beginPath();
    ctx.moveTo(snap(g, x1), snap(g, y1));
    ctx.lineTo(snap(g, x2), snap(g, y2));
    ctx.stroke();
  }
  function gPath(g, pts, color, width, dash, close) {
    if (!pts || pts.length < 2) return;
    var ctx = g.ctx;
    ctx.strokeStyle = color;
    ctx.lineWidth = width === undefined ? 1 : width;
    if (ctx.setLineDash) ctx.setLineDash(dash && dash.length ? dash : []);
    ctx.beginPath();
    ctx.moveTo(snap(g, pts[0][0]), snap(g, pts[0][1]));
    for (var i = 1; i < pts.length; i++) ctx.lineTo(snap(g, pts[i][0]), snap(g, pts[i][1]));
    if (close) ctx.closePath();
    ctx.stroke();
  }
  function gFillPath(g, pts, color) {
    if (!pts || pts.length < 3) return;
    var ctx = g.ctx;
    ctx.fillStyle = color;
    ctx.beginPath();
    ctx.moveTo(snap(g, pts[0][0]), snap(g, pts[0][1]));
    for (var i = 1; i < pts.length; i++) ctx.lineTo(snap(g, pts[i][0]), snap(g, pts[i][1]));
    ctx.closePath();
    ctx.fill();
  }
  function gRect(g, x, y, w, h, fill, stroke, lw) {
    if (!(w > 0) && !(h > 0)) { w = w || 0.01; h = h || 0.01; }
    var ctx = g.ctx;
    if (fill) { ctx.fillStyle = fill; ctx.fillRect(snap(g, x), snap(g, y), snap(g, w), snap(g, h)); }
    if (stroke) {
      ctx.strokeStyle = stroke; ctx.lineWidth = lw === undefined ? 1 : lw;
      if (ctx.setLineDash) ctx.setLineDash([]);
      ctx.strokeRect(snap(g, x), snap(g, y), snap(g, w), snap(g, h));
    }
  }
  function gDot(g, x, y, r, color) {
    var ctx = g.ctx;
    if (ctx.beginPath) {
      ctx.fillStyle = color;
      ctx.beginPath();
      ctx.arc(snap(g, x), snap(g, y), Math.max(0.5, r), 0, Math.PI * 2);
      ctx.fill();
    }
  }
  function textW(g, s, font) {
    var ctx = g.ctx;
    if (ctx.measureText) {
      try {
        ctx.font = font;
        var m = ctx.measureText(String(s));
        if (m && isNum(m.width)) return m.width;
      } catch (e) { /* 忽略，退回估算 */ }
    }
    var w = 0;
    s = String(s);
    var em = parseFloat(font) || 12;
    for (var i = 0; i < s.length; i++) w += s.charCodeAt(i) > 255 ? em : em * 0.56;
    return w;
  }
  function clipText(g, s, maxW, font) {
    s = String(s === null || s === undefined ? '' : s);
    if (!maxW || maxW <= 0) return s;
    if (textW(g, s, font) <= maxW) return s;
    var out = '';
    for (var i = 0; i < s.length; i++) {
      if (textW(g, out + s.charAt(i) + '…', font) > maxW) break;
      out += s.charAt(i);
    }
    return out + '…';
  }
  function gText(g, x, y, s, o) {
    if (s === null || s === undefined || s === '') return;
    o = o || {};
    var font = o.font || FONT.t12;
    var ctx = g.ctx;
    ctx.fillStyle = o.fill || C.muted;
    ctx.font = font;
    ctx.textAlign = o.align || 'left';
    ctx.textBaseline = o.baseline || 'middle';
    if (o.maxW) s = clipText(g, s, o.maxW, font);
    ctx.fillText(String(s), snap(g, x), snap(g, y));
  }
  function gFrame(g, x, y, w, h, color) { gRect(g, x, y, w, h, null, color || C.border, 1); }

  /* 占位（空数据）：第一行必须是「无数据」，方便离线断言 */
  function placeholder(g, big, hint) {
    big = big || '无数据';
    gText(g, g.W / 2, g.H / 2 - (hint ? 9 : 0), big, { fill: C.muted, font: FONT.t13, align: 'center' });
    if (hint) gText(g, g.W / 2, g.H / 2 + 11, hint, { fill: C.faint, font: FONT.t12, align: 'center', maxW: g.W - 20 });
  }

  function drawError(canvas, name, err) {
    var g = fit(canvas);
    if (!g) return;
    gText(g, g.W / 2, g.H / 2, '无数据（画图失败：' + name + '）', { fill: '#ff9c9c', font: FONT.t12, align: 'center' });
    gText(g, g.W / 2, g.H / 2 + 16, String((err && err.message) || err || ''), { fill: C.faint, font: FONT.t12, align: 'center', maxW: g.W - 20 });
  }

  function header(g, left, right) {
    if (left) gText(g, 10, 15, left, { fill: C.fg, font: FONT.t13b, maxW: right ? g.W * 0.55 : g.W - 20 });
    if (right) gText(g, g.W - 10, 15, right, { fill: C.muted, font: FONT.n12, align: 'right', maxW: g.W * 0.45 });
  }
  function footer(g, y, text, fill, maxW) {
    gText(g, 10, y, text, { fill: fill || C.faint, font: FONT.t12, maxW: maxW || (g.W - 20) });
  }

  /* 读数框（hover） */
  function readout(g, x, y, lines, o) {
    o = o || {};
    var pad = 7, lh = 17, i;
    var wMax = 0;
    for (i = 0; i < lines.length; i++) wMax = Math.max(wMax, textW(g, lines[i].t, lines[i].font || FONT.n12));
    var w = wMax + pad * 2 + (o.swatch ? 12 : 0);
    var h = lines.length * lh + pad * 2 - 3;
    var bx = x + 12, by = y - h / 2;
    if (bx + w > g.W - 4) bx = x - 12 - w;
    if (bx < 4) bx = 4;
    if (by < 4) by = 4;
    if (by + h > g.H - 4) by = g.H - 4 - h;
    gRect(g, bx, by, w, h, C.panel, C.border, 1);
    for (i = 0; i < lines.length; i++) {
      var L = lines[i];
      gText(g, bx + pad, by + pad + i * lh + 3, L.t, { fill: L.fill || C.fg, font: L.font || FONT.n12, align: 'left' });
    }
  }

  /* 图例（可点选：opt.clickable / trend100 强制可点） */
  function legendRow(g, x, y, items, maxRight) {
    var lx = x;
    g.st.legend = g.st.legend || [];
    for (var i = 0; i < items.length; i++) {
      var it = items[i];
      var tw = textW(g, it.t, FONT.t12);
      if (lx + 22 + tw > maxRight) break;
      gLine(g, lx, y, lx + 16, y, it.col, 3);
      gText(g, lx + 21, y, it.t, { fill: it.dim ? C.faint : C.muted, font: FONT.t12, align: 'left' });
      if (it.key) g.st.legend.push({ x0: lx, x1: lx + 21 + tw, y0: y - 8, y1: y + 8, key: it.key });
      lx += 26 + tw;
    }
    return lx;
  }

  /* 交互绑定：hover / click 只在浏览器里有效（Node 自检时 addEventListener 不存在） */
  function bindInteract(canvas, st, name, args, fn) {
    st.name = name; st.args = args; st.draw = fn;
    if (st.bound || typeof canvas.addEventListener !== 'function') { st.bound = !!st.bound; return; }
    st.bound = true;
    canvas.addEventListener('mousemove', function (ev) {
      var p = pointerPos(canvas, ev);
      var idx = null;
      if (st.pick && p) { try { idx = st.pick(p.x, p.y); } catch (e) { idx = null; } }
      var changed = (idx === null) !== (st.hover === null) ||
                    (idx !== null && st.hover && st.hover.idx !== idx) ||
                    (idx !== null && !st.hover);
      st.hover = idx === null ? null : { idx: idx, x: p.x, y: p.y };
      st.pickXY = p;
      if (changed) redraw(st);
    });
    canvas.addEventListener('mouseleave', function () {
      if (st.hover) { st.hover = null; redraw(st); }
    });
    canvas.addEventListener('click', function (ev) {
      var p = pointerPos(canvas, ev);
      if (!p || !st.legend || !st.legend.length) return;
      for (var i = 0; i < st.legend.length; i++) {
        var b = st.legend[i];
        if (p.x >= b.x0 && p.x <= b.x1 && p.y >= b.y0 && p.y <= b.y1) {
          st.hidden[b.key] = !st.hidden[b.key];
          if (st.onLegendPick) st.onLegendPick(b.key, st.hidden[b.key]);
          redraw(st);
          return;
        }
      }
    });
    observeResize(canvas, st);
  }
  function pointerPos(canvas, ev) {
    if (!ev) return null;
    if (isNum(ev.offsetX) && isNum(ev.offsetY)) return { x: ev.offsetX, y: ev.offsetY };
    var r = canvas.getBoundingClientRect ? canvas.getBoundingClientRect() : null;
    if (!r) return null;
    return { x: ev.clientX - r.left, y: ev.clientY - r.top };
  }
  function observeResize(canvas, st) {
    if (st.ro || typeof root.ResizeObserver !== 'function') return;
    try {
      var run = function () {
        st.roRaf = 0;
        var cw = Math.max(1, Math.round(cssSize(canvas, 'Width')));
        var chh = Math.max(1, Math.round(cssSize(canvas, 'Height')));
        if ((cw + 'x' + chh) === st.lastCss) return;   /* 只换 DPR 不重画，避免回环 */
        redraw(st);
      };
      /* 重绘本身会写 canvas.width/height，同一帧内回灌 ResizeObserver，
         Chromium 就报「ResizeObserver loop completed with undelivered notifications」
         （2026-11-16 12:34 窗口变化时一次刷 7 条，污染 ztgui.log 的 前端[err]）。
         推迟到下一帧、且每帧最多一次即可拆开回环；显示结果与 Python 版一致（只是少一次同步重绘）。 */
      st.ro = new root.ResizeObserver(function () {
        if (st.roRaf) return;
        if (typeof root.requestAnimationFrame === 'function') {
          st.roRaf = root.requestAnimationFrame(run);
        } else {
          run();
        }
      });
      st.ro.observe(canvas);
    } catch (e) { st.ro = null; }
  }
  function redraw(st) {
    if (!st.draw) return;
    try { st.draw.apply(null, st.args); }
    catch (e) { try { drawError(st.canvas, st.name, e); } catch (e2) { /* 忽略 */ } }
  }

  /* 公共包装：任何一张图画崩了只影响它自己，并给出「无数据（画图失败）」占位 */
  function guard(name, fn) {
    return function (canvas) {
      var args = Array.prototype.slice.call(arguments, 0);
      try { return fn.apply(null, args); }
      catch (e) { try { drawError(canvas, name, e); } catch (e2) { /* 忽略 */ } return undefined; }
    };
  }

  /* ------------------------------------------------------------------
   * 3. 分时图  minute(canvas, data, opt)
   *    data: {points:[{t,p,v}]}（也兼容 [[t,p,v]] / pts）
   *    opt:  {firstSeal, firstTouch, limit, name, prevClose, segments}
   * ------------------------------------------------------------------ */
  function normMinute(data) {
    var arr = null;
    if (Array.isArray(data)) arr = data;
    else if (data) arr = data.points || data.pts || data.series || data.mins || null;
    var out = [];
    if (!arr || !arr.length) return out;
    for (var i = 0; i < arr.length; i++) {
      var q = arr[i], t, p, v;
      if (q === null || q === undefined) continue;
      if (Array.isArray(q)) { t = q[0]; p = q[1]; v = q[2]; }
      else { t = (q.t !== undefined ? q.t : q.time); p = (q.p !== undefined ? q.p : q.price); v = (q.v !== undefined ? q.v : q.vol); }
      if (t === undefined || t === null) t = '';
      var pn = num(p, NaN);
      out.push({ t: String(t), p: pn, v: nz(v) });
    }
    return out;
  }

  function minuteInner(canvas, data, opt) {
    opt = opt || {};
    var g = fit(canvas, opt);
    if (!g) return;
    bindInteract(canvas, g.st, 'minute', [canvas, data, opt], minuteInner);
    g.st.pick = null; g.st.legend = [];

    var pts = normMinute(data);
    if (!pts.length) { placeholder(g, '无数据', opt.emptyText || '没有当日分时数据'); return; }

    var limit = num(opt.limit, 0), prev = num(opt.prevClose, 0);
    if (!prev && data) prev = num(data.prevClose !== undefined ? data.prevClose : data.prev, 0);
    var name = opt.name || (data && data.name) || '';

    var pmin = Infinity, pmax = -Infinity, n = pts.length, i;
    var valid = [];
    for (i = 0; i < n; i++) {
      if (isNum(pts[i].p) && pts[i].p > 0) {
        valid.push(i);
        if (pts[i].p < pmin) pmin = pts[i].p;
        if (pts[i].p > pmax) pmax = pts[i].p;
      }
    }
    if (!valid.length) { placeholder(g, '无数据', '分时价格全为空'); return; }

    var ctr = prev || (pmax + pmin) / 2;
    var hiB = pmax, loB = pmin;
    if (limit > 0) hiB = Math.max(hiB, limit);
    if (prev > 0) loB = Math.min(loB, prev);
    /* 上下量程**不再强制对称**（2026-11-28 用户要求：开盘就涨停的票，线贴在顶部、
       开板回落几乎看不出）。零轴仍然是昨收(0%)，只是上/下各按当日数据自适应，
       两边至少留 0.6% 昨收的余量，避免 pmax==pmin（一字板）时量程退化成 0。 */
    var halfUp = Math.max((hiB - ctr) * 1.06, Math.max(ctr * 0.006, 1e-6));
    var halfDn = Math.max((ctr - loB) * 1.06, Math.max(ctr * 0.006, 1e-6));
    if (!(halfUp > 0)) halfUp = Math.max(Math.abs(ctr) * 0.01, 1e-6);
    if (!(halfDn > 0)) halfDn = Math.max(Math.abs(ctr) * 0.01, 1e-6);

    /* 版面：上=价格（昨收 0% 居中） 下=成交量 */
    var x0 = 58, x1 = g.W - 62;
    var top = 34, footH = 18;
    if (x1 - x0 < 40 || g.H < 90) { placeholder(g, '无数据', '窗口太小'); return; }
    var bottom = Math.max(top + 120, g.H - footH);
    var vh = Math.max(24, Math.round((bottom - top) * 0.20));
    var vbot = bottom, vtop = vbot - vh, pbv = vtop - 16;
    /* 昨收(0%) 这条线的位置**按上下量程分配**，不再固定居中。
       2026-11-28 现场：600825 全天一字板（12.36，昨收 11.24）→ 下量程只用到 0.6%，
       若把 0% 线钉在画布正中，分时线贴顶、下方 97.7% 全是空白（用户报「分时显示数据异常」）。
       夹到 10%~90% 之间：0% 线不会贴边，标签也放得下。 */
    var pH = pbv - top; if (pH <= 0) pH = 1;
    var fracUp = clamp(halfUp / (halfUp + halfDn), 0.10, 0.90);
    var mid = top + pH * fracUp;
    var ampUp = mid - top, ampDn = pbv - mid;
    if (ampUp <= 0) ampUp = 1;
    if (ampDn <= 0) ampDn = 1;
    var amp = (pH) / 2;   // 兼容旧字段（诊断/geom 用）

    function X(lab) { return sessX(x0, x1, lab); }
    function Y(p) { return p >= ctr ? mid - (p - ctr) / halfUp * ampUp : mid + (ctr - p) / halfDn * ampDn; }

    /* 时间轴（价格区 + 量区共用） */
    for (i = 0; i < SESS_TICKS.length; i++) {
      var tk = SESS_TICKS[i], tx = x0 + (x1 - x0) * sessGridFrac(tk[0], tk[1]);
      gLine(g, tx, top, tx, vbot, C.grid, 1);
      gText(g, tx, vbot + 10, tk[2], {
        fill: C.muted, font: FONT.n12,
        align: i === 0 ? 'left' : (i === SESS_TICKS.length - 1 ? 'right' : 'center')
      });
    }
    /* 纵轴：以昨收(0%) 为中点对称，左价格 右涨幅 */
    var kk = [1.0, 0.5, 0.0, -0.5, -1.0];
    for (i = 0; i < kk.length; i++) {
      var pv = ctr + (kk[i] >= 0 ? halfUp : halfDn) * kk[i], yy = Y(pv);
      gLine(g, x0, yy, x1, yy, C.grid, 1);
      gText(g, x0 - 6, yy, pv.toFixed(2), { fill: C.muted, font: FONT.n12, align: 'right' });
      if (prev > 0) gText(g, x1 + 6, yy, signed((pv / prev - 1) * 100, 1) + '%', { fill: C.faint, font: FONT.n12, align: 'left' });
    }
    gFrame(g, x0, top, x1 - x0, pbv - top);
    gFrame(g, x0, vtop, x1 - x0, vh);

    /* 封板段底纹（opt.segments = '09:31-10:02 10:15-11:20'，同 Python 的 seal_segments） */
    var segs = opt.segments || (data && data.seal_segments);
    if (segs && prev >= 0) {
      var parts = String(segs).split(/\s+/);
      for (i = 0; i < parts.length; i++) {
        var ab = parts[i].split('-');
        if (ab.length !== 2) continue;
        var xa = X(ab[0]), xb = X(ab[1]);
        if (xb > xa) gRect(g, xa, top, xb - xa, pbv - top, '#3a1c1c');
      }
    }

    /* 昨收基线 + 涨停线 */
    if (prev > 0) {
      gLine(g, x0, mid, x1, mid, C.axis, 1, [5, 3]);
      gText(g, x1 - 4, mid - 10, '昨收 ' + prev.toFixed(2) + '（0%）', { fill: C.muted, font: FONT.t12, align: 'right' });
    } else {
      gText(g, (x0 + x1) / 2, top + 12, '缺昨收：只画点位，不画昨收(0%)轴', { fill: '#e0a03c', font: FONT.t12b, align: 'center' });
    }
    if (limit > 0) {
      var yl = Y(limit);
      if (yl >= top - 40 && yl <= pbv + 40) {
        gLine(g, x0, yl, x1, yl, C.limit, 1, [6, 3]);
        gText(g, x1 - 4, yl - 10, '涨停 ' + limit.toFixed(2), { fill: C.sealText, font: FONT.t12, align: 'right' });
      }
    }

    /* 昨收与分时线之间的填充带（整段一张，随末点在昨收上/下方换色）
     * 注意：能进折线的点必须和算量程的点用同一个判据（p>0），否则脏点会画到轴外 */
    function okP(i2) { return isNum(pts[i2].p) && pts[i2].p > 0; }
    var band = [];
    for (i = 0; i < n; i++) if (okP(i)) band.push([X(pts[i].t), Y(pts[i].p)]);
    if (band.length > 1 && prev > 0) {
      var lastP = pts[valid[valid.length - 1]].p;
      band.push([band[band.length - 1][0], mid]);
      band.push([band[0][0], mid]);
      gFillPath(g, band, lastP >= prev ? C.bandUp : C.bandDown);
    }

    /* 分时价格线 */
    var line = [];
    for (i = 0; i < n; i++) if (okP(i)) line.push([X(pts[i].t), Y(pts[i].p)]);
    gPath(g, line, C.minute, 1.6);

    /* 均价线（VWAP：按分钟成交量加权累计） */
    var accA = 0, accV = 0, vline = [];
    for (i = 0; i < n; i++) {
      var vv = nz(pts[i].v);
      if (okP(i)) { accA += pts[i].p * vv; accV += vv; }
      var vw = accV > 0 ? accA / accV : null;
      if (vw !== null && vw >= ctr - halfDn * 1.6 && vw <= ctr + halfUp * 1.6) vline.push([X(pts[i].t), Y(vw)]);
      pts[i].vw = vw;
    }
    gPath(g, vline, C.vwap, 1.0, [3, 2]);

    /* 成交量柱（下半区，逐分钟量；涨=红 跌=绿，同 Python 的分钟比较口径） */
    var vmax = 0;
    for (i = 0; i < n; i++) if (pts[i].v > vmax) vmax = pts[i].v;
    if (vmax <= 0) vmax = 1;
    var bw = Math.max(1.0, (x1 - x0) / SESS_SPAN * 0.62);
    var ih = 0;
    for (i = 0; i < n; i++) {
      if (pts[i].v <= 0) continue;
      var hh = pts[i].v / vmax * (vh - 3);
      var up = (i === 0) || (nz(pts[i].p) >= nz(pts[i - 1].p));
      gRect(g, X(pts[i].t), vbot - hh, bw, hh, up ? C.volUp : C.volDown);
      if (pts[i].v >= pts[ih].v) ih = i;
    }
    gText(g, x0 - 6, vtop + 9, volShort(vmax), { fill: C.muted, font: FONT.n12, align: 'right' });
    gText(g, x0 - 6, vbot - 9, '0', { fill: C.muted, font: FONT.n12, align: 'right' });
    gText(g, x0 + 4, vtop + 9, '成交量（手/分钟）', { fill: C.faint, font: FONT.t12, align: 'left' });
    if (n > 1) gLine(g, X(pts[ih].t), vtop, X(pts[ih].t), vbot, C.faint, 1);

    /* 高低点标注 */
    var ihi = valid[0], ilo = valid[0];
    for (i = 0; i < valid.length; i++) {
      var q = valid[i];
      if (pts[q].p > pts[ihi].p) ihi = q;
      if (pts[q].p < pts[ilo].p) ilo = q;
    }
    gText(g, X(pts[ihi].t), Y(pts[ihi].p) - 11, '高 ' + pts[ihi].p.toFixed(2) + ' @' + hhmm(pts[ihi].t),
          { fill: C.sealText, font: FONT.t12, align: 'center', maxW: (x1 - x0) * 0.6 });
    gText(g, X(pts[ilo].t), Y(pts[ilo].p) + 12, '低 ' + pts[ilo].p.toFixed(2) + ' @' + hhmm(pts[ilo].t),
          { fill: '#8ee06a', font: FONT.t12, align: 'center', maxW: (x1 - x0) * 0.6 });

    /* 首封竖线 —— 必须两边都换成「当天分钟数」再比。
     * Python 版曾用 '0925'（去掉冒号）去和分时标签 '09:31' 做字符串比较，
     * ':' (0x3a) > 数字，结果 14:59 的封板会画到 14:00。这里绝不那么写。 */
    var fsLab = hhmm(opt.firstSeal !== undefined && opt.firstSeal !== null ? opt.firstSeal : (data && data.first_seal));
    var fsMin = mmOf(fsLab);
    if (fsMin !== null) {
      var idx = null;
      for (i = 0; i < n; i++) { var m = mmOf(pts[i].t); if (m === null) continue; if (m >= fsMin) { idx = i; break; } }
      if (idx === null) idx = n - 1;          /* 封板晚于最后一根分时（14:59 之后）→ 画在右端 */
      var xs = clamp(X(pts[idx].t), x0, x1);
      gLine(g, xs, top, xs, vbot, C.seal, 1);
      gText(g, clamp(xs, x0 + 20, x1 - 20), top - 9, '首封 ' + hhmm(opt.firstSeal || (data && data.first_seal)),
            { fill: C.sealText, font: FONT.t12b, align: 'center' });
      g.st.sealX = xs;      /* 自检用（不参与绘制） */
      g.st.sealFrac = (xs - x0) / (x1 - x0);
    }
    var ftLab = hhmm(opt.firstTouch !== undefined && opt.firstTouch !== null ? opt.firstTouch : (data && data.first_touch));
    var ftMin = mmOf(ftLab);
    if (ftMin !== null && ftMin !== fsMin) {
      var jt = null;
      for (i = 0; i < n; i++) { var m2 = mmOf(pts[i].t); if (m2 === null) continue; if (m2 >= ftMin) { jt = i; break; } }
      if (jt === null) jt = n - 1;
      var xt = clamp(X(pts[jt].t), x0, x1);
      gLine(g, xt, top, xt, vbot, C.touch, 1, [4, 3]);
      gText(g, clamp(xt, x0 + 20, x1 - 20), top - 9, '触板 ' + ftLab, { fill: '#d8a05a', font: FONT.t12, align: 'center' });
    }

    /* 抬头 + 脚注 */
    var lastValid = pts[valid[valid.length - 1]];
    var chgNow = prev > 0 ? (lastValid.p / prev - 1) * 100 : NaN;
    var lcol = !isNum(chgNow) ? C.muted : (chgNow >= 0 ? C.up : C.down);
    header(g, (name + '  分时').trim(),
      '现价 ' + fixed(lastValid.p, 2) + '  ' + pct(chgNow) + '  昨收 ' + fixed(prev, 2) +
      '  涨停 ' + (limit > 0 ? limit.toFixed(2) : '-') + '  量 ' + volShort(pts.reduce(function (a, b) { return a + nz(b.v); }, 0)));
    gText(g, x1, 30, '高 ' + fixed(pmax, 2) + ' 低 ' + fixed(pmin, 2) + ' 均价 ' + fixed(lastValid.vw, 2),
          { fill: C.faint, font: FONT.n12, align: 'right' });
    var axUp = prev > 0 ? (halfUp / prev * 100).toFixed(2) + '%' : fixed(halfUp, 2);
    var axDn = prev > 0 ? (halfDn / prev * 100).toFixed(2) + '%' : fixed(halfDn, 2);
    footer(g, g.H - 6, '横轴 09:30-11:30/13:00-15:00 连续 240 分钟（午休不占位）｜纵轴以昨收(0%) 为零轴，上 ' + axUp +
      ' / 下 ' + axDn + '（按当日数据自适应，不强制对称）｜蓝虚线=分时均价（按分钟量加权）', C.faint);

    /* hover 十字线 + 读数 */
    var xsArr = [];
    for (i = 0; i < n; i++) xsArr.push(X(pts[i].t));
    g.st.geom = {
      x0: x0, x1: x1, top: top, bot: vbot, xs: xsArr, n: n,
      /* 自检用（不参与绘制）：零轴与上下量程 —— 2026-11-28 起上下不再强制对称 */
      mid: mid, amp: amp, ampUp: ampUp, ampDn: ampDn, fracUp: fracUp, ctr: ctr, halfUp: halfUp, halfDn: halfDn
    };
    g.st.pick = function (px, py) {
      if (px < x0 - 4 || px > x1 + 4 || py < top - 4 || py > vbot + 20) return null;
      var bi = 0, bd = Infinity;
      for (var j = 0; j < xsArr.length; j++) { var d = Math.abs(xsArr[j] - px); if (d < bd) { bd = d; bi = j; } }
      return bi;
    };
    if (g.st.hover && g.st.hover.idx >= 0 && g.st.hover.idx < n) {
      var hi2 = g.st.hover.idx, hp = pts[hi2];
      var hx = xsArr[hi2], hy = isNum(hp.p) ? Y(hp.p) : clamp(g.st.hover.y, top, pbv);
      gLine(g, hx, top, hx, vbot, '#8f98a6', 1, [3, 3]);
      gLine(g, x0, hy, x1, hy, '#8f98a6', 1, [3, 3]);
      gDot(g, hx, hy, 3, C.minute);
      var hp2 = prev > 0 ? (hp.p / prev - 1) * 100 : NaN;
      readout(g, hx, hy, [
        { t: hhmm(hp.t), fill: C.fg, font: FONT.n13 },
        { t: '价格 ' + fixed(hp.p, 2) + '   ' + pct(hp2), fill: isNum(hp2) ? (hp2 >= 0 ? C.up : C.down) : C.muted, font: FONT.n12 },
        { t: '均价 ' + fixed(hp.vw, 2), fill: C.vwap, font: FONT.n12 },
        { t: '量 ' + volShort(hp.v), fill: C.muted, font: FONT.n12 }
      ]);
    }
  }

  /* ------------------------------------------------------------------
   * 4. 日K  kline(canvas, bars, opt)
   *    bars: [{d,o,h,l,c,v,a,up,down}]  opt:{ma:[5,10,20], breadth, head, tail}
   * ------------------------------------------------------------------ */
  function normBars(bars) {
    var arr = Array.isArray(bars) ? bars : (bars && (bars.bars || bars.points)) || [];
    var out = [];
    for (var i = 0; i < arr.length; i++) {
      var b = arr[i];
      if (!b) continue;
      var c = num(b.c !== undefined ? b.c : b.close, NaN);
      var o = num(b.o !== undefined ? b.o : b.open, NaN);
      var h = num(b.h !== undefined ? b.h : b.high, NaN);
      var l = num(b.l !== undefined ? b.l : b.low, NaN);
      if (!isNum(c)) c = isNum(o) ? o : NaN;
      if (!isNum(o)) o = c;
      /* 没有任何价格信息的根直接丢掉（别让 h/l 被补成 0 后混进量程） */
      if (!isNum(c) && !isNum(o)) continue;
      o = num(o, num(c, 0)); c = num(c, o);
      h = isNum(h) ? h : Math.max(o, c);
      l = isNum(l) ? l : Math.min(o, c);
      if (h < l) { var sw = h; h = l; l = sw; }
      out.push({
        d: (b.d !== undefined ? b.d : b.date), o: o, h: h, l: l, c: c,
        v: nz(b.v !== undefined ? b.v : b.vol), a: nz(b.a),
        up: num(b.up, null), down: num(b.down, null)
      });
    }
    return out;
  }
  function maSeries(vals, k) {
    var out = [], sum = 0, i;
    for (i = 0; i < vals.length; i++) {
      sum += vals[i];
      if (i >= k) sum -= vals[i - k];
      out.push(i >= k - 1 ? sum / k : null);
    }
    return out;
  }

  function klineInner(canvas, bars, opt) {
    opt = opt || {};
    var g = fit(canvas, opt);
    if (!g) return;
    bindInteract(canvas, g.st, 'kline', [canvas, bars, opt], klineInner);
    g.st.pick = null; g.st.legend = [];

    var B = normBars(bars);
    if (!B.length) { placeholder(g, '无数据', opt.emptyText || '没有K线数据'); return; }
    if (B.length === 1) {
      var only = B[0];
      B = [{ d: only.d, o: only.o, h: only.h, l: only.l, c: only.c, v: only.v, a: only.a, up: only.up, down: only.down },
           { d: only.d, o: only.c, h: only.c, l: only.c, c: only.c, v: 0, a: 0, up: null, down: null }];
    }
    var n = B.length;
    var hasBreadth = !!opt.breadth;
    if (opt.breadth === undefined) {
      for (var q = 0; q < n; q++) { if (B[q].up !== null || B[q].down !== null) { hasBreadth = true; break; } }
    }

    var x0 = 56, x1 = g.W - 18;
    var top = 34, foot = 20;
    if (x1 - x0 < 40 || g.H < 110) { placeholder(g, '无数据', '窗口太小'); return; }
    var bottom = g.H - foot;
    var span = bottom - top;
    var volH = Math.max(20, Math.round(span * (hasBreadth ? 0.14 : 0.18)));
    var brH = hasBreadth ? Math.max(20, Math.round(span * 0.14)) : 0;
    var vbot = bottom - (brH ? brH + 10 : 0), vtop = vbot - volH;
    var pb = vtop - 10;
    var brBot = bottom, brTop = bottom - brH;

    var lo = Infinity, hi = -Infinity, i, b;
    for (i = 0; i < n; i++) {
      if (isNum(B[i].l) && B[i].l < lo) lo = B[i].l;
      if (isNum(B[i].h) && B[i].h > hi) hi = B[i].h;
    }
    if (!isNum(lo) || !isNum(hi)) { placeholder(g, '无数据', 'K线价格字段全为空'); return; }
    if (hi < lo) { var tt = hi; hi = lo; lo = tt; }
    var pad = (hi - lo) * 0.06 || (Math.abs(hi) * 0.01 || 1);
    lo -= pad; hi += pad;
    var dg = priceDigits(lo, hi);
    var vtopMax = 1;
    for (i = 0; i < n; i++) if (B[i].v > vtopMax) vtopMax = B[i].v;

    function X(i2) { return x0 + (x1 - x0) * (i2 + 0.5) / n; }
    function Y(p) { return pb - (pb - top) * (num(p, lo) - lo) / (hi - lo); }

    /* 横向网格 + 左轴价格 */
    for (i = 0; i < 5; i++) {
      var pr = lo + (hi - lo) * i / 4, yy = Y(pr);
      gLine(g, x0, yy, x1, yy, C.grid, 1);
      gText(g, x0 - 6, yy, pr.toFixed(dg), { fill: C.muted, font: FONT.n12, align: 'right' });
    }
    /* X 轴日期标签稀疏化 */
    var stepn = Math.max(1, Math.floor(n / 8));
    for (i = 0; i < n; i += stepn) {
      gLine(g, X(i), top, X(i), pb, '#232833', 1);
      if (hasBreadth) gLine(g, X(i), brTop, X(i), brBot, '#232833', 1);
      gText(g, X(i), brH ? brBot + 10 : bottom + 10, fmtDay(B[i].d), { fill: C.muted, font: FONT.n12, align: 'center' });
    }
    gFrame(g, x0, top, x1 - x0, pb - top);
    gFrame(g, x0, vtop, x1 - x0, volH);
    if (hasBreadth) gFrame(g, x0, brTop, x1 - x0, brH);

    var bw = Math.max(1.0, (x1 - x0) / n * 0.66);
    /* 蜡烛 + 量柱 */
    for (i = 0; i < n; i++) {
      b = B[i];
      var upBar = num(b.c, 0) >= num(b.o, 0);
      var col = upBar ? C.up : C.down;
      gLine(g, X(i), Y(num(b.h, b.c)), X(i), Y(num(b.l, b.c)), col, 1);
      var y1 = Y(Math.max(num(b.o, 0), num(b.c, 0))), y2 = Y(Math.min(num(b.o, 0), num(b.c, 0)));
      gRect(g, X(i) - bw / 2, y1, bw, Math.max(y2 - y1, 1), col);
      var vv = b.v / vtopMax * (volH - 2);
      if (vv > 0) gRect(g, X(i) - bw / 2, vbot - vv, bw, vv, upBar ? 'rgba(224,72,63,0.62)' : 'rgba(31,168,96,0.55)');
    }
    /* MA */
    var mas = opt.ma && opt.ma.length ? opt.ma : [5, 10, 20];
    var closes = [];
    for (i = 0; i < n; i++) closes.push(num(B[i].c, 0));
    var maLast = {};
    for (var mi = 0; mi < mas.length; mi++) {
      var k = mas[mi];
      if (n <= k) continue;
      var ms = maSeries(closes, k), pts = [];
      for (i = 0; i < n; i++) {
        if (ms[i] === null) continue;
        pts.push([X(i), Y(ms[i])]);
        maLast[k] = ms[i];
      }
      gPath(g, pts, C.ma[k] || C.series[mi % C.series.length], 1.3);
    }
    /* 涨跌家数副图（板块指数 7709 才有 up/down） */
    if (hasBreadth) {
      var mzc = 1, upv, dnv;
      for (i = 0; i < n; i++) { upv = num(B[i].up, 0); dnv = num(B[i].down, 0); mzc = Math.max(mzc, upv, dnv); }
      var zero = (brTop + brBot) / 2;
      gLine(g, x0, zero, x1, zero, C.grid, 1);
      for (i = 0; i < n; i++) {
        upv = num(B[i].up, 0); dnv = num(B[i].down, 0);
        if (upv > 0) gRect(g, X(i) - bw / 2, zero - (brH / 2 - 1) * upv / mzc, bw, (brH / 2 - 1) * upv / mzc, 'rgba(224,72,63,0.66)');
        if (dnv > 0) gRect(g, X(i) - bw / 2, zero, bw, (brH / 2 - 1) * dnv / mzc, 'rgba(31,168,96,0.60)');
      }
      gText(g, x0 + 4, brTop + 9, '涨/跌家数', { fill: C.faint, font: FONT.t12, align: 'left' });
      gText(g, x1 - 2, brTop + 9, '峰值 ' + Math.round(mzc) + ' 家', { fill: C.faint, font: FONT.n12, align: 'right' });
    }
    /* 高低点 */
    var ih2 = 0, il2 = 0;
    for (i = 1; i < n; i++) {
      if (num(B[i].h, -Infinity) > num(B[ih2].h, -Infinity)) ih2 = i;
      if (num(B[i].l, Infinity) < num(B[il2].l, Infinity)) il2 = i;
    }
    gText(g, X(ih2), Y(num(B[ih2].h, hi)) - 10, '高 ' + fixed(B[ih2].h, dg), { fill: C.sealText, font: FONT.t12, align: 'center' });
    gText(g, X(il2), Y(num(B[il2].l, lo)) + 11, '低 ' + fixed(B[il2].l, dg), { fill: '#8ee06a', font: FONT.t12, align: 'center' });
    /* 最后一根（今天，未收盘）位置标记 */
    gLine(g, X(n - 1), top, X(n - 1), pb, C.faint, 1, [3, 3]);

    /* 读数 */
    var first = num(B[0].c, 0), last = num(B[n - 1].c, 0), prevC = n > 1 ? num(B[n - 2].c, last) : last;
    var chg = first ? (last / first - 1) * 100 : NaN;
    var today = prevC ? (last / prevC - 1) * 100 : NaN;
    var hiAll = num(B[ih2].h, NaN), fromHi = hiAll ? (last / hiAll - 1) * 100 : NaN;
    var chg5 = n > 5 && num(B[n - 6].c, 0) ? (last / num(B[n - 6].c, last) - 1) * 100 : NaN;
    var legTxt = [];
    for (mi = 0; mi < mas.length; mi++) if (maLast[mas[mi]] !== undefined) legTxt.push('MA' + mas[mi] + ' ' + maLast[mas[mi]].toFixed(dg));
    header(g, opt.head || opt.title || ((opt.name ? opt.name + '  ' : '') + '日K ' + n + ' 根'),
      fmtDayFull(B[0].d) + '→' + fmtDayFull(B[n - 1].d) + '  收 ' + fixed(last, dg) + '  区间 ' + pct(chg) + '  5日 ' + pct(chg5) + '  今日 ' + pct(today) + '  距高点 ' + pct(fromHi));
    legendRow(g, x0, 30, (function () {
      var a = [];
      for (var z = 0; z < mas.length; z++) a.push({ t: 'MA' + mas[z] + (maLast[mas[z]] !== undefined ? ' ' + maLast[mas[z]].toFixed(dg) : ''), col: C.ma[mas[z]] || C.series[z % C.series.length] });
      return a;
    })(), x1);
    if (opt.tail) footer(g, g.H - 6, opt.tail, C.faint);

    /* hover */
    g.st.geom = { x0: x0, x1: x1, top: top, bot: brH ? brBot : bottom, n: n, bw: bw };
    g.st.pick = function (px, py) {
      if (px < x0 || px > x1 || py < top - 6 || py > (brH ? brBot : bottom) + 14) return null;
      var i2 = Math.round((px - x0) / (x1 - x0) * n - 0.5);
      return clamp(i2, 0, n - 1);
    };
    if (g.st.hover && g.st.hover.idx >= 0 && g.st.hover.idx < n) {
      var bi = g.st.hover.idx, bb = B[bi];
      var cx = X(bi), cy = Y(num(bb.c, (top + pb) / 2));
      gLine(g, cx, top, cx, brH ? brBot : bottom, '#8f98a6', 1, [3, 3]);
      gLine(g, x0, cy, x1, cy, '#8f98a6', 1, [3, 3]);
      gDot(g, cx, cy, 3, C.minute);
      var dchg = num(bb.o, 0) ? (num(bb.c, 0) / num(bb.o, 0) - 1) * 100 : NaN;
      var lines = [
        { t: fmtDayFull(bb.d), fill: C.fg, font: FONT.n13 },
        { t: '开 ' + fixed(bb.o, dg) + '  高 ' + fixed(bb.h, dg), fill: C.muted, font: FONT.n12 },
        { t: '低 ' + fixed(bb.l, dg) + '  收 ' + fixed(bb.c, dg), fill: num(bb.c, 0) >= num(bb.o, 0) ? C.up : C.down, font: FONT.n12 },
        { t: '涨幅 ' + pct(dchg) + '  量 ' + amtShort(bb.v), fill: C.muted, font: FONT.n12 }
      ];
      if (bb.a) lines.push({ t: '成交额 ' + amtShort(bb.a), fill: C.muted, font: FONT.n12 });
      if (bb.up !== null || bb.down !== null) lines.push({ t: '涨 ' + nz(bb.up) + ' 家 / 跌 ' + nz(bb.down) + ' 家', fill: C.muted, font: FONT.n12 });
      readout(g, cx, cy, lines);
    }
  }

  /* ==================================================================
   * 5~6/8 这几节是「晋级率 / 板块热度→板块走势」三页专用的图，
   * 逐元素照搬 Python：draw_curve / draw_candles+paint_kline /
   * draw_trend_overlay / draw_minute / draw_minute_overlay。
   * 颜色、线宽、坐标边距、文案全部取 zt_gui.py 的字面值，不自创。
   * ================================================================== */

  /* zt_gui.py:36-52 的字面配色（只给这几张新图用，别和上面 C.* 混） */
  var PY = {
    fg: '#eaeef2',        // FG
    axis: '#8a8f98',      // 左轴/时间刻度
    axis2: '#6f7985',     // 右轴刻度
    note: '#9aa3ad',      // 底部读数
    txt: '#c9d0d8',       // 右上读数 / 图例文字
    grid: '#2b2e33',      // 横向网格
    grid2: '#262a2f',     // 时间竖网格（draw_curve）
    grid3: '#23262b',     // 分时/日K 竖网格
    frame: '#3a3f46',     // 画框
    hi: '#ff9c9c', lo: '#8ee06a',
    up: '#e05555', down: '#2bb673',                       // paint_kline 蜡烛
    ma: [[5, '#ffd166'], [20, '#4fc3f7'], [60, '#b07ee8']], // paint_kline MA
    lastBar: '#5a6069'
  };
  /* 晋级率曲线配色：zt_gui.py:50-52（CURVE_COLORS / CURVE_MAIN / CURVE_ZT） */
  var CURVE_COLORS = ['#4fc3f7', '#8ee06a', '#e05fd0', '#ff8a5c', '#9aa7ff', '#c8b46a'];
  var CURVE_MAIN = '#ffd166';
  var CURVE_ZT = '#7d8896';

  /* Python 的 '%.df' 是半偶舍入（'%.0f'%2.5='2'），toFixed 不是 —— 逐字符对齐。
     app.js 的文案格式化也用它（ZTChart.pyFix），两处口径必须一致。 */
  function pyFix(v, d) {
    d = d === undefined ? 0 : d;
    var x = num(v, NaN);
    if (!isFinite(x)) return '-';
    var neg = x < 0;
    x = Math.abs(x);
    var m = Math.pow(10, d);
    var y = x * m;
    var f = Math.floor(y);
    var rem = y - f;
    var r = (rem > 0.5) ? f + 1 : (rem < 0.5 ? f : ((f % 2 === 0) ? f : f + 1));
    var s = String(r);
    if (d > 0) {
      while (s.length <= d) s = '0' + s;
      s = s.slice(0, s.length - d) + '.' + s.slice(s.length - d);
    }
    return (neg && r !== 0 ? '-' : '') + s;
  }
  /* Python '%+.2f'：正数也带符号 */
  function pySigned(v, d) {
    var x = num(v, NaN);
    if (!isFinite(x)) return '-';
    return (x < 0 ? '-' : '+') + pyFix(Math.abs(x), d);
  }
  /* Python '%d' % 7.5 = '7'（截断，不是四舍五入）—— draw_curve 右轴刻度就是 %d */
  function pyTrunc(v) {
    var x = num(v, NaN);
    if (!isFinite(x)) return '-';
    return String(x < 0 ? Math.ceil(x) : Math.floor(x));
  }
  /* zt_monitor.py:2687 Monitor.hm2min：'HH:MM'/'HH:MM:SS' -> 当天分钟数 */
  function hm2min(s) {
    var x = String(s === null || s === undefined ? '' : s);
    var a = parseInt(x.slice(0, 2), 10), b = parseInt(x.slice(3, 5), 10);
    return (isFinite(a) && isFinite(b)) ? a * 60 + b : NaN;
  }
  /* block_trend.py:454 fmt_d：20261113 -> 2026-11-13 */
  function pyFmtD(d) {
    var s = String(d === null || d === undefined ? '' : d);
    return s.length === 8 ? (s.slice(0, 4) + '-' + s.slice(4, 6) + '-' + s.slice(6, 8)) : s;
  }
  /* colorsys.hsv_to_rgb(h, .62, .98) + int(round(c*255))：draw_trend_overlay 取色 */
  function hsv2hex(h, s, v) {
    var i = Math.floor(h * 6), f = h * 6 - i;
    var p = v * (1 - s), q = v * (1 - f * s), t = v * (1 - (1 - f) * s);
    var m = ((i % 6) + 6) % 6, r, gg, b;
    if (m === 0) { r = v; gg = t; b = p; } else if (m === 1) { r = q; gg = v; b = p; }
    else if (m === 2) { r = p; gg = v; b = t; } else if (m === 3) { r = p; gg = q; b = v; }
    else if (m === 4) { r = t; gg = p; b = v; } else { r = v; gg = p; b = q; }
    function hx(x2) { var o = Math.round(x2 * 255).toString(16); return o.length < 2 ? '0' + o : o; }
    return '#' + hx(r) + hx(gg) + hx(b);
  }

  /* ------------------------------------------------------------------
   * 5. 晋级率曲线  curve(canvas, points, promo, opt)
   *    = zt_gui.py:1891 draw_curve，一像素都不改：
   *      绘图区 (56,46)-(W-58,H-44)；左轴 ymax=max(20,min(100,ceil(max/10)*10)) 5 格 '%d%%'；
   *      右轴 ztop=max(10,ceil(max zt/10)*10)；X 按数组下标等分（242 点栅格）；
   *      每 30 分钟一条竖网格 + HH:MM；右轴虚线(1.2, dash 5/3)；各档 1.6；主线 2.4；
   *      档位可见性 groups[n].total>=3（勾了小样本全画）；峰值点 r=4 + '峰值 HH:MM x.x%'；
   *      图例单行、lx += 26 + 9*len(txt)，放不下在 (x1-6,18) 画 '…'。
   *    points: PromoCurve().points（[{t,zt,ok,tiers:{'1':n}}]）
   *    promo : Promotion()（用到 groups / total）
   *    opt   : {small:bool 显示小样本档位, zt:bool 右轴当日涨停家数}
   * ------------------------------------------------------------------ */
  function normCurvePoints(points) {
    var arr = Array.isArray(points) ? points : ((points && points.points) || []);
    var out = [];
    for (var i = 0; i < arr.length; i++) {
      var p = arr[i];
      if (!p) continue;
      out.push({
        t: (p.t === undefined || p.t === null) ? '' : String(p.t),
        zt: num(p.zt, 0), ok: num(p.ok, 0),
        tiers: (p.tiers && typeof p.tiers === 'object') ? p.tiers : {}
      });
    }
    return out;
  }

  function curveInner(canvas, points, promo, opt) {
    opt = opt || {};
    var g = fit(canvas, opt);
    if (!g) return;
    bindInteract(canvas, g.st, 'curve', [canvas, points, promo, opt], curveInner);
    g.st.pick = null; g.st.legend = [];
    var W = g.W, H = g.H;
    if (W < 160 || H < 130) return;                     // draw_curve:1897 太小直接不画
    var pts = normCurvePoints(points);
    var p = (promo && num(promo.total, 0)) ? promo : null;
    if (!pts.length || !p) {                            // draw_curve:1901-1904
      gText(g, Math.round(W / 2), Math.round(H / 2),
            '暂无晋级率曲线（取不到昨日涨停池，或今日尚无连板数据）',
            { fill: PY.axis, font: FONT.t13, align: 'center' });
      return;
    }
    var groups = p.groups || {};
    var tiers = [];
    for (var kk in groups) if (Object.prototype.hasOwnProperty.call(groups, kk)) {
      var tn = Number(kk);
      if (isFinite(tn)) tiers.push(tn);
    }
    tiers.sort(function (a, b) { return a - b; });
    var vis = [];
    for (var i = 0; i < tiers.length; i++) {            // draw_curve:1906
      var n = tiers[i];
      if (opt.small || num((groups[n] || groups[String(n)] || {}).total, 0) >= 3) vis.push(n);
    }
    var np = pts.length;
    var x0 = 56, y0 = 46, x1 = W - 58, y1 = H - 44;     // draw_curve:1908

    function X(i2) { return x0 + (x1 - x0) * i2 / Math.max(1, np - 1); }
    function tierTotal(t) { return num((groups[t] || groups[String(t)] || {}).total, 0); }
    function tierAt(t, pt) {
      var d = tierTotal(t);
      return d ? 100.0 * num(pt.tiers[t] !== undefined ? pt.tiers[t] : pt.tiers[String(t)], 0) / d : 0.0;
    }
    var tot = [], vals = [], maxZt = 0, i, i2;
    for (i = 0; i < np; i++) {
      var v = 100.0 * num(pts[i].ok, 0) / num(p.total, 1);
      tot.push(v); vals.push(v);
      if (num(pts[i].zt, 0) > maxZt) maxZt = num(pts[i].zt, 0);
      for (i2 = 0; i2 < vis.length; i2++) vals.push(tierAt(vis[i2], pts[i]));
    }
    var ymax = Math.max(20, Math.min(100, Math.ceil(Math.max.apply(null, vals) / 10.0) * 10.0));
    function Y(r) { return y1 - (y1 - y0) * (r / ymax); }
    var ztop = Math.max(10, Math.ceil(maxZt / 10.0) * 10);
    function ZY(c) { return y1 - (y1 - y0) * (c / ztop); }

    for (i = 0; i < 5; i++) {                           // 横向网格 + 左右轴刻度（draw_curve:1927）
      var rr = ymax * i / 4.0, cc = ztop * i / 4.0;
      gLine(g, x0, Y(rr), x1, Y(rr), PY.grid, 1);
      gText(g, x0 - 8, Y(rr), pyFix(rr, 0) + '%', { fill: PY.axis, font: FONT.n12, align: 'right' });
      if (opt.zt) {
        gText(g, x1 + 8, ZY(cc), pyTrunc(cc), { fill: PY.axis2, font: FONT.n12, align: 'left' });
      }
    }
    for (i = 0; i < np; i++) {                          // 时间网格：每 30 分钟一条（draw_curve:1936）
      var mm = hm2min(pts[i].t);
      if (!(isFinite(mm) && mm % 30 === 0)) continue;
      gLine(g, X(i), y0, X(i), y1, PY.grid2, 1);
      gText(g, X(i), y1 + 12, pts[i].t, { fill: PY.axis, font: FONT.n12, align: 'center' });
    }
    gFrame(g, x0, y0, x1 - x0, y1 - y0, PY.frame);      // 边框先画，别压住线
    if (opt.zt) {                                       // 右轴：当日涨停家数（虚线）
      var zp = [];
      for (i = 0; i < np; i++) zp.push([X(i), ZY(num(pts[i].zt, 0))]);
      gPath(g, zp, CURVE_ZT, 1.2, [5, 3]);
    }
    for (i = 0; i < vis.length; i++) {                  // 各档晋级率
      var tp = [];
      for (i2 = 0; i2 < np; i2++) tp.push([X(i2), Y(tierAt(vis[i], pts[i2]))]);
      gPath(g, tp, CURVE_COLORS[i % CURVE_COLORS.length], 1.6);
    }
    var mline = [];                                     // 连板总晋级率（主线）
    for (i = 0; i < np; i++) mline.push([X(i), Y(tot[i])]);
    gPath(g, mline, CURVE_MAIN, 2.4);

    var ip = 0, best = -Infinity;                       // 峰值标记（draw_curve:1955）
    for (i = 0; i < np; i++) if (num(pts[i].ok, 0) > best) { best = num(pts[i].ok, 0); ip = i; }
    var px = X(ip), py = Y(tot[ip]);
    gDot(g, px, py, 4, CURVE_MAIN);
    gText(g, px, py - 16, '峰值 ' + pts[ip].t + ' ' + pyFix(tot[ip], 1) + '%',
          { fill: CURVE_MAIN, font: FONT.t12b, align: 'center' });

    var items = [];                                     // 图例（单行，放不下补 '…'）
    items.push({ t: '连板总晋级 ' + pyTrunc(num(pts[np - 1].ok, 0)) + '/' + pyTrunc(p.total),
                 col: CURVE_MAIN });
    for (i = 0; i < vis.length; i++) {
      var tv = num(pts[np - 1].tiers[vis[i]] !== undefined ? pts[np - 1].tiers[vis[i]]
                      : pts[np - 1].tiers[String(vis[i])], 0);
      items.push({ t: vis[i] + '进' + (vis[i] + 1) + ' ' + pyTrunc(tv) + '/' + pyTrunc(tierTotal(vis[i])),
                   col: CURVE_COLORS[i % CURVE_COLORS.length] });
    }
    if (opt.zt) items.push({ t: '涨停家数(右轴)', col: CURVE_ZT });
    var lx = x0 + 6;
    for (i = 0; i < items.length; i++) {
      if (lx > x1 - 90) {
        gText(g, x1 - 6, 18, '…', { fill: PY.axis, font: FONT.t12, align: 'right' });
        break;
      }
      gLine(g, lx, 18, lx + 18, 18, items[i].col, 3);
      gText(g, lx + 22, 18, items[i].t, { fill: PY.txt, font: FONT.t12, align: 'left' });
      lx += 26 + 9 * items[i].t.length;                 // Python 就是按字符数估宽
    }
    gText(g, x0 - 8, y0 - 14, '晋级率', { fill: PY.axis, font: FONT.t12, align: 'right' });
    if (opt.zt) {
      gText(g, x1 + 8, y0 - 14, '涨停只数', { fill: PY.axis2, font: FONT.t12, align: 'left' });
    }
    g.st.geom = { x0: x0, y0: y0, x1: x1, y1: y1, n: np, ymax: ymax, ztop: ztop, tiers: vis };
  }

  /* ------------------------------------------------------------------
   * 6. 板块走势（原「概念100日走势」）blockKline(canvas, row, opt) / blockOverlay(canvas, trend, sel, opt)
   *    blockKline      = zt_gui.py:1571 draw_candles + :320 paint_kline（单板块蜡烛）
   *    blockOverlay    = zt_gui.py:1587 draw_trend_overlay（首日归一多线）
   *    row = BlockTrend()[i]：{key,kind,name,cnt,label,src,via,code,how,range,live,note,bars,s}
   *    2026-12-02：这一页的行集合是概念/风格/行业三档各前 25 合并 ⇒ 名字会撞
   *    （三级口径下聚氨酯/跨境电商/燃料电池 同名；二级下实测不同名），所以**行身份是 key=kind|name**；
   *    sel 传的就是 key，图上给人看的文字仍然只用 name。
   * ------------------------------------------------------------------ */
  function blockKlineInner(canvas, row, opt) {
    opt = opt || {};
    var g = fit(canvas, opt);
    if (!g) return;
    bindInteract(canvas, g.st, 'blockKline', [canvas, row, opt], blockKlineInner);
    g.st.pick = null; g.st.legend = [];
    var W = g.W, H = g.H;
    if (W < 200 || H < 160) return;                     // draw_trend:1398 太小不画
    if (!row) return;
    var bars = row.bars || [];
    if (!bars.length) return;                           // draw_trend:1418 无 bars 直接返回
    var s = row.s || {};
    var n = bars.length;
    if (n < 2) {                                        // paint_kline:328-331
      gText(g, Math.round(W / 2), Math.round(H / 2), 'K线数据不足',
            { fill: PY.axis, font: FONT.t13, align: 'center' });
      return;
    }
    /* 底部读数（draw_candles:1574-1584，一字不改）
     * 2026-12-02：这一页三档共用，「该概念」改「该板块」（present.MinuteConceptCopy 同一口径）。 */
    var fs = function (v2) { return isNum(num(v2, NaN)) ? pySigned(v2, 2) + '%' : '-'; };
    var tail = '今日该板块涨停 ' + num(row.cnt, 0) + ' 只 ｜ MA5 ' +
      (num(s.ma5, 0) ? pyFix(s.ma5, 0) : '-') + ' MA20 ' + (num(s.ma20, 0) ? pyFix(s.ma20, 0) : '-') +
      ' ｜ 连涨 ' + num(s.up_run, 0) + ' 天 ｜ 距高点 ' + fs(s.from_hi) + ' ｜ 源 ' + (row.src || '-');
    if (s.up_today !== null && s.up_today !== undefined) {
      tail += ' ｜ 板块内涨/跌 ' + s.up_today + '/' + (s.down_today || 0) +
              '（20日均宽度 ' + (s.breadth20 === null || s.breadth20 === undefined ? '-' : pyFix(s.breadth20, 0) + '%') + '）';
    }
    tail += ' ｜ 量柱只看相对高低（不同源的量单位不一致）';
    if (row.note) tail += '  ‖ ' + row.note;

    /* paint_kline:332-395 的坐标与画法 */
    var x0 = 56, x1 = W - 18, top = 40, plotb = H - 78;
    var vh = Math.max(28, Math.round((H - 40 - 78) * 0.20));
    var pb = plotb - vh - 8;
    var lo = Infinity, hi = -Infinity, i, i2, b;
    for (i = 0; i < n; i++) {
      b = bars[i];
      if (num(b.l, Infinity) < lo) lo = num(b.l, Infinity);
      if (num(b.h, -Infinity) > hi) hi = num(b.h, -Infinity);
    }
    if (!isFinite(lo) || !isFinite(hi)) return;
    var pad = (hi - lo) * 0.06 || (Math.abs(hi) * 0.01);
    lo -= pad; hi += pad;
    var vtop = 1;
    for (i = 0; i < n; i++) if (num(bars[i].v, 0) > vtop) vtop = num(bars[i].v, 0);

    function X(i3) { return x0 + (x1 - x0) * (i3 + 0.5) / n; }
    function Y(p) { return pb - (pb - top) * (num(p, lo) - lo) / (hi - lo); }
    for (i = 0; i < 5; i++) {
      var pv = lo + (hi - lo) * i / 4, yy = Y(pv);
      gLine(g, x0, yy, x1, yy, PY.grid, 1);
      gText(g, x0 - 8, yy, pyFix(pv, 0), { fill: PY.axis, font: FONT.n12, align: 'right' });
    }
    var stepn = Math.max(1, Math.floor(n / 8));
    for (i = 0; i < n; i += stepn) {
      var d = String(bars[i].d === null || bars[i].d === undefined ? '' : bars[i].d);
      gLine(g, X(i), top, X(i), pb, PY.grid3, 1);
      gText(g, X(i), pb + vh + 16, d.length >= 8 ? (d.slice(4, 6) + '-' + d.slice(6, 8)) : d,
            { fill: PY.axis, font: FONT.n12, align: 'center' });
    }
    var bw = Math.max(1.0, (x1 - x0) / n * 0.66);
    for (i = 0; i < n; i++) {
      b = bars[i];
      var upBar = num(b.c, 0) >= num(b.o, 0);
      var col = upBar ? PY.up : PY.down;
      gLine(g, X(i), Y(b.h), X(i), Y(b.l), col, 1);
      var y1 = Y(Math.max(num(b.o, 0), num(b.c, 0))), y2 = Y(Math.min(num(b.o, 0), num(b.c, 0)));
      gRect(g, X(i) - bw / 2, y1, bw, Math.max(y2, y1 + 1) - y1, col, col, 1);
      var vv = num(b.v, 0) / vtop * vh;
      if (vv > 0) gRect(g, X(i) - bw / 2, pb + vh - vv, bw, vv, col, col, 1);
    }
    var closes = [];
    for (i = 0; i < n; i++) closes.push(num(bars[i].c, 0));
    for (i = 0; i < PY.ma.length; i++) {
      var k = PY.ma[i][0];
      if (n <= k) continue;                             // paint_kline:372 n>k 才画
      var pts = [];
      for (i2 = 0; i2 + k <= n; i2++) {
        var sum = 0;
        for (var j = i2; j < i2 + k; j++) sum += closes[j];
        pts.push([X(i2 + k - 1), Y(sum / k)]);
      }
      gPath(g, pts, PY.ma[i][1], 1.3);
    }
    var ih = 0, il = 0;
    for (i = 1; i < n; i++) {
      if (num(bars[i].h, -Infinity) > num(bars[ih].h, -Infinity)) ih = i;
      if (num(bars[i].l, Infinity) < num(bars[il].l, Infinity)) il = i;
    }
    gText(g, X(ih), Y(bars[ih].h) - 10, '高 ' + pyFix(bars[ih].h, 2),
          { fill: PY.hi, font: FONT.t12, align: 'center' });
    gText(g, X(il), Y(bars[il].l) + 12, '低 ' + pyFix(bars[il].l, 2),
          { fill: PY.lo, font: FONT.t12, align: 'center' });
    gLine(g, X(n - 1), top, X(n - 1), pb, PY.lastBar, 1, [3, 3]);
    gFrame(g, x0, top, x1 - x0, pb - top, PY.frame);
    gFrame(g, x0, pb, x1 - x0, vh, PY.frame);
    gText(g, x0, 14, (opt.head || (row.name + '  ' + (row.label || ''))),
          { fill: PY.fg, font: FONT.t13b, align: 'left', maxW: x1 - x0 });
    gText(g, x1, 14,
          pyFmtD(bars[0].d) + '→' + pyFmtD(bars[n - 1].d) + '  收 ' + pyFix(num(s.last, closes[n - 1]), 2) +
          '  区间 ' + fs(s.chg) + '  20日 ' + fs(s.chg20) + '  5日 ' + fs(s.chg5) +
          '  今日 ' + fs(s.today) + '  距高点 ' + fs(s.from_hi),
          { fill: PY.txt, font: FONT.n12, align: 'right', maxW: x1 - x0 });
    if (tail) gText(g, x0, H - 16, tail, { fill: PY.note, font: FONT.t12, align: 'left' });
    g.st.geom = { x0: x0, x1: x1, top: top, pb: pb, vh: vh, n: n };
  }

  // trendSelHit：叠加图里「这条线是不是当前选中的那一行」。
  // 2026-12-02 走势表主键换成 key=kind|name（三档合并后 name 会撞），所以 sel 传的是 key。
  // 两种认法都留着：① 按身份（行里没带 key 就现拼，缺 kind 按概念档算）——app.js 走这条路；
  // ② 按 name —— 老调用/自检里 sel 直接就是板块名。少一条都会把选中行的高亮认丢。
  function trendSelHit(r, sel) {
    if (!r || sel === null || sel === undefined) return false;
    var s = String(sel);
    return trendKeyOf(r) === s || String(r.name) === s;
  }

  function blockOverlayInner(canvas, trend, selName, opt) {
    opt = opt || {};
    var g = fit(canvas, opt);
    if (!g) return;
    bindInteract(canvas, g.st, 'blockOverlay', [canvas, trend, selName, opt], blockOverlayInner);
    g.st.pick = null; g.st.legend = [];
    var W = g.W, H = g.H;
    if (W < 200 || H < 160) return;
    var x0 = 56, x1 = W - 170, top = 34, bot = H - 40;   // draw_trend_overlay:1588
    var series = [], i, i2;
    var rows = trend || [];
    for (i = 0; i < rows.length; i++) {
      var r = rows[i], bars = (r && r.bars) || [];
      if (!bars || bars.length < 5) continue;            // :1592
      var base = num(bars[0].c, 0);
      if (!base) continue;                               // :1595
      var arr = [];
      for (i2 = 0; i2 < bars.length; i2++) arr.push((num(bars[i2].c, 0) / base - 1.0) * 100.0);
      series.push({ r: r, arr: arr });
    }
    if (!series.length) return;
    var vals = [], lo = Infinity, hi = -Infinity, nmax = 0;
    for (i = 0; i < series.length; i++) {
      if (series[i].arr.length > nmax) nmax = series[i].arr.length;
      for (i2 = 0; i2 < series[i].arr.length; i2++) {
        var v = series[i].arr[i2];
        vals.push(v);
        if (v < lo) lo = v;
        if (v > hi) hi = v;
      }
    }
    var pad = (hi - lo) * 0.06 || 1;
    lo -= pad; hi += pad;
    function X(i3) { return x0 + (x1 - x0) * i3 / Math.max(1, nmax - 1); }
    function Y(v2) { return bot - (bot - top) * (v2 - lo) / (hi - lo); }
    for (i = 0; i < 5; i++) {
      var gv = lo + (hi - lo) * i / 4;
      gLine(g, x0, Y(gv), x1, Y(gv), PY.grid, 1);
      gText(g, x0 - 8, Y(gv), pySigned(gv, 0) + '%', { fill: PY.axis, font: FONT.n12, align: 'right' });
    }
    if (lo < 0 && hi > 0) gLine(g, x0, Y(0), x1, Y(0), '#6b7280', 1, [5, 3]);
    gFrame(g, x0, top, x1 - x0, bot - top, PY.frame);
    series.sort(function (a, b2) { return -a.arr[a.arr.length - 1] + b2.arr[b2.arr.length - 1]; });
    for (i = 0; i < series.length; i++) {
      var hue = i / Math.max(1, series.length);
      var col = hsv2hex(hue, 0.62, 0.98);
      var pts = [];
      for (i2 = 0; i2 < series[i].arr.length; i2++) pts.push([X(i2), Y(series[i].arr[i2])]);
      var wide = trendSelHit(series[i].r, selName) ? 2.6 : 1.3;
      gPath(g, pts, col, wide);
      var ly = top + 12 + i * 15;
      if (ly > bot - 6) continue;
      gLine(g, x1 + 8, ly, x1 + 24, ly, col, 2);
      gText(g, x1 + 28, ly,
            series[i].r.name + ' ' + pySigned(series[i].arr[series[i].arr.length - 1], 1) +
            '%(' + num(series[i].r.cnt, 0) + '只)',
            { fill: PY.txt, font: FONT.t12, align: 'left', maxW: W - (x1 + 28) - 4 });
    }
    // 2026-12-02：这一页不再只有概念（概念/风格/行业三档各前 25 合并），
    // 标题里的两处「概念」都换成「板块」；归一化口径本身一个字没动。
    gText(g, x0, 14, '板块叠加对比（归一化到首日=0%，' + series.length + ' 个板块，按区间涨幅排序）',
          { fill: PY.fg, font: FONT.t13b, align: 'left', maxW: W - 20 });
    g.st.geom = { x0: x0, x1: x1, top: top, bot: bot, n: series.length };
  }


  /* ------------------------------------------------------------------
   * 7. 情绪温度 + 平均股价  tempAvg(canvas, temp, avg, opt)
   *    temp: [{date, zt_n, lb_max, broken, temp, label}]
   *    avg : [{d, o, h, l, c, a, v}]（880003；a/v 可能为 null -> 补 0）
   *    上下共用一套「交易日」X 轴：只保留温度覆盖的交易日
   * ------------------------------------------------------------------ */
  function normTemp(temp) {
    var arr = Array.isArray(temp) ? temp : (temp && temp.points) || [];
    var out = [];
    for (var i = 0; i < arr.length; i++) {
      var x = arr[i];
      if (!x) continue;
      out.push({
        d: (x.date !== undefined ? x.date : x.d),
        temp: num(x.temp, 0), label: x.label || '', zt: num(x.zt_n, null),
        lb: num(x.lb_max, null), broken: num(x.broken, null)
      });
    }
    return out;
  }

  function tempAvgInner(canvas, temp, avg, opt) {
    opt = opt || {};
    var g = fit(canvas, opt);
    if (!g) return;
    bindInteract(canvas, g.st, 'tempAvg', [canvas, temp, avg, opt], tempAvgInner);
    g.st.pick = null; g.st.legend = [];

    var T = normTemp(temp), A = normBars(avg);
    if (!T.length && !A.length) { placeholder(g, '无数据', '还没有温度数据（等周期线程算出第一份）'); return; }

    /* 对齐轴：以温度覆盖的交易日为准（Python 版就是这么裁的），按日期升序去重 */
    var dates = [], seen = {}, i;
    var src = T.length ? T : A;
    for (i = 0; i < src.length; i++) { var k = String(src[i].d); if (!seen[k]) { seen[k] = 1; dates.push(k); } }
    dates.sort();
    if (!dates.length) { placeholder(g, '无数据', '没有交易日'); return; }
    var tBy = {}, aBy = {};
    for (i = 0; i < T.length; i++) tBy[String(T[i].d)] = T[i];
    for (i = 0; i < A.length; i++) aBy[String(A[i].d)] = A[i];
    var n = dates.length;

    var x0 = 46, x1 = g.W - 46, top = 34, foot = 18;
    if (x1 - x0 < 40 || g.H < 150) { placeholder(g, '无数据', '窗口太小'); return; }
    var bottom = g.H - foot;
    var tempBot = Math.round(top + (bottom - top) * 0.42);
    var gap = 22;
    var cTop = tempBot + gap, cBot = bottom;
    var volH = Math.max(12, Math.round((cBot - cTop) * 0.16));
    var kBot = cBot - volH - 6, kTop = cTop;
    var B = [], maxV = 1, lo = Infinity, hi = -Infinity;
    for (i = 0; i < n; i++) {
      var a = aBy[dates[i]];
      var rec = a ? { d: a.d, o: num(a.o, NaN), h: num(a.h, NaN), l: num(a.l, NaN), c: num(a.c, NaN), v: nz(a.v), a: nz(a.a) } : null;
      B.push(rec);
      if (rec) {
        if (isNum(rec.l) && rec.l < lo) lo = rec.l;
        if (isNum(rec.h) && rec.h > hi) hi = rec.h;
        if (rec.v > maxV) maxV = rec.v;
      }
    }
    var hasIdx = !!A.length;
    if (!isNum(lo) || !isNum(hi)) { lo = 0; hi = 1; }
    if (hi - lo < 1e-9) { hi += 0.5; lo -= 0.5; }
    var pad2 = (hi - lo) * 0.06; lo -= pad2; hi += pad2;
    var dg2 = priceDigits(lo, hi);

    function X(i2) { return x0 + (x1 - x0) * (n > 1 ? (i2 + 0.5) / n : 0.5); }
    function YT(v) { return tempBot - (tempBot - top) * (clamp(nz(v), 0, 100) / 100); }
    function YK(p) { return kBot - (kBot - kTop) * (num(p, lo) - lo) / (hi - lo); }

    /* 上图：分档刻度（温度柱已按要求取消，只剩折线 + 读数） */
    var bands = [[20, '冰点'], [40, '退潮'], [60, '温和'], [80, '亢奋']];
    for (i = 0; i < bands.length; i++) {
      gLine(g, x0, YT(bands[i][0]), x1, YT(bands[i][0]), C.grid, 1, [3, 3]);
      gText(g, x0 - 4, YT(bands[i][0]), bands[i][0] + ' ' + bands[i][1], { fill: C.faint, font: FONT.n12, align: 'right' });
    }
    gText(g, x0 - 4, top, '100', { fill: C.faint, font: FONT.n12, align: 'right' });
    gText(g, x0 - 4, tempBot, '0', { fill: C.faint, font: FONT.n12, align: 'right' });
    gFrame(g, x0, top, x1 - x0, tempBot - top);
    var bw = Math.max(1.5, (x1 - x0) / n * 0.66);   // 下图 K 线实体/量柱仍按这个宽度
    /* 2026-11-28 按要求：上图**只留折线**，取消温度柱（Python 的 draw_temp 是柱+线，这一处是有意
       偏离，纯显示形态：数值、分档、读数、X 轴对齐一概不变） */
    var stepPx = n > 1 ? (x1 - x0) / n : (x1 - x0);
    var showLabelEvery = stepPx >= 30 ? 1 : Math.max(1, Math.round(34 / Math.max(1, stepPx)));
    for (i = 0; i < n; i++) {
      var t = tBy[dates[i]];
      if (!t) continue;
      var v = clamp(nz(t.temp), 0, 100), col = tempColor(v);
      if (i % showLabelEvery === 0 || i === n - 1) {
        gText(g, X(i), YT(v) - 9, (t.label || tempBand(v)) + ' ' + v.toFixed(0), { fill: col, font: FONT.t12, align: 'center' });
      }
    }
    /* 温度折线（同 Python 的 draw_temp 主曲线） */
    var tp = [];
    for (i = 0; i < n; i++) if (tBy[dates[i]]) tp.push([X(i), YT(num(tBy[dates[i]].temp, 0))]);
    gPath(g, tp, C.main, 1.2, [2, 2]);
    for (i = 0; i < tp.length; i++) {                 // 折线上的小圆点：仍能定位到具体交易日
      if (i % showLabelEvery === 0 || i === tp.length - 1) gDot(g, tp[i][0], tp[i][1], 1.8, C.main);
    }

    /* 下图：880003 平均股价 K 线（同一套 X，缺失的根直接留空/补 0） */
    if (hasIdx) {
      for (i = 0; i < 5; i++) {
        var pr = lo + (hi - lo) * i / 4;
        gLine(g, x0, YK(pr), x1, YK(pr), C.grid, 1);
        if (i % 2 === 0) gText(g, x0 - 4, YK(pr), pr.toFixed(dg2), { fill: C.muted, font: FONT.n12, align: 'right' });
      }
      gFrame(g, x0, kTop, x1 - x0, kBot - kTop);
      for (i = 0; i < n; i++) {
        var b2 = B[i];
        if (!b2 || !isNum(b2.c)) continue;
        var upB = num(b2.c, 0) >= num(b2.o, 0);
        var c2 = upB ? C.up : C.down;
        gLine(g, X(i), YK(num(b2.h, b2.c)), X(i), YK(num(b2.l, b2.c)), c2, 1);
        var y1b = YK(Math.max(num(b2.o, 0), num(b2.c, 0))), y2b = YK(Math.min(num(b2.o, 0), num(b2.c, 0)));
        gRect(g, X(i) - bw / 2, y1b, bw, Math.max(y2b - y1b, 1), c2);
        var vv2 = nz(b2.v) / maxV * (volH - 2);
        if (vv2 > 0) gRect(g, X(i) - bw / 2, cBot - vv2, bw, vv2, upB ? 'rgba(224,72,63,0.6)' : 'rgba(31,168,96,0.55)');
      }
      gText(g, x0 + 4, kTop + 9, '平均股价 880003（' + n + ' 个交易日）', { fill: C.faint, font: FONT.t12, align: 'left' });
    } else {
      gText(g, (x0 + x1) / 2, (cTop + cBot) / 2, '无数据（880003 平均股价暂时取不到）', { fill: C.muted, font: FONT.t13, align: 'center' });
    }
    /* 共用的 X 轴标签（稀疏）+ 贯穿上下两图的竖网格，肉眼确认对齐 */
    var stepd2 = Math.max(1, Math.floor(n / 8));
    for (i = 0; i < n; i += stepd2) {
      gLine(g, X(i), top, X(i), tempBot, '#232833', 1);
      if (hasIdx) gLine(g, X(i), cTop, X(i), cBot, '#232833', 1);
      gText(g, X(i), bottom + 9, fmtDay(dates[i]), { fill: C.muted, font: FONT.n12, align: 'center' });
    }

    var lastT = T.length ? T[T.length - 1] : null;
    header(g, opt.title || '情绪温度 / 平均股价',
      lastT ? ('当前温度 ' + nz(lastT.temp).toFixed(0) + '（' + (lastT.label || tempBand(lastT.temp)) + '）  涨停 ' + nz(lastT.zt) + ' 只  最高 ' + nz(lastT.lb) + '板  炸板率 ' + nz(lastT.broken).toFixed(0) + '%') : '');
    footer(g, g.H - 4, 'X 轴按交易日对齐（只保留温度覆盖的交易日）；880003 缺的根直接留空，a/v 为 null 按 0 处理；温度分档：' +
      bands.map(function (b3) { return b3[0] + ' ' + b3[1]; }).join(' / '), C.faint);

    g.st.geom = { x0: x0, x1: x1, top: top, bottom: bottom, n: n, dates: dates };
    g.st.pick = function (px, py) {
      if (px < x0 - 2 || px > x1 + 2 || py < top - 6 || py > bottom + 10) return null;
      var i2 = Math.floor((px - x0) / (x1 - x0) * n);
      return clamp(i2, 0, n - 1);
    };
    if (g.st.hover && g.st.hover.idx >= 0 && g.st.hover.idx < n) {
      var hi3 = g.st.hover.idx, cx3 = X(hi3), dd = dates[hi3];
      gLine(g, cx3, top, cx3, bottom, '#8f98a6', 1, [3, 3]);
      var tv = tBy[dd], av = B[hi3];
      var ls = [{ t: fmtDayFull(dd), fill: C.fg, font: FONT.n13 }];
      if (tv) {
        ls.push({ t: '温度 ' + nz(tv.temp).toFixed(0) + '  ' + (tv.label || tempBand(tv.temp)), fill: tempColor(tv.temp), font: FONT.n12 });
        ls.push({ t: '涨停 ' + nz(tv.zt) + ' 只  最高 ' + nz(tv.lb) + '板', fill: C.muted, font: FONT.n12 });
        ls.push({ t: '炸板率 ' + nz(tv.broken).toFixed(1) + '%', fill: C.muted, font: FONT.n12 });
      } else ls.push({ t: '温度 无数据', fill: C.faint, font: FONT.n12 });
      if (av && isNum(av.c)) {
        var ac = num(av.o, 0) ? (num(av.c, 0) / num(av.o, 0) - 1) * 100 : NaN;
        ls.push({ t: '平均股价 ' + fixed(av.c, dg2) + '  ' + pct(ac), fill: num(av.c, 0) >= num(av.o, 0) ? C.up : C.down, font: FONT.n12 });
        ls.push({ t: '量 ' + amtShort(av.v), fill: C.muted, font: FONT.n12 });
      } else ls.push({ t: '平均股价 无数据（按空根处理）', fill: C.faint, font: FONT.n12 });
      readout(g, cx3, (top + bottom) / 2, ls);
    }
  }

  /* ------------------------------------------------------------------
   * 8. 板块分时（7709）
   *    blockMinute(canvas, m, opt)                       = zt_gui.py:1422 draw_minute
   *    blockMinuteOverlay(canvas, mins, trend, sel, opt) = zt_gui.py:1513 draw_minute_overlay
   *    m = BlockMinute(板块名, 日期, 档)：{name,code,date,prev,prev_src,points:[[t,价,量]],s{…}}
   *    mins 的键与 sel 都是**行身份 kind|name**（2026-12-02：三档合并后 name 会撞），
   *    给人看的图例文字仍然只有板块名（见 trendRowOf）。
   *    横轴 240 分钟栅格（午休不占位）、纵轴以昨收(0%) 居中，坐标照 :108 paint_minute_axes。
   * ------------------------------------------------------------------ */
  function minuteAxes(g, x0, x1, top, bot, labelY) {   // paint_minute_axes(:108-120)
    for (var i = 0; i < SESS_TICKS.length; i++) {
      var tk = SESS_TICKS[i];
      var x = x0 + (x1 - x0) * sessGridFrac(tk[0], tk[1]);
      gLine(g, x, top, x, bot, PY.grid3, 1);
      var align = tk[2] === '09:30' ? 'left' : (tk[2] === '15:00' ? 'right' : 'center');
      gText(g, x, labelY, tk[2], { fill: PY.axis, font: FONT.n12, align: align });
    }
  }
  function blockMinutePoints(m) {
    var arr = (m && (m.points || m.pts)) || [], out = [];
    for (var i = 0; i < arr.length; i++) {
      var q = arr[i];
      if (!q) continue;
      if (Array.isArray(q)) out.push({ t: String(q[0] === undefined ? '' : q[0]), p: num(q[1], 0), v: num(q[2], 0) });
      else out.push({ t: String(q.t === undefined ? '' : q.t), p: num(q.p !== undefined ? q.p : q.price, 0), v: num(q.v !== undefined ? q.v : q.vol, 0) });
    }
    return out;
  }

  function blockMinuteInner(canvas, m, opt) {
    opt = opt || {};
    var g = fit(canvas, opt);
    if (!g) return;
    bindInteract(canvas, g.st, 'blockMinute', [canvas, m, opt], blockMinuteInner);
    g.st.pick = null; g.st.legend = [];
    var W = g.W, H = g.H;
    if (opt.busyText) {                                 // draw_trend:1404-1408 取数中的占位
      gText(g, Math.round(W / 2), Math.round(H / 2), String(opt.busyText),
            { fill: PY.axis, font: FONT.t13, align: 'center' });
      return;
    }
    var pts = blockMinutePoints(m);
    if (!m || !pts.length) {                            // draw_minute:1423-1426 空态
      gText(g, Math.round(W / 2), Math.round(H / 2),
            '这个板块的分时取不到（无 880xxx/881xxx 代码 / 非交易日 / 站点不通）',
            { fill: PY.axis, font: FONT.t13, align: 'center' });
      return;
    }
    var s = m.s || m.stats || {};
    var prev = num(m.prev, 0);
    var n = pts.length, i;
    var labs = [], ps = [], vs = [];
    for (i = 0; i < n; i++) { labs.push(pts[i].t); ps.push(pts[i].p); vs.push(pts[i].v); }
    var x0 = 62, x1 = W - 68, top = 42, plotb = H - 74;
    var vh = Math.max(24, Math.round((H - 42 - 74) * 0.18));
    var pb = plotb - vh - 8;
    var mn = Math.min.apply(null, ps), mx = Math.max.apply(null, ps);
    var ctr = prev || ((mx + mn) / 2.0);
    var half = symHalf(ctr, mn, mx, 1.08, Math.max(ctr * 0.004, 1e-6));
    var mid = (top + pb) / 2.0, amp = (pb - top) / 2.0;
    function Xf(lab) { return sessX(x0, x1, lab); }
    function Y(v) { return mid - (v - ctr) / half * amp; }

    minuteAxes(g, x0, x1, top, pb, pb + vh + 16);
    var kk = [1.0, 0.5, 0.0, -0.5, -1.0];               // 纵轴：昨收(0%) 居中
    for (i = 0; i < kk.length; i++) {
      var v = ctr + half * kk[i], yy = Y(v);
      gLine(g, x0, yy, x1, yy, PY.grid, 1);
      gText(g, x0 - 8, yy, pyFix(v, 0), { fill: PY.axis, font: FONT.n12, align: 'right' });
      if (prev) {
        gText(g, x1 + 8, yy, pySigned((v / prev - 1) * 100, 2) + '%',
              { fill: PY.axis2, font: FONT.n12, align: 'left' });
      }
    }
    if (prev) {                                         // 与昨收之间的填充带：整段一张
      var band = [];
      for (i = 0; i < n; i++) band.push([Xf(labs[i]), Y(ps[i])]);
      band.push([Xf(labs[n - 1]), mid]);
      band.push([Xf(labs[0]), mid]);
      gFillPath(g, band, ps[n - 1] >= prev ? '#3d1f1f' : '#1f3a2a');
    }
    var line = [];
    for (i = 0; i < n; i++) line.push([Xf(labs[i]), Y(ps[i])]);
    gPath(g, line, '#ffd166', 1.6);
    if (prev) {                                         // 昨收(0%) 基线最后画
      gLine(g, x0, mid, x1, mid, '#6b7280', 1, [5, 3]);
      gText(g, x1 + 8, mid - 10, '昨收 0%', { fill: PY.note, font: FONT.t12, align: 'left' });
    } else {                                            // :1470-1473 缺昨收要说清楚
      gText(g, (x0 + x1) / 2.0, top + 12,
            '缺昨收：7709 在线K线没给该板块昨收（本机 vipdoc 已不再读）—— 只画点位，不画昨收(0%)轴',
            { fill: '#e0a03c', font: FONT.t12b, align: 'center', maxW: x1 - x0 });
    }
    var bw = Math.max(1.0, (x1 - x0) / SESS_SPAN * 0.62);
    var vmax = 0;
    for (i = 0; i < n; i++) if (vs[i] > vmax) vmax = vs[i];
    vmax = vmax || 1;
    for (i = 0; i < n; i++) {                           // 量能（只表示相对高低）
      var hh = vs[i] / vmax * vh;
      if (hh <= 0) continue;
      var up = (i === 0) || (ps[i] >= ps[i - 1]);
      gRect(g, Xf(labs[i]), pb + vh - hh, bw, hh, up ? '#7a5a2a' : '#2f6b52');
    }
    var ih = 0, il = 0;
    for (i = 1; i < n; i++) { if (ps[i] > ps[ih]) ih = i; if (ps[i] < ps[il]) il = i; }
    gText(g, Xf(labs[ih]), Y(ps[ih]) - 11, '高 ' + pyFix(ps[ih], 2) + ' @' + labs[ih],
          { fill: PY.hi, font: FONT.t12, align: 'center' });
    gText(g, Xf(labs[il]), Y(ps[il]) + 13, '低 ' + pyFix(ps[il], 2) + ' @' + labs[il],
          { fill: PY.lo, font: FONT.t12, align: 'center' });
    gFrame(g, x0, top, x1 - x0, pb - top, PY.frame);
    gFrame(g, x0, pb, x1 - x0, vh, PY.frame);
    var fp = function (v2) { return isNum(num(v2, NaN)) ? pySigned(v2, 2) + '%' : '-'; };
    gText(g, x0, 14, m.name + '  ' + (m.code || '') + '  分时（7709 0x0fb4）',
          { fill: PY.fg, font: FONT.t13b, align: 'left', maxW: x1 - x0 });
    gText(g, x1, 14,
          String(m.date === undefined ? '' : m.date) + '  开 ' + pyFix(s.open, 2) + '(' + fp(s.open_chg) + ')' +
          '  收 ' + pyFix(s.close, 2) + '(' + fp(s.chg) + ')' +
          '  振幅 ' + (prev ? pyFix((num(s.high, 0) - num(s.low, 0)) / prev * 100, 2) + '%' : '-') +
          '  在昨收上方 ' + ((s.above_prev === null || s.above_prev === undefined) ? '-' : pyFix(s.above_prev * 100, 0) + '%'),
          { fill: PY.txt, font: FONT.n12, align: 'right' });
    gText(g, x0, H - 16,
          '上午均值 ' + fp(s.am_chg) + ' ｜ 下午均值 ' + fp(s.pm_chg) + ' ｜ 尾盘30分钟 ' + fp(s.tail_chg) +
          ' ｜ 最高 ' + pyFix(s.high, 2) + '(' + (s.high_t === undefined ? '' : s.high_t) + ')' +
          ' ｜ 最低 ' + pyFix(s.low, 2) + '(' + (s.low_t === undefined ? '' : s.low_t) + ')' +
          '  ‖ 横轴 09:30-11:30/13:00-15:00 连续 240 分钟（午休不占位）' +
          '｜纵轴以昨收(0%)为中点、上下各 ' + pyFix(prev ? half / prev * 100 : 0, 2) + '%' +
          '  ‖ 量能条只表示相对高低  ‖ 昨收 ' + (prev ? pyFix(prev, 2) : '取不到') +
          '（来源：' + (m.prev_src || '7709在线K线') + '）',
          { fill: PY.note, font: FONT.t12, align: 'left' });
    g.st.geom = { x0: x0, x1: x1, top: top, pb: pb, vh: vh, n: n, mid: mid, half: half, ctr: ctr };
  }

  // trendKeyOf：走势行的身份 = kind|name（与 app.js 的 trendRowKey、Go 的 api.TrendRowKey
  // 同一口径；行里没带 key 就现拼，缺 kind 按概念档算）。
  function trendKeyOf(r) {
    if (r.key !== null && r.key !== undefined && String(r.key) !== '') return String(r.key);
    var k = (r.kind !== null && r.kind !== undefined && String(r.kind) !== '') ? String(r.kind) : 'concept';
    return k + '|' + (r.name === null || r.name === undefined ? '' : String(r.name));
  }
  // trendRowOf：按**缓存键**（kind|name）找回势表里的那一行。
  // 先按身份配，配不上再按 name 配（老调用里 names 直接就是板块名）。
  // 图例文字与「涨停只数」都从这一行取：既不能把 "concept|新能源车" 印给人看，
  // 也不能按名字抓错档（聚氨酯 概念/行业 两行的涨停只数不一样）。
  function trendRowOf(trend, key) {
    var rows = trend || [], i;
    for (i = 0; i < rows.length; i++) {
      var r = rows[i];
      if (r && trendKeyOf(r) === String(key)) return r;
    }
    for (i = 0; i < rows.length; i++) {
      var q = rows[i];
      if (q && String(q.name) === String(key)) return q;
    }
    return null;
  }

  function blockMinuteOverlayInner(canvas, mins, trend, selName, opt) {
    opt = opt || {};
    var g = fit(canvas, opt);
    if (!g) return;
    bindInteract(canvas, g.st, 'blockMinuteOverlay',
                 [canvas, mins, trend, selName, opt], blockMinuteOverlayInner);
    g.st.pick = null; g.st.legend = [];
    var W = g.W, H = g.H;
    var series = [], i, i2;
    var names = opt.names || Object.keys(mins || {});
    for (i = 0; i < names.length; i++) {
      var nm = names[i], m = (mins || {})[nm];
      var prev = m ? num(m.prev, 0) : 0;
      if (!m || !prev) continue;                         // draw_minute_overlay:1517
      var pts = blockMinutePoints(m), arr = [];
      for (i2 = 0; i2 < pts.length; i2++) arr.push((pts[i2].p / prev - 1.0) * 100.0);
      if (!arr.length) continue;
      // nm 是**缓存键**（app.js 的 TR.mins 按 kind|name 缓存，2026-12-02）：
      // 图例上给人看的是板块名，涨停只数也按这一行取。
      var row = trendRowOf(trend, nm);
      series.push({
        nm: nm, lab: row ? String(row.name || nm) : String(nm),
        cnt: row ? num(row.cnt, 0) : 0,
        m: m, labs: pts.map(function (q) { return q.t; }), arr: arr
      });
    }
    if (!series.length) {
      gText(g, Math.round(W / 2), Math.round(H / 2), '叠加需要昨收（7709 在线K线没给该板块昨收）',
            { fill: PY.axis, font: FONT.t13, align: 'center' });
      return;
    }
    var x0 = 62, x1 = W - 190, top = 34, bot = H - 56;
    var lo = Infinity, hi = -Infinity;
    for (i = 0; i < series.length; i++) for (i2 = 0; i2 < series[i].arr.length; i2++) {
      var v0 = series[i].arr[i2];
      if (v0 < lo) lo = v0;
      if (v0 > hi) hi = v0;
    }
    var half = Math.max(1.0, Math.max(Math.abs(lo), Math.abs(hi)) * 1.10);
    var mid = (top + bot) / 2.0, amp = (bot - top) / 2.0;
    function Xf(lab) { return sessX(x0, x1, lab); }
    function Y(v) { return mid - v / half * amp; }
    minuteAxes(g, x0, x1, top, bot, bot + 12);
    var kk = [1.0, 0.5, 0.0, -0.5, -1.0];
    for (i = 0; i < kk.length; i++) {
      var v = half * kk[i];
      gLine(g, x0, Y(v), x1, Y(v), PY.grid, 1);
      gText(g, x0 - 8, Y(v), pySigned(v, 1) + '%', { fill: PY.axis, font: FONT.n12, align: 'right' });
    }
    gLine(g, x0, mid, x1, mid, '#6b7280', 1, [5, 3]);
    gFrame(g, x0, top, x1 - x0, bot - top, PY.frame);
    series.sort(function (a, b2) { return -a.arr[a.arr.length - 1] + b2.arr[b2.arr.length - 1]; });
    for (i = 0; i < series.length; i++) {
      var col = hsv2hex(i / Math.max(1, series.length), 0.62, 0.98);
      var pl = [];
      for (i2 = 0; i2 < series[i].arr.length; i2++) pl.push([Xf(series[i].labs[i2]), Y(series[i].arr[i2])]);
      gPath(g, pl, col, series[i].nm === selName ? 2.4 : 1.2);
      var ly = top + 12 + i * 14;
      if (ly > bot - 6) continue;
      var cnt = series[i].cnt;
      gLine(g, x1 + 8, ly, x1 + 24, ly, col, 2);
      gText(g, x1 + 28, ly,
            series[i].lab + ' ' + pySigned(series[i].arr[series[i].arr.length - 1], 2) + '%(' + cnt + '只)',
            { fill: PY.txt, font: FONT.t12, align: 'left', maxW: W - (x1 + 28) - 4 });
    }
    gText(g, x0, 14, '板块分时叠加（相对各自昨收的涨幅%，' + series.length + ' 个板块，按收盘涨幅排序）',
          { fill: PY.fg, font: FONT.t13b, align: 'left', maxW: W - 20 });
    gText(g, x0, H - 18,
          '横轴 09:30-11:30/13:00-15:00 连续 240 分钟（午休不占位）｜纵轴以 0% 为中点、上下各 ' + pyFix(half, 1) + '%',
          { fill: PY.note, font: FONT.t12, align: 'left', maxW: W - 20 });
    g.st.geom = { x0: x0, x1: x1, top: top, bot: bot, n: series.length };
  }

  /* ------------------------------------------------------------------
   * 9. 相位时间线  phase(canvas, rows, opt)
   *    rows: cycle:snapshot 的 rows（含 phase/divergent/provisional/days_in_phase…）
   *    每概念一行，按日期画 S1..S4/S9 色块；背离行末加 '!'
   * ------------------------------------------------------------------ */
  var PHASE_ORDER = { S3: 0, S2: 1, S4: 2, S1: 3, S0: 4, S9: 5 };
  function phaseHist(row) {
    var h = row.hist || row.phases || row.series || row.phase_hist;
    if (!Array.isArray(h)) return null;
    var out = [];
    for (var i = 0; i < h.length; i++) {
      var x = h[i];
      if (!x) continue;
      out.push({
        d: (x.date !== undefined ? x.date : x.d),
        phase: String(x.phase || 'S0'),
        strength: num(x.strength, null),
        divergent: !!x.divergent,
        provisional: !!x.provisional
      });
    }
    return out.length ? out : null;
  }
  function normPhase(rows) {
    var arr = Array.isArray(rows) ? rows : (rows && rows.rows) || [];
    var out = [];
    for (var i = 0; i < arr.length; i++) {
      var r = arr[i];
      if (!r) continue;
      out.push({
        concept: String(r.concept || r.name || ''),
        phase: String(r.phase || 'S0'),
        divergent: !!r.divergent,
        provisional: !!r.provisional,
        strength: num(r.strength, null),
        days: num(r.days_in_phase, null),
        date: num(r.date, null),
        s1: num(r.s1_start, null),
        reason: r.reason || '',
        hist: phaseHist(r)
      });
    }
    out.sort(function (a, b) {
      var d = (PHASE_ORDER[a.phase] === undefined ? 9 : PHASE_ORDER[a.phase]) - (PHASE_ORDER[b.phase] === undefined ? 9 : PHASE_ORDER[b.phase]);
      if (d) return d;
      return num(b.strength, 0) - num(a.strength, 0);
    });
    return out;
  }

  function phaseInner(canvas, rows, opt) {
    opt = opt || {};
    var g = fit(canvas, opt);
    if (!g) return;
    bindInteract(canvas, g.st, 'phase', [canvas, rows, opt], phaseInner);
    g.st.pick = null; g.st.legend = [];

    var R = normPhase(rows);
    if (!R.length) { placeholder(g, '无数据', '还没有周期数据（等周期线程算出第一份）'); return; }

    var maxRows = opt.maxRows === undefined ? 30 : Math.max(1, num(opt.maxRows, 30));
    var shown = R.slice(0, maxRows);
    var i, j;

    /* 日期轴：有逐日 hist 就用 hist；否则用快照日 + days_in_phase 往回补工作日 */
    var dset = {}, dates = [];
    for (i = 0; i < shown.length; i++) if (shown[i].hist) for (j = 0; j < shown[i].hist.length; j++) {
      var k = String(shown[i].hist[j].d);
      if (!dset[k]) { dset[k] = 1; dates.push(k); }
    }
    var synth = !dates.length;
    if (synth) {
      var snapDate = num(opt.date, null);
      if (snapDate === null) for (i = 0; i < shown.length; i++) if (shown[i].date !== null) { snapDate = shown[i].date; break; }
      if (snapDate === null) snapDate = num(shown[0].hist && shown[0].hist.length ? shown[0].hist[0].d : 0, 20261113);
      var span = 1;
      for (i = 0; i < shown.length; i++) span = Math.max(span, num(shown[i].days, 1));
      span = clamp(Math.round(span), 1, num(opt.days, 30));
      dates = backWeekdays(snapDate, span);
    }
    dates.sort();
    var didx = {};
    for (i = 0; i < dates.length; i++) didx[dates[i]] = i;
    var nd = dates.length;

    var x0 = Math.min(170, Math.max(90, g.W * 0.24)), x1 = g.W - 16, top = 34, foot = 30;
    if (x1 - x0 < 40 || g.H < 80) { placeholder(g, '无数据', '窗口太小'); return; }
    var bottom = g.H - foot;
    var rowH = (bottom - top) / shown.length;
    var cellW = (x1 - x0) / nd;
    var barH = Math.max(3, Math.min(20, rowH * 0.66));

    function X(i2) { return x0 + cellW * i2; }

    /* 顶部：相位图例 */
    var leg = [];
    var keys = ['S1', 'S2', 'S3', 'S4', 'S9', 'S0'];
    for (i = 0; i < keys.length; i++) leg.push({ t: keys[i] + ' ' + C.phaseName[keys[i]], col: C.phase[keys[i]] });
    legendRow(g, x0, 18, leg, x1);
    header(g, opt.title || ('周期相位时间线（' + (synth ? '按当前相位天数近似' : '逐日相位') + '，' + shown.length + ' 个概念）'),
           fmtDay(dates[0]) + '→' + fmtDay(dates[nd - 1]) + '　行名带 ! = 背离，~ = 盘中未定');

    var stepd4 = Math.max(1, Math.floor(nd / 10));
    for (i = 0; i < nd; i += stepd4) {
      gLine(g, X(i), top - 4, X(i), bottom, '#232833', 1);
      gText(g, X(i), bottom + 9, fmtDay(dates[i]), { fill: C.muted, font: FONT.n12, align: 'center' });
    }
    gLine(g, x1, top - 4, x1, bottom, C.grid, 1);

    for (i = 0; i < shown.length; i++) {
      var r = shown[i], yc = top + rowH * (i + 0.5);
      var label = r.concept + (r.provisional ? '~' : '') + (r.divergent ? '!' : '');
      gText(g, x0 - 8, yc, label, { fill: r.divergent ? '#ffb3a7' : C.muted, font: FONT.t12, align: 'right', maxW: x0 - 16 });
      var cells = r.hist ? r.hist : [{ d: dates[Math.max(0, nd - Math.round(num(r.days, 1)))], phase: r.phase, divergent: r.divergent, provisional: r.provisional, spanDays: num(r.days, 1) }];
      /* 连续同相位合并成一段，少画点矩形 */
      var run = null;
      for (j = 0; j < cells.length; j++) {
        var c = cells[j], di = didx[String(c.d)];
        if (di === undefined) continue;
        var endDi = c.spanDays ? Math.min(nd - 1, di + Math.round(c.spanDays) - 1) : di;
        if (run && run.phase === c.phase && run.end + 1 === di) { run.end = endDi; continue; }
        if (run) paintPhaseRun(g, run, X, yc, barH);
        run = { phase: c.phase, start: di, end: endDi, divergent: !!c.divergent, provisional: !!c.provisional };
      }
      if (run) paintPhaseRun(g, run, X, yc, barH);
      if (r.divergent) {
        gText(g, g.W - 4, yc, '!', { fill: '#ffb3a7', font: FONT.t13b, align: 'right' });
      }
    }
    if (R.length > shown.length) {
      gText(g, x1, bottom + 22, '其余 ' + (R.length - shown.length) + ' 个概念省略（共 ' + R.length + ' 个）', { fill: C.faint, font: FONT.t12, align: 'right' });
    }

    g.st.geom = { x0: x0, x1: x1, top: top, bottom: bottom, rowH: rowH, n: shown.length, dates: dates };
    g.st.pick = function (px, py) {
      if (py < top || py > bottom || px < 4) return null;
      var i2 = Math.floor((py - top) / rowH);
      if (i2 < 0 || i2 >= shown.length) return null;
      var di = Math.floor((px - x0) / cellW);
      return { row: i2, di: clamp(di, 0, nd - 1) };
    };
    var hv = (g.st.hover && g.st.hover.idx && typeof g.st.hover.idx === 'object') ? g.st.hover.idx : null;
    if (hv && shown[hv.row]) {
      var rr = shown[hv.row], ddi = clamp(hv.di | 0, 0, nd - 1), yy = top + rowH * (hv.row + 0.5);
      gRect(g, 4, yy - rowH / 2, g.W - 8, rowH, 'rgba(255,255,255,0.05)');
      var cell = null;
      if (rr.hist) for (j = 0; j < rr.hist.length; j++) if (String(rr.hist[j].d) === dates[ddi]) { cell = rr.hist[j]; break; }
      var ph = cell ? cell.phase : rr.phase;
      var ls3 = [
        { t: rr.concept + (rr.divergent ? '（背离）' : ''), fill: C.fg, font: FONT.t13 },
        { t: dates[ddi] + '  ' + ph + ' ' + (C.phaseName[ph] || ''), fill: C.phase[ph] || C.muted, font: FONT.n12 },
        { t: '强度 ' + fixed(rr.strength, 0) + '  当前相位 ' + nz(rr.days) + ' 天', fill: C.muted, font: FONT.n12 }
      ];
      if (rr.reason) ls3.push({ t: clipText(g, rr.reason, 320, FONT.t12), fill: C.muted, font: FONT.t12 });
      readout(g, X(ddi) + cellW / 2, yy, ls3);
    }
  }
  function paintPhaseRun(g, run, X, yc, barH) {
    var xa = X(run.start), xb = X(run.end + 1);
    var col = C.phase[run.phase] || C.phase.S0;
    gRect(g, xa, yc - barH / 2, Math.max(1, xb - xa - 0.5), barH, col);
    if (run.provisional) gRect(g, xa, yc - barH / 2, Math.max(1, xb - xa - 0.5), barH, null, '#d8dee9', 1);
    if (run.divergent) gLine(g, xa, yc + barH / 2 + 1.5, xb, yc + barH / 2 + 1.5, '#ffb3a7', 1.5);
    if ((xb - xa) >= 26) gText(g, (xa + xb) / 2, yc, run.phase, { fill: '#10141a', font: FONT.t12b, align: 'center' });
  }
  function backWeekdays(yyyyMMdd, span) {
    var s = String(yyyyMMdd), out = [];
    if (s.length !== 8) { for (var i = 0; i < span; i++) out.push(String(yyyyMMdd) + '#' + i); return out; }
    var y = +s.slice(0, 4), m = +s.slice(4, 6) - 1, d = +s.slice(6, 8);
    var cur = new Date(Date.UTC(y, m, d));
    var got = 0, guard = 0;
    var buf = [];
    while (got < span && guard < span * 4 + 30) {
      var wd = cur.getUTCDay();
      if (wd !== 0 && wd !== 6) {
        var mm = cur.getUTCMonth() + 1, dd2 = cur.getUTCDate();
        buf.push(String(cur.getUTCFullYear()) + (mm < 10 ? '0' + mm : mm) + (dd2 < 10 ? '0' + dd2 : dd2));
        got++;
      }
      cur = new Date(cur.getTime() - 86400000);
      guard++;
    }
    buf.reverse();
    for (var k = 0; k < buf.length; k++) out.push(buf[k]);
    return out;
  }

  /* ------------------------------------------------------------------
   * 10. 导出
   * ------------------------------------------------------------------ */
  var curveFn = guard('curve', curveInner);
  var ZTChart = {
    minute: guard('minute', minuteInner),
    kline: guard('kline', klineInner),
    curve: curveFn,                                     // 晋级率曲线（draw_curve：242 点、档位、右轴只数、峰值/图例）
    promo: curveFn,                                     // API.md §5 的旧名，现在就是上面这个形状（不是多日 r1/r2/r3）
    blockKline: guard('blockKline', blockKlineInner),   // 板块日K 蜡烛（paint_kline）
    blockOverlay: guard('blockOverlay', blockOverlayInner),
    blockMinute: guard('blockMinute', blockMinuteInner),
    blockMinuteOverlay: guard('blockMinuteOverlay', blockMinuteOverlayInner),
    tempAvg: guard('tempAvg', tempAvgInner),
    phase: guard('phase', phaseInner),
    fit: function (canvas, opt) { return fit(canvas, opt); },
    /* 自检 / 壳层可用：调色板、字体、分时坐标、canvas 状态、Python 口径的数字格式 */
    COLORS: C, FONTS: FONT, PY_COLORS: PY, CURVE_COLORS: CURVE_COLORS,
    CURVE_MAIN: CURVE_MAIN, CURVE_ZT: CURVE_ZT,
    pyFix: pyFix, pySigned: pySigned, pyTrunc: pyTrunc, hm2min: hm2min, fmtD: pyFmtD,
    util: {
      mmOf: mmOf, hhmm: hhmm, sessFrac: sessFrac, sessX: sessX,
      sessGridFrac: sessGridFrac, symHalf: symHalf, num: num,
      fmtDay: fmtDay, fmtDayFull: fmtDayFull, backWeekdays: backWeekdays
    },
    state: function (canvas) { return stateOf(canvas); },
    clearAll: function () { STATES.clear(); }
  };

  root.ZTChart = ZTChart;
  if (typeof module !== 'undefined' && module.exports) module.exports = ZTChart;
})(typeof window !== 'undefined' ? window : (typeof globalThis !== 'undefined' ? globalThis : this));
