package agent

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"slc/internal/proto"
)

// fileCtx is what we must remember about a log file between reads.
type fileCtx struct {
	// common
	Session string `json:"s,omitempty"`
	Cwd     string `json:"c,omitempty"`
	// claude: last route record of the session ("customEndpoint", "firstParty", ...)
	ClaudeRoute string `json:"cr,omitempty"`
	// codex
	Provider string `json:"p,omitempty"`
	Model    string `json:"m,omitempty"`
	Effort   string `json:"e,omitempty"`
	Sub      bool   `json:"sub,omitempty"`
}

type parsed struct {
	events []proto.Event
	calls  []proto.ToolCall
}

func parseTS(s string) int64 {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}


// ---- Claude Code: <claude>/projects/<project>/<session>.jsonl ----

var (
	bUsage = []byte(`"usage"`)
	bRoute = []byte(`"api-request-route"`)
)

type claudeLine struct {
	Type        string `json:"type"`
	Provider    string `json:"provider"`
	Timestamp   string `json:"timestamp"`
	SessionID   string `json:"sessionId"`
	Cwd         string `json:"cwd"`
	IsSidechain bool   `json:"isSidechain"`
	RequestID   string `json:"requestId"`
	UUID        string `json:"uuid"`
	Effort      any    `json:"effort"`
	Message     *struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Content []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"content"`
		Usage *struct {
			Input        int64 `json:"input_tokens"`
			Output       int64 `json:"output_tokens"`
			CacheRead    int64 `json:"cache_read_input_tokens"`
			CacheCreate  int64 `json:"cache_creation_input_tokens"`
			CacheDetails *struct {
				E5m int64 `json:"ephemeral_5m_input_tokens"`
				E1h int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
			OutputDetails *struct {
				Thinking int64 `json:"thinking_tokens"`
			} `json:"output_tokens_details"`
			ServerTools *struct {
				WebSearch int64 `json:"web_search_requests"`
			} `json:"server_tool_use"`
		} `json:"usage"`
	} `json:"message"`
}

func (t *tailer) parseClaude(line []byte, ctx *fileCtx, out *parsed) {
	isRoute := bytes.Contains(line, bRoute)
	if !isRoute && !bytes.Contains(line, bUsage) {
		return
	}
	var l claudeLine
	if json.Unmarshal(line, &l) != nil {
		return
	}
	if l.Type == "api-request-route" {
		ctx.ClaudeRoute = l.Provider
		return
	}
	if l.Type != "assistant" || l.Message == nil || l.Message.Usage == nil {
		return
	}
	if l.Cwd != "" {
		ctx.Cwd = l.Cwd
	}
	if l.SessionID != "" {
		ctx.Session = l.SessionID
	}
	m := l.Message
	if m.Model == "" || strings.HasPrefix(m.Model, "<") { // "<synthetic>": local error messages
		return
	}
	r := claudeRoute(ctx.Cwd)
	if ctx.ClaudeRoute != "" && ctx.ClaudeRoute != "customEndpoint" && ctx.ClaudeRoute != "unrecorded" {
		r = route{Host: "api.anthropic.com"} // subscription login / first party, never our provider
	}
	if !hostIn(r.Host, t.hosts()) {
		return
	}
	ts := parseTS(l.Timestamp)
	bf, keep := t.classify(ts)
	if !keep {
		return
	}
	u := m.Usage
	key := m.ID
	if key == "" {
		key = l.RequestID
	}
	if key == "" {
		key = l.UUID
	}
	e := proto.Event{
		Key: "c:" + key, Tool: "claude", TS: ts, Model: m.Model, Session: t.sessionHash(ctx.Session),
		Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheW5m: u.CacheCreate,
		Subagent: l.IsSidechain, Host: r.Host, KeyPrefix: r.KeyPrefix, Backfill: bf,
	}
	if s, ok := l.Effort.(string); ok {
		e.Effort = s
	}
	if d := u.CacheDetails; d != nil && d.E5m+d.E1h > 0 {
		e.CacheW5m, e.CacheW1h = d.E5m, d.E1h
	}
	if d := u.OutputDetails; d != nil {
		e.Reasoning = d.Thinking
	}
	if s := u.ServerTools; s != nil {
		e.WebSearch = s.WebSearch
	}
	if e.Input+e.Output+e.CacheRead+e.CacheW5m+e.CacheW1h > 0 {
		out.events = append(out.events, e)
	}
	for _, c := range m.Content {
		if (c.Type == "tool_use" || c.Type == "server_tool_use") && c.ID != "" && c.Name != "" {
			out.calls = append(out.calls, proto.ToolCall{ID: c.ID, Tool: "claude", TS: ts, Name: proto.ToolCategory(c.Name), Host: r.Host, Backfill: bf})
		}
	}
}

// ---- Codex: <codex>/sessions/YYYY/MM/DD/rollout-*.jsonl ----

var (
	bSessionMeta = []byte(`"session_meta"`)
	bTurnContext = []byte(`"turn_context"`)
	bUsageRecord = []byte(`"token_usage_record"`)
	bCall        = []byte(`_call"`)
)

type codexLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexMeta struct {
	ID            string `json:"id"`
	Cwd           string `json:"cwd"`
	ModelProvider string `json:"model_provider"`
	Source        any    `json:"source"`
	ThreadSource  string `json:"thread_source"`
}

