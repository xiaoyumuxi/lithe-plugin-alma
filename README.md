# Alma Agent for Lithe

在 [Lithe](https://github.com/1lck/Lithe-IDEA) 里使用已安装的 [Alma](https://github.com/yetone/alma)：从终端启动 `alma tui`，并在「AI 管理」中查看、搜索 Alma 的本机对话和 Token 用量。

[English](#english)

## 要求

- Apple Silicon Mac。
- Lithe Desktop 0.9.0 或更高版本，并已启用自带的 Agent Manager 插件。
- 已安装并使用过 Alma。只看对话和用量时，不需要 `alma` 命令。

## 安装和使用

1. 在 Lithe 的「设置 → 插件 → 插件市场」搜索 Alma。插件在“未审核”列表中，安装前会列出程序和权限供你确认。也可以从 [Releases](https://github.com/xiaoyumuxi/lithe-plugin-alma/releases) 下载 ZIP，再从磁盘安装。
2. 打开「AI 管理」，在会话和用量中查看 Alma。首次同步可能需要几秒。
3. 新建 Agent 终端时选择 Alma，会启动 `alma tui`。Lithe 找不到命令时，请确认终端里能运行 `alma --version`。

**从 0.0.1 升级**：插件 ID 已改为 `io.github.xiaoyumuxi.alma-agent`，Lithe 会把它当成另一个插件。请先卸载 0.0.1，再安装新版。

## 显示哪些内容

| 内容 | 说明 |
| --- | --- |
| 对话 | 标题、所在文件夹、时间、当前分支上的问答正文、附件名，以及每次工具调用的一行摘要 |
| 子代理 | 归到启动它的对话下 |
| 分叉 | 作为独立对话，并记录来源 |
| 用量 | 按 Alma 自己的用量记录统计模型和 Token，不与其他 Agent 去重 |

- 不显示隐身对话和定时任务，也不计入它们的用量。
- 不包含思考过程、工具输出和附件内容。
- 只包含 Alma 自己数据库里的对话；其他 Agent 的会话由它们各自的插件提供。
- 子代理折叠和 `[Fork]` 标签由 Lithe 显示，需要 0.9.0 之后的版本；0.9.0 上对话和用量仍可查看。
- 对话总量极大时，先省略较早的工具摘要和正文，并在对话里注明；用量不会只统计一部分。

## 权限与隐私

| 权限 | 用途 |
| --- | --- |
| `agents.run` | 在终端里启动你已安装的 `alma tui` |
| `agents.sessions.read` | 读取 Alma 的本机对话和用量 |
| `backend.launch` | 运行插件自带的 `bin/alma-agent` 来完成读取 |

- 插件只读取 `~/Library/Application Support/alma/chat_threads.db`，以只读方式打开，不修改 Alma 的任何数据。
- **插件会读取对话正文**，交给 Lithe 用于显示和搜索，**Lithe 会在本机缓存这些内容**。插件的读取程序不联网，也不另外保存文件。
- 如果你在 Lithe 中打开了 MCP 会话搜索，本机的 MCP 客户端也能搜到这些对话。
- 从终端启动的 Alma 是你自己安装的程序，它是否联网由 Alma 决定。

## 本地构建

需要 Apple Silicon Mac、Go 1.27.x、Python 3.9+ 和 Xcode 命令行工具，以及一份 [Lithe-core-rust](https://github.com/Lithe-IDEA/Lithe-core-rust) 检出，其中要有 `core.lock.json` 固定的提交。

```sh
LITHE_CORE_RUST_DIR=../Lithe-core-rust python3 -B build.py --test
```

ZIP 输出到本仓库的上一级目录。测试只使用合成数据。测试范围和已知限制见 [VERIFICATION.md](VERIFICATION.md)。

推送与清单版本一致的 `v*` 标签后，GitHub Actions 会重新测试并发布；发布前要写好 `docs/releases/v<version>.md`。

## English

Use your installed [Alma](https://github.com/yetone/alma) in [Lithe](https://github.com/1lck/Lithe-IDEA): start `alma tui` in a terminal, and browse and search Alma's local conversations and token usage in AI Management.

**Requirements**: an Apple Silicon Mac, Lithe Desktop 0.9.0 or later with the bundled Agent Manager plugin enabled, and Alma. The `alma` command is only needed for the terminal.

**Install**: search for Alma in Settings → Plugins → Marketplace, where it is listed as unreviewed, or install a ZIP from [Releases](https://github.com/xiaoyumuxi/lithe-plugin-alma/releases) from disk. Uninstall 0.0.1 first: the plugin ID has changed.

**What you see**: titles, folders, the messages on the current branch, attachment names, a one-line summary of each tool call, and usage as Alma recorded it. Subagents belong to the conversation that started them, and forks remember their origin; Lithe versions after 0.9.0 nest subagents and label forks `[Fork]`. Incognito conversations and scheduled tasks are left out, as are reasoning, tool output and attachment contents.

**Privacy**: the plugin opens `~/Library/Application Support/alma/chat_threads.db` read-only. **It reads message text and passes it to Lithe, which caches it on this computer** for display and search. The plugin's reader uses no network and writes no files of its own. If you turn on MCP session search in Lithe, MCP clients on this computer can search these conversations too.

**Build**: see the command above. It needs Go 1.27.x and a Lithe-core-rust checkout that contains the commit in `core.lock.json`.

## 许可 / License

代码遵循 [Apache-2.0](LICENSE)。`assets/icon.svg` 由 Alma 的图标描摹，遵循 MIT License，见 [assets/LICENSE.alma](assets/LICENSE.alma)。

Code is under [Apache-2.0](LICENSE). `assets/icon.svg` is traced from Alma's icon under the MIT License, see [assets/LICENSE.alma](assets/LICENSE.alma).
