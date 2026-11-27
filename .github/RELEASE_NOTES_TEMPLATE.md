# AstrBot MCP Go {{TAG}}

{{SUMMARY}}

## 本版亮点

{{HIGHLIGHTS}}

## 功能变更

### 接入与生命周期

{{CONNECTION_CHANGES}}

### 插件开发与对话调试

{{PLUGIN_CHAT_CHANGES}}

### 观测与运维

{{OBSERVABILITY_OPS_CHANGES}}

### OpenAPI 与 MCP 工具

{{OPENAPI_TOOL_CHANGES}}

### 权限、配置与安全

{{SECURITY_CONFIG_CHANGES}}

### CLI 与分发

{{CLI_DISTRIBUTION_CHANGES}}

## 升级注意事项

{{UPGRADE_NOTES}}

## 使用方式

{{USAGE_NOTES}}

## 发布产物

本版本提供以下预编译包，所有文件均带版本标签 `{{TAG}}`：

| 平台 | 架构 | 文件名 |
| --- | --- | --- |
| Linux | AMD64 | `astrbot-mcp_{{TAG}}_linux_amd64.tar.gz` |
| Linux | ARM64 | `astrbot-mcp_{{TAG}}_linux_arm64.tar.gz` |
| macOS | AMD64 | `astrbot-mcp_{{TAG}}_darwin_amd64.tar.gz` |
| macOS | ARM64 | `astrbot-mcp_{{TAG}}_darwin_arm64.tar.gz` |
| Windows | AMD64 | `astrbot-mcp_{{TAG}}_windows_amd64.zip` |
| Windows | ARM64 | `astrbot-mcp_{{TAG}}_windows_arm64.zip` |

安装脚本：`astrbot-mcp_{{TAG}}_install.sh`（Linux/macOS）和 `astrbot-mcp_{{TAG}}_install.ps1`（Windows）。
永久安装地址：`https://github.com/Astrhub/astrbot-mcp-go/releases/latest/download/install.sh` 和 `https://github.com/Astrhub/astrbot-mcp-go/releases/latest/download/install.ps1`。

SHA256 校验文件：`astrbot-mcp_{{TAG}}_SHA256SUMS.txt`

预编译程序无需安装 Go 或其他运行时。源码构建要求见 `go.mod`。

## 完整变更

{{COMPARE_URL}}
