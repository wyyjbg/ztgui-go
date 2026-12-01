package uiapp

// dialog_test.go —— 钉住「导出 CSV」的三种结果：选路径 / 取消 / 对话框出错退回。
//
// 为什么全走注入：真「另存为」对话框要真窗口 —— mygo 在主线程上、App 还没 Run 时调它
// 直接 panic（vendor mygo/app.go:161-169 needsApp），所以测试里一律换假件（askPath/writeCSV/logf），
// 真对话框只在人眼可见的窗口里验（本轮没验，见汇报）。
//
// 三条都能证伪：
//   * 取消 → 断言**一个文件都没落**（连兜底目录都不许建），而且没有 err 级日志；
//   * 出错 → 断言日志里有一句 warn 写明「为什么退回」+ 文件落在 fallbackDir 的旧命名上；
//   * 选路径 → 断言写到用户选的地方、内容 = BOM + present 那份 CSV 文本，一字不多。

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type loggedMsg struct{ level, text string }

// exportHarness 假件：把「弹框、落盘、记日志」三件事都记下来，供断言。
type exportHarness struct {
	// 输入
	chosen    string // 假对话框返回的路径（"" = 取消）
	cancel    bool   // 假对话框取消
	dialogErr error  // 假对话框本身出错
	writeErr  error  // 落盘出错（测「选的地方写不进去」）
	// 记录
	files  map[string][]byte
	logs   []loggedMsg
	defKey string // 假对话框收到的默认文件名
	// realWrite=true 时用真 os.WriteFile 落到 root 下（测「取消不建目录」这种磁盘事实）
	realWrite bool
	root      string
}

func (h *exportHarness) deps(t *testing.T) exportDeps {
	t.Helper()
	h.files = map[string][]byte{}
	write := func(p string, b []byte) error {
		if h.writeErr != nil {
			return h.writeErr
		}
		h.files[p] = append([]byte{}, b...)
		return nil
	}
	if h.realWrite {
		write = func(p string, b []byte) error {
			if h.writeErr != nil {
				return h.writeErr
			}
			h.files[p] = append([]byte{}, b...)
			return os.WriteFile(p, b, 0o644)
		}
	}
	return exportDeps{
		askPath: func(name string) (string, error) {
			h.defKey = name
			if h.dialogErr != nil {
				return "", h.dialogErr
			}
			if h.cancel {
				return "", nil // MyGo 的取消口径：路径为空、err 为 nil（vendor mygo/dialog.go:215-217）
			}
			return h.chosen, nil
		},
		writeCSV:    write,
		logf:        func(lv, msg string) { h.logs = append(h.logs, loggedMsg{lv, msg}) },
		fallbackDir: filepath.Join(h.root, "output"),
		now:         func() time.Time { return time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC) },
	}
}

func (h *exportHarness) countLevel(level string) int {
	n := 0
	for _, l := range h.logs {
		if l.level == level {
			n++
		}
	}
	return n
}

func (h *exportHarness) hasContaining(level, needle string) bool {
	for _, l := range h.logs {
		if l.level == level && strings.Contains(l.text, needle) {
			return true
		}
	}
	return false
}

// TestExportWritesToChosenPath ①：用户选哪儿就写哪儿，内容口径 = BOM + CSV 文本。
func TestExportWritesToChosenPath(t *testing.T) {
	h := &exportHarness{root: t.TempDir()}
	h.chosen = filepath.Join(t.TempDir(), "自选位置.csv")
	const csv = `"代码","名称"` + "\r\n" + `"000001","测试"` + "\r\n"
	got := runExport(csv, "row", h.deps(t))
	if got != h.chosen {
		t.Fatalf("返回的路径不是用户选的那个：%q", got)
	}
	if len(h.files) != 1 {
		t.Fatalf("写了 %d 个文件，只该写 1 个：%v", len(h.files), keysOf(h.files))
	}
	body := h.files[h.chosen]
	if !bytes.HasPrefix(body, []byte{0xEF, 0xBB, 0xBF}) {
		t.Errorf("出口少了 BOM（Excel 会乱码）：前 4 字节=% x", body[:min(4, len(body))])
	}
	if string(body) != "\xEF\xBB\xBF"+csv {
		t.Errorf("CSV 内容被改了：得=%q", string(body))
	}
	if h.countLevel("err") != 0 || h.countLevel("warn") != 0 {
		t.Errorf("成功导出却记了 err/warn：%+v", h.logs)
	}
	if !h.hasContaining("info", "已导出 CSV："+h.chosen) {
		t.Errorf("没有「已导出 CSV：<用户路径>」这条 info：%+v", h.logs)
	}
}

