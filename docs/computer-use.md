# AnewHand 视觉控制

动作校验、截图定位、快慢决策调度、历史管理和执行全部由 Go 实现。浏览器使用 Chrome DevTools Protocol，macOS 复用项目已有的窗口捕获和辅助功能桥接，通过系统 API 投递输入。

本项目参考 [SkyCUA 的 v1 数据结构](https://github.com/Accio-org/SkyCUA/blob/41490cd327296e3fdfae4b166487cea679f2cfa6/src/skycua/serving/types.py)、[路由逻辑](https://github.com/Accio-org/SkyCUA/blob/41490cd327296e3fdfae4b166487cea679f2cfa6/src/skycua/serving/policy.py) 和 [交互评测循环](https://github.com/Accio-org/SkyCUA/blob/41490cd327296e3fdfae4b166487cea679f2cfa6/tools/evaluate_dynamic.py)。这里只实现 Computer Use，仓库不包含模型权重、模型训练或语音模块。

| 使用场景 | 入口 | 依赖 |
|---|---|---|
| 点击唯一控件、匹配颜色或模板 | `run -provider local` | 浏览器或已授权的 macOS 窗口 |
| 给截图定位，完全不操作设备 | `predict` | 本地颜色或模板，或 v1 端点 |
| 自定义持续反馈控制 | [skycua.LocalPolicy](../skycua/local.go) 和 [Run](../skycua/run.go) | Go 回调，可使用截图、可见文字和控件 |
| 自然语言任务 | `run -provider chat` | 兼容 Chat Completions 的模型 |
| 使用 SkyCUA 格式的动作计划 | `run -provider skycua` | 兼容 v1 的推理端点 |
| 比较两种浏览器延迟 | `bench` | 本机 Chrome |
| 网页游戏实测 | [Bopku 越野驾驶](../examples/bopku/README.md) | 联网、Chrome 与 WebGL |

## 不需要模型的本机验证

```sh
go build -o bin/anewhand ./cmd/anewhand
./bin/anewhand demo
./bin/anewhand run -provider local -input '需要复核'
./bin/anewhand run -provider local -input -color 116455 -min-pixels 3500 \
  -expect '请输入名称' '点击创建'
./bin/anewhand predict -provider local -image docs/demo.jpg -color 116455 -min-pixels 3500
./bin/anewhand bench -rounds 24 -seed 93
./bin/anewhand bench -rounds 24 -seed 93 -realtime=false
```

`local` 命令只发起一次点击。没有指定颜色或模板时，任务文本就是完整控件名。名称重复、控件禁用、像素区域不够明确时，执行器停止。单图定位无法确认目标时会返回 `grounding_refusal`。输入已送达时，验证阶段只补拍截图。没有设置 `-expect` 时不会把一次成功投递标记成业务目标已验证。

- `-color RRGGBB` 寻找连通色块，默认至少 36 个像素，每个颜色通道容差为 32。用 `-min-pixels` 和 `-tolerance` 调整。若质心落在空洞内，会选取距离质心最近的匹配像素。
- `-template crop.png` 匹配紧凑的同尺度截图裁片。宽高均须在 3 至 512 像素之间。透明背景可忽略，默认平均每通道容差为 15。匹配预算耗尽时拒绝猜测。
- [Target.Find](../skycua/target.go) 接受 `Region` 限制搜索区域。结构化控件只在本机控制器中使用，HTTP 请求不序列化 `View` 和控件编号。
- `bench` 使用一组在不同位置出现的圆点。Go 决策函数只能看到当次截图，正确命中才显示下一个圆点。每轮用时合并定位和输入后返回新视图的时间，不含启动 Chrome 的时间。结果包含中位数、P95 和按这些用时计算的每秒操作数。它衡量本地视觉循环，无法代表通用模型在未知任务上的准确率。

## 连接 SkyCUA 兼容服务

运行以下命令需要已启动的服务。使用 `ready` 先检查连通性，它只请求 `GET /readyz`。默认地址为 `http://127.0.0.1:8000`，也可用 `-endpoint` 或 `ANEWHAND_SKYCUA_ENDPOINT` 设置其他可信的 HTTPS 基地址或本机回环 HTTP 地址。可选的令牌从 `ANEWHAND_SKYCUA_TOKEN` 读取。

```sh
./bin/anewhand ready
./bin/anewhand predict -vision -image docs/demo.jpg -domain grounding '定位创建按钮'
./bin/anewhand run -provider skycua -mode dual -vision -input -extended \
  -steps 20 -limit 60 -slow-steps 4 -history 4 -trace \
  -expect '已创建：检查日报（待复核）' \
  '创建名为检查日报的任务，勾选需要复核，看到创建回执后完成。'
```

`predict` 读取单张 PNG 或 JPEG，输出归一化动作和单点像素坐标。默认 `grounding` 只接受一个点击位置或明确拒绝定位。另可设 `-domain browser`、`desktop` 或 `mobile` 查看预测计划。`run` 根据 `-target` 和 `-mobile` 选择域，绝不把单图预测直接投递到系统。

可用下面的测试检查实际服务能否定位「创建」按钮。它先访问 `/readyz`，再将仓库中的 [练习页截图](demo.jpg) 和固定指令发到显式指定的端点，断言预测像素位于按钮范围内。测试不读取桌面，也不执行点击。示例假设服务运行在本机的 8000 端口。

```sh
ANEWHAND_TEST_SKYCUA=1 ANEWHAND_SKYCUA_ENDPOINT=http://127.0.0.1:8000 \
  go test -count=1 -v -run '^TestLiveSkyCUAGrounding$' ./cmd/anewhand
```

`-vision` 授权将截图发送给配置的视觉服务。v1 请求还可能包含任务、历史输入、笔记、反馈和近期图片。`-history` 设为 1 至 9 控制历史图像数量，设为 -1 时仅发送当前图片，文字动作历史仍保留。发送前请确认画面和操作内容适合交给该端点。客户端不跟随重定向，使用 `POST /v1/cua/act`，默认 multipart 二进制传图，也支持 `-wire-json` 和 `-socket`。Go 接口另支持带行填充的 uint8 RGB。

| `-mode` | v1 名称 | 行为 |
|---|---|---|
| `dual` | `skycua_dual` | 由统一服务或 Go 分流器决定快慢路径，要求慢路径确认完成 |
| `fast` | `skycua_fast` | 一次一项结构化动作或一个终止状态 |
| `native` | `native_think` | 接收多动作计划 |
| `direct` | `native_no_think` | 请求直接输出的多动作计划 |

统一服务使用单个入口。若有两个独立端点，加 `-slow-endpoint` 让 [Go 路由器](../skycua/router.go) 请求独立慢路径，第二个令牌从 `ANEWHAND_SKYCUA_SLOW_TOKEN` 读取。双路径中，画面未变化、近似重复点击、在两个动作间循环、置信度不足或模型输出无效会触发慢路径判断。用 `-sticky` 指定升级后连续采用慢路径的轮数。独立路由默认不确定度阈值为 0.8，可在 Go 中设置。

`-slow-steps` 限制每个任务的慢路径轮数，0 表示不限。最后一轮留给完成核验。慢路径单次截断可在同一轮扩大输出预算重新预测。执行后不会自动重放输入。遇到网络或服务故障会停止。格式错误时仅允许在具备有效快速候选、无需复核完成且不属于单图定位的场景退回该候选。

- `-steps` 限制决策轮数，`-limit` 限制会话总调用次数，包含首次观察、每项操作和额外截图。多动作计划会先完整校验，再逐项授权、执行并刷新观察。后续动作不能使用已过期的控件编号。部分失败返回已确认操作数。
- `-steer` 接受新目标。推理阶段取消旧请求，执行阶段在操作边界丢弃未开始的旧动作。新目标重新观察，清空旧目标的历史、笔记和按键状态，保持原目标窗口、总预算和宿主检查条件。`/stop` 取消整个任务。
- `-expect` 在收到完成声明后检查可见文字，最多额外等待两秒接收异步回执。`-stop-on-expect` 可在观察符合条件时直接完成。Go 中可使用更严格的 `Check` 检查。原生窗口的文字只含窗口说明，应使用控件或截图检查。
- `-trace` 将每轮的动作名、路由、耗时、重复状态写入 stderr。当前视图和结果留在 stdout。服务端的原始生成文本不写入轨迹。运行结果可能是 `finished`、`infeasible` 或 `needs_user`，后两个状态会让运行命令返回非零退出码。

## 扩展动作

`session`、`mcp` 和 `run` 共享权限。默认只读。`-input` 开启基本键鼠输入。`-extended` 需要同时指定 `-input`，开启驱动支持的以下能力。实际工具以 `Session.Spec()` 和 `Session.Actions()` 为准。每个输入都需要最新的 `frame`。坐标以截图的左上角为原点。

| JSON 动作 | 参数和限制 |
|---|---|
| `right_click`、`middle_click`、`triple_click` | 与 `click` 相同，提供 `ref` 或 `x,y` |
| `mouse_down`、`mouse_up` | 同上，`button` 可为 `left`、`middle`、`right`，两次应相同。可配合 `move` |
| `long_press` | 起点和 `duration_ms`，1 至 10000 毫秒 |
| `swipe`、`drag` | 起点和 `to_x,to_y`，可选时长 |
| `scroll` | `delta_y`、可选 `delta_x`，扩展模式可以用 `x,y` 指定滚动区域 |
| `hotkey` | `key`，如 `Shift+Tab`、`Control+a` |
| `key_down`、`key_up` | `key` 是一个键，支持 `w`、`ShiftRight`、`Numpad1` 等。会话最多同时持有 8 个键和一个鼠标键 |
| `copy` | `text` 存入本次会话的私有缓冲区。用 `hotkey` 的 `Control+v` 或 `Meta+v` 插入可编辑的非密码字段 |
| `wait` | `duration_ms`，1 至 10000 毫秒，结束后返回新视图 |
| `navigate_back`、`navigate_home` | 网页使用同站历史或回到初始地址。原生窗口发送后退快捷键或 Home |
| `launch`、`get_url` | 仅网络页面。地址限初始站点的同源 URL，读取结果在 `feedback` |
| `open_app` | 仅明确注册过的网页应用。命令行用 `-app 'Docs=https://example.org/'` 注册，以 `app` 字段指定名称 |
| `select_option` | 网页下拉控件。先点击控件读取反馈，再立即发从 0 开始的 `index`。选项变化、禁用或值重复时拒绝 |

v1 的 `hover` 映射为 `move`，`goto` 映射为限定站点的 `launch`。`take_note` 保留在当前任务的上下文中。文本输入支持先点击、全选清空、Unicode、多行输入和回车。浏览器与桌面坐标分别按最近像素和向下取整处理，右下边界保持在窗口内。

`-mobile` 是移动网页触控模拟，默认 390×844。可用 `-width`、`-height` 设置其他尺寸。`-visible` 显示独立的静音窗口。`-realtime` 减少等待，适合反馈快的页面和游戏。原生 macOS 操作始终限定在已绑定的前台窗口，只向目标进程发送事件，不能自动启动其他应用。

## 回归测试

```sh
go test ./...
CGO_ENABLED=0 go test ./...
ANEWHAND_TEST_CHROME=1 go test -race -count=1 ./...
go test ./skycua -bench BenchmarkColor -benchmem
```

真实 Chrome 测试涵盖触控、无手机视口声明时的缩放、下拉框、按键释放、导航范围、离线移动目标、本地 HTTP 图像请求、双路径决策和中文表单回执。[协议测试](../skycua/protocol_test.go) 另检查请求身份、异常输出、凭据与队列限制。[Go 处理器](../skycua/server.go) 可将宿主提供的决策策略暴露为 v1 预测接口，不包含设备输入端点。集成测试使用本机 Go 策略，未加载 SkyCUA 原始权重，也未运行上游整套模型评测。
