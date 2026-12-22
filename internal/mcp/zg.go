// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/alibaba/open-code-review/internal/llm"
	"github.com/alibaba/open-code-review/internal/tool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type zgProvider struct {
	kind   tool.Tool
	remote string
	root   string
	client *Client
}

func (c *Client) RegisterZG(reg *tool.Registry, root string) error {
	providers := []zgProvider{
		{kind: tool.FindDefinition, remote: "zvec_grep_find_definition", root: root, client: c},
		{kind: tool.SemanticSearch, remote: "zvec_grep_search", root: root, client: c},
		{kind: tool.Caller, remote: "zvec_grep_callers", root: root, client: c},
		{kind: tool.Callee, remote: "zvec_grep_callees", root: root, client: c},
	}
	for _, p := range providers {
		if !slices.ContainsFunc(c.Tools(), func(t *mcp.Tool) bool { return t.Name == p.remote }) {
			return fmt.Errorf("ZG agent toolset did not provide %s", p.remote)
		}
	}
	for i := range providers {
		reg.Register(&providers[i])
	}
	return nil
}

func (p *zgProvider) Tool() tool.Tool { return p.kind }

func (p *zgProvider) Execute(ctx context.Context, args map[string]any) (string, error) {
	allowed := []string{"symbol", "globs", "limit"}
	switch p.kind {
	case tool.FindDefinition:
		allowed = []string{"symbol", "globs"}
	case tool.SemanticSearch:
		allowed = []string{"query", "globs", "limit", "preview"}
	}
	for name := range args {
		if !slices.Contains(allowed, name) {
			return "", fmt.Errorf("%s: unsupported argument %q", p.kind.Name(), name)
		}
	}
	params := make(map[string]any, len(args)+2)
	maps.Copy(params, args)
	// Some model clients serialize array arguments as JSON strings.
	if raw, ok := params["globs"].(string); ok {
		var globs []string
		if err := json.Unmarshal([]byte(raw), &globs); err != nil || globs == nil {
			return "", fmt.Errorf("%s: globs must be an array of strings", p.kind.Name())
		}
		params["globs"] = globs
	}
	params["root"] = p.root
	if p.kind == tool.SemanticSearch {
		params["autoUpdate"] = false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	reply, err := p.client.session.CallTool(ctx, &mcp.CallToolParams{Name: p.remote, Arguments: params})
	if err != nil {
		return "", fmt.Errorf("%s: %w", p.remote, err)
	}
	text := contentToText(reply.Content)
	if reply.IsError {
		return "", fmt.Errorf("%s: %s", p.remote, text)
	}
	return text, nil
}

func AvailableZGTools(defs []llm.ToolDef, reg *tool.Registry) []llm.ToolDef {
	return slices.DeleteFunc(defs, func(def llm.ToolDef) bool {
		name := def.Function.Name
		switch tool.OfName(name) {
		case tool.FindDefinition, tool.SemanticSearch, tool.Caller, tool.Callee:
			_, ok := reg.Get(name)
			return !ok
		}
		return false
	})
}
