# AstrBot MCP Go 

纯 Go 单静态二进制、零插件直连 AstrBot 原生 FastAPI `/api/v1/*` 的 MCP Server，面向 **AstrBot 插件开发调试** 与 **运维审计**。

## 核心特性

- **零插件直连**：AstrBot 4.26 起使用原生 `/api/v1/*`。连接时根据实例的实时 OpenAPI 核对工具所需的方法、路径和必填查询参数。旧版 Quart Dashboard 通过版本核验后可用密码或 JWT 接入（实测 4.25.2）；接入需要登录前可读的就绪接口，4.10.2 不具备此条件。Quart 模式只提供系统统计、会话列表和单条会话查询。
- **三种连接模式与 Dashboard JWT**：
  - **Managed 托管模式**：MCP 加载时默认不拉起子进程，按需通过 `start_astrbot` 启动本地 AstrBot，自动注入 `ASTRBOT_DESKTOP_MANAGED=1` 与随机 256 位 `ASTRBOT_DESKTOP_SESSION_SECRET`，通过 `/api/v1/auth/desktop-session` 免密换取满血 Dashboard JWT；支持单实例 lockfile 冲突保护、跨平台防孤儿（Windows Job Object / Linux `Pdeathsig` + 进程组）与崩溃 stdout/stderr 环形捕获。
  - **Hosted 常驻模式**：通过 `start_astrbot(persist=true)` 或 `astrbot-mcp host start` 启动独立 host daemon，AstrBot 生命周期不随 MCP 会话结束；支持按 `host_id`、`host_name` 或目录重新接管，控制 token 仅保存在权限为 `0600` 的注册表中，进程停止后仍可读取环形输出并重启。
  - **Attach 接入模式**：通过 `connect_astrbot` 连接本地或远端 AstrBot，支持账号密码登录（含 RFC 6238 TOTP 自动验证码）、预置 JWT 以及 API Key 降级，并在 401 时做单飞刷新以避开登录限流。
- **默认只读 + 档位热变更**：初始默认 `audit`（只读审计），`ASTRBOT_CAPABILITY_MODE` 仅决定启动默认档位，不影响运行期通过 `set_capability_mode` 在 `audit` / `dev` / `full` 之间热切换；仅当显式配置 `ASTRBOT_MAX_CAPABILITY_MODE` 时施加不可突破的硬上限。
- **极简顶层 + 中英文搜索引擎**：顶层仅暴露 8 个核心工具，降低上下文 Token 占用；数十项插件、日志、Trace、对话测试、运维审计工具通过 `search_tools` / `call_tool` 按需发现调用（支持 `ASTRBOT_TOOL_EXPOSURE=all` 平铺模式）。
- **OpenAPI 查询**：连接后默认查询实例规范；还没有连接时使用官方文档。指定 `source: "official"` 可查阅官网快照，它不参与实例兼容性判断。
- **双层 `.astrbot-mcp/` 目录约定**：同时支持全局 `~/.astrbot-mcp/`（多插件仓库共用本体与缓存）和项目/AstrBot 根目录便携 `.astrbot-mcp/`（本体与配置同目录、凭据分离并自带 `.gitignore`）。

## 快速开始

### 1. 安装或构建

使用平台安装脚本，默认安装到用户目录并校验 SHA256；已有安装时复用 CLI `upgrade`：

Linux / macOS：

```bash
curl -fsSL https://raw.githubusercontent.com/Astrhub/astrbot-mcp-go/main/install.sh | bash
```

Windows PowerShell：

```powershell
& ([scriptblock]::Create((Invoke-RestMethod "https://raw.githubusercontent.com/Astrhub/astrbot-mcp-go/main/install.ps1")))
```

默认无交互并安装最新 Release：Linux/macOS 安装到 `XDG_BIN_HOME` 或 `~/.local/bin`，Windows 安装到 `$HOME\.local\bin` 并更新用户 PATH。已有安装复用 CLI `upgrade`。环境配置默认关闭，需要时使用 `--configure`（PowerShell 使用 `-Configure`）。

