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
	"unicode/utf8"

	"github.com/alibaba/open-code-review/internal/llm"
	"github.com/alibaba/open-code-review/internal/tool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const zgRGMaxBytes = 32 * 1024

var zgTools = []tool.Tool{tool.ZGRipgrep, tool.FindDefinition}

type zgProvider struct {
	kind   tool.Tool
	root   string
	client *Client
}

func (c *Client) RegisterZG(reg *tool.Registry, root string) error {
	for _, kind := range zgTools {
		if !slices.ContainsFunc(c.Tools(), func(t *mcp.Tool) bool { return t.Name == kind.Name() }) {
			return fmt.Errorf("ZG did not provide %s", kind.Name())
		}
	}
	for _, kind := range zgTools {
		reg.Register(&zgProvider{kind: kind, root: root, client: c})
	}
	return nil
}

func (p *zgProvider) Tool() tool.Tool { return p.kind }

func (p *zgProvider) Execute(ctx context.Context, args map[string]any) (string, error) {
	allowed := []string{"symbol", "globs"}
	if p.kind == tool.ZGRipgrep {
		allowed = []string{"command"}
	}
	for name := range args {
		if !slices.Contains(allowed, name) {
			return "", fmt.Errorf("%s: unsupported argument %q", p.kind.Name(), name)
		}
	}
	params := make(map[string]any, len(args)+1)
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
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	reply, err := p.client.session.CallTool(ctx, &mcp.CallToolParams{Name: p.kind.Name(), Arguments: params})
	if err != nil {
		return "", fmt.Errorf("%s: %w", p.kind.Name(), err)
	}
	text := contentToText(reply.Content)
	if p.kind == tool.ZGRipgrep && len(text) > zgRGMaxBytes {
		const notice = "\n[Output truncated at 32 KiB. Narrow the path or pattern.]"
		end := zgRGMaxBytes - len(notice)
		for !utf8.RuneStart(text[end]) {
			end--
		}
		text = text[:end] + notice
	}
	if reply.IsError {
		return "", fmt.Errorf("%s: %s", p.kind.Name(), text)
	}
	return text, nil
}

func AvailableZGTools(defs []llm.ToolDef, reg *tool.Registry) []llm.ToolDef {
	return slices.DeleteFunc(defs, func(def llm.ToolDef) bool {
		name := def.Function.Name
		if !slices.Contains(zgTools, tool.OfName(name)) {
			return false
		}
		_, registered := reg.Get(name)
		return !registered
	})
}
