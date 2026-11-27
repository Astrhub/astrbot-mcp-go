# AstrBot MCP Go (`Astrhub/astrbot-mcp-go`)

纯 Go 单静态二进制、零插件直连 AstrBot 原生 FastAPI `/api/v1/*` 的 MCP Server，面向 **AstrBot 插件开发调试** 与 **运维审计**。

## 核心特性

- **零插件直连**：不需要安装任何额外 AstrBot 网关插件，直接对接 AstrBot `v4.30+` 原生 `/api/v1/*` 接口。
- **三种连接模式与 Dashboard JWT**：
  - **Managed 托管模式**：MCP 加载时默认不拉起子进程，按需通过 `start_astrbot` 启动本地 AstrBot，自动注入 `ASTRBOT_DESKTOP_MANAGED=1` 与随机 256 位 `ASTRBOT_DESKTOP_SESSION_SECRET`，通过 `/api/v1/auth/desktop-session` 免密换取满血 Dashboard JWT；支持单实例 lockfile 冲突保护、跨平台防孤儿（Windows Job Object / Linux `Pdeathsig` + 进程组）与崩溃 stdout/stderr 环形捕获。
  - **Hosted 常驻模式**：通过 `start_astrbot(persist=true)` 或 `astrbot-mcp host start` 启动独立 host daemon，AstrBot 生命周期不随 MCP 会话结束；支持按 `host_id`、`host_name` 或目录重新接管，控制 token 仅保存在权限为 `0600` 的注册表中，进程停止后仍可读取环形输出并重启。
  - **Attach 接入模式**：通过 `connect_astrbot` 连接本地或远端 AstrBot，支持账号密码登录（含 RFC 6238 TOTP 自动验证码）、预置 JWT 以及 API Key 降级，并在 401 时做单飞刷新以避开登录限流。
- **默认只读 + 档位热变更**：初始默认 `audit`（只读审计），`ASTRBOT_CAPABILITY_MODE` 仅决定启动默认档位，不影响运行期通过 `set_capability_mode` 在 `audit` / `dev` / `full` 之间热切换；仅当显式配置 `ASTRBOT_MAX_CAPABILITY_MODE` 时施加不可突破的硬上限。
- **极简顶层 + 中英文搜索引擎**：顶层仅暴露 8 个核心工具，降低上下文 Token 占用；40+ 项插件、日志、Trace、对话测试、运维审计工具通过 `search_tools` / `call_tool` 按需发现调用（支持 `ASTRBOT_TOOL_EXPOSURE=all` 平铺模式）。
- **实时与官方 OpenAPI 文档查询**：支持离线或在线检索 AstrBot OpenAPI v1 规范（优先已连实例的 `/api/v1/openapi.json`，自动回退至官方 `https://docs.astrbot.app/openapi.json` 并做磁盘缓存），自动展开 `$ref` Schema 与所需 Scope。
- **双层 `.astrbot-mcp/` 目录约定**：同时支持全局 `~/.astrbot-mcp/`（多插件仓库共用本体与缓存）和项目/AstrBot 根目录便携 `.astrbot-mcp/`（本体与配置同目录、凭据分离并自带 `.gitignore`）。

## 快速开始

### 1. 安装或构建

使用平台安装脚本，默认安装到用户目录并校验 SHA256；已有安装时复用 CLI `upgrade`：

Linux / macOS：

```bash
curl -fsSL https://github.com/Astrhub/astrbot-mcp-go/releases/latest/download/install.sh | bash
```

Windows PowerShell：

```powershell
& ([scriptblock]::Create((Invoke-RestMethod "https://github.com/Astrhub/astrbot-mcp-go/releases/latest/download/install.ps1")))
```

首次安装会依次询问语言、安装目录、是否配置环境变量以及是否注册全局命令，默认不配置环境变量。无人值守模式使用 `--yes`（PowerShell 使用 `-Yes`）：默认不配置环境变量，并创建全局 `astrbot-mcp` 命令；`--register none` 可明确跳过，`--configure` 可开启环境配置。Bash 默认在 `~/.local/bin` 创建链接，Windows 在用户 `WindowsApps` 目录创建 `astrbot-mcp.cmd`。已有同名命令只报告冲突，不覆盖。

```bash
curl -fsSL https://github.com/Astrhub/astrbot-mcp-go/releases/latest/download/install.sh | bash -s -- --yes
```

```powershell
& ([scriptblock]::Create((Invoke-RestMethod "https://github.com/Astrhub/astrbot-mcp-go/releases/latest/download/install.ps1"))) -Yes
```

也可以从 [GitHub Releases](https://github.com/Astrhub/astrbot-mcp-go/releases) 下载对应平台压缩包，或在本地构建：
```bash
go build -o astrbot-mcp ./cmd/astrbot-mcp
```

Release 构建会把 Git tag 注入 CLI，可通过 `astrbot-mcp version` 查看。所有发布包、安装脚本和 SHA256 校验文件均带对应 tag。
初始化全局或项目根目录 `.astrbot-mcp/`（自动生成安全 `.gitignore` 与可直接粘贴的 MCP 客户端配置片段）：

```bash
./astrbot-mcp init --dir /path/to/your/workspace --astrbot-dir /path/to/AstrBot
```

### 2. 可选：手动接入 Agent

安装器只注册全局 `astrbot-mcp` 命令，不会修改 Agent 配置。如果需要接入 Agent，再手动执行：

```bash
# Claude Code：注册用户级 MCP
claude mcp add --scope user astrbot -- "$HOME/.astrbot-mcp/bin/astrbot-mcp"

# Codex：写入全局 ~/.codex/config.toml
codex mcp add astrbot -- "$HOME/.astrbot-mcp/bin/astrbot-mcp"

# Antigravity CLI
agy mcp add astrbot "$HOME/.astrbot-mcp/bin/astrbot-mcp"

# 使用 agy-cpa 配置时
agy-cpa mcp add astrbot "$HOME/.astrbot-mcp/bin/astrbot-mcp"
```

Windows 将命令末尾的可执行文件路径替换为 `$HOME\.astrbot-mcp\bin\astrbot-mcp.exe`。注册后重新打开客户端会话即可使用。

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
