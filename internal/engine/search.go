package engine

import (
	"sort"
	"strings"
	"unicode"

	"github.com/Astrhub/astrbot-mcp-go/internal/capability"
)

// DefaultTopK is the default number of catalog search results.
const DefaultTopK = 10

// SearchHit describes one matched tool from Catalog.Search.
type SearchHit struct {
	Name                   string            `json:"name"`
	Category               string            `json:"category"`
	Summary                string            `json:"summary"`
	MinMode                capability.Mode   `json:"min_mode"`
	AvailableInCurrentMode bool              `json:"available_in_current_mode"`
	AvailableOnInstance    *bool             `json:"available_on_instance,omitempty"`
	UnavailableReason      string            `json:"unavailable_reason,omitempty"`
	UnavailableActions     map[string]string `json:"unavailable_actions,omitempty"`
	Risk                   ToolRisk          `json:"risk"`
	Score                  int               `json:"score"`
	InputSchema            map[string]any    `json:"input_schema,omitempty"`
}

// SearchResult is returned by search_tools.
type SearchResult struct {
	Query        string            `json:"query,omitempty"`
	Category     string            `json:"category,omitempty"`
	CurrentMode  capability.Mode   `json:"current_mode"`
	MaxMode      capability.Mode   `json:"max_mode"`
	MaxLocked    bool              `json:"max_locked"`
	TotalTools   int               `json:"total_tools"`
	MatchedCount int               `json:"matched_count"`
	Categories   []CategorySummary `json:"categories,omitempty"`
	Results      []SearchHit       `json:"results"`
}

var zhSynonyms = map[string][]string{
	"插件":   {"plugin", "plugins"},
	"重载":   {"reload"},
	"重启":   {"restart", "reload"},
	"启用":   {"enable", "enabled"},
	"禁用":   {"disable", "enabled"},
	"开关":   {"enable", "toggle", "state"},
	"安装":   {"install"},
	"更新":   {"update"},
	"卸载":   {"uninstall", "delete"},
	"失败":   {"failed", "error"},
	"日志":   {"log", "logs"},
	"输出":   {"output", "stdout", "stderr", "process"},
	"追踪":   {"trace", "traces"},
	"链路":   {"trace", "traces"},
	"诊断":   {"diagnostics", "export"},
	"状态":   {"status", "stats"},
	"统计":   {"stats", "token"},
	"存储":   {"storage", "cleanup"},
	"清理":   {"cleanup"},
	"配置":   {"config", "profile"},
	"搜索":   {"search"},
	"查找":   {"search", "list"},
	"修改":   {"patch", "save", "update"},
	"对话":   {"chat", "conversation"},
	"聊天":   {"chat", "message"},
	"会话":   {"session", "conversation"},
	"消息":   {"message", "im", "chat"},
	"中断":   {"stop"},
	"停止":   {"stop"},
	"命令":   {"command", "commands"},
	"指令":   {"command", "commands"},
	"冲突":   {"conflict", "conflicts"},
	"工具":   {"tool", "tools"},
	"平台":   {"bot", "bots", "platform"},
	"机器人":  {"bot", "bots"},
	"模型":   {"provider", "providers", "model"},
	"供应商":  {"provider", "providers"},
	"测试":   {"test", "chat"},
	"密钥":   {"api_key", "apikey", "key"},
	"定时":   {"cron", "job"},
	"计划任务": {"cron", "job"},
	"人格":   {"persona", "personas"},
	"人设":   {"persona", "personas"},
	"技能":   {"skill", "skills"},
	"子代理":  {"agent", "subagent"},
	"备份":   {"backup", "backups"},
	"文档":   {"openapi", "doc", "endpoint"},
	"接口":   {"openapi", "api", "endpoint"},
}

