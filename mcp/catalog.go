// Package mcp is TruERP's built-in Model Context Protocol server.
//
// It exposes the REST API as MCP tools (Streamable HTTP at /mcp, legacy
// HTTP+SSE at /sse + /messages) for agent platforms such as Goosebot and for
// ChatGPT, Claude and Gemini connectors. Tools run in-process: each call is
// dispatched through the backend's own gin router with the caller's token, so
// every auth, OAuth scope, store and permission check applies exactly as it
// does for the REST API.
//
// The tool catalog lives in catalog/*.json (one file per toolset). Most tools
// are declarative: a spec says which REST route a tool calls and how its
// arguments map onto path, query and body. The few tools with their own logic
// (search/fetch, customer self-service, staff chat linking) are in Go.
package mcp

import (
	"embed"
	"encoding/json"
	"fmt"
	"path"
	"strings"
)

//go:embed catalog/*.json
var catalogFS embed.FS

// Spec describes how a tool maps onto the REST API.
type Spec struct {
	// Kind: endpoint | download | upload | merge | custom | native.
	Kind string `json:"kind"`
	// HTTP method (endpoint, download, upload, merge).
	Method string `json:"method,omitempty"`
	// Route with :params (endpoint, download, upload).
	Path string `json:"path,omitempty"`
	// endpoint: where non-path args go: auto (GET/DELETE → query, else body) | query | body.
	ParamStyle string `json:"param_style,omitempty"`
	// endpoint: GET list tool with page/per_page (gets the default page size).
	Paginated bool `json:"paginated,omitempty"`
	// download: default file name.
	FileName string `json:"file_name,omitempty"`
	// upload: multipart field name and default file name.
	Field           string `json:"field,omitempty"`
	DefaultFileName string `json:"default_file_name,omitempty"`
	// merge: read the current settings from GetPath, PUT the merged object to PutPath.
	GetPath    string   `json:"get_path,omitempty"`
	PutPath    string   `json:"put_path,omitempty"`
	SecretKeys []string `json:"secret_keys,omitempty"`
	// merge: keys sent only when the caller passes them — never carried over
	// from the current record (e.g. a status whose PUT triggers an action).
	FreshKeys []string `json:"fresh_keys,omitempty"`
	// merge: keys carried over from the current record although the tool
	// does not expose them, so the PUT does not reset them.
	PreserveKeys []string `json:"preserve_keys,omitempty"`
	// merge: GET the record as-is; don't look inside wrapper keys such as
	// "settings" or "data" (records, unlike settings, aren't wrapped).
	NoUnwrap bool `json:"no_unwrap,omitempty"`
}

// Tool is one catalog entry: its MCP definition plus its spec.
type Tool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description"`
	Spec        Spec            `json:"spec"`
	Annotations Annotations     `json:"annotations"`
	InputSchema json.RawMessage `json:"inputSchema"`

	Toolset string         `json:"-"`
	schema  map[string]any // parsed InputSchema, for validation
}

// Annotations are MCP tool hints.
type Annotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    bool   `json:"readOnlyHint"`
	DestructiveHint bool   `json:"destructiveHint"`
	IdempotentHint  bool   `json:"idempotentHint"`
	OpenWorldHint   bool   `json:"openWorldHint"`
}

// toolJSON is the tools/list form of a tool.
type toolJSON struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations Annotations     `json:"annotations"`
}

func (t *Tool) listJSON() toolJSON {
	return toolJSON{Name: t.Name, Title: t.Title, Description: t.Description, InputSchema: t.InputSchema, Annotations: t.Annotations}
}

