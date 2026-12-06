package tools

import (
	"slices"
	"strings"

	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

// Each alternative lists the operations needed for one supported form of a tool.
var fastAPIVariants = map[string][][]string{
	"get_system_stats":         {{"GET /stats"}},
	"get_provider_token_stats": {{"GET /stats/provider-tokens"}},
	"get_storage_status":       {{"GET /stats/storage"}},
	"cleanup_storage":          {{"POST /stats/storage/cleanup"}},
	"list_traces":              {{"GET /trace/history"}},
	"get_trace_detail":         {{"GET /trace/{trace_id}"}},
	"set_trace_enabled":        {{"PUT /trace/settings"}},
	"export_diagnostics":       {{"GET /logs/export"}},
	"chat_with_astrbot":        {{"POST /chat"}},
	"stop_chat_session":        {{"POST /chat/sessions/{session_id}/stop"}},
	"list_chat_sessions":       {{"GET /chat/sessions"}},
	"get_chat_session":         {{"GET /chat/sessions/{session_id}"}},
	"list_conversations":       {{"GET /conversations"}},
	"list_active_sessions":     {{"GET /sessions/active-umos"}},
	"get_session_overrides":    {{"GET /sessions/overrides"}},
	"send_im_message":          {{"POST /im/messages"}},
	"list_plugins":             {{"GET /plugins"}},
	"get_plugin_details":       {{"GET /plugins/{plugin_id}"}},
	"get_plugin_config":        {{"GET /plugins/{plugin_id}/config"}},
	"save_plugin_config":       {{"PUT /plugins/{plugin_id}/config"}},
	"patch_plugin_config":      {{"GET /plugins/{plugin_id}/config", "PUT /plugins/{plugin_id}/config"}},
	"set_plugin_log_level":     {{"PUT /plugins/{plugin_id}/log-level"}},
	"reload_plugin":            {{"POST /plugins/{plugin_id}/reload"}, {"POST /plugins/failed/{plugin_id}/reload"}},
	"set_plugin_enabled":       {{"PATCH /plugins/{plugin_id}/enabled"}},
	"install_plugin":           {{"POST /plugins/install/upload"}, {"POST /plugins/install/url"}, {"POST /plugins/install/github"}},
	"update_plugin":            {{"POST /plugins/{plugin_id}/update"}},
	"uninstall_plugin":         {{"DELETE /plugins/{plugin_id}"}, {"DELETE /plugins/failed/{plugin_id}"}},
	"list_commands":            {{"GET /commands"}},
	"list_command_conflicts":   {{"GET /commands/conflicts"}},
	"list_tools":               {{"GET /tools"}},
	"set_tool_state":           {{"PATCH /tools/{tool_id}/enabled"}, {"PATCH /tools/{tool_id}/permission"}},
	"inspect_config":           {{"GET /system-config"}, {"GET /config-profiles/{config_id}"}},
	"list_config_profiles":     {{"GET /config-profiles"}},
	"search_config":            {{"GET /system-config"}, {"GET /config-profiles/{config_id}"}, {"GET /plugins/{plugin_id}/config"}},
	"patch_config":             {{"GET /system-config", "PUT /system-config"}, {"GET /config-profiles/{config_id}", "PUT /config-profiles/{config_id}"}},
	"list_bots":                {{"GET /bots"}},
	"get_bot_stats":            {{"GET /bots/stats"}},
	"list_providers":           {{"GET /providers"}},
	"list_provider_sources":    {{"GET /provider-sources"}},
	"test_provider":            {{"POST /providers/test"}},
	"list_api_keys":            {{"GET /api-keys"}},
	"list_mcp_servers":         {{"GET /mcp/servers"}},
	"test_mcp_server":          {{"POST /mcp/servers/test"}},
	"manage_mcp_server":        {{"POST /mcp/servers"}, {"PUT /mcp/servers/by-name"}, {"PATCH /mcp/servers/enabled"}, {"DELETE /mcp/servers/by-name"}},
	"list_cron_jobs":           {{"GET /cron/jobs"}},
	"run_cron_job":             {{"POST /cron/jobs/{job_id}/run"}},
	"manage_cron_job":          {{"POST /cron/jobs"}, {"PATCH /cron/jobs/{job_id}"}, {"DELETE /cron/jobs/{job_id}"}},
	"list_agent_configs":       {{"GET /agent-configs", "GET /agent-runtimes"}},
	"list_personas":            {{"GET /personas"}},
	"list_skills":              {{"GET /skills"}},
	"list_backups":             {{"GET /backups"}},
	"create_backup":            {{"POST /backups"}},
}

var suppliedQueries = map[string][]string{
	"GET /sessions/overrides":     {"umo"},
	"DELETE /mcp/servers/by-name": {"server_name"},
	"GET /conversations":          {"page", "page_size", "include_history"},
	"GET /trace/history":          {"page", "limit"},
	"GET /stats":                  {"offset_sec"},
	"GET /stats/provider-tokens":  {"days"},
}

// FastAPIChecks reports why no supported variant can run; an empty reason denotes a match.
func FastAPIChecks(ops map[string][]string) map[string]string {
	checks := make(map[string]string, len(fastAPIVariants))
	for tool, variants := range fastAPIVariants {
		var reasons []string
		for _, variant := range variants {
			reason := missingContract(ops, variant)
			if reason == "" {
				reasons = nil
				break
			}
			reasons = append(reasons, reason)
		}
		checks[tool] = strings.Join(reasons, "; ")
	}
	return checks
}

func missingContract(ops map[string][]string, routes []string) string {
	for _, route := range routes {
		method, path, _ := strings.Cut(route, " ")
		key := method + " /api/v1" + path
		params, exists := ops[key]
		if !exists {
			return "missing " + key
		}
		for _, name := range params {
			if !slices.Contains(suppliedQueries[route], name) {
				return key + " requires unsupported query parameter " + name
			}
		}
	}
	return ""
}

// QuartChecks only enables dashboard operations with a verified legacy mapping.
func QuartChecks(cat *engine.Catalog) map[string]string {
	checks := make(map[string]string)
	for _, def := range cat.All() {
		switch def.Name {
		case "list_conversations", "get_system_stats":
			checks[def.Name] = ""
		case "get_openapi_endpoint", "search_openapi", "get_process_output":
			// These tools can work without an AstrBot HTTP endpoint.
		default:
			checks[def.Name] = "no compatible Quart dashboard operation"
		}
	}
	return checks
}
