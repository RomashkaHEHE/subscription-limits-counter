package proto

import "strings"

// Tool categories. Real tool names (and MCP server names in particular) say
// too much about what someone works on, so only these leave the device.
const (
	CatShell    = "shell"
	CatRead     = "read"
	CatEdit     = "edit"
	CatSearch   = "search"
	CatWeb      = "web"
	CatImage    = "image"
	CatSubagent = "subagent"
	CatMCP      = "mcp"
	CatOther    = "other"
)

var categories = map[string]bool{CatShell: true, CatRead: true, CatEdit: true, CatSearch: true, CatWeb: true,
	CatImage: true, CatSubagent: true, CatMCP: true, CatOther: true}

var exact = map[string]string{
	// Claude Code
	"bash": CatShell, "bashoutput": CatShell, "killshell": CatShell, "powershell": CatShell,
	"read": CatRead, "notebookread": CatRead,
	"edit": CatEdit, "write": CatEdit, "multiedit": CatEdit, "notebookedit": CatEdit,
	"glob": CatSearch, "grep": CatSearch, "ls": CatSearch, "toolsearch": CatSearch,
	"webfetch": CatWeb, "websearch": CatWeb, "web_search": CatWeb, "web_fetch": CatWeb,
	"task": CatSubagent, "agent": CatSubagent,
	// Codex
	"exec": CatShell, "shell": CatShell, "exec_command": CatShell, "local_shell": CatShell, "write_stdin": CatShell, "js": CatShell,
	"apply_patch": CatEdit, "view_image": CatRead,
	"image_generation": CatImage, "spawn_agent": CatSubagent,
}

// ToolCategory maps a tool name to its category. A category passes through.
func ToolCategory(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if categories[n] {
		return n
	}
	if strings.Contains(n, "image") {
		return CatImage
	}
	if c, ok := exact[n]; ok {
		return c
	}
	if strings.HasPrefix(n, "mcp__") || strings.HasPrefix(n, "mcp_") {
		return CatMCP
	}
	return CatOther
}
