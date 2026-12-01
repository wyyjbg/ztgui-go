/* stub.js —— 假的 Wails 绑定：让前端在没有 Go 进程时也能跑完整逻辑。
 * 数据来自 devstub_data.js（由 tools\gen_frontend_stub.py 从 Go 金标准夹具生成）。 */
(function () {
  'use strict';
  var D = window.STUB_DATA || {};
  var subs = {};
  function emit(name, payload) {
    var ev = { seq: ++emit.seq, ts: '08:00:00', name: name, payload: payload };
    (subs[name] || []).forEach(function (cb) { try { cb(ev); } catch (e) { window.__ERRS.push('cb:' + e); } });
  }
  emit.seq = 0;

  window.runtime = {
    EventsOn: function (name, cb) { (subs[name] = subs[name] || []).push(cb); },
    EventsEmit: emit,
    EventsOff: function (name) { subs[name] = []; }
  };

  function P(v) { return new Promise(function (r) { setTimeout(function () { r(v); }, 5); }); }

  window.go = { api: { App: {
    Status: function () { return P(D.status || {}); },
    Rows: function () { return P(D.rows || []); },
    TopMovers: function (n) { return P((D.movers || []).slice(0, n || 30)); },
    Promo: function () { return P(D.promo || []); },
    ChartDay: function (m, code) {
      if (String(code).indexOf('88') === 0) return P(D.concept_day || { bars: [] });
      return P(D.day || { bars: [] });
    },
    ChartMinute: function () { return P(D.minute || { points: [] }); },
    CycleSnapshot: function () { emit('log:line', { ts: '08:00:01', level: 'info', text: '桩：周期快照已返回' });
      setTimeout(function () { emit('cycle:snapshot', D.cycle || {}); }, 60); return P(D.cycle || {}); },
    CycleExplain: function () { return P({}); },
    CycleThresholds: function () { return P({}); },
    SetCycleThreshold: function () { return P(''); },
    SetMode: function () { return P(''); },
    StartScan: function () {
      setTimeout(function () {
        (D.rows || []).slice(0, 6).forEach(function (r) {
          emit('alert:seal', { time: '09:31:00', code: r.code, name: r.name,
            event: '首次封板', price: r.price, seal_amount: r.seal_amount, note: '桩事件' });
        });
        emit('status', D.status || {});
      }, 120);
      return P('');
    },
    StopScan: function () { return P(''); },
    Logs: function () { return P([]); },
    Pull: function (cur) { return P({ cursor: cur || 0, events: [], gap: false }); }
  } } };

  window.__stubEmit = emit;
  window.__stubReport = function () {
    var tr = document.querySelectorAll('#tblRows tbody tr').length;
    var tp = document.querySelectorAll('#tblPhase tbody tr').length;
    var cv = Array.prototype.map.call(document.querySelectorAll('canvas'), function (c) {
      return c.id + ':' + (c.width || 0) + 'x' + (c.height || 0);
    }).join(' ');
    return { rows: tr, phase: tp, canvases: cv, errors: window.__ERRS || [],
      status: (document.getElementById('status') || {}).textContent,
      ident: (document.querySelectorAll('#identBox .card').length || 0) };
  };
})();
