/* table.js —— 增量 diff 表格（对应 zt_gui.py render() 的 iid_map / row_sig 思路）
 *
 * 规则：
 *   - 每行按 key（默认 code）建索引；只有 sig() 变了的行才重写单元格；
 *   - 重排用 moveBefore，不重建 DOM；
 *   - 刷新时保持选中行与滚动位置（用户自己滚走过就别抢回去）；
 *   - 渲染节流由调用方控制（app.js 里 1 秒一帧）。
 */
(function (root) {
  'use strict';

  function esc(s) {
    return String(s === null || s === undefined ? '' : s)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
  }
  function defFmt(v, col) {
    if (v === null || v === undefined || v === '') return '-';
    if (typeof v === 'number') {
      if (col && col.dec !== undefined) return v.toFixed(col.dec);
      if (Math.abs(v) >= 10000) return Math.round(v).toLocaleString('en-US');
      return String(Math.round(v * 100) / 100);
    }
    return String(v);
  }

  function Table(mount, cols, opt) {
    opt = opt || {};
    this.cols = cols;
    this.opt = opt;
    this.key = opt.key || 'code';
    this.sigOf = opt.sig || null;
    this.filter = opt.filter || null;
    this.rowClass = opt.rowClass || null;
    this.cellClass = opt.cellClass || null;
    this.sortable = opt.sortable !== false;   // Python 的板块热度/概念走势表：列头没绑 command → 不可排序
    this.mount = typeof mount === 'string' ? document.querySelector(mount) : mount;
    this.nodes = new Map();      // key -> <tr>
    this.data = new Map();       // key -> row object
    this.order = [];             // 当前 key 顺序
    this.selKey = null;
    this.sortKey = opt.sortKey || null;
    this.sortAsc = opt.sortAsc === undefined ? false : opt.sortAsc;
    this.userScrolled = false;
    this.onChange = opt.onChange || null;
    this.build();
  }

  Table.prototype.build = function () {
    var self = this;
    var t = document.createElement('table');
    var thead = document.createElement('thead');
    var trh = document.createElement('tr');
    this.cols.forEach(function (c) {
      var th = document.createElement('th');
      th.innerHTML = esc(c.t) + '<span class="ar"></span>';
      th.style.width = c.w ? c.w : 'auto';
      th.title = c.t;
      if (c.headAlign) th.style.textAlign = c.headAlign;   // 照 Python 的 heading(anchor=…)
      if (self.sortable) th.onclick = function () { self.sort(c.k); };
      trh.appendChild(th);
    });
    thead.appendChild(trh);
    var tb = document.createElement('tbody');
    t.appendChild(thead); t.appendChild(tb);
    this.mount.innerHTML = '';
    this.mount.appendChild(t);
    this.table = t; this.tb = tb; this.headCells = trh.children;

    tb.parentElement && null;
    this.mount.addEventListener('scroll', function () {
      // 用户手动滚动后 8 秒内不自动回滚到底
      self.userScrolled = true;
      if (self._st) clearTimeout(self._st);
      self._st = setTimeout(function () { self.userScrolled = false; }, 8000);
    });
  };

  Table.prototype._sig = function (r) {
    if (this.sigOf) return this.sigOf(r);
    var s = '';
    for (var i = 0; i < this.cols.length; i++) {
      var v = r[this.cols[i].k];
      s += (v === null || v === undefined ? '' : String(v)) + '\u0001';
    }
    return s;
  };

  /* 列的对齐：num/align:'right' → 右；align:'center' → 居中（照 Python Treeview 的 anchor） */
  Table.prototype._colCls = function (c) {
    var cn = '';
    if (c.num || c.align === 'right') cn += 'num ';
    if (c.align === 'center') cn += 'ctr ';
    if (c.cls) cn += c.cls;
    return cn.trim();
  };

  Table.prototype._mkRow = function (r) {
    var self = this;
    var tr = document.createElement('tr');
    tr.dataset.k = String(r[this.key]);
    this.cols.forEach(function (c) {
      var td = document.createElement('td');
      // 用 className 赋值，不用 classList.add：列定义里 cls 可以是「mono dim」这种
      // 多 token 字符串，classList.add 遇到空格会抛 InvalidCharacterError（真机上整表渲染中断）。
      var cn = self._colCls(c);
      if (cn) td.className = cn;
      tr.appendChild(td);
    });
    self._paintRow(tr, r);
    tr.addEventListener('click', function () { self.select(String(r[self.key]), true); });
    // 双击：Python 的 hot 表绑 <Double-1> → jump_trend（热度页双击跳概念走势）
    if (this.opt.onDblClick) {
      tr.addEventListener('dblclick', function () {
        var k = String(r[self.key]);
        if (self.selKey !== k) self.select(k, true);
        self.opt.onDblClick(self.data.get(k) || r, k);
      });
    }
    return tr;
  };

  Table.prototype._titleOf = function (c, r, v) {
    // P2b：悬浮全文也是口径的一部分，优先吃行上的单元格描述 r.__d
    // （ViewCells 从 Go 的 internal/present 拿回来的，或 app.js 兜底副本现算的）。
    // 没有 __d 时照老路走（自检里独立 new 的表格就没有 __d）。
    var d = (r && r.__d && Array.isArray(r.__d.cells) && c.__i >= 0) ? r.__d.cells[c.__i] : null;
    if (d && typeof d.title === 'string') return d.title;
    // 显式 titleOf（如「最热概念」列悬浮给全部概念）优先；带 wrap 的列默认给本列全文。
    if (c.titleOf) { var x = c.titleOf(r); return x === null || x === undefined ? '' : String(x); }
    if (c.cls && String(c.cls).indexOf('wrap') >= 0) {
      return v === null || v === undefined ? '' : String(v);
    }
    return '';
  };

  Table.prototype._paintRow = function (tr, r) {
    for (var i = 0; i < this.cols.length; i++) {
      var c = this.cols[i], td = tr.children[i], v = r[c.k];
      var html = c.html ? c.html(v, r) : esc(c.fmt ? c.fmt(v, r) : defFmt(v, c));
      if (td.dataset.h !== html) { td.innerHTML = html; td.dataset.h = html; }
      var cls = this._colCls(c);
      if (this.cellClass) cls += ' ' + (this.cellClass(c, v, r) || '');
      if (td.dataset.cls !== cls) { td.className = cls.trim(); td.dataset.cls = cls; }
      // 一行省略之后，全文得能拿到：挂 title（原生 tooltip，零依赖）
      var tt = this._titleOf(c, r, v);
      if (td.dataset.tt !== tt) { td.title = tt; td.dataset.tt = tt; }
    }
    var rc = this.rowClass ? (this.rowClass(r) || '') : '';
    if (tr.dataset.rc !== rc) {
      // 注意：真实浏览器对空 token 会抛 SyntaxError（classList.remove('')），
      // 所以两边都要判空——否则第一行就炸，整张表一行都渲染不出来。
      if (tr.dataset.rc) tr.classList.remove(tr.dataset.rc);
      if (rc) tr.classList.add(rc);
      tr.dataset.rc = rc;
    }
    tr.dataset.sig = this._sig(r);
  };

  Table.prototype._pass = function (r) {
    if (!this.filter) return true;
    return this.filter(r);
  };

  /** 全量设定（首次 / 排序变化 / 过滤变化） */
  Table.prototype.setAll = function (rows) {
    var self = this;
    var frag = document.createDocumentFragment();
    this.nodes.clear(); this.data.clear(); this.order = [];
    var kept = 0;
    rows.forEach(function (r) {
      if (!self._pass(r)) return;
      var k = String(r[self.key]);
      var tr = self._mkRow(r);
      self.nodes.set(k, tr); self.data.set(k, r); self.order.push(k);
      frag.appendChild(tr); kept++;
    });
    this.tb.innerHTML = '';
    this.tb.appendChild(frag);
    if (this.sortKey) this.resort();   // 全量刷新也要保住用户点出来的排序
    if (this.selKey && this.nodes.has(this.selKey)) this._markSel();
    this.keepScroll();
    if (this.onChange) this.onChange(this.count(), rows.length);
    return kept;
  };

  /** 增量更新：upsert 里 sig 没变的行只挪位置（如果顺序变了） */
  Table.prototype.upsert = function (list, order) {
    var self = this;
    var addFrag = document.createDocumentFragment();
    var changed = 0;
    (list || []).forEach(function (r) {
      var k = String(r[self.key]);
      self.data.set(k, r);
      if (!self._pass(r)) { self.remove(k); return; }
      var tr = self.nodes.get(k);
      if (!tr) {
        tr = self._mkRow(r);
        self.nodes.set(k, tr);
        addFrag.appendChild(tr);
        changed++;
      } else if (tr.dataset.sig !== self._sig(r)) {
        self._paintRow(tr, r);
        changed++;
      }
    });
    if (addFrag.childNodes.length) this.tb.appendChild(addFrag);
    if (order && order.length) {
      if (this.sortKey) {
        // **用户点过列头排序**：后端每轮推来的 order（状态→封单金额）不能再把用户的排序冲掉。
        // 后端 order 只用来：① 把本轮新出现的行补进 this.order；② 下面判定哪些行消失了。
        // （2026-11-28 修：原来这里无条件 applyOrder(order) → 点任何列头都在 1~5 秒后被刷回封单金额序）
        var known = new Set(this.order);
        for (var oi = 0; oi < order.length; oi++) {
          var ok = String(order[oi]);
          if (this.nodes.has(ok) && !known.has(ok)) { this.order.push(ok); known.add(ok); }
        }
        this.resort();
      } else {
        this.applyOrder(order);
      }
    } else {
      this.resort();
    }
    // 删掉本轮不存在的行
    if (order && order.length) {
      var want = new Set(order.map(String));
      Array.from(this.nodes.keys()).forEach(function (k) { if (!want.has(k)) self.remove(k); });
    }
    this.keepScroll();
    if (this.onChange) this.onChange(this.count(), (list || []).length);
    return changed;
  };

  /* P2b：口径绑定（internal/present）回来之后刷新单元格 —— 只重写这几行的格子。
   * 不碰 sig 比对、顺序、选中、滚动：那些语义仍然按**原始字段**走（setAll/upsert 那条路一字未改）。
   * 两边口径一致时 _paintRow 里的 dataset.h 一比对就跳过，等于 DOM 一动不动；
   * 不一致时以 Go 为准（这正是我们要看到的「口径只有一个来源」）。 */
  Table.prototype.refreshCells = function (list) {
    var self = this;
    (list || []).forEach(function (r) {
      if (!r) return;
      var k = String(r[self.key]);
      var tr = self.nodes.get(k);
      if (!tr) return;
      if (self.data.get(k) !== r) return;   // 这行已被新一轮 delta 换掉：别把旧应答盖到新行上
      self._paintRow(tr, r);
    });
  };

  Table.prototype.remove = function (k) {
    var tr = this.nodes.get(k);
    if (tr) { tr.remove(); this.nodes.delete(k); }
    this.data.delete(k);
    var i = this.order.indexOf(k);
    if (i >= 0) this.order.splice(i, 1);
  };

  Table.prototype.applyOrder = function (order) {
    var self = this;
    var want = order.map(String).filter(function (k) { return self.nodes.has(k); });
    // 过滤掉的行放到末尾（不丢）
    Array.from(this.nodes.keys()).forEach(function (k) { if (want.indexOf(k) < 0) want.push(k); });
    var prev = null;
    for (var i = want.length - 1; i >= 0; i--) {
      var tr = this.nodes.get(want[i]);
      if (!tr) continue;
      if (tr.nextSibling !== prev || prev === null && tr.nextSibling !== null) {
        this.tb.insertBefore(tr, prev || null);
      }
      prev = tr;
    }
    this.order = want;
  };

  Table.prototype.sort = function (k) {
    if (this.sortKey === k) this.sortAsc = !this.sortAsc;
    else { this.sortKey = k; this.sortAsc = false; }
    for (var i = 0; i < this.cols.length; i++) {
      this.headCells[i].querySelector('.ar').textContent =
        this.cols[i].k === this.sortKey ? (this.sortAsc ? '\u25b2' : '\u25bc') : '';
    }
    this.resort();
    this.keepScroll();
  };

  Table.prototype.resort = function () {
    if (!this.sortKey) return;
    var self = this, k = this.sortKey, asc = this.sortAsc;
    var arr = this.order.slice();
    arr.sort(function (a, b) {
      var ra = self.data.get(a) || {}, rb = self.data.get(b) || {};
      var va = ra[k], vb = rb[k];
      var na = typeof va === 'number', nb = typeof vb === 'number';
      var c;
      if (na && nb) c = va - vb;
      else c = String(va === null || va === undefined ? '' : va).localeCompare(
        String(vb === null || vb === undefined ? '' : vb), 'zh');
      return asc ? c : -c;
    });
    this.applyOrder(arr);
  };

  Table.prototype.select = function (k, byUser) {
    this.selKey = String(k);
    this._markSel();
    if (this.opt.onSelect) {
      var r = this.data.get(this.selKey);
      this.opt.onSelect(r || null, byUser);
    }
  };
  Table.prototype._markSel = function () {
    var self = this;
    this.nodes.forEach(function (tr, k) {
      tr.classList.toggle('sel', k === self.selKey);
    });
  };
  Table.prototype.selected = function () { return this.data.get(this.selKey) || null; };
  Table.prototype.firstKey = function () { return this.order.length ? this.order[0] : null; };
  Table.prototype.count = function () { return this.nodes.size; };
  Table.prototype.rows = function () {
    var self = this;
    return this.order.map(function (k) { return self.data.get(k); }).filter(Boolean);
  };
  Table.prototype.keepScroll = function () {
    var tr = this.selKey ? this.nodes.get(this.selKey) : null;
    if (tr && this.opt.followSel && !this.userScrolled) {
      var box = this.mount;
      var top = tr.offsetTop - box.clientHeight / 2;
      if (Math.abs(box.scrollTop - top) > 40) box.scrollTop = top;
    }
  };
  Table.prototype.csv = function () {
    var self = this;
    var head = this.cols.map(function (c) { return '"' + String(c.t).replace(/"/g, '""') + '"'; }).join(',');
    var lines = [head];
    this.rows().forEach(function (r) {
      lines.push(self.cols.map(function (c) {
        var v = r[c.k];
        if (v === null || v === undefined) v = '';
        return '"' + String(v).replace(/"/g, '""') + '"';
      }).join(','));
    });
    return lines.join('\r\n');
  };

  root.Table = Table;
  if (typeof module !== 'undefined' && module.exports) module.exports = { Table: Table };
})(typeof window !== 'undefined' ? window : globalThis);
