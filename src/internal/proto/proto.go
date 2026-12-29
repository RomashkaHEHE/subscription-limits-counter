// Package proto holds the wire types shared by the agent and the server.
//
// The agent never sends prompt or response text, project names, real session
// ids or tool names: only token counts, model names, tool categories, an
// opaque per-device session hash and the provider route.
package proto

// Version of the agent<->server protocol. Bump on incompatible changes; the
// server pushes an update to agents speaking an older protocol.
const Protocol = 1

// Event is one model response (one API call) seen in a local agent log.
type Event struct {
	Key       string `json:"k"`             // unique per device: claude message id / codex response id
	Tool      string `json:"tool"`          // "claude" | "codex"
	TS        int64  `json:"ts"`            // unix ms
	Model     string `json:"model"`         //
	Session   string `json:"session"`       // opaque hash of the session id, keyed per device
	Input     int64  `json:"in"`            // uncached input tokens
	Output    int64  `json:"out"`           // output tokens (reasoning included)
	CacheRead int64  `json:"cr"`            // cached input tokens
	CacheW5m  int64  `json:"cw"`            // cache writes, 5 min TTL (or unknown TTL)
	CacheW1h  int64  `json:"cw1h"`          // cache writes, 1 h TTL
	Reasoning int64  `json:"rs,omitempty"`  // reasoning tokens (informational, part of Output)
	WebSearch int64  `json:"ws,omitempty"`  // server-side web searches
	Subagent  bool   `json:"sub,omitempty"` // produced by a subagent / sidechain
	Effort    string `json:"effort,omitempty"`
	Host      string `json:"host"`         // provider host the request went to
	KeyPrefix string `json:"kp,omitempty"` // first 11 chars of the provider key, e.g. ck-0123abcd
	Backfill  bool   `json:"bf,omitempty"` // read from history at install time, not live
}

// ToolCall is one tool invocation by the model: only its category.
type ToolCall struct {
	ID       string `json:"id"`
	Tool     string `json:"tool"` // claude | codex
	TS       int64  `json:"ts"`
	Name     string `json:"name"` // a ToolCategory, never the real tool name
	Host     string `json:"host"`
	Backfill bool   `json:"bf,omitempty"`
}

// AgentMsg is sent agent -> server over the websocket.
type AgentMsg struct {
	Type string `json:"type"` // hello | batch | detect | ping

	// hello
	Version  string `json:"version,omitempty"`
	Protocol int    `json:"protocol,omitempty"`
	OS       string `json:"os,omitempty"`
	Arch     string `json:"arch,omitempty"`
	Hostname string `json:"hostname,omitempty"`
	Machine  string `json:"machine,omitempty"`  // hashed OS machine id (+ instance name)
	Instance string `json:"instance,omitempty"` // named agent instance on this computer, "" = default

	// batch
	Seq    int64      `json:"seq,omitempty"`
	Events []Event    `json:"events,omitempty"`
	Calls  []ToolCall `json:"calls,omitempty"`

	// detect: which agents are installed and where they point
	Detect *Detect `json:"detect,omitempty"`
}

// Detect describes the local AI agents found on the device.
type Detect struct {
	Claude *Route `json:"claude,omitempty"`
	Codex  *Route `json:"codex,omitempty"`
}

// Route is where an agent currently sends requests.
type Route struct {
	Installed bool   `json:"installed"`
	Host      string `json:"host"`
	KeyPrefix string `json:"kp,omitempty"`
	Ours      bool   `json:"ours"`
}

// ServerMsg is sent server -> agent.
type ServerMsg struct {
	Type string `json:"type"` // config | ack | update | status | revoked

	// config
	Config *AgentConfig `json:"config,omitempty"`

	// ack
	Seq int64 `json:"seq,omitempty"`

	// update
	Update *Update `json:"update,omitempty"`

	// status (tray tooltip)
	Status []StatusLine `json:"status,omitempty"`
}

// AgentConfig is pushed by the server; edited from the web dashboard.
type AgentConfig struct {
	DeviceName    string   `json:"device_name"`
	Tray          bool     `json:"tray"`
	ProviderHosts []string `json:"provider_hosts"` // usage to other hosts is ignored
	DashboardURL  string   `json:"dashboard_url"`
	Paused        bool     `json:"paused"`
}

// Update tells the agent to replace itself.
type Update struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
}

// StatusLine is one limit window, shown in the tray menu.
type StatusLine struct {
	Service string  `json:"service"` // claude | codex
	Kind    string  `json:"kind"`    // 5h | 7d
	Left    float64 `json:"left"`    // percent of the key's share left
	ResetAt int64   `json:"reset_at"`
	Plan    string  `json:"plan,omitempty"`
	Device  float64 `json:"device"`         // percent spent by the receiving device in this window
	Over    float64 `json:"over,omitempty"` // its estimated spending past the exhausted share
}

// EnrollRequest is POSTed by `slc-agent setup` with the one-time code.
type EnrollRequest struct {
	Code     string `json:"code"`
	Name     string `json:"name"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Hostname string `json:"hostname"`
	Machine  string `json:"machine"` // hashed OS machine id (+ instance): one device per computer, instance and user
	Instance string `json:"instance,omitempty"`
	Tray     bool   `json:"tray"`
	// Replace takes the device over even if an agent with the same machine id
	// is connected right now (normally that means a second, separate agent
	// that needs its own --instance).
	Replace bool `json:"replace,omitempty"`
}

// EnrollResponse returns the device credentials.
type EnrollResponse struct {
	DeviceID      int64    `json:"device_id"`
	Token         string   `json:"token"`
	Reused        bool     `json:"reused"` // this computer was already registered: same device, new token
	User          string   `json:"user"`
	Group         string   `json:"group"`
	ProviderHosts []string `json:"provider_hosts"`
	DashboardURL  string   `json:"dashboard_url"`
}
