//go:build wailsui

// 旧界面：Wails v2 + 手写 HTML/JS（WebView2）。
//
// 2026-11-30 起**默认界面是 MyGo 原生 UI**（ui_mygo.go）。这个文件只在 `-tags wailsui` 下参与编译，
// 作为回滚口整份留着 —— 因为换 UI 最怕的就是「新界面某天起不来、当天就要退回去」。
//
//	回滚编译：go build -tags "wailsui production" -o bin\ztgui-wails.exe .
//
// 引擎、绑定、internal/present 全都不分支，两边共用；本文件只有「窗口怎么起、页面怎么装载、
// 页面自检脚本、WebView2 数据目录按会话加锁」这些 WebView2 专属的事。
//
// 注意：`//go:embed all:frontend` 也搬到这里 —— 默认（MyGo）构建不再嵌 HTML/JS，exe 因此小一截，
// 前端资源只在回滚口里存在。

package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/logger"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	wopts "github.com/wailsapp/wails/v2/pkg/options/windows"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"dingpan/internal/api"
)

//go:embed all:frontend
var assets embed.FS

// uiName 打进日志和错误里：同一份源码两种界面，出事时必须一眼看出这是哪个构建。
func uiName() string { return "Wails/WebView2（-tags wailsui 回滚口）" }

// runUI 是 main.go 调的界面入口，签名与 ui_mygo.go 里的实现一致。
func runUI(app *api.App, src api.Source, base string, o UIOptions) error {
	var webAssets fs.FS = assets
	if o.Dev != "" {
		webAssets = os.DirFS(o.Dev)
	} else {
		sub, err := fs.Sub(assets, "frontend")
		if err != nil {
			return fmt.Errorf("打包前端资源失败：%w", err)
		}
		webAssets = sub
	}
	return runWails(app, webAssets, base, o.StartScan)
}

// bootProbeJS 让页面自检并把结果送回后端日志（走 App.Log('diag')，会写进 ztgui.log）。
// 「界面起来了但数据全空」这类问题，只看后端日志是查不出来的。
const bootProbeJS = `(function(){try{
var ns=Object.keys(window.go||{});
var A=window.go&&window.go.api&&window.go.api.App;
var d=(typeof window.__ztDiag==='function')?window.__ztDiag():'no __ztDiag';
if(A&&A.Log){A.Log('diag','probe ns='+JSON.stringify(ns)+' eventsOn='+(!!(window.runtime&&window.runtime.EventsOn))+' model='+d);}
if(A&&A.ChartMinute&&A.Log){A.ChartMinute(1,'600519',0).then(function(r){A.Log('diag','chart minute pts='+((r&&r.points)?r.points.length:0)+' date='+((r&&r.date)||'-')+' src='+((r&&r.src)||'-')+((r&&r.err)?(' err='+r.err):''));});}
var dbg=window.__ztDbg||{};var cv=document.getElementById('cvMinute');var rct=cv?cv.getBoundingClientRect():null;
if(A&&A.Log){var cH=(dbg.CH||{});A.Log('diag','minute view sel='+((dbg.M&&dbg.M.sel)||'-')+' kind='+((dbg.M&&dbg.M.selKind)||'-')+' canvas='+((cv&&(cv.width||0)+'x'+(cv.height||0))||'none')+' dataPts='+((dbg.CH&&dbg.CH.minute&&dbg.CH.minute.data&&dbg.CH.minute.data.points)?dbg.CH.minute.data.points.length:-1)+' req='+(cH.minReq||0)+' seen='+(cH.minSeen||0)+' reqDate='+(cH.minReqDate||0)+' err='+(cH.minErr||'-'));}
if(A&&A.Log&&!window.__ztClicked){window.__ztClicked=1;setTimeout(function(){try{
var tr=document.querySelector('#tblRows tbody tr');if(tr)tr.click();
setTimeout(function(){var D=window.__ztDbg||{};var m=(D.CH&&D.CH.minute)||{};var dd=m.data||{};
A.Log('diag','after-click sel='+((D.M&&D.M.sel)||'-')+' kind='+((D.M&&D.M.selKind)||'-')+' ageMs='+Math.round(Date.now()-(m.at||0))+' pts='+((dd.points||[]).length)+' prev='+((D.M&&D.M.rows&&D.M.rows[0])?D.M.rows[0].prev_close:'-')+((dd.err)?(' err='+dd.err):''));},2200);}catch(e){}},600);}
}catch(e){}})();`

