# 验证记录 · 0.1.0

2026-12-27，macOS arm64，Go 1.27.x。Core 契约和 Go SDK 的提交见 `core.lock.json`。

## 自动测试

`python3 -B build.py --test` 只使用合成的 SQLite 数据，不启动 Lithe，也不读取真实数据库。

| 范围 | 证据 |
| --- | --- |
| 对话正文、标题、文件夹、当前分支、子代理、分叉 | `cmd/agent/chats_test.go`、`tests/plugin.py` |
| 用量、模型名、坏用量行跳过并记日志 | `cmd/agent/convert_test.go`、`tests/plugin.py` |
| 隐身对话和定时任务不出现，思考过程和工具输出不出现 | `cmd/agent/chats_test.go`、`tests/plugin.py` |
| 数据库只读，来源限制 | `cmd/agent/convert_test.go`、`tests/plugin.py` |
| 分页、续页、未变文件复用、大小上限 | `cmd/agent/pages_test.go`、`cmd/agent/convert_test.go` |
| Agent Manager 通道和 `alma` 工具定位 | `tests/plugin.py` |

## 发布前的手动核对

- 清单和其中的 Agent 声明通过固定版 Core 的 JSON Schema。
- 用 Lithe 的 Agent Manager 会话读取代码加载安装包，以只读方式读取一份真实的 Alma 数据库：各项 Token 总数与直接用 SQL 汇总的结果一致，子代理都能打开，分叉来源正确，搜索和翻页正常，没有内容因大小被省略。

## 尚未验证

- 在完整的 Lithe 桌面窗口里安装、授权和浏览。
- 从 Lithe 终端启动 `alma tui`。
- Intel Mac、Windows 和 Linux 不受支持。

## 日志

后端通过 Go SDK 上报日志，成功的读取不记录。

| 级别 | 类别 | 含义 |
| --- | --- | --- |
| WARN | `alma.invalidUsage` | 跳过了无法识别的用量行 |
| ERROR | `alma.invalidSource`、`alma.invalidCursor` | 来源或分页请求无效 |
| ERROR | `alma.databaseRead` | 数据库读取失败或超时 |
| ERROR | `alma.snapshotLimit` | 用量超过单次同步的上限 |
| ERROR | `alma.invalidExport` | 会话文件无法解析 |
