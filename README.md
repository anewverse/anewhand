# AnewHand

用 Go 读取并操作一个独立的 Chromium 页面或一个指定的 macOS 前台窗口。可以直接写 Go、通过命令行逐步控制、接入 MCP，或给兼容 Chat Completions 的模型一条文字任务。浏览器由 Go 直接驱动，无需 Node.js、麦克风或语音服务。

## 先运行本地练习

准备 Go 1.26+ 和 Chrome 或 Chromium，在仓库根目录执行。

```sh
go build -o bin/anewhand ./cmd/anewhand
./bin/anewhand demo
```

程序在临时浏览器里找到「任务名称」，输入「检查日报」，勾选「需要复核」，点击「创建」，等待并读取页面回执。没有读到「已创建：检查日报（待复核）」就返回错误。此流程使用固定的 Go 逻辑，无需模型或系统录屏权限。加 `-save result.jpg` 可以把最后一帧写入新文件。

![练习页创建检查日报后的真实截图](docs/demo.jpg)

## 用 Chrome 实测越野驾驶

用独立、静音的 Chrome 打开波酷首页，依次选择「驾驶」「全地形越野」「选择路线」和「出发」。这个例子使用 Go 读取仪表和小地图，控制油门、转向和刹车。需要联网和可用的 WebGL，无需模型服务、麦克风或桌面辅助功能权限。

```sh
go run ./examples/bopku -visible -meters 120 -out ./offroad-run
```

`-out` 指向一个新目录。运行后查看 `06-driving.jpg`、`07-stopped.jpg` 和 `drive.json`。测试会检查行驶距离、停车时的稳定读数和全程车况。详情见 [Bopku 驾驶用例](examples/bopku/README.md)。

## 本地视觉控制与 SkyCUA

```sh
# 两次使用相同的 24 个目标，比较定位、点击、拿到新截图的耗时
./bin/anewhand bench -rounds 24 -seed 93
./bin/anewhand bench -rounds 24 -seed 93 -realtime=false

# 只按可见的唯一控件名操作一次，并等待练习页给出回执
./bin/anewhand run -provider local -input -expect '请输入名称' '创建'

# 只读取图片，返回目标像素，不打开浏览器
./bin/anewhand predict -provider local -image docs/demo.jpg -color 116455 -min-pixels 3500
```

[视觉控制指南](docs/computer-use.md) 介绍了纯 Go 本机策略、SkyCUA v1 接口、快慢路径、目标切换、移动网页、动作序列和权限限制。本机定位支持唯一控件名、颜色和同尺度模板。需要开放式任务规划时，可以使用已有 Chat Completions 端点或显式配置 SkyCUA 兼容服务。

## 选择入口

| 命令 | 用途 |
|---|---|
| `anewhand status` | 查询原生驱动支持、已有权限和前台应用，不申请权限 |
| `anewhand observe -target demo -save first.jpg` | 返回一次观察结果，并将 JPEG 保存到新文件 |
| `anewhand session -target demo -input` | 保持一个会话，从 stdin 逐行读取 JSON |
| `anewhand run -input -steer "任务"` | 让指定模型逐步决策，允许中途替换目标 |
| `anewhand run -provider skycua -vision -input "任务"` | 将当前截图和近期视觉历史发送至配置的 v1 端点，校验后执行 |
| `anewhand predict -vision -image view.jpg "目标"` | 只请求截图定位，不执行输入 |
| `anewhand ready` | 检查 SkyCUA 服务是否就绪，不发送图片 |
| `anewhand mcp -target demo -input` | 通过标准输入输出提供 `computer_use` 工具 |
| `anewhand mcp -port 8739` | 通过本机 Streamable HTTP 提供同一工具，需设置令牌 |

`-target` 默认使用内置练习页，也可填写可信 HTTP(S) 地址或 `desktop:应用BundleID`。除固定的 `demo` 命令外，默认只读。只有明确加 `-input` 才允许键鼠操作。动作和目标写入 stderr，结果写入 stdout。Ctrl+C 终止任务，已经发出的操作无法撤销。

### 用文字交给模型

```sh
# 换成你自己的兼容端点和模型名。如果服务需要密钥，另行设置 ANEWHAND_API_KEY。
export ANEWHAND_ENDPOINT=http://127.0.0.1:8000/v1/chat/completions
export ANEWHAND_MODEL=your-model
./bin/anewhand run -target demo -input -steer -limit 16 \
  -expect '已创建：检查日报（待复核）' \
  '创建名为检查日报的任务，勾选需要复核。等页面显示已创建后再报告结果。'
```

