//go:build !wailsui

// 默认界面：MyGo 原生 UI（D3D11 自绘，无 WebView2、无 HTML/JS）。
//
//	go build -tags production -o bin\ztgui-gui.exe .          ← 默认就是这套
//	go build -tags "wailsui production" -o bin\ztgui-gui-wails.exe .  ← 回滚口
//
// 这里只搭桥：把「数据源 + 事件总线 + 工作目录 + 节拍」交给 internal/uiapp。
// 界面内部（页签、表格、图表、状态条）全在 uiapp 里，main.go 不参与。
package main

import (
	"log"

	"dingpan/internal/api"
	"dingpan/internal/uiapp"
)

// uiName 打进日志与错误里：同一份源码两种界面，出事时必须一眼看出这是哪个构建。
func uiName() string { return "MyGo（原生，默认）" }

func runUI(app *api.App, src api.Source, base string, o UIOptions) error {
	_ = src // 界面只通过 app 的绑定与 hub 拿数据，不直接碰取数器（与 Wails 口同一规矩）
	if o.Dev != "" {
		// 别默默忽略：--dev 是回滚口的开关，在这里写了它说明命令是照着旧说明敲的。
		log.Printf("界面：--dev=%q 在 MyGo 界面下没有意义（那是 -tags wailsui 回滚口读磁盘前端的开关），已忽略", o.Dev)
	}
	sh := &uiapp.Shell{
		App:       app,
		Hub:       app.Hub(),
		Base:      base,
		StartScan: o.StartScan,
		Interval:  uiInterval(o.IntervalMS),
		StartTab:  o.StartTab,
		SelectKey: o.SelectKey,
	}
	return sh.Run()
}
