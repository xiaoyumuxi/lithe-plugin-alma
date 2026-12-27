# Alma Agent v0.0.2 · 本地验证记录

ID `io.github.xiaoyumuxi.alma-agent`；schema、pluginAPI、agents、backend、toolDefinitions 均为 0；`onAgent:alma` 按需激活。程序、三项权限用途、构建资源、离线复用及双语说明见 `README.md`，清单见 `plugin.json`。依赖通用 API-45 `sessionSources.convert` + `paged: true`，Lithe Desktop 0.8.37 起支持。

## 0.0.2 复验（2026-12-27）

Go 1.27.4 下 `python3 -B build.py --test` 通过。`tests/integration.py` 用 Lithe 本机构建的 release Core 静态库和 Core `420af5119ffd6c3cd192693e772128746b7cf7ee`（Lithe Desktop 当前固定修订）的契约通过：清单 schema、安装审查、权限拒绝、分页同步、重复刷新、修正和删除。均使用合成数据，没有在完整桌面窗口里安装或启动 Alma CLI。

以下是 0.0.1 的记录，其中“固定版”指当时的 Core 修订。

## 版本和验证边界

- 宿主固定修订、基准契约及官方 Go SDK v0.1.0 源码：`acc740c703dc9c1013c50bffaca282281a6bac3e`（树校验见 `core.lock.json`）。SDK 普通函数 `maxResultBytes = 1 << 20`，插件要求严格小于该值。固定版 schema 实测拒绝 `convert` 和 `paged`；未修改或放宽校验。ZIP 中清单通过本地分页草案 `../core/shared/plugins/contract/v1/plugin-manifest.schema.json` 的 Draft 2020-12 验证，schema SHA-256 `93fcefc0909c59044187774de7cf386e9ec67b1bd6d5bc43ff48c896b0d5f8b2`。本地 Core 安装审查已通过，不代表已发布。
- Go 1.26.4：`python3 -B build.py --test`、Go 单测、`go vet`、`codesign --verify` 和合成 SDK 进程测试通过。本地 ZIP 校验值不代表 GitHub 构建，发布包以随附的 `SHA256SUMS` 为准。
- 仅使用合成 SQLite。真实 Core `bd4a84a43c8aac1362cd00db889a55d8adc21219` 与安装包通过 `tests/integration.py` C ABI 联调。未读取真实库，未运行桌面或 Alma CLI。该脚本要求一个线程 6000 条、`readBytes > 1 MiB`，重复同步 `filesRead=0`；校验中间行等长更正、重复刷新、单条删除、失败保留及整文件删除至零。GitHub 托管验证仅使用锁定的 SDK 和合成数据，不运行本地 Core 联调。
- 本机仅 macOS arm64。Linux、Windows 和 Intel Mac 均未支持或验证。主机测试稳定性扫描器不覆盖独立插件；插件测试自己设置子进程、RPC 和 Go 测试超时并回收进程。

## 功能矩阵 · macOS arm64

| 能力 | 实测情况 | 插件内证据 |
|---|---|---|
| 清单、ID、终端和工具 | ZIP 字段与 `tui` 通过；新版安装审查、权限拒绝、合成工具注册通过；真实终端待验 | `plugin.json`、`tests/plugin.py`、`tests/integration.py` |
| 授权与同步 | SDK 注册及拒绝跨插件来调用通过；授权拒绝及 Core 缓存路由通过，未变时 filesRead=0 | `cmd/agent/main.go`、`cmd/agent/convert.go`、`tests/integration.py` |
| 来源限制 | 隔离 HOME、URI 特殊字符、错误 ID、非默认路径、链接、空匹配和取消通过 | `cmd/agent/convert_test.go`、`tests/plugin.py` |
| 账本与隐私 | 无消息表、拒绝伪装视图、主辅表、过滤、去重及冲突、模型与 Token、已提交与未提交 WAL 通过 | `cmd/agent/ledger.go`、`internal/usage/record.go`、`tests/fixtures.py`、`tests/plugin.py` |
| 只读 | 只读 VFS、只读 SHM；无旁文件时不创建 WAL。实测合成库、WAL、SHM、HOME 和解包文件清单、SHA-256、mtime 不变。无旧导出目录、无残留后端进程 | `cmd/agent/ledger.go`、`tests/plugin.py` |
| 分页快照 | 合成单线程 6000 条，重组 1,632,218 字节，四页序列化结果分别为 575411、575479、575479、68582 字节；连续同名、LF、头摘要、无遗漏或重复，末页无游标。首页后提交 WAL 更正，当前轮输入仍 60000，新轮 60001 | `cmd/agent/convert.go`、`cmd/agent/pages.go`、`tests/plugin.py` |
| 重复刷新和删除 | 完整、部分、空 known、错误正文摘要、混合复用、隐身与删除至零通过。6000 条连续两次刷新均仅返回单个 unchanged，结果 115 字节 | `tests/plugin.py` |
| 限额、并发和回收 | 恰好 8 MiB × 2 通过；单文件多 1 字节、含复用总量超限、文件 4097、页 257 拒绝。跨源、重复 known、并发重放、虚拟时钟到期、最早快照淘汰通过 | `cmd/agent/convert_test.go`、`cmd/agent/pages_test.go`、`tests/plugin.py` |
| 重复构建开销 | `BenchmarkRefresh` 对同一批 6000 行、相同 known，比较未缓存和缓存指纹，`-benchmem -benchtime=10x -count=3`。构建阶段每轮分配由 6,850,140–6,852,750 B 降到 1,325–1,378 B，分配次数由约 12,047 降到 13。不含 SQLite 读取与 RPC，不代表整机耗时 | `cmd/agent/pages_test.go` |
| scan/read 和统一统计 | 两条示例共 136 Token，标题哈希和空消息通过 SDK；Core 统计、修正、删除及失败保留通过（66000 → 66000 → 66001） | `cmd/agent/main.go`、`tests/plugin.py`、`tests/integration.py` |
| 语言和日志 | SDK 英中错误文本、成功静默、失败单条关联且无路径/私有字段通过；真实桌面语言和日志窗口待验 | `cmd/agent`、`tests/plugin.py` |

## 日志接线和未通过项

Go SDK 后端 `bin/alma-agent`，协商 `litheLogging:0`，由 Core 映射至 `plugins/io.github.xiaoyumuxi.alma-agent/host`，进程生命周期由宿主管理。失败只交 SDK 上报一次，取消不记录。无低频写操作、无降级或恢复分支、无原生日志、无上游子进程或轮转配置。无自定义界面、设置、可翻译清单字段或界面截图对象；专名 Alma / Alma CLI 不翻译，用户错误由后端按 locale 切换。

| 操作 | 成功 | 失败类别（ERROR） |
|---|---|---|
| `alma.sessions.convert` | 高频静默 | `alma.invalidSource` 来源或请求、`alma.invalidCursor` 失效或重放游标、`alma.databaseRead` 读取或超时、`alma.invalidUsage` 账本、`alma.snapshotLimit` 超限 |
| `alma.sessions.scan`、`alma.sessions.read` | 高频静默 | `alma.invalidExport` 快照或请求无效，沿用原类别 |
| 声明式 `alma tui` | 应由宿主代记 | 固定版 `diagnostics/src/plugin_operations.rs` 的 `CONTRIBUTIONS` 缺 Agent 终端尝试终态，不能在插件补写日志；需宿主通用扩展。启动成功、失败、取消未验。 |

Agent 终端的启动结果仍没有宿主日志，真实桌面验收也未完成。