- 每次请求携带当前任务、最新控件和可见文字、最近八个已执行动作。模型须在完整的非流式回复中返回一个 JSON 对象。开启 `-vision` 后还会附上当前 JPEG。端点仅支持 HTTPS 或本机回环 HTTP。
- `-steer` 从 stdin 接受完整的新目标，丢弃尚未执行的旧决策，重新观察后继续。输入 `/stop` 停止。更改任务不会改变原有 `-expect`、权限或目标窗口。已经进入驱动的动作会先处理完。
- 模型声称完成时，`-expect` 要求最新的 `text` 包含指定文字。匹配失败会返回错误。省略时结果中的 `verified` 为 false。业务核验可通过 Go 的 [agent.Options.Check](agent/run.go) 自定义。仅凭页面上的文字不能证明后台业务已完成。
- 自定义模型实现 [agent.Planner](agent/run.go)，返回一次操作参数、`{"done":"完成说明"}` 或 `{"blocked":"原因"}`。非法或截断的回复不会触发操作。

### 逐步控制

```sh
./bin/anewhand session -target demo -input
```

先发送第一行，拿到结果后再发下一行。把占位符替换成上次返回的 `frame`，并核对实际控件编号。独立启动的 `observe` 不共享会话。

```jsonl
{"action":"screenshot"}
{"action":"click","frame":"<第一步返回的frame>","ref":1}
{"action":"type","frame":"<第二步返回的frame>","text":"检查日报"}
```

| 动作 | 所需参数 |
|---|---|
| `screenshot` | 仅传 action，获取新观察 |
| `click`、`double_click`、`move` | frame，加 ref 或 x 和 y |
| `drag` | 同上，另加 to_x 和 to_y |
| `type` | frame、text，1 到 4096 个字符，须先聚焦可写的非密码文本控件 |
| `key` | frame、key，见[按键列表](action.go)，Control+a 在 Mac 对应全选 |
| `scroll` | frame、delta_y，可选 delta_x，每轴最多 4096 像素，正值向下或向右 |

坐标从画面左上角 (0,0) 开始。控件编号从 1 开始，每步刷新。输入进入授权环节时消耗上一帧，即使被拒绝也要重新观察。引用控件时会复查名称、角色、坐标、可用状态和可获取的勾选状态。按坐标操作无法核对控件语义。

