# Alma Agent for Lithe

在 [Lithe](https://github.com/1lck/Lithe-IDEA) 的终端里使用已安装的 [Alma](https://github.com/yetone/alma) CLI，并按会话查看它在本机的模型和 Token 用量。插件不读取消息正文。

- **要求**：Apple Silicon Mac，Lithe Desktop 0.8.37 或更高版本，已安装 `alma` CLI。
- **安装**：在 Lithe 的「设置 → 插件 → 插件市场」搜索 Alma；也可以从 [Releases](https://github.com/xiaoyumuxi/lithe-plugin-alma/releases) 下载 `alma-agent-<版本>-darwin-arm64.zip`，再从磁盘安装。
- **从 0.0.1 升级**：0.0.2 起插件 ID 由 `local.yaoyao.alma-agent` 改为 `io.github.xiaoyumuxi.alma-agent`，Lithe 会把它当成另一个插件。请先卸载旧版，再安装新版并重新授权读取会话记录。

## 权限与数据

- `agents.run`：终端使用用户已安装的 `alma tui`；不附带 CLI，不运行导出器。聊天可能联网。`backend.launch`：按需启动包内 `bin/alma-agent`。`agents.sessions.read`：在 Lithe 启用该 Agent 的记录后，同步可读取默认 Alma 用量库。撤回时停用记录并让宿主忘记缓存。
- 授权由宿主管理。每次同步由 Core 按来源请求首页并按需续页，包括只有 WAL 更新时；后端不会自行发现、定时轮询、下载或写文件。没有手工导出或 `Sync Alma.command`，不读取、更新或删除旧快照。快照含哈希标识、时间、模型和 Token，仍属敏感数据；Core 自行管理缓存。
- 唯一来源是当前进程 `HOME` 下的 `Library/Application Support/alma/chat_threads.db`。无匹配时 `paths: []` 返回 `files: []`，不探测默认库。非空只接受该库一个精确绝对路径；拒绝其他来源、链接、非本用户文件、回滚日志或不成对的 WAL/SHM。无法安全读取时请稍后重试，不要手动修改数据库或旁文件。
- 系统 SQLite 同一只读事务读取主账本和可选辅助账本，使用线程 ID、隐身位、标题前缀和 metadata 中的 isCron 排除隐身、定时任务、无归属及异常元数据。不查消息表，不提供正文。主辅表分别按流水 ID 去重；冲突、无效时间或异常计数使整次转换失败。输入扣除缓存读写，通用写入归 cacheWrite5m，reasoning 已计入输出，多于输出时按输出计；模型剥离供应商前缀，非法名称省略。
- 每个有合格用量的线程一个 UTF-8 JSONL 字符串，以 LF 结尾，沿用 `alma-<64 位小写 SHA-256>.jsonl`、首行摘要及起止时间。按线程、时间、流水键稳定排序。JSONL、`scan` 和 `read` 的格式不变，`parserVersion` 保持 1。不支持分页转换的旧版 Lithe 不能使用本插件。

## 分页快照协议

每次调用 `alma.sessions.convert` 都传相同的 `agentID: "alma"`、`sourceID: "usage"`、`paths`。另传且只传以下一个字段：

- 首页：`known: {文件名: 摘要}`，允许 `{}` 或子集。摘要是上次已提交的**完整原始 content UTF-8 字节**的 SHA-256 小写十六进制，包括首行及末尾 LF；不是首行内的正文摘要，也不是外层 JSON 转义串的摘要。
- 续页：`cursor: string` 原样回传上一页的 `nextCursor`，不再传 `known`。游标为随机 64 个 ASCII 字符（协议上限 128），一次有效，绑定来源与路径。后端最多保留两组未消费完的分页数据，满时淘汰最早一组；从首页生成起 60 秒到期，不续期，末页后释放。过期、重放、跨源、重启失效时丢弃已收页，从首页重试。

结果为 `{files, nextCursor?}`；最终页省略 `nextCursor`。`files` 中的 `{name, content, more?: true}` 每段均以 LF 结尾，`more: true` 后紧接同名片段，直接拼接、不加分隔符，最后段省略 `more`。仅与首页 `known` 匹配的完整文件可返回 `{name, unchanged: true}`。所有页合起来列举当前**完整集合**，未列即删除；应在末页验证通过后整体替换，任何错误保留上次提交。

首页只读一次 SQLite 一致快照，关闭连接后组页，续页只消费内存。每页序列化结果严格小于 1 MiB，最多 256 页、4096 个文件，原始内容每文件最多 8 MiB、合计最多 16 MiB（含复用文件）。超限在返回首页前失败。重复刷新仍读取并校验账本，不依赖主文件 mtime；最近一次成功构建的线程行指纹、完整内容摘要和字节数缓存 60 秒。行指纹和 `known` 均匹配才跳过排序、JSONL 构建与内容传输。缓存未命中时重新计算完整摘要。

## English

Requires an Apple Silicon Mac, Lithe Desktop 0.8.37 or later and an installed `alma` CLI. Since 0.0.2 the plugin ID is `io.github.xiaoyumuxi.alma-agent`; uninstall 0.0.1 before installing it, then grant access to session records again. `agents.run` launches your installed `alma tui`; `backend.launch` starts the packaged backend on demand. With `agents.sessions.read` enabled, each Core sync requests one complete in-memory snapshot from the default Alma usage ledgers, including committed WAL changes. No message bodies, network access by the converter, file export or manual sync helper. Hashed IDs, times, model names and counts are sensitive. Disable records and forget the host cache to revoke access. Never change database sidecars manually.

Send `agentID`, `sourceID` and `paths` on every request, plus `known` (possibly empty, mapping names to lowercase SHA-256 of complete raw UTF-8 content) on the first page or only `cursor` thereafter. Each serialized result is under 1 MiB. Join consecutive LF-terminated `more: true` fragments of the same file until `more` is absent. Reuse only matching `unchanged: true` files. Commit the complete set only when `nextCursor` is absent, removing unlisted files. Restart on errors or expired single-use cursors. Limits including reuse: 256 pages, 4096 files, 8 MiB per file and 16 MiB total.

## 本地构建和验证 / Build and verification

在本插件仓库执行 `python3 -B build.py --test`。需要 macOS arm64、Go 1.26.x、Python 3.9+、Xcode 命令行工具、系统 SQLite。`LITHE_CORE_RUST_DIR` 指向持有 `core.lock.json` 固定提交的 Git 仓库（默认 `../core`；仅取锁定提交的 Git 对象，不读取其工作树）。构建校验 Git tree、SDK 和基准契约树，离线 `git archive` 提取官方 Go SDK 到临时目录，锁定 SDK 声明 Go 1.27.4，仅在临时副本将 `go` 指令对齐插件的 1.26.0，启用 `GOEXPERIMENT=jsonv2` 支持严格 JSON 校验。不改 SDK 源码或工作区依赖。Go 构建缓存和 Git 对象可复用；临时 SDK、程序及测试 HOME 自动回收。ZIP 输出在本插件仓库上一级，仅含清单和后端。没有捆绑 Core 或第三方运行时。

`--test` 运行 Go 单测、vet、签名及隔离 HOME 的合成 SQLite 真包测试，不启动 Core、不读取真实数据库。另行联调需要 Python `jsonschema`、已经编译好的支持分页的新 Core 静态库、对应头文件和新契约。命令不构建 Rust，仅链接临时 C 桥；示例使用本地调试库。默认头文件从契约所在的 Core 仓库推导，必要时传 `--include` 和 `--native-libs` 指向头文件目录及 `native-static-libs.txt`。脚本输出各输入 SHA-256 供主线程记录，不以旧 Core 身份冒充新版本。

```sh
python3 -B tests/integration.py --core-lib ../core/rust/target/debug/liblithe_core.a --contract ../core/shared/plugins/contract/v1
```

测试范围、已知限制和日志见 `VERIFICATION.md`。

## 发布 / Release

`main` 推送、PR 和手动验证使用 GitHub 托管的 `macos-15` arm64 环境，独立检出锁定的公开 Core 仓库，不需要本地静态库。推送 `v*` 标签时，版本须与清单完全一致，并提供 `docs/releases/v<version>.md` 双语说明。测试通过后仅发布作业可写入 GitHub Release。

Download the ZIP and `SHA256SUMS` from the GitHub release. Run `shasum -a 256 -c SHA256SUMS` in the download directory before installing from disk. For offline builds, set `LITHE_CORE_RUST_DIR` to a Git checkout containing the locked commit and run `python3 -B build.py --test` with Go 1.26.x on macOS arm64. Core integration is local only.

## 许可 / License

代码遵循 [Apache-2.0](LICENSE)。`assets/icon.svg` 由 [Alma](https://github.com/yetone/alma) 的图标描摹，遵循 MIT License，见 [assets/LICENSE.alma](assets/LICENSE.alma)。

Code is under [Apache-2.0](LICENSE). `assets/icon.svg` is traced from the icon of [Alma](https://github.com/yetone/alma) under the MIT License, see [assets/LICENSE.alma](assets/LICENSE.alma).
