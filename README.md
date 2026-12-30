# 涨停盯盘（Go 版）

A 股「涨停板」盯盘终端，Go 实现。**只依赖通达信免费行情服务**（就是免费版通达信客户端连的那批 7709 行情站），
不读本机通达信安装目录、不要求装通达信、不要数据库、不要浏览器内核。

原为 Python 版（`zt_gui.py` / `zt_monitor.py`），本仓库是它的**整体 Go 迁移**：判定口径逐字段对齐，
用跨语言夹具对拍，换语言不改结论。

**[预发布版 v0.12.0-beta.1](https://github.com/wyyjbg/ztgui-go/releases/tag/v0.12.0-beta.1)** · [稳定版 v0.11](https://github.com/wyyjbg/ztgui-go/releases/tag/v0.11) · [更新日志](CHANGELOG.md) · [操作说明](docs/操作说明.md)

本次预发布将九个页签迁移至 MyGo 1.0，改进分时断线恢复、切股、表格排序和搜索。提供 Windows x86_64、Windows ARM64、macOS 双架构包及 SHA-256 校验文件。

---

## 它能做什么

| 页签 | 内容 |
|---|---|
| 涨停列表 | 当日进入状态机的每只股票一行：状态 / 首封 / 末封 / 开板 / 板型 / 连板 / N天M板 / 现价 / 涨幅 / 封单金额 / 封成比 / 换手 / 流通市值 / 最热概念 / 所属风格板块（后端 41 字段，界面显示 17 列） |
| 晋级率曲线 | 以昨日涨停池为分母的晋级率分钟级曲线，叠各连板档位与当日涨停家数 |
| 板块热度 | 概念 / 风格 / 行业三类板块各自的涨停家数与代表个股（按封单）；三个子页，每档前 25 |
| 板块走势 | 上述三类板块（各取热度榜前 25，合并最多 75 行）的 100 根日K 结构指标（区间/20日/5日/今日/距高点/MA20/涨跌家数/宽度），默认按今日涨幅降序；右侧联动该板块的分时与日K |
| 周期相位 | 269 个概念 × 60 个交易日的六相周期（一致/分歧/承接修复/二阶段/退潮/背离）＋逐行判定理由 |
| 辨识度·信号 | 概念内的龙头 / 新卡位排名与命中的维度证据 |
| 情绪温度 | 逐日情绪温度折线 + 880003 平均股价日K，共用同一套交易日轴 |
| 事件流 | 封板/开板等状态跃迁告警 |
| 日志 | 引擎与取数的自证行（缓存命中了几次、哪一层在等锁，都写在日志里） |

判定只用 7709 的数据；东财公开接口**只喂显示列**（换手率、流通市值、行业→封成比的分母），不参与涨跌停判定 —— 这条分界是整个程序最重要的口径纪律。

## 技术栈

- **Go 1.27.3+**（实测 go1.27.5），**无 cgo**（`CGO_ENABLED=0`），`vendor/` 依赖快照 ⇒ 断网可编译
- 界面默认 **MyGo v1.0.0-beta.19**（原生自绘：Windows=D3D11、macOS=Metal，经 purego 绑定，不要 WebView2）；
  另有 `-tags wailsui` 的 **Wails/WebView2** 回滚口，靠编译标签切换，引擎与绑定完全不分支
- 行情协议自行实现（五档 0x053e / 日K 0x052d / 分时 0x0fb4 / 逐笔 0x0fb5 / 名称表 0x0450 / 板块文件 0x02c5+0x06b9 / 板块指数 880xxx）
- 展示口径集中在 `goapp/internal/present`（表、列、单元格文本、排序语义），两个界面共用同一份

## 跨平台

| 平台 | 状态 |
|---|---|
| Windows x86_64 | 提供原生界面和控制台程序。可另行编译 Wails 版本 |
| macOS arm64（Apple Silicon） | 交叉编译并检查包结构，本次预发布尚未实机验证 |
| macOS x86_64（Intel） | 同一个包里另一颗二进制：编译与包结构自证过，**尚未在 Intel Mac 上实测** |
| Windows ARM64 | 提供原生界面程序，尚未实机验证 |
| Linux | 代码无 Linux 专属分支（MyGo 有 linux 后端），缺一次真机验证，故未打包 |

没有 cgo 是交叉编译成立的前提：界面库在运行时绑定系统图形 API，不是编译期链接 C 库。

## 快速开始

```powershell
# Windows 下载对应架构的 zip，解压到可写目录，双击 run.cmd。以下控制台命令适用于 x86_64。
bin\ztgui.exe --version      # 确认版本
bin\ztgui.exe --smoke -v     # 验站点链路（连接 → 证券列表 → 五档 → 日K → 分时）
bin\ztgui-gui.exe            # 起界面
```

```sh
# macOS：解压后
xattr -d com.apple.quarantine run.command bin/ztgui-arm64 bin/ztgui-x86_64
./run.command --smoke -v
./run.command
```

源码构建：

```powershell
cd goapp
go build -trimpath -tags "production mygo_noinspector" -ldflags "-H windowsgui -s -w -X github.com/egoist/mygo.production=1" -o bin/ztgui-gui.exe .
```

正式打包可从仓库根目录运行 `./scripts/package.ps1 -SkipWails`，仅分发 MyGo 界面。去掉 `-SkipWails` 会同时打包 Windows x86_64 的 Wails 回滚程序。加 `-WindowsArm64` 可生成独立的 Windows ARM64 包。

当前主程序使用 [MyGo 1.0 保留式界面](https://github.com/egoist/mygo/blob/v1.0.0-beta.19/docs/ui/migration.md)。依赖固定在预发布版 v1.0.0-beta.19，构建使用仓库内的 vendor。历史原型 spike 和 0.10 API 清单仅供对照。

窗口挂载时创建顶栏、页签和页脚，切页仅替换内容区。后台取数通过窗口上下文提交，表格按业务主键同步选中项，图表收到新数据或指针事件时重绘。运行 `go test ./internal/uiapp -run TestRetained` 可验证跨线程刷新、搜索、切股、排序、滚动位置和九个页签的交互。

MyGo 界面按行情版本更新列表，搜索直接过滤最近的快照。切股时清空上一只股票的图表，后台只保留最新的待加载请求。日志保留最近 5,000 行，向上翻阅时暂停跟随。关闭窗口会停止订阅和扫描，并给后台请求和缓存保存留出最多 5 秒。

## 仓库结构

```
goapp/            Go 模块（module dingpan）
  main.go           参数、工作目录、日志、界面通道选择
  internal/tdx/     7709 协议与选站
  internal/engine/  状态机、全市场涨停池扫描、连板/晋级率、周期相位、辨识度、事件
  internal/api/     界面绑定、缓存层、换日重载、盘后"当日已定盘"降级
  internal/present/ 表/列/单元格文本的唯一口径（两个界面共用）
  internal/uiapp/   MyGo 界面（图表是纯计算层，headless 可测）
  frontend/         Wails 回滚口的手写 HTML/JS（//go:embed）
  testdata/golden/  跨语言对拍夹具（**本仓库不带**，见下）
  vendor/           依赖快照（离线编译）
docs/             操作说明（含 9 张页签截图与逐页设计说明）
scripts/          build.ps1 / test.ps1 / package.ps1 / run.ps1
packaging/        发布包里的说明与素材
```

## 测试与门禁

```powershell
powershell -File scripts/test.ps1        # gofmt + go vet（两套标签）+ go test + 前端 JS 自检
powershell -File scripts/build.ps1       # 三个 exe + 版本号自证（--version 读回）
powershell -File scripts/package.ps1     # 打 Windows + macOS 发布包（自证 Mach-O/PE/zip）
```

**换一台干净机器跑 `go test ./...` 会有 21 个 fail**，报错全是「找不到文件」——那些用例**只读跨语言对拍夹具**
（`goapp/testdata/golden/`，未随仓库分发，夹具来自 Python 侧导出）。所以改动的验收口径是
「**失败名单不扩大**」：`scripts/test.ps1` 会自动与 `goapp/debug/baseline_fails.txt`（22 条）逐名比对并报「新增失败」。

前端另有三套 `.mjs` 自检（需要 Node，无 node_modules），只覆盖 Wails 那套 HTML/JS；
MyGo 界面的等价自检在 Go 里（`goapp/internal/uiapp/*_test.go`，用 headless 渲染器真画一帧再数像素）。

## 已知限制

- 本次预发布尚未在 macOS 或 Windows ARM64 实机上运行。
- 盘中逐笔命令对**当天**常返回 0 笔，故「开板」列盘中走 1 分钟分时下限口径，收盘后才用逐笔重建；
- 免费行情的快照粒度不是毫秒级 tick；
- `seal_minutes` 跨午的算法与 Python 版尚未统一（要两边同步改，没同步前不动）；
- 涨停列表和周期相位支持点击列头排序。
- 首次启动需要加载全市场涨停池，晋级率和周期数据可能需要几分钟才会完整显示。
- 与 Python 版并跑时行业这一列层级不同（Go 二级 / Python 三级，已在开发记录 `扫尾清单.md` 登记；那份是过程文档，不随发布仓库分发）。

详见 [docs/操作说明.md §10](docs/操作说明.md)。

## 数据源与使用边界

行情数据的所有权与可用性属于数据提供方。本程序只使用公开可连的通达信免费行情服务与公开财经接口，
不绕过访问控制、不重分发行情数据；内置的站点列表就是免费客户端用的那批公开行情站，可用 `--host/--port` 覆盖。
程序里的缓存层、取数节流、"当日已定盘后停止重取"等设计，都是为**低负载**写的。

## 反馈

**欢迎使用并提出反馈意见：wyyjbg@gmail.com**

有用的反馈尽量带上这三样（有一样就够我定位问题）：

1. 跑的命令与平台（`--version` 的输出、Windows 还是 mac、arm64 还是 Intel）；
2. 工作目录下的 `ztgui.log`（程序所有自证行都在里面：取了几次、真打站点几次、哪一步失败）；
3. 界面截图（状态条那一行「行 N / M、上次取数=…」很关键）。

## 许可

MIT（见 [LICENSE](LICENSE)）。第三方依赖的许可证见 `goapp/vendor/` 内各自LICENSE。
