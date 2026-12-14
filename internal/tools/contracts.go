package tools

import (
	"slices"
	"strings"

	"github.com/Astrhub/astrbot-mcp-go/internal/engine"
)

var fastAPIRoutes = map[string][]string{
	"get_system_stats":         {"GET /stats"},
	"get_provider_token_stats": {"GET /stats/provider-tokens"},
	"get_storage_status":       {"GET /stats/storage"},
	"cleanup_storage":          {"POST /stats/storage/cleanup"},
	"list_traces":              {"GET /trace/history"},
	"get_trace_detail":         {"GET /trace/{trace_id}"},
	"set_trace_enabled":        {"PUT /trace/settings"},
	"export_diagnostics":       {"GET /logs/export"},
	"chat_with_astrbot":        {"POST /chat"},
	"stop_chat_session":        {"POST /chat/sessions/{session_id}/stop"},
	"list_chat_sessions":       {"GET /chat/sessions"},
	"get_chat_session":         {"GET /chat/sessions/{session_id}"},
	"list_conversations":       {"GET /conversations"},
	"get_conversation":         {"GET /conversations", "GET /conversations/{conversation_id}"},
	"list_active_sessions":     {"GET /sessions/active-umos"},
	"get_session_overrides":    {"GET /sessions/overrides"},
	"send_im_message":          {"POST /im/messages"},
	"list_plugins":             {"GET /plugins"},
	"get_plugin_details":       {"GET /plugins/{plugin_id}"},
	"get_plugin_config":        {"GET /plugins/{plugin_id}/config"},
	"save_plugin_config":       {"PUT /plugins/{plugin_id}/config"},
	"patch_plugin_config":      {"GET /plugins/{plugin_id}/config", "PUT /plugins/{plugin_id}/config"},
	"set_plugin_log_level":     {"PUT /plugins/{plugin_id}/log-level"},
	"set_plugin_enabled":       {"PATCH /plugins/{plugin_id}/enabled"},
	"update_plugin":            {"POST /plugins/{plugin_id}/update"},
	"list_commands":            {"GET /commands"},
	"list_command_conflicts":   {"GET /commands/conflicts"},
	"list_tools":               {"GET /tools"},
	"list_config_profiles":     {"GET /config-profiles"},
	"list_bots":                {"GET /bots"},
	"get_bot_stats":            {"GET /bots/stats"},
	"list_providers":           {"GET /providers"},
	"list_provider_sources":    {"GET /provider-sources"},
	"test_provider":            {"POST /providers/test"},
	"list_api_keys":            {"GET /api-keys"},
	"list_mcp_servers":         {"GET /mcp/servers"},
	"test_mcp_server":          {"POST /mcp/servers/test"},
	"list_cron_jobs":           {"GET /cron/jobs"},
	"run_cron_job":             {"POST /cron/jobs/{job_id}/run"},
	"list_agent_configs":       {"GET /agent-configs", "GET /agent-runtimes"},
	"list_personas":            {"GET /personas"},
	"get_persona":              {"GET /personas/by-id"},
	"update_persona":           {"PUT /personas/by-id"},
	"list_skills":              {"GET /skills"},
	"list_backups":             {"GET /backups"},
	"create_backup":            {"POST /backups"},

	"list_knowledge_bases":           {"GET /knowledge-bases"},
	"list_knowledge_base_documents":  {"GET /knowledge-bases/{kb_id}/documents"},
	"list_knowledge_base_chunks":     {"GET /knowledge-bases/{kb_id}/chunks"},
	"retrieve_knowledge_base":        {"POST /knowledge-bases/{kb_id}/retrieve"},
	"delete_knowledge_base_document": {"DELETE /knowledge-bases/{kb_id}/documents/{document_id}"},
	"delete_knowledge_base":          {"DELETE /knowledge-bases/{kb_id}"},
}