// runWails 起窗口。单独包一层是为了能 recover panic 并落到日志文件里。
// startScan 从参数进来（以前是包级变量，切界面时容易看漏）。
func runWails(app *api.App, webAssets fs.FS, base string, startScan bool) (err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("panic：%v\n%s", r, debug.Stack())
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	// WebView2 的用户数据目录按「登录会话」分开：默认路径 %APPDATA%\ztgui.exe 是**按用户**的，
	// 服务会话里跑的实例会把目录锁住，你在桌面上双击就创建不了浏览器环境 → 一闪退出。
	dataDir := filepath.Join(base, "webview2", sessionTag())
	_ = os.MkdirAll(dataDir, 0o755)
	lock, ok := acquireLock(filepath.Join(dataDir, ".single.lock"))
	if !ok {
		log.Printf("检测到同一会话里已有实例在跑（锁：%s）；先关掉旧窗口再启动", dataDir)
		return fmt.Errorf("已有实例在运行（%s）。关掉已打开的「涨停盯盘」窗口，或删除该目录后重试", dataDir)
	}
	defer releaseLock(lock)
	log.Printf("WebView2 数据目录：%s", dataDir)
	// 坑：Wails 的 internal/app 按编译标签分文件。不带 -tags production（或 dev）时，
	// CreateApp 是那个只弹「Error」对话框的占位实现，而且**返回 nil**——wails.Run 正常返回、
	// 没有任何错误可打，表现出来就是「黑窗一闪就没」。所以这里自己判定。
	started := make(chan struct{})
	var startOnce sync.Once
	wailsErr := wails.Run(&options.App{
		Title:     "涨停盯盘 · Go/Wails",
		Width:     1520,
		Height:    920,
		MinWidth:  1100,
		MinHeight: 700,
		AssetServer: &assetserver.Options{
			Assets: webAssets,
		},
		BackgroundColour: &options.RGBA{R: 18, G: 21, B: 26, A: 255},
		OnStartup: func(ctx context.Context) {
			startOnce.Do(func() { close(started) })
			log.Printf("OnStartup：窗口已创建")
			app.Startup(ctx)
			if !startScan {
				return
			}
			go func() {
				defer func() {
					if r := recover(); r != nil {
						log.Printf("启动扫描 panic：%v", r)
					}
				}()
				if e := app.StartScan(); e != "" {
					log.Printf("启动扫描失败：%s", e)
					app.Log("err", "启动扫描失败："+e)
				} else {
					log.Printf("扫描循环已启动")
				}
			}()
		},
		OnShutdown: func(ctx context.Context) {
			log.Printf("窗口已关闭，正在退出进程…")
			app.Shutdown(ctx)
		},
		OnDomReady: func(ctx context.Context) {
			log.Printf("OnDomReady：前端 DOM 就绪")
			go func() {
				defer func() {
					if r := recover(); r != nil {
						log.Printf("前端探针 panic：%v", r)
					}
				}()
				// 界面上「什么都没显示」时，光看后端日志是查不出来的：
				// 让页面自己把 window.go 命名空间、事件通道、模型计数报回 App.Log（会写进 ztgui.log）。
				for _, delay := range []time.Duration{3 * time.Second, 10 * time.Second, 45 * time.Second} {
					time.Sleep(delay)
					wailsruntime.WindowExecJS(ctx, bootProbeJS)
				}
			}()
		},
		Bind:     []interface{}{app},
		LogLevel: logger.WARNING,
		Windows: &wopts.Options{
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
			Theme:                wopts.SystemDefault,
			// WebView2 的用户数据目录放到工作目录旁（按会话分开），避免默认路径
			// （%APPDATA%\ztgui.exe）被另一个会话里的实例占住导致创建浏览器环境失败。
			WebviewUserDataPath: dataDir,
		},
	})
	select {
	case <-started:
		return wailsErr
	default:
	}
	if wailsErr == nil {
		wailsErr = fmt.Errorf("界面没起来：wails.Run 直接返回且 OnStartup 从未触发——基本可以确定编译时缺 -tags production。" +
			`重编：go build -tags production -ldflags "-H windowsgui -s -w" -o bin\ztgui-gui.exe .（或直接 run_gui_go.bat build）`)
	}
	return wailsErr
}

// sessionTag 登录会话名（把 WebView2 数据目录按会话分开，跨会话不再互相锁住）。
func sessionTag() string {
	s := strings.TrimSpace(os.Getenv("SESSIONNAME"))
	if s == "" {
		return "console"
	}
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "console"
	}
	return b.String()
}

// acquireLock 以「独占」方式打开锁文件：拿不到就说明同一会话里已经有一个实例在跑。
func acquireLock(path string) (syscall.Handle, bool) {
	defer func() { _ = recover() }()
	if path == "" {
		return 0, true
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, true
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, nil, syscall.CREATE_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return 0, false
	}
	return h, true
}

func releaseLock(h syscall.Handle) {
	defer func() { _ = recover() }()
	if h != 0 && h != syscall.InvalidHandle {
		_ = syscall.CloseHandle(h)
	}
}
