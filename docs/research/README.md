# Computer Use 参考项目

[清单](projects.csv) 沿用本地 anewloop 的调研结果。每行记录仓库名、语言、当时的 GitHub 许可证标识、设计建议和链接。原始检索包含 computer use、桌面自动化、浏览器 Agent、GUI Agent、Go 浏览器自动化、移动端和 macOS 辅助功能等 8 组，各 100 条，按仓库名去重后有 747 个候选。此次用留存的搜索快照逐项核对了 100 个入选仓库的名称和许可标识。[清单测试](catalog_test.go) 检查数量、重复项及字段完整性。没有逐个运行这些项目或重新审计许可证。

| 方向 | 数量 | 在 AnewHand 中的取舍 |
|---|---:|---|
| 桌面驱动 | 30 | [agent-desktop](https://github.com/vercel-labs/agent-desktop) 与 [hunch-mcp](https://github.com/PrithviSeran/hunch-mcp) 的控件引用思路用于[单窗口辅助功能树](../../desktop_darwin.m)，保留坐标回退 |
| 浏览器 | 24 | 用 [chromedp](https://github.com/chromedp/chromedp) 直接驱动 Chrome。参考 [Web-Use](https://github.com/Jeomon/Web-Use) 与 [onlyread](https://github.com/onlyreadai/onlyread)，按[可见控件](../../browser/observe.js)定位，并在会话层限制输入权限 |
| 执行循环 | 27 | 参考 [OpenAI CUA sample](https://github.com/openai/openai-cua-sample-app)、[OpenAdapt](https://github.com/OpenAdaptAI/OpenAdapt) 和 [Reticle](https://github.com/reticlehq/reticle)，用本地练习页检验异步回执，结果不确定时锁定会话 |
| 交互与中断 | 11 | 参考 [BUADive](https://github.com/AliSharjeell/BUADive) 的文本控制与执行中更改目标。新目标取消待完成的规划，丢弃旧决策并重新观察，见[调度逻辑](../../agent/run.go) |
| 移动设备 | 8 | [MobileAgent](https://github.com/X-PLUG/MobileAgent) 和 [mobile-use](https://github.com/MadeAgents/mobile-use) 用于对照驱动边界。当前没有移动端驱动 |

另参考了 [VoiceDive](https://github.com/KinGao294/voicedive) 对受控窗口的反馈。AnewHand 在 stderr 显示目标、动作和指针坐标，并在原生操作前后核对窗口。未移植其浮层或语音模块。该项目在原快照中的许可标识为 NOASSERTION，单独列出。

代码从本地 anewloop 的 `computeruse`、练习页和测试起步，拆除了对其 Agent 运行时的依赖。原生桥接层承接 [OmniX cecff5c](https://github.com/herlanai/omnix/tree/cecff5c8a59e48a8af2760c9ce2a623314a5513e/pkg/computeruse) 的窗口绑定、定向事件与分段 Unicode 输入。对应 MIT 声明见 [anewloop](../../LICENSE.anewloop) 和 [OmniX](../../LICENSE.omnix)。本仓库独立实现了模型规划、运行中替换目标、MCP 服务、结果核验及额外的焦点与状态检查。