type codexTurn struct {
	Model           string `json:"model"`
	Effort          string `json:"effort"`
	ReasoningEffort string `json:"reasoning_effort"`
	Cwd             string `json:"cwd"`
	Collab          *struct {
		Settings *struct {
			Model           string `json:"model"`
			ReasoningEffort string `json:"reasoning_effort"`
		} `json:"settings"`
	} `json:"collaboration_mode"`
}

type codexUsage struct {
	ResponseID string `json:"response_id"`
	SessionID  string `json:"session_id"`
	Usage      struct {
		Input     int64 `json:"input_tokens"`
		Cached    int64 `json:"cached_input_tokens"`
		CacheW    int64 `json:"cache_write_input_tokens"`
		Output    int64 `json:"output_tokens"`
		Reasoning int64 `json:"reasoning_output_tokens"`
	} `json:"usage"`
}

type codexItem struct {
	Type   string `json:"type"`
	Name   string `json:"name"`
	CallID string `json:"call_id"`
	ID     string `json:"id"`
	Server string `json:"server"`
}

func (t *tailer) parseCodex(line []byte, ctx *fileCtx, out *parsed) {
	var kind int
	switch {
	case bytes.Contains(line, bUsageRecord):
		kind = 1
	case bytes.Contains(line, bTurnContext):
		kind = 2
	case bytes.Contains(line, bSessionMeta):
		kind = 3
	case bytes.Contains(line, bCall):
		kind = 4
	default:
		return
	}
	var l codexLine
	if json.Unmarshal(line, &l) != nil {
		return
	}
	switch l.Type {
	case "session_meta":
		var m codexMeta
		if json.Unmarshal(l.Payload, &m) == nil {
			if ctx.Session == "" {
				ctx.Session = m.ID
			}
			if m.Cwd != "" {
				ctx.Cwd = m.Cwd
			}
			if m.ModelProvider != "" {
				ctx.Provider = m.ModelProvider
			}
			if _, isObj := m.Source.(map[string]any); isObj || m.ThreadSource == "subagent" {
				ctx.Sub = true // spawned by another agent
			}
		}
		return
	case "turn_context":
		var tc codexTurn
		if json.Unmarshal(l.Payload, &tc) == nil {
			if tc.Model != "" {
				ctx.Model = tc.Model
			}
			eff := tc.Effort
			if eff == "" {
				eff = tc.ReasoningEffort
			}
			if tc.Collab != nil && tc.Collab.Settings != nil {
				if eff == "" {
					eff = tc.Collab.Settings.ReasoningEffort
				}
				if ctx.Model == "" {
					ctx.Model = tc.Collab.Settings.Model
				}
			}
			if eff != "" {
				ctx.Effort = eff
			}
			if tc.Cwd != "" {
				ctx.Cwd = tc.Cwd
			}
		}
		return
	}
	_ = kind
	r := codexRoute(ctx.Provider)
	if !hostIn(r.Host, t.hosts()) {
		return
	}
	ts := parseTS(l.Timestamp)
	bf, keep := t.classify(ts)
	if !keep {
		return
	}
	switch l.Type {
	case "token_usage_record":
		var u codexUsage
		if json.Unmarshal(l.Payload, &u) != nil || u.ResponseID == "" {
			return
		}
		cached := u.Usage.Cached
		in := u.Usage.Input - cached // OpenAI counts cached tokens inside input
		if in < 0 {
			in = 0
		}
		sess := ctx.Session
		if sess == "" {
			sess = u.SessionID
		}
		out.events = append(out.events, proto.Event{
			Key: "x:" + u.ResponseID, Tool: "codex", TS: ts, Model: ctx.Model, Session: t.sessionHash(sess),
			Input: in, Output: u.Usage.Output, CacheRead: cached, CacheW5m: u.Usage.CacheW, Reasoning: u.Usage.Reasoning,
			Effort: ctx.Effort, Subagent: ctx.Sub, Host: r.Host, KeyPrefix: r.KeyPrefix, Backfill: bf,
		})
	case "response_item":
		var it codexItem
		if json.Unmarshal(l.Payload, &it) != nil {
			return
		}
		id := it.CallID
		if id == "" {
			id = it.ID
		}
		name := it.Name
		switch it.Type {
		case "function_call", "custom_tool_call", "mcp_tool_call":
			if it.Server != "" && name != "" {
				name = "mcp__" + it.Server + "__" + name
			}
		case "web_search_call":
			name = "web_search"
		case "image_generation_call":
			name = "image_generation"
		case "local_shell_call":
			name = "shell"
		default:
			return
		}
		if id == "" || name == "" {
			return
		}
		out.calls = append(out.calls, proto.ToolCall{ID: "x:" + id, Tool: "codex", TS: ts, Name: proto.ToolCategory(name), Host: r.Host, Backfill: bf})
	}
}

// sessionHash turns a session id into an opaque value: stable on this device
// (so usage can be grouped by session) but meaningless anywhere else.
func (t *tailer) sessionHash(id string) string {
	if id == "" {
		return ""
	}
	m := hmac.New(sha256.New, []byte(t.cfg.Salt))
	m.Write([]byte(id))
	return hex.EncodeToString(m.Sum(nil))[:16]
}
