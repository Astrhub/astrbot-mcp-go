package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestConversationWindowPaginatesOnlyMatches(t *testing.T) {
	var details []string
	cat := chatCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/conversations" {
			details = append(details, r.URL.Path)
			if r.URL.Query().Get("user_id") != "owner" {
				t.Error("missing owner from metadata")
			}
			fmt.Fprint(w, `{"cid":"second","user_id":"owner","history":"[{\"content\":\"正文\"}]"}`)
			return
		}
		q := r.URL.Query()
		if q.Get("platforms") != "p" || q.Get("include_history") != "false" || q.Get("page_size") != "1" {
			t.Errorf("unexpected metadata query: %v", q)
		}
		rows := map[string]string{"1": `{"cid":"first","updated_at":100}`, "2": `{"cid":"outside","updated_at":120}`, "3": `{"cid":"old","updated_at":99}`, "4": `{"cid":"second","updated_at":110,"user_id":"owner"}`}
		n := q.Get("page")
		if rows[n] == "" {
			t.Error("scanned beyond last page")
			return
		}
		fmt.Fprintf(w, `{"pagination":{"page":%s,"total":4,"total_pages":4},"conversations":[%s]}`, n, rows[n])
	})
	value, err := cat.Call(context.Background(), nil, nil, "list_conversations", map[string]any{"platform": "p", "page": 2, "page_size": 1, "updated_since": "1970-01-01T01:01:40+01:00", "updated_before": "1970-01-01T00:02:00Z", "include_history": true, "max_messages": 1})
	if err != nil {
		t.Fatal(err)
	}
	page := value.(map[string]any)
	p := page["pagination"].(map[string]any)
	rows := page["conversations"].([]map[string]any)
	if p["snapshot"] != false || p["total"] != 2 || p["total_pages"] != 2 || len(rows) != 1 || rows[0]["cid"] != "second" || rows[0]["history_truncated"] != false || len(details) != 1 || details[0] != "/api/v1/conversations/second" {
		t.Fatalf("bad filtered page %v, detail calls %v", page, details)
	}
}

func TestGetConversationExactIdentityAndUnicodeLimits(t *testing.T) {
	cat := chatCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("search") != "wanted" {
			t.Error("expected metadata lookup by cid")
		}
		if r.URL.Query().Get("page") == "1" {
			fmt.Fprint(w, `{"pagination":{"page":1,"total":2,"total_pages":2},"conversations":[{"cid":"other","title":"wanted"}]}`)
			return
		}
		fmt.Fprint(w, `{"pagination":{"page":2,"total":2,"total_pages":2},"conversations":[{"cid":"wanted","history":"[{\"content\":\"discard\"},{\"content\":\"甲乙丙丁\",\"n\":9007199254740993}]"}]}`)
	})
	invoke := func(chars, messages int) map[string]any {
		t.Helper()
		v, err := cat.Call(context.Background(), nil, nil, "get_conversation", map[string]any{"cid": "wanted", "max_messages": messages, "max_chars": chars})
		if err != nil {
			t.Fatal(err)
		}
		return v.(map[string]any)
	}
	row := invoke(0, 1)
	text := row["history"].(string)
	if row["cid"] != "wanted" || row["history_truncated"] != true || !json.Valid([]byte(text)) || strings.Contains(text, "discard") || !strings.Contains(text, "9007199254740993") {
		t.Fatal("incorrect message selection or numeric precision")
	}
	n := len([]rune(text))
	if exact := invoke(n, 1); exact["history"] != text {
		t.Fatalf("message at the Unicode limit was lost: %v", exact)
	}
	cut := invoke(n-1, 0)
	if cut["history"] != "[]" || cut["history_truncated"] != true || cut["history_total_messages"] != 2 || cut["history_next_max_chars"] != n {
		t.Fatalf("expected an empty array for an oversized message: %v", cut)
	}
}

func TestHistoryCharLimitKeepsCompleteRecentMessages(t *testing.T) {
	const recent = `[{"content":"你好","role":"assistant"},{"content":"a,b","role":"tool"}]`
	row := map[string]any{"history": `[{"content":"old"},` + recent[1:]}
	if err := (historyLimits{chars: len([]rune(recent))}).apply(row); err != nil {
		t.Fatal(err)
	}
	if row["history"] != recent || row["history_truncated"] != true || row["history_total_messages"] != 3 || row["history_preview"] != nil {
		t.Fatalf("wrong message suffix: %v", row)
	}
}

func TestBadConversationBoundsRejectBeforeFetch(t *testing.T) {
	cat := chatCatalog(t, func(http.ResponseWriter, *http.Request) { t.Error("invalid arguments reached the instance") })
	for _, args := range []map[string]any{{"updated_since": "today"}, {"updated_since": "2026-01-02T00:00:00Z", "updated_before": "2026-01-01T00:00:00Z"}, {"max_chars": -1}, {"max_chars": 1, "include_history": true}, {"max_messages": 2}} {
		if _, err := cat.Call(context.Background(), nil, nil, "list_conversations", args); err == nil {
			t.Fatal("invalid window or limit accepted")
		}
	}
}

func TestConversationWindowRejectsChangingTotals(t *testing.T) {
	cat := chatCatalog(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			fmt.Fprint(w, `{"pagination":{"page":1,"total":2,"total_pages":2},"conversations":[{"cid":"first","updated_at":100}]}`)
			return
		}
		fmt.Fprint(w, `{"pagination":{"page":2,"total":1,"total_pages":1},"conversations":[]}`)
	})
	_, err := cat.Call(context.Background(), nil, nil, "list_conversations", map[string]any{"page_size": 1, "updated_since": "1970-01-01T00:00:00Z"})
	if err == nil || !strings.Contains(err.Error(), "changed during pagination") {
		t.Fatalf("changed list incorrectly treated as complete: %v", err)
	}
}

func TestConversationWindowDoesNotCountShiftedOffsetPages(t *testing.T) {
	for _, tc := range []struct{ name, secondPage string }{
		{"duplicate cid", `[{"cid":"first","updated_at":100}]`},
		{"missing row", `[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cat := chatCatalog(t, func(w http.ResponseWriter, r *http.Request) {
				n := r.URL.Query().Get("page")
				rows := `[{"cid":"first","updated_at":100}]`
				if n == "2" {
					rows = tc.secondPage
				}
				fmt.Fprintf(w, `{"pagination":{"page":%s,"total":2,"total_pages":2},"conversations":%s}`, n, rows)
			})
			result, err := cat.Call(context.Background(), nil, nil, "list_conversations", map[string]any{"page_size": 1, "updated_since": "1970-01-01T00:00:00Z"})
			if result != nil || err == nil || !strings.Contains(err.Error(), "retry") {
				t.Fatalf("unstable scan returned %v, %v", result, err)
			}
		})
	}
}
