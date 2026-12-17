# Alma Agent 0.2.0 · macOS Apple Silicon

仅本地联调，不是市场发布版。沿用 `local.yaoyao.alma-agent`、`alma`、`usage` 和 `alma tui`，与旧版不是两款可并装插件。仅在支持 API-45 `sessionSources.convert` 的测试宿主上从磁盘审查安装 `alma-agent-0.2.0-darwin-arm64.zip`。固定版宿主会拒绝新字段。升级前请核对既有会话读取授权；不要把旧授权当成本次测试同意。

- `agents.run`：终端使用用户已安装的 `alma tui`；不附带 CLI，不运行导出器。聊天可能联网。`backend.launch`：按需启动包内 `bin/alma-agent`。`agents.sessions.read`：在 Lithe 启用该 Agent 的记录后，同步可读取默认 Alma 用量库。撤回时停用记录并让宿主忘记缓存。
- 授权由宿主管理。每次同步由 Core 按来源调用一次转换，包括只有 WAL 更新时；后端不会自行发现、定时轮询、下载或写文件。没有手工导出或 `Sync Alma.command`，不读取、更新或删除旧快照。快照含哈希标识、时间、模型和 Token，仍属敏感数据；Core 自行管理缓存。
- 唯一来源是当前进程 `HOME` 下的 `Library/Application Support/alma/chat_threads.db`。无匹配时 `paths: []` 返回 `files: []`，不探测默认库。非空只接受该库一个精确绝对路径；拒绝其他来源、链接、非本用户文件、回滚日志或不成对的 WAL/SHM。无法安全读取时请稍后重试，不要手动修改数据库或旁文件。
- 系统 SQLite 同一只读事务读取主账本和可选辅助账本，使用线程 ID、隐身位、标题前缀和 metadata 中的 isCron 排除隐身、定时任务、无归属及异常元数据。不查消息表，不提供正文。主辅表分别按流水 ID 去重；冲突、无效时间或异常计数使整次转换失败。输入扣除缓存读写，通用写入归 cacheWrite5m，reasoning 已计入输出；模型剥离供应商前缀，非法名称省略。
- 每个有合格用量的线程一个 UTF-8 JSONL 字符串，以 LF 结尾，沿用 `alma-<64 位小写 SHA-256>.jsonl`、首行摘要及起止时间。按线程、时间、流水键稳定排序。上限是 SDK 整个序列化函数结果 **1 MiB**（含转义和文件名）；超限返回错误，不截断、不分页。没有向旧宿主的降级路径。

## Local test build

Use only with a test host supporting `sessionSources.convert`. This package replaces the old plugin ID. Review the existing record grant before upgrading. `agents.run` launches your installed `alma tui`; `backend.launch` starts the packaged backend on demand. With `agents.sessions.read` enabled, each Core sync requests one complete in-memory snapshot from the default Alma usage ledgers, including committed WAL changes. No message bodies, network access by the converter, file export or manual sync helper. Hashed IDs, times, model names and counts are sensitive. Disable records and forget the host cache to revoke access. Over 1 MiB of encoded result fails the whole conversion; never change database sidecars manually.

## 本地构建和验证 / Build and verification

在本插件仓库执行 `python3 -B build.py --test`。需要 macOS arm64、Go 1.27.4、Python 3.9+、Xcode 命令行工具、系统 SQLite。`LITHE_CORE_RUST_DIR` 指向持有 `core.lock.json` 固定提交的 Git 仓库（默认宿主的同级 `Lithe-core-rust`，不是并行编辑的联调副本）。构建校验 Git tree、SDK 和基准契约树，离线 `git archive` 提取官方 Go SDK 到临时目录，用临时模块替换，不改工作区依赖。Go 构建缓存和 Git 对象可复用；临时 SDK、程序及测试 HOME 自动回收。ZIP 输出在本插件仓库上一级，仅含清单和后端。没有捆绑 Core 或第三方运行时。

另行联调需要 Python `jsonschema`、已经编译好的新 Core 静态库、对应头文件和新契约。命令不构建 Rust，仅链接临时 C 桥；`CORE_LIB` 设为该 `.a` 文件路径。默认头文件从契约所在的 Core 仓库推导，必要时传 `--include` 和 `--native-libs` 指向头文件目录及 `native-static-libs.txt`。脚本输出各输入 SHA-256 供主线程记录，不以旧 Core 身份冒充新版本。

```sh
python3 -B tests/integration.py --core-lib "$CORE_LIB" --contract ../core/shared/plugins/contract/v1
```

测试范围、已知限制和日志见 `VERIFICATION.md`。