// TestExportAddsMissingExtension 用户只写了名字没写扩展名 → 补 .csv（与 MyGo 自己的导出路一致，
// vendor mygo/document_flow.go:452-458：GTK 的对话框不补扩展名）。
func TestExportAddsMissingExtension(t *testing.T) {
	h := &exportHarness{root: t.TempDir()}
	h.chosen = filepath.Join(t.TempDir(), "涨停表")
	got := runExport("a,b\r\n1,2", "hot", h.deps(t))
	if filepath.Ext(got) != ".csv" {
		t.Errorf("没补扩展名：得=%q", got)
	}
	if len(h.files) != 1 {
		t.Fatalf("写了 %d 个文件：%v", len(h.files), keysOf(h.files))
	}
}

// TestExportCancelWritesNothing ②：取消 = 什么都不写、也不报错。
// 磁盘事实也要钉：连兜底的 output\ 目录都不许顺手创建（旧口那条路是先 MkdirAll 再写，
// 换成对话框以后取消就是纯 no-op）。
func TestExportCancelWritesNothing(t *testing.T) {
	root := t.TempDir()
	h := &exportHarness{root: root, cancel: true, realWrite: true}
	got := runExport("a,b\r\n1,2", "row", h.deps(t))
	if got != "" {
		t.Errorf("取消却返回了路径：%q", got)
	}
	if len(h.files) != 0 {
		t.Errorf("取消却写了文件：%v", keysOf(h.files))
	}
	if h.countLevel("err") != 0 {
		t.Errorf("取消被当成错误：%+v", h.logs)
	}
	if h.hasContaining("warn", "退回") {
		t.Errorf("取消却走了兜底退回：%+v", h.logs)
	}
	if _, err := os.Stat(filepath.Join(root, "output")); !os.IsNotExist(err) {
		t.Errorf("取消后兜底目录被创建了（err=%v）：应该是纯 no-op", err)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("临时根目录异常：%v", err)
	}
	// 真磁盘上翻一遍，确认没有任何 csv
	var found []string
	_ = filepath.Walk(root, func(p string, fi os.FileInfo, e error) error {
		if e == nil && !fi.IsDir() && strings.HasSuffix(p, ".csv") {
			found = append(found, p)
		}
		return nil
	})
	if len(found) != 0 {
		t.Errorf("取消之后磁盘上出现了 csv：%v", found)
	}
}

// TestExportDialogErrorFallsBack ③：对话框不可用/出错 → 退回 <工作目录>\output\，
// 且日志里必须写清为什么退回（不能静默）。
func TestExportDialogErrorFallsBack(t *testing.T) {
	root := t.TempDir()
	h := &exportHarness{root: root, realWrite: true}
	h.dialogErr = errors.New("save dialog: not supported on this backend")
	got := runExport("a,b\r\n1,2", "trend", h.deps(t))
	want := filepath.Join(root, "output", "zt_trend_20260304_050607.csv")
	if got != want {
		t.Fatalf("退回路径不对：得=%q 期望=%q", got, want)
	}
	if len(h.files) != 1 {
		t.Fatalf("写了 %d 个文件：%v", len(h.files), keysOf(h.files))
	}
	on, err := os.ReadFile(want)
	if err != nil {
		t.Fatalf("兜底文件没落盘：%v", err)
	}
	if string(on) != "\xEF\xBB\xBFa,b\r\n1,2" {
		t.Errorf("兜底文件内容不对：%q", string(on))
	}
	// 为什么退回：warn 级、带对话框的错误原文、带退回到的路径
	if !h.hasContaining("warn", "另存为对话框不可用") || !h.hasContaining("warn", "not supported") ||
		!h.hasContaining("warn", want) {
		t.Errorf("退回原因没写清楚（要 level=warn + 错误原文 + 落点）：%+v", h.logs)
	}
	if h.countLevel("err") != 0 {
		t.Errorf("退回不是错误，不该记 err：%+v", h.logs)
	}
}

// TestExportNoTableIsWarnOnly 当前页没有表（exportCSV 返回空串）：只记一句 warn，什么都不写。
func TestExportNoTableIsWarnOnly(t *testing.T) {
	h := &exportHarness{root: t.TempDir()}
	if got := runExport("", "row", h.deps(t)); got != "" {
		t.Errorf("没表却返回了路径：%q", got)
	}
	if len(h.files) != 0 {
		t.Errorf("没表却写了文件：%v", keysOf(h.files))
	}
	if !h.hasContaining("warn", "当前页没有可导出的表") {
		t.Errorf("没表却没记那句 warn（旧口口径）：%+v", h.logs)
	}
	if h.defKey != "" {
		t.Errorf("没表还去弹了对话框（默认名=%q）", h.defKey)
	}
}

