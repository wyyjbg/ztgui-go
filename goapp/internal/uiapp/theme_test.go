package uiapp

// 主题只在挂载时设置一次。后续多帧必须保持同样的背景色。

import (
	"image"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// cornerBG 取画面四角的中位观感（四角都落在根容器上，不参与布局抖动）。
func cornerBG(img image.Image) (int, int, int) {
	r0 := img.Bounds()
	xs := []int{r0.Min.X + 2, r0.Max.X - 3, r0.Min.X + 2, r0.Max.X - 3}
	ys := []int{r0.Min.Y + 2, r0.Min.Y + 2, r0.Max.Y - 3, r0.Max.Y - 3}
	var rs, gs, bs int
	for i := range xs {
		r, g, b, _ := img.At(xs[i], ys[i]).RGBA()
		rs += int(r >> 8)
		gs += int(g >> 8)
		bs += int(b >> 8)
	}
	n := len(xs)
	return rs / n, gs / n, bs / n
}

func TestBrandThemeAppliesEveryFrame(t *testing.T) {
	mounts := 0
	tt := ui.NewTester(func() {
		mounts++
		// 与 view.go 一样：挂载时先设置主题，再建根容器
		applyBrandTheme()

		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background)).Children(func() {
			ui.Text("第二帧也必须是深色")
		})
	}, 420, 260)

	for i := 1; i <= 3; i++ {
		tt.Frame()
		r, g, b := cornerBG(tt.Image())
		t.Logf("第 %d 帧四角底色=#%02x%02x%02x（期望 #%02x%02x%02x）", i, r, g, b,
			int(ColBG.R), int(ColBG.G), int(ColBG.B))
		if absNear(r, int(ColBG.R), 12) == false || absNear(g, int(ColBG.G), 12) == false || absNear(b, int(ColBG.B), 12) == false {
			t.Fatalf("第 %d 帧底色不是品牌深色：=#%02x%02x%02x —— 主题只在某些帧生效", i, r, g, b)
		}
	}
	if mounts != 1 {
		t.Fatalf("三帧应只挂载一次，实际挂载 %d 次", mounts)
	}
}

// TestBrandColorsMatchStyleCSS 钉住色值来源：这些数字抄自 style.css:2-8，改一处要两处一起改。
// 不这么钉的话，「顺手调个色」就会让新旧界面的主次分不出来（前端功能清单 §2.8）。
func TestBrandColorsMatchStyleCSS(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  s.Color
		want string
	}{
		{"--bg", ColBG, "#12151a"},
		{"--bg2", ColBG2, "#171b22"},
		{"--bg3", ColBG3, "#1b1f26"},
		{"--line", ColLine, "#2b3240"},
		{"--fg", ColFG, "#d8dee9"},
		{"--dim", ColDim, "#8b95a5"},
		{"--up", ColUp, "#e0483f"},
		{"--down", ColDown, "#1fa860"},
		{"--acc", ColAcc, "#5aa9e6"},
		{"--promo", ColPromo, "#ffd166"},
		{"--warn", ColWarn, "#e5a13c"},
	} {
		want := hex(tc.want)
		if tc.got != want {
			t.Errorf("%s = (%d,%d,%d,%d)，应为 %s = (%d,%d,%d,%d)",
				tc.name,
				int(tc.got.R), int(tc.got.G), int(tc.got.B), int(tc.got.A),
				tc.want, int(want.R), int(want.G), int(want.B), int(want.A))
		}
	}
}