// Actions are independently discoverable, but all routes for a selected action must exist.
var fastAPIActions = map[string]map[string][]string{
	"upload_file": {
		"file":  {"POST /file"},
		"files": {"POST /files"},
	},
	"reload_plugin": {
		"loaded": {"POST /plugins/{plugin_id}/reload"},
		"failed": {"POST /plugins/failed/{plugin_id}/reload"},
	},
	"install_plugin": {
		"upload":     {"POST /plugins/install/upload"},
		"url":        {"POST /plugins/install/url"},
		"repository": {"POST /plugins/install/github"},
	},
	"uninstall_plugin": {
		"loaded": {"DELETE /plugins/{plugin_id}"},
		"failed": {"DELETE /plugins/failed/{plugin_id}"},
	},
	"set_tool_state": {
		"enabled":    {"PATCH /tools/{tool_id}/enabled"},
		"permission": {"PATCH /tools/{tool_id}/permission"},
	},
	"inspect_config": {
		"system":  {"GET /system-config"},
		"profile": {"GET /config-profiles/{config_id}"},
	},
	"search_config": {
		"system":  {"GET /system-config"},
		"profile": {"GET /config-profiles/{config_id}"},
		"plugin":  {"GET /plugins/{plugin_id}/config"},
	},
	"patch_config": {
		"system":  {"GET /system-config", "PUT /system-config"},
		"profile": {"GET /config-profiles/{config_id}", "PUT /config-profiles/{config_id}"},
	},
	"manage_mcp_server": {
		"create":      {"POST /mcp/servers"},
		"update":      {"PUT /mcp/servers/by-name"},
		"set_enabled": {"PATCH /mcp/servers/enabled"},
		"delete":      {"DELETE /mcp/servers/by-name"},
	},
	"manage_cron_job": {
		"create": {"POST /cron/jobs"},
		"update": {"PATCH /cron/jobs/{job_id}"},
		"delete": {"DELETE /cron/jobs/{job_id}"},
	},
	"get_logs": {"history": {"GET /logs/history"}, "live": {"GET /logs/live"}},
}

var suppliedQueries = map[string][]string{
	"GET /chat/sessions/new":               {"platform_id"},
	"GET /sessions/overrides":              {"umo"},
	"GET /personas/by-id":                  {"persona_id"},
	"DELETE /mcp/servers/by-name":          {"server_name"},
	"GET /conversations":                   {"page", "page_size", "include_history"},
	"GET /conversations/{conversation_id}": {"user_id"},
	"GET /trace/history":                   {"page", "limit"},
	"GET /stats":                           {"offset_sec"},
	"GET /stats/provider-tokens":           {"days"},

	"GET /knowledge-bases":                   {"page", "page_size"},
	"GET /knowledge-bases/{kb_id}/documents": {"page", "page_size", "search"},
	"GET /knowledge-bases/{kb_id}/chunks":    {"doc_id", "page", "page_size"},
}

// FastAPIChecks keeps partial tools visible and records the individual actions they cannot serve.
func FastAPIChecks(ops map[string][]string, processOutput bool) (map[string]string, map[string]map[string]string) {
	checks := make(map[string]string)
	unavailable := make(map[string]map[string]string)
	for name, routes := range fastAPIRoutes {
		checks[name] = missingContract(ops, routes)
	}
	for name, actions := range fastAPIActions {
		var reasons []string
		for action, routes := range actions {
			if reason := missingContract(ops, routes); reason != "" {
				if unavailable[name] == nil {
					unavailable[name] = make(map[string]string)
				}
				unavailable[name][action] = reason
				reasons = append(reasons, reason)
			}
		}
		checks[name] = ""
		if len(reasons) == len(actions) {
			slices.Sort(reasons)
			checks[name] = strings.Join(reasons, "; ")
		}
	}
	if reason := checks["upload_file"]; reason != "" {
		for _, name := range []string{"chat_with_astrbot", "send_im_message"} {
			unavailable[name] = map[string]string{"local_path": reason}
		}
	}
	if reason := missingContract(ops, []string{"GET /chat/sessions/new"}); reason != "" {
		if unavailable["chat_with_astrbot"] == nil {
			unavailable["chat_with_astrbot"] = make(map[string]string)
		}
		unavailable["chat_with_astrbot"]["new_dashboard_session"] = reason
	}
	// Live capture extends the history window; by itself it cannot serve get_logs.
	checks["get_logs"] = unavailable["get_logs"]["history"]
	if processOutput {
		checks["get_logs"] = ""
	} else {
		if unavailable["get_logs"] == nil {
			unavailable["get_logs"] = make(map[string]string)
		}
		unavailable["get_logs"]["file"] = "file log search requires a Managed or Hosted instance"
	}
	return checks, unavailable
}

func (d *Deps) requireAction(tool, action string) error {
	if reason := d.Client.Target().UnavailableActions[tool][action]; reason != "" {
		return &engine.UnavailableError{Tool: tool, Reason: action + ": " + reason}
	}
	return nil
}

func (d *Deps) configPath(tool string, args map[string]any) (string, error) {
	if id := engine.ArgString(args, "config_id", ""); id != "" {
		return "/api/v1/config-profiles/" + escapeSegment(id), d.requireAction(tool, "profile")
	}
	return "/api/v1/system-config", d.requireAction(tool, "system")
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
		case "list_conversations", "get_conversation", "get_system_stats":
			checks[def.Name] = ""
		case "get_openapi_endpoint", "search_openapi", "get_process_output":
			// These tools can work without an AstrBot HTTP endpoint.
		default:
			checks[def.Name] = "no compatible Quart dashboard operation"
		}
	}
	return checks
}