type catalogMeta struct {
	Version  string `json:"version"`
	Toolsets []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"toolsets"`
	OptInToolsets         []string            `json:"opt_in_toolsets"`
	StaffChatTools        []string            `json:"staff_chat_tools"`
	Presets               map[string][]string `json:"presets"`
	Instructions          string              `json:"instructions"`
	StaffChatInstructions string              `json:"staff_chat_instructions"`
}

// Catalog is the full set of tools, in registration order.
type Catalog struct {
	Meta   catalogMeta
	Tools  []*Tool
	byName map[string]*Tool
	optIn  map[string]bool
}

// Lookup returns a tool by name.
func (c *Catalog) Lookup(name string) *Tool { return c.byName[name] }

// LoadCatalog reads the embedded catalog.
func LoadCatalog() (*Catalog, error) {
	raw, err := catalogFS.ReadFile("catalog/meta.json")
	if err != nil {
		return nil, err
	}
	c := &Catalog{byName: map[string]*Tool{}, optIn: map[string]bool{}}
	if err := json.Unmarshal(raw, &c.Meta); err != nil {
		return nil, fmt.Errorf("catalog meta: %w", err)
	}
	for _, s := range c.Meta.OptInToolsets {
		c.optIn[s] = true
	}
	for _, ts := range c.Meta.Toolsets {
		raw, err := catalogFS.ReadFile(path.Join("catalog", ts.Name+".json"))
		if err != nil {
			return nil, fmt.Errorf("catalog toolset %s: %w", ts.Name, err)
		}
		var tools []*Tool
		if err := json.Unmarshal(raw, &tools); err != nil {
			return nil, fmt.Errorf("catalog toolset %s: %w", ts.Name, err)
		}
		for _, t := range tools {
			if _, dup := c.byName[t.Name]; dup {
				return nil, fmt.Errorf("catalog: duplicate tool %q", t.Name)
			}
			t.Toolset = ts.Name
			if err := json.Unmarshal(t.InputSchema, &t.schema); err != nil {
				return nil, fmt.Errorf("catalog tool %s: input schema: %w", t.Name, err)
			}
			if isFileTool(t) {
				if err := addDeliveryArg(t); err != nil {
					return nil, fmt.Errorf("catalog tool %s: %w", t.Name, err)
				}
			}
			c.byName[t.Name] = t
			c.Tools = append(c.Tools, t)
		}
	}
	return c, nil
}

// Filter narrows which tools a connection sees.
type Filter struct {
	Toolsets []string // toolset or preset names; empty = all
	ReadOnly bool     // hide tools that can change data
	Include  []string // add individual tools
	Exclude  []string // hide individual tools
	Always   []string // always present (staff chat link tools)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func (c *Catalog) allowed(t *Tool, f Filter) bool {
	if contains(f.Always, t.Name) {
		return true
	}
	if contains(f.Exclude, t.Name) {
		return false
	}
	if f.ReadOnly && !t.Annotations.ReadOnlyHint {
		return false
	}
	if contains(f.Include, t.Name) {
		return true
	}
	if contains(f.Toolsets, t.Toolset) {
		return true
	}
	if c.optIn[t.Toolset] {
		return false
	}
	if len(f.Toolsets) == 0 || contains(f.Toolsets, "all") {
		return true
	}
	for _, s := range f.Toolsets {
		if contains(c.Meta.Presets[s], t.Name) {
			return true
		}
	}
	return false
}

// Select returns the tools a filter allows, in catalog order.
func (c *Catalog) Select(f Filter) []*Tool {
	out := make([]*Tool, 0, len(c.Tools))
	for _, t := range c.Tools {
		if c.allowed(t, f) {
			out = append(out, t)
		}
	}
	return out
}

func csv(v string) []string {
	return strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' })
}

func truthy(v string) (bool, bool) {
	if v == "" {
		return false, false
	}
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on":
		return true, true
	}
	return false, true
}

// Describe renders a filter for logs.
func (f Filter) Describe() string {
	parts := []string{"toolsets=all"}
	if len(f.Toolsets) > 0 {
		parts[0] = "toolsets=" + strings.Join(f.Toolsets, ",")
	}
	if f.ReadOnly {
		parts = append(parts, "readonly")
	}
	if len(f.Include) > 0 {
		parts = append(parts, fmt.Sprintf("include=%d", len(f.Include)))
	}
	if len(f.Exclude) > 0 {
		parts = append(parts, fmt.Sprintf("exclude=%d", len(f.Exclude)))
	}
	return strings.Join(parts, " ")
}

// withQuery merges per-connection query parameters over the defaults. A
// connection can narrow but never widen a server that is read-only by env.
func (f Filter) withQuery(get func(string) string) Filter {
	toolsets := csv(get("toolsets"))
	if len(toolsets) == 0 {
		toolsets = csv(get("toolset"))
	}
	if len(toolsets) == 0 {
		toolsets = f.Toolsets
	}
	ro := get("readonly")
	if ro == "" {
		ro = get("read_only")
	}
	roOn, _ := truthy(ro)
	return Filter{
		Toolsets: toolsets,
		ReadOnly: f.ReadOnly || roOn,
		Include:  append(append([]string{}, f.Include...), csv(get("include"))...),
		Exclude:  append(append([]string{}, f.Exclude...), csv(get("exclude"))...),
		Always:   f.Always,
	}
}