// Search ranks catalog tools for bilingual queries and optional category filtering.
func (c *Catalog) Search(
	query string,
	category string,
	gate *capability.Gate,
	onlyAvailable bool,
	topK int,
	includeSchema bool,
	listCategories bool,
) SearchResult {
	if topK <= 0 {
		topK = DefaultTopK
	}

	catFilter := strings.ToLower(strings.TrimSpace(category))
	qTrim := strings.TrimSpace(query)
	tokens := expandTokens(qTrim)

	checks := c.checks()
	hits := make([]SearchHit, 0, len(c.order))
	for _, def := range c.All() {
		if catFilter != "" && strings.ToLower(def.Category) != catFilter {
			continue
		}
		reason, checked := checks[def.Name]
		avail := (gate == nil || gate.Allows(def.MinMode)) && reason == ""
		if onlyAvailable && !avail {
			continue
		}

		score := 1
		if qTrim != "" {
			score = scoreTool(def, qTrim, tokens)
			if score <= 0 {
				continue
			}
		}

		hit := SearchHit{
			Name:                   def.Name,
			Category:               def.Category,
			Summary:                def.Summary,
			MinMode:                def.MinMode,
			AvailableInCurrentMode: avail,
			Risk:                   def.Risk,
			UnavailableActions:     c.UnavailableActions[def.Name],
			Score:                  score,
		}
		if checked {
			supported := reason == ""
			hit.AvailableOnInstance = &supported
			hit.UnavailableReason = reason
		}
		if includeSchema {
			hit.InputSchema = def.InputSchema
		}
		hits = append(hits, hit)
	}

	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		if hits[i].AvailableInCurrentMode != hits[j].AvailableInCurrentMode {
			return hits[i].AvailableInCurrentMode
		}
		return hits[i].Name < hits[j].Name
	})

	totalMatched := len(hits)
	if len(hits) > topK {
		hits = hits[:topK]
	}

	res := SearchResult{
		Query:        qTrim,
		Category:     catFilter,
		TotalTools:   len(c.order),
		MatchedCount: totalMatched,
		Results:      hits,
	}
	if gate != nil {
		res.CurrentMode = gate.Current()
		res.MaxMode = gate.MaxMode()
		res.MaxLocked = gate.MaxLocked()
	}
	if listCategories || (qTrim == "" && catFilter == "") {
		res.Categories = c.categories(gate, checks)
	}
	return res
}

func scoreTool(def ToolDef, rawQuery string, tokens []string) int {
	qLower := strings.ToLower(rawQuery)
	nameLower := strings.ToLower(def.Name)
	catLower := strings.ToLower(def.Category)
	sumLower := strings.ToLower(def.Summary)
	aliasText := strings.ToLower(strings.Join(def.Aliases, " "))
	kwText := strings.ToLower(strings.Join(def.Keywords, " "))

	score := 0
	if nameLower == qLower {
		score += 140
	} else if strings.HasPrefix(nameLower, qLower) {
		score += 80
	} else if strings.Contains(nameLower, qLower) {
		score += 55
	}
	for _, a := range def.Aliases {
		al := strings.ToLower(a)
		if al == qLower {
			score += 100
		} else if strings.Contains(al, qLower) {
			score += 45
		}
	}
	if catLower == qLower {
		score += 40
	}
	if strings.Contains(sumLower, qLower) {
		score += 35
	}

	matched := 0
	for _, tok := range tokens {
		ts := 0
		if nameLower == tok {
			ts += 60
		} else if strings.Contains(nameLower, tok) {
			ts += 30
		}
		if strings.Contains(aliasText, tok) {
			ts += 28
		}
		if strings.Contains(kwText, tok) {
			ts += 24
		}
		if strings.Contains(catLower, tok) {
			ts += 20
		}
		if strings.Contains(sumLower, tok) {
			ts += 15
		}
		if ts > 0 {
			matched++
			score += ts
		}
	}
	if len(tokens) > 1 && matched == len(tokens) {
		score += 20
	}
	return score
}

func expandTokens(raw string) []string {
	if raw == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(t string) {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		out = append(out, t)
	}

	// Expand Chinese synonym terms first.
	for zh, mapped := range zhSynonyms {
		if strings.Contains(raw, zh) {
			add(zh)
			for _, m := range mapped {
				add(m)
			}
		}
	}

	// Tokenize ASCII words and camelCase parts.
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			add(cur.String())
			cur.Reset()
		}
	}
	var prev rune
	for _, r := range raw {
		if unicode.Is(unicode.Han, r) {
			flush()
			continue
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if unicode.IsUpper(r) && unicode.IsLower(prev) {
				flush()
			}
			cur.WriteRune(unicode.ToLower(r))
			prev = r
		} else {
			flush()
			prev = 0
		}
	}
	flush()
	return out
}
