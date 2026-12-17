# Alma Agent v0.2.0 · 本地验证记录（2026-12-17）

独立 Git 仓库 `agent-v2`，仅本地测试。ID `local.yaoyao.alma-agent`；schema、pluginAPI、agents、backend、toolDefinitions 均为 0；`onAgent:alma` 按需激活。程序、三项权限用途、构建资源、离线复用及双语说明见 `README.md`，清单见 `plugin.json`。未修改宿主和 Core，未提交 PR。需要 Core 另行提供通用 API-45 `sessionSources.convert` 扩展和相应授权、缓存与读取路由。

## 版本和验证边界

- 宿主固定修订、契约参考及官方 Go SDK v0.1.0 源码：`acc740c703dc9c1013c50bffaca282281a6bac3e`（树校验见 `core.lock.json`）。SDK 普通函数 `maxResultBytes = 1 << 20`；固定版 schema 对打包清单的唯一拒绝项为 `agentSessionSource.convert`，不改写或放宽该 schema。联调脚本使用调用方提供的新版契约和静态库，并打印哈希；尚无已验证的新 Core 版本。旧契约扫描文字为 4 MiB，固定实现分块为 512 KiB，保留跨 512 KiB 的样例。
- `python3 -B build.py --test`、`gofmt -d`、Go 单测、`go vet`、`codesign --verify`、合成 SDK 进程测试通过。未运行 Rust 构建、桌面、Alma CLI 或真实数据。Python 脚本语法、`tests/integration.py --help`、`tests/core.c` 使用既有头文件的 clang 语法检查通过；不表示 ABI 已联调。手动 CI `.github/workflows/verify.yml` 需预置 SDK Git 仓库、`LITHE_CORE_LIB` 和 `LITHE_PLUGIN_CONTRACT_DIR`，未远程执行。
- 本机仅 macOS arm64。Linux、Windows 和 Intel Mac 均未支持或验证。主机测试稳定性扫描器不覆盖独立插件；插件测试自己设置子进程、RPC 和 Go 测试超时并回收进程。

## 功能矩阵 · macOS arm64

| 能力 | 实测情况 | 插件内证据 |
|---|---|---|
| 清单、ID、终端和工具 | ZIP 字段与 `tui` 通过；新版安装审查、权限拒绝、工具注册及真实终端待验 | `plugin.json`、`tests/plugin.py`、`tests/integration.py` |
| 授权与同步 | SDK 注册及拒绝跨插件来调用通过；授权边界、每次 sync 调用次数与 Core 缓存路由待主线程联调 | `cmd/agent/main.go`、`cmd/agent/convert.go`、`tests/integration.py` |
| 来源限制 | 隔离 HOME、URI 特殊字符、错误 ID、非默认路径、链接、空匹配和取消通过 | `cmd/agent/convert_test.go`、`tests/plugin.py` |
| 账本与隐私 | 无消息表、拒绝伪装视图、主辅表、过滤、去重及冲突、模型与 Token、已提交与未提交 WAL 通过 | `cmd/agent/ledger.go`、`internal/usage/record.go`、`tests/fixtures.py`、`tests/plugin.py` |
| 只读 | 只读 VFS、只读 SHM；无旁文件时不创建 WAL。实测合成库、WAL、SHM、HOME 和解包文件清单、SHA-256、mtime 不变。无旧导出目录、无残留后端进程 | `cmd/agent/ledger.go`、`tests/plugin.py` |
| 快照和重读 | 安全文件名、LF、头摘要、排序、重读一致、改值、隐身、删除至零、2500 行通过；5000 行超限拒绝；跨文件转义后超限无部分结果 | `cmd/agent/convert.go`、`cmd/agent/convert_test.go`、`tests/plugin.py` |
| scan/read 和统一统计 | 两条示例共 136 Token，标题哈希和空消息通过 SDK；Core 统计、修正、删除及失败保留待验 | `cmd/agent/main.go`、`tests/plugin.py`、`tests/integration.py` |
| 语言和日志 | SDK 英中错误文本、成功静默、失败单条关联且无路径/私有字段通过；真实桌面语言和日志窗口待验 | `cmd/agent`、`tests/plugin.py` |

## 日志接线和未通过项

Go SDK 后端 `bin/alma-agent`，协商 `litheLogging:0`，由 Core 映射至 `plugins/local.yaoyao.alma-agent/host`，进程生命周期由宿主管理。失败只交 SDK 上报一次，取消不记录。无低频写操作、无降级或恢复分支、无原生日志、无上游子进程或轮转配置。无自定义界面、设置、可翻译清单字段或界面截图对象；专名 Alma / Alma CLI 不翻译，用户错误由后端按 locale 切换。

| 操作 | 成功 | 失败类别（ERROR） |
|---|---|---|
| `alma.sessions.convert` | 高频静默 | `alma.invalidSource` 来源、`alma.databaseRead` 读取或超时、`alma.invalidUsage` 账本、`alma.snapshotLimit` 超限 |
| `alma.sessions.scan`、`alma.sessions.read` | 高频静默 | `alma.invalidExport` 快照或请求无效，沿用原类别 |
| 声明式 `alma tui` | 应由宿主代记 | 固定版 `diagnostics/src/plugin_operations.rs` 的 `CONTRIBUTIONS` 缺 Agent 终端尝试终态，不能在插件补写日志；需宿主通用扩展。启动成功、失败、取消未验。 |

保留旧版终端能力，但由于该代记缺口和未完成的新 Core/真实宿主验收，不作为已兼容的正式交付或市场发布。
