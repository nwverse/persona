# 录演示

[English](README.md) · [日本語](README.ja.md)

按脚本操作网页，录成 60 到 120 秒、带字幕的视频。`demo-recorder` 技能和它的程序会给助手，也会给 Persona 在每台电脑上启动的 Agent。

| 扩展点 | 贡献 | 行为 |
| --- | --- | --- |
| `skills` | `demo-recorder` | 技能（`skills/demo-recorder/SKILL.md`）和它的程序，每个平台一份；`agents: true`。 |

## 要求

- Apple 芯片的 macOS，或 amd64、arm64 的 Linux。
- 一个 Chromium 系浏览器。依次找 `setup` 下载的、Playwright 的、系统的。都没有时，`demo-recorder setup` 先说明要下载什么（Chrome for Testing，106 到 132 MB，装好最多占 294 MB），加 `--yes` 才下载。不需要 ffmpeg、Node 和管理员权限；只有精简的 Linux 可能要补装浏览器用到的系统库。
- 只有从官方市场安装，或在 `personad extension dev` 下，其他电脑上的 Agent 才会收到这个技能。

## 命令

| 命令 | 做什么 |
| --- | --- |
| `demo-recorder record <脚本.json> [-o 视频.mp4] [--force] [--json]` | 录制，同时写出 `.sheet.jpg` 拼图和 `.report.json` 报告 |
| `demo-recorder check <脚本.json>` | 检查脚本，估计时长 |
| `demo-recorder doctor` | 检查浏览器、编码、字体和磁盘 |
| `demo-recorder setup [--font] [--yes]` | 下载固定版本的浏览器，或 Linux 用的中文字体 |
| `demo-recorder sample <文件夹>` | 写出示例脚本和网页 |

脚本格式见 [SKILL.md](skills/demo-recorder/SKILL.md)。提示是中文，`--json` 里有固定的错误代码。退出码：2 脚本写错，3 电脑没准备好，4 某一步失败，5 视频没通过检查，130 被中断。

## 怎么做到的

1. 用临时资料启动无界面浏览器，走管道，不开调试端口，存下 `Page.startScreencast` 给的画面。
2. 在同一个浏览器里把画面、字幕、鼠标和按键画到画布上，用 WebCodecs 编码（H.264，没有时用 VP9），再由程序写成 MP4 或 WebM。
3. 把成片放一遍，每步取一帧和画的内容比对。通过检查并且不超过 10 MB 才留下。

## 隐私

- 网页只能来自本机地址、`open` 里的网站和 `allow` 里的网站。跳到别处时，在请求发出前就停止。允许的网页自己用到的图片、脚本等资源不受限制。
- 扫描画面里的邮箱、令牌、手机号、证件号和内网地址，打码后列出。图片、画布和视频里的字读不到，请看拼图。
- 不上传任何东西。录完、失败或按 Ctrl-C 后，都会删掉临时资料和画面。

## 开发

```sh
go test -count=1 ./...                                    # 没有浏览器时跳过浏览器用例
DEMO_RECORDER_REQUIRE_BROWSER=1 go test -count=1 ./...    # 没有浏览器就算失败
```