// TestExportChosenPathWriteFailureNoFallback 用户选的地方写不进去：记 err，
// **不许**换个地方偷偷再写一遍（那条只在对话框本身不灵时才走）。
func TestExportChosenPathWriteFailureNoFallback(t *testing.T) {
	h := &exportHarness{root: t.TempDir()}
	h.chosen = filepath.Join(t.TempDir(), "写不进去.csv")
	h.writeErr = errors.New("permission denied")
	if got := runExport("a,b", "row", h.deps(t)); got != "" {
		t.Errorf("写失败却返回了路径：%q", got)
	}
	if len(h.files) != 0 {
		t.Errorf("写失败却留下了文件：%v", keysOf(h.files))
	}
	if !h.hasContaining("err", "permission denied") {
		t.Errorf("写失败没记 err：%+v", h.logs)
	}
	if h.hasContaining("warn", "退回") || h.hasContaining("info", "已导出") {
		t.Errorf("写失败还假装成功或走了兜底：%+v", h.logs)
	}
}

// TestExportFallbackWriteFailureStillLogs 兜底那条路也写不进去：仍然要有 err，
// 且「为什么退回」那句已经先记过了（现场至少知道试到哪一步）。
func TestExportFallbackWriteFailureStillLogs(t *testing.T) {
	h := &exportHarness{root: t.TempDir()}
	h.dialogErr = errors.New("no dialog backend")
	h.writeErr = errors.New("disk full")
	if got := runExport("a,b", "row", h.deps(t)); got != "" {
		t.Errorf("写失败却返回了路径：%q", got)
	}
	if !h.hasContaining("warn", "另存为对话框不可用") {
		t.Errorf("没先记「为什么退回」：%+v", h.logs)
	}
	if !h.hasContaining("err", "disk full") {
		t.Errorf("兜底写失败没记 err：%+v", h.logs)
	}
	if h.hasContaining("info", "已导出") {
		t.Errorf("没写成本却记了成功：%+v", h.logs)
	}
}

// TestExportFallbackNameKeepsOldShape 兜底文件名必须还是旧口那个形状 zt_<表>_<时间戳>.csv
// （现场脚本按这个名字找文件，别顺手改成别的）。
func TestExportFallbackNameKeepsOldShape(t *testing.T) {
	h := &exportHarness{root: t.TempDir()}
	h.dialogErr = errors.New("boom")
	runExport("x", "phase", h.deps(t))
	if len(h.files) != 1 {
		t.Fatalf("兜底没写文件：%v", keysOf(h.files))
	}
	name := filepath.Base(keysOf(h.files)[0])
	if name != "zt_phase_20260304_050607.csv" {
		t.Errorf("兜底文件名形状变了：%q", name)
	}
	if h.defKey != "zt_phase.csv" {
		t.Errorf("对话框默认文件名变了：%q", h.defKey)
	}
}

// TestExportNoWindowFallsBack 接线层的兜底：没有窗口（u.win==nil）时**不许去弹对话框**
// ——App 没 Run 时 mygo 会直接 panic（vendor mygo/app.go:161-169）——必须退回旧那条
// <工作目录>\output\ 的路，并把原因记下来。这条测的是真 exportDeps（真 os.WriteFile），
// 只把 askPath 换掉，所以能证伪「win 为空还去调 Dialog.Save」。
func TestExportNoWindowFallsBack(t *testing.T) {
	root := t.TempDir()
	u := &uiRuntime{m: newModel(nil, nil), shell: &Shell{Base: root}} // App 为 nil：这条路上没有日志页可写
	u.m.grid.SetAll([]map[string]any{
		{"code": "000001", "name": "测试甲", "price": 10.5},
		{"code": "000002", "name": "测试乙", "price": 11.5},
	})
	if u.m.currentTable() != "row" {
		t.Fatalf("夹具页签不对：%q", u.m.currentTable())
	}
	u.exportCSVToFile() // 不 panic、不弹框，落到兜底路径

	files, _ := filepath.Glob(filepath.Join(root, "output", "zt_row_*.csv"))
	if len(files) != 1 {
		t.Fatalf("兜底文件应该正好一个，得 %d 个：%v", len(files), files)
	}
	body, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatalf("读兜底文件失败：%v", err)
	}
	want := "\xEF\xBB\xBF" + u.m.exportCSV() // 内容口径仍是 present.Grid.CSV()
	if string(body) != want {
		t.Errorf("导出内容与 present 口径不一致：\n得 =%q\n期 =%q", string(body), want)
	}
}

func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