在 `session`、`run`、`mcp` 中用 `-input -extended` 开启[长按、组合键、按下与释放、手势和导航](docs/computer-use.md#扩展动作)。`-visible` 显示浏览器窗口，`-mobile` 启用触控与手机视口，`-realtime` 缩短输入后等待时间。针对异步页面请同时核对实际回执。

### macOS 控制标识

有 AppKit 主事件循环的宿主使用原生窗口驱动时，会在目标窗口上沿显示紫色 AnewHand 标识。标识在目标失去前台焦点时隐藏，关闭会话时移除。它不接收鼠标或键盘输入，也不替代系统授权。自定义控件驱动可以实现 `WindowTarget`，提供由宿主绑定的进程、窗口下标和标题。独立浏览器驱动仅可用自己启动的进程和下标 -1。宿主必须在任务结束、出错和取消时关闭会话。

原生驱动优先对已核对的具名按钮调用辅助功能 AXPress。只有在分发前确认不可用时才会使用可见坐标。已发送但回执不明确的输入不会重放。部分移出主显示器的窗口仍可观察，坐标输入只能落在主显示器内未被遮挡的目标区域。

### 作为 Go 库

```go
// ctx 由宿主提供。导入 github.com/anewverse/anewhand 和 github.com/anewverse/anewhand/browser。
s, err := browser.Open(ctx, browser.Config{
    HTML: `<label>标题<input></label><button>保存</button>`,
}, anewhand.Options{AllowInput: true, MaxActions: 8})
if err != nil { return err }
defer s.Close()

f, err := s.Observe(ctx)
if err != nil { return err }
f, err = s.Click(ctx, f, "标题")
if err != nil { return err }
f, err = s.Type(ctx, f, "检查日报")
if err != nil { return err }
_, err = s.Click(ctx, f, "保存")
return err
```

完整的回执验证见 [demo](cmd/anewhand/main.go)。`s.WaitFor` 只轮询观察，不重放输入。`s.Spec()` 提供工具描述和参数 Schema，`s.Invoke(ctx, raw)` 校验并执行一条 JSON 动作。`Frame.JPEG` 只供本地调用，JSON 编码会忽略图片。自定义驱动实现 [Driver](session.go)，经 `anewhand.New` 注入。输入结果不确定时，驱动应返回包含 `anewhand.ErrUncertain` 的错误。

### MCP 与 anewloop

支持 stdio 的宿主直接启动 `/绝对路径/anewhand mcp -target demo -input`。在客户端配置中，将程序路径和各参数分开。工具默认返回文字及结构化观察，显式添加 `-vision` 才会附带 JPEG。

本地 anewloop 使用 Streamable HTTP。下面的例子在同一终端设置一次性令牌，运行前确认端口空闲，看到服务启动提示后再调用。

```sh
export anewloop_mcp_token="$(openssl rand -hex 32)"
./bin/anewhand mcp -target demo -input -port 8739 &
hand_pid=$!
../anewloop/bin/anewloop call -mcp http://127.0.0.1:8739/mcp \
  -mcp-tool hand=computer_use hand '{"action":"screenshot"}'
# 可以继续调用，使用最后一次返回的 frame。结束后关闭服务。
kill "$hand_pid"
unset anewloop_mcp_token
```

HTTP 模式仅监听 127.0.0.1，要求至少 32 个字符的令牌，拒绝带 Origin 的请求。同一进程的所有客户端共享窗口、最新画面编号和操作额度，只将令牌交给一个受信任的宿主。anewloop 当前 MCP 适配器读取结构化结果或文字。多次独立的 `call` 可以连接同一个 AnewHand 进程。

### macOS 原生窗口

需要 macOS 14.2+、支持 ScreenCaptureKit 的 SDK 和 cgo。运行 `status` 后，在「系统设置 → 隐私与安全性」检查实际宿主的屏幕录制与辅助功能权限。程序不自动授权。

```sh
CGO_ENABLED=1 go build -o bin/anewhand ./cmd/anewhand
./bin/anewhand status
./bin/anewhand observe -target desktop:com.apple.TextEdit -delay 5s -save window.jpg
```

在倒计时内切到一个空白文本编辑窗口，使其完全位于主显示器，并保持在前台。驱动检查应用、进程、窗口编号与几何位置，鼠标操作还检查遮挡。切换窗口或移动窗口可能使操作失败。桌面仅提取有限的辅助功能控件，`text` 是窗口说明，不包含文档正文。若应用没有暴露可写控件，文字输入可能被拒绝。需要读取窗口内容时，可在可信的视觉端点上显式开启 `-vision`。使用 Go API 时，`OpenDesktop` 要求宿主提供逐步授权回调 `Options.Authorize`。CLI 的 `-input` 对本次会话整体生效。

## 使用边界

- 默认每个会话最多 32 次驱动调用，每次限时 20 秒。CLI 整体默认 5 分钟。可用 `-limit`、`-timeout` 调整。驱动可能在系统调用返回后才响应取消。输入发出但无法确认结果时，会话停止接受操作，请人工核对后另开会话。
- 浏览器使用临时配置，默认视口为 1280×800，禁用下载。顶层页面离开当前授权站点后停止操作。只有宿主明确注册的网页应用可通过 `open_app` 切换。页面仍可发出网络请求、嵌入外部内容或造成实际业务变更。HTML 入口仅用于可信的自包含页面。只读模式也会加载并执行页面自身脚本。
- 页面内容、模型输出和控件名都可能包含误导性指令。界面可能在检查和投递之间变化。请先使用测试数据，敏感动作可在 `Authorize` 中要求人工确认。模型请求和 MCP 结果可能包含页面文字、操作参数和控件信息，请勿输入密钥。
- 原生桌面当前仅实现 macOS。禁用 cgo 时仍可使用 Chromium。未实现语音、跨应用自动切换或后台控制。

## 复验与来源

```sh
go test ./...
go vet ./...
CGO_ENABLED=0 go test ./...
ANEWHAND_TEST_CHROME=1 go test -race -count=1 ./...
go mod verify
```

Chrome 集成测试会启动独立 Chrome 和本机回环服务，使用 Go 测试策略，不向真实模型发请求。原生单测不向用户窗口发送输入。访问线上游戏需单独运行 `ANEWHAND_TEST_BOPKU=1 go test -count=1 -v ./examples/bopku`。

[100 个项目与设计取舍](docs/research/README.md) · [项目清单](docs/research/projects.csv) · [MIT](LICENSE) · [anewloop 许可](LICENSE.anewloop) · [OmniX 许可](LICENSE.omnix)