没有安装 Go 时，也可以直接从 [GitHub Releases](https://github.com/Astrhub/astrbot-mcp-go/releases) 下载：Linux/macOS 提供 `.tar.gz`，Windows 提供 `.exe`。预编译程序可用 `astrbot-mcp version` 查看发布标签，安装脚本会根据 GitHub Release Asset 的 `digest` 校验 SHA256。

使用 Go 1.26.10 或更高版本时，可以用 `go install` 安装最新发布版：

```bash
go install github.com/Astrhub/astrbot-mcp-go/cmd/astrbot-mcp@latest
```

要固定版本，可将 `@latest` 换成 `@v1.2.6`。用 `go env GOBIN` 查看安装目录；如果输出为空，程序会安装到 `go env GOPATH` 返回的第一个目录下的 `bin` 子目录，通常是 `~/go/bin`。可在 [pkg.go.dev](https://pkg.go.dev/github.com/Astrhub/astrbot-mcp-go/cmd/astrbot-mcp) 查阅模块文档和版本。

`go install` 默认不注入发布标签，因此 `astrbot-mcp version` 显示 `v0.1.0-dev`。运行 `go version -m <可执行文件路径>`，查看 `mod` 行即可确认实际安装的模块版本。

也可以在仓库根目录构建：

```bash
go build -o astrbot-mcp ./cmd/astrbot-mcp
```

将安装目录加入 `PATH` 后，可以用以下命令在全局或项目根目录初始化 `.astrbot-mcp/`，生成 `.gitignore` 和 MCP 客户端配置片段。从当前目录运行本地构建的程序时，请使用 `./astrbot-mcp init`。

```bash
astrbot-mcp init --dir /path/to/your/workspace --astrbot-dir /path/to/AstrBot
```

### 2. 可选：手动接入 Agent

安装程序不会修改 Agent 配置。以下示例使用平台安装脚本的默认路径；如果使用 `go install`，请替换为 Go 安装的可执行文件路径。

```bash
# Claude Code：注册用户级 MCP
claude mcp add --scope user astrbot -- "$HOME/.local/bin/astrbot-mcp"

# Codex：写入全局 ~/.codex/config.toml
codex mcp add astrbot -- "$HOME/.local/bin/astrbot-mcp"

# Antigravity CLI
agy mcp add astrbot "$HOME/.local/bin/astrbot-mcp"
```

Windows 将命令末尾的可执行文件路径替换为 `$HOME\.local\bin\astrbot-mcp.exe`。注册后重新打开客户端会话即可使用。

### 3. MCP 客户端配置示例

零预设参数启动（由 Agent 按需调用 `start_astrbot` 或 `connect_astrbot`）：

```json
{
  "mcpServers": {
    "astrbot": {
      "command": "/path/to/astrbot-mcp"
    }
  }
}
```

带默认值并在首次调用时按需自动拉起（Managed `lazy`）：

```json
{
  "mcpServers": {
    "astrbot": {
      "command": "/path/to/astrbot-mcp",
      "env": {
        "ASTRBOT_DIR": "/path/to/AstrBot",
        "ASTRBOT_PORT": "0",
        "ASTRBOT_AUTO_START": "lazy",
        "ASTRBOT_CAPABILITY_MODE": "audit"
      }
    }
  }
}
```

连接远端生产实例并锁死只读审计上限（Attach）：

```json
{
  "mcpServers": {
    "astrbot-prod": {
      "command": "/path/to/astrbot-mcp",
      "env": {
        "ASTRBOT_URL": "https://astrbot.example.com",
        "ASTRBOT_USERNAME": "admin",
        "ASTRBOT_PASSWORD": "your-password",
        "ASTRBOT_CAPABILITY_MODE": "audit",
        "ASTRBOT_MAX_CAPABILITY_MODE": "audit"
      }
    }
  }
}
```

### 4. Hosted 常驻托管（可选）

```bash
./astrbot-mcp host start --dir /path/to/AstrBot --port 0 --name dev
./astrbot-mcp host status --name dev
./astrbot-mcp host output --name dev --lines 100
```

MCP 调用 `connect_astrbot` 且未显式传 `url` 时，会优先连接唯一匹配的 Hosted 实例；多个匹配时必须传 `host_id`、`host_name` 或 `dir`。MCP 退出不会停止 Hosted 实例。

## 双层 `.astrbot-mcp/` 目录与配置优先级

配置按从高到低顺序覆盖：

1. 工具调用参数（如 `start_astrbot` / `connect_astrbot`）
2. CLI 参数（如 `--mode`、`--url`、`--dir`、`--config-dir`）
3. 环境变量（`ASTRBOT_*`）
4. 项目 `./.astrbot-mcp/local.json`（本地凭据与覆盖，默认被 `.gitignore` 忽略）
5. 项目 `./.astrbot-mcp/config.json`（非敏感项目配置）
6. 二进制同级 `.astrbot-mcp/{local,config}.json`（便携模式）
7. 全局 `~/.astrbot-mcp/{local,config}.json`（可用 `ASTRBOT_MCP_HOME` 覆盖）
8. 内置默认值（`audit` 只读、`manual` 不自动启动、`http://127.0.0.1:6185`）

## 顶层工具与业务目录

顶层 8 个常驻工具：

| 工具 | 说明 |
| --- | --- |
| `start_astrbot` | 按需启动本地 AstrBot；`persist=true` 使用可跨 MCP 会话的 Hosted 常驻模式 |
| `connect_astrbot` | 优先发现 Hosted 实例；显式传 `url` 时通过账号密码/TOTP、JWT 或 API Key 接入已有实例 |
| `stop_astrbot` | 停止 Managed/Hosted 实例或断开 Attach；Hosted 可用 `shutdown_host=true` 同时停止 daemon |
| `restart_astrbot` | 重启 AstrBot 实例（需 `dev` 档位） |
| `get_instance_status` | 查看连接模式、鉴权状态、当前档位/上限、版本与可选受管输出尾部 |
| `set_capability_mode` | 运行期热切换 `audit` / `dev` / `full` |
| `search_tools` | 中英文检索内置业务工具，支持 `include_openapi: true` 联合搜 OpenAPI 文档 |
| `call_tool` | 调用搜索引擎中的业务工具，入参校验失败时自动返回精确 Schema |

搜索引擎五大业务分类：`observability`、`plugins`、`chat`、`ops`、`openapi`。

`search_tools` 的工具列表始终在顶层 `results`。联合检索增加 `openapi` 或 `openapi_error`，不再使用旧的 `tools.results`。支持结构化输出的客户端可直接读取 `structuredContent`。

`search_tools` 仅在 `query` 非空且请求的 `top_k` 不超过 10 时默认返回 `input_schema`。`top_k` 默认为 10。浏览完整目录可传 `top_k: 1000`，查看单个工具的参数可传 `query: "list_plugins", top_k: 1`。显式传入 `include_schema: true` 或 `false` 可以覆盖默认行为。

`list_conversations` 默认只返回会话元数据。用 `platform` 按平台筛选，需要正文时传 `include_history: true`。在不支持服务端省略正文的旧版上，MCP 会在返回前移除 `history`。

`updated_since`（含）和 `updated_before`（不含）接受带时区的 RFC3339 时间。MCP 先扫描候选会话再对匹配项分页；`pagination.total` 是本次扫描的匹配数。上游不提供跨页快照，时间窗结果标记 `pagination.snapshot: false`。

扫描时遇到重复 `cid`、上游总数或页数变化，或读完的唯一 ID 数与上游总数不符，MCP 都会报错并提示重试。若扫描期间发生了无法从分页结果识别的等量替换或更新时间变化，结果仍可能来自不同时间点。旧版列表会同时发送正文，大会话可调小 `page_size`。

`get_conversation(cid)` 按精确 ID 读取跨平台会话，默认返回最近 20 条消息、最多 16,000 个字符。`max_messages` 和 `max_chars` 传 `0` 可取消限制。`max_chars` 至少为 2，超限时保留最新的连续完整消息并按原顺序返回 JSON 数组。若最新消息放不下，返回 `[]`，并用 `history_next_max_chars` 告知下一条完整消息所需的上限。客户端应解析 `history`，用 `history_truncated` 判断是否截断，响应不再包含 `history_preview`。

`get_session_overrides` 需要精确的 `umo`。省略 `profile_id` 会读取会话当前生效的配置；传空字符串可预览路由决定的配置，传具体 ID 可预览指定配置。返回的配置会脱敏。

连接结果中的 `api_era` 和 `server_version` 表示实际识别的后端。目录里的 `available_on_instance: false` 和 `unavailable_reason` 说明工具为何不适用；多种调用形式只要有一种匹配就可发现。没有核对实例规范时不返回此字段，规范读取失败的原因见 `catalog_warning`。平铺模式的 `tools/list` 会随连接同步移除或恢复工具。

部分动作兼容时工具仍可发现，`unavailable_actions` 列出缺失动作及原因。调用前会核对本次选中的动作；Attach 仅在有日志历史接口时提供 `get_logs`，Managed 和 Hosted 仍可读取本实例的进程输出。

`get_persona` 按 `persona_id` 读取人格详情。`update_persona` 需要 `full` 档，只更新显式传入的 `system_prompt`、`begin_dialogs`、`tools` 和 `skills`。提示词不能为空，预设对话按用户和助手成对传入。工具和技能可以用名称列表替换。传 `null` 表示全部启用，传 `[]` 表示全部禁用。若要保留已有的来源分组，请省略对应字段。

一次工具调用始终使用同一连接的目录、凭据与数据源。切换实例只影响后续调用，不会把已开始的查询或配置写回转到新实例。

`list_knowledge_bases` 列出知识库 ID 和名称。用 `kb_id` 调用 `list_knowledge_base_documents` 查看文档，再把 `kb_id` 和 `doc_id` 传给 `list_knowledge_base_chunks` 查看分块。三个列表都支持 `page` 和 `page_size`，单页最多返回 100 项。

`retrieve_knowledge_base` 需要 `dev` 或 `full` 档。`kb_id` 用于请求路径，`kb_names` 指定实际检索的知识库名称列表，不能为空。用 `query` 指定检索内容，`top_k` 默认是 5。`delete_knowledge_base_document` 会删除指定文档和分块，`delete_knowledge_base` 会删除整个知识库，两者都需要 `full` 档。

并发连接或断开时，以较晚的显式请求为准；被取代的握手不会发布连接或改变权限档位。多个工具同时触发按需连接时共用正在进行的连接。

`list_traces` 默认合并摘要、详情、span 和事件中的模型归属，去重后返回 `models_used`；只有一个模型来源时也返回 `provider_id` 和 `model`。每页最多查 10 条候选链路，传 `include_model: false` 可跳过详情查询并取最多 100 条。`model` 和 `provider_id` 按同一次调用精确筛选当前页；`candidate_total` 是筛选前的候选总数，空页也应继续使用 `history.cursor`，直到游标为空。

`get_logs.window_count` 是本次读取的原始日志条数，`matched_count` 是筛选后、合并重复项前的条数，`count` 是最终返回条数。`total_count` 保留为 `window_count` 的别名。Attach 模式只能查询实例提供的日志窗口。

Managed/Hosted 可用 `get_logs(source: "file")` 搜索当前日志和保留的 Loguru 轮转文件；传 `since`（含）或 `before`（不含）也会选择文件。时间用带时区的 RFC3339，可与 `level`、`query`、`limit` 一起使用。`scanned_count` 是扫描的记录数，`window_count` 是时间窗内的记录数，多行异常按一条记录计算。

文件记录的是 AstrBot 进程的本地时间，没有 UTC 偏移。夏令时回拨时不能可靠区分重复小时里的两个同名时刻；需要精确审计这段时间时，应让写日志的进程使用 UTC。

文件查询只读取实例 `data` 目录内配置的日志，不接受调用者提供的路径。Hosted 由守护进程读取，需要同步更新守护进程；旧守护进程会返回 404，MCP 不会回退到无扫描上限的接口。文件日志未启用、不可读或来源为 Attach 时会返回原因，不会拿尾部窗口代替。返回上限为 1,000 条、1 MiB 正文，触及字节上限时返回 `output_limited`；文件日志默认脱敏，取消脱敏需要 `full` 档。

同一受管实例一次只运行一个文件查询，其他查询会提示稍后重试。每次最多检查 4,096 个目录项，最多扫描 16 个日志文件、合计 128 MiB。超过任一上限会在读取日志正文前报错，不返回部分统计；缩小时间窗或 `limit` 不会减少需要检查的文件。

文件查询会跳过时间窗内超过 8 MiB 的整条记录，继续检索后续记录。`skipped_oversize` 是跳过的记录数；非零时 `complete: false`，`matched_count` 只统计已检查的匹配项。`complete` 表示扫描是否完整，与返回正文的 `output_limited` 分开。

### 发送消息和上传附件

`chat_with_astrbot` 和 `send_im_message` 的 `message` 既接受原来的纯文本或命令，也接受按发送顺序排列的消息段数组。WebChat 需要 `dev` 或 `full` 档，使用 API Key 时还要传入会话所属的 `username`。主动推送 IM 消息和读取本地文件上传都需要 `full` 档。

使用 Dashboard 登录时，如果省略 `session_id`，MCP 会先创建 WebChat 会话，成功后再上传附件。如果上传或发送失败，错误结果会保留已知的 `session_id`，重试时可以继续使用这个会话。如果实例缺少创建会话的接口，可以传入已有的 `session_id`。使用 API Key 时，AstrBot 会在处理聊天请求时按 `username` 创建新会话。

下面的 `call_tool` 请求会把 MCP 所在机器上的图片上传到当前 AstrBot 实例，再把文字和图片作为一条 IM 消息发给指定的 `umo`。

```json
{
  "name": "send_im_message",
  "arguments": {
    "umo": "example:GroupMessage:123456",
    "message": [
      {"type": "plain", "text": "本次测试的截图"},
      {"type": "image", "local_path": "/tmp/screenshot.png"}
    ]
  }
}
```

如果要重复使用附件，可以先调用 `upload_file(file_path)`，再把返回的 `attachment_id` 填入消息段。下面的 WebChat 请求引用了一条消息，并附上已经上传的文件。

```json
{
  "name": "chat_with_astrbot",
  "arguments": {
    "username": "tester",
    "session_id": "session-1",
    "message": [
      {"type": "reply", "message_id": "123", "selected_text": "测试结果"},
      {"type": "plain", "text": "请总结这份报告。"},
      {"type": "file", "attachment_id": "attachment-1", "filename": "报告.pdf"}
    ]
  }
}
```

- `image`、`record`、`video` 和 `file` 每段都要在 `attachment_id` 和 `local_path` 中选一个。AstrBot 根据上传文件的 MIME 类型确定附件类型。使用 API Key 上传时需要 `file` 权限。
- `reply` 需要 `message_id`，还要搭配至少一个其他类型的消息段。`button_interaction` 需要 AstrBot 4.29.4 或更高版本，必填 `callback_data`，可选 `source_message_id`。MCP 会把其他段类型和扩展字段原样交给实例处理。
- `upload_file` 和 `local_path` 优先使用 `POST /api/v1/file`。如果实例规范只提供兼容的 `POST /api/v1/files`，MCP 就使用该接口。两个接口都不可用时，仍可发送文本和已有附件。
- AstrBot 4.29.0-beta.2 之前会覆盖同名附件。使用 `upload_file`、`local_path` 或通过 `call_openapi` 向 `/api/v1/file`、`/api/v1/files` 上传时，MCP 会给这些版本的附件加上唯一前缀。4.26.5 起可以用 `filename` 指定显示名，更早的版本会显示带前缀的存储名。

如果后续上传或消息发送失败，返回结果中的 `uploaded_attachments` 会列出本次已经上传的附件。每项包含从 0 开始的消息段下标 `part_index` 和 `attachment_id`。WebChat 回复流报错或提前结束时也会返回这些回执。

重试前请确认连接的是原来的 AstrBot 实例。在同一实例上可以把对应段的 `local_path` 换成 `attachment_id`，避免重复上传。如果切换了实例，请在新实例上重新上传文件，并使用新实例的会话 ID。

MCP 会先把上传表单写入系统临时目录。并发上传时，临时目录需要容纳这些请求的全部文件和表单字段，MCP 没有单独限制临时文件的总大小。认证刷新后，或收到保留请求方法的同源 307、308 重定向时，MCP 会重发相同的内容。如果上传接口返回 301、302、303 或跨站重定向，MCP 会停止上传并报错。

请求结束后，MCP 会删除临时文件。如果清理失败，MCP 会把警告写到标准错误输出，并保留远端返回的上传结果。

要直接调用上传接口，可在 `call_openapi` 中使用 `POST`、`PUT` 或 `PATCH`，传入 `file_path` 和可选的 `file_field`（默认 `file`）。`form_fields` 用于补充字符串表单字段，不能同时传 JSON `body`。每次请求上传一个文件。如果实例支持分片接口，可用 `file_field: "chunk"` 和 `form_fields` 中的 `upload_id`、`chunk_index` 上传准备好的分片。

## CLI 子命令

- `astrbot-mcp [flags]`：以 stdio 模式启动 MCP Server。
- `astrbot-mcp init [flags]`：初始化 `.astrbot-mcp/` 与 `.gitignore` 并输出客户端 JSON。
- `astrbot-mcp config [flags]`：查看当前合并后的最终配置（自动隐藏密码/JWT/密钥）。
- `astrbot-mcp host <run|start|list|status|output|restart|stop>`：启动、发现、检查和停止 Hosted 实例；`host start` 后台运行，`host stop` 默认同时停止 daemon，`--shutdown-host=false` 仅停止 AstrBot。
- `astrbot-mcp upgrade [--check] [--version vX.Y.Z]`：从 GitHub Releases 校验 SHA256 并原子替换当前二进制。
- `astrbot-mcp version`：打印版本号。

## 开发与测试

```bash
go vet ./...
go test -race ./...
```

发布时复制 `.github/RELEASE_NOTES_TEMPLATE.md` 为 `.github/release-notes/vX.Y.Z.md`，填写版本摘要与变更条目；Release 工作流使用该文件作为正式正文。
