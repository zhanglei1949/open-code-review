// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package mcp

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/alibaba/open-code-review/internal/tool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBuiltinZGRouting(t *testing.T) {
	ctx := t.Context()
	impl := &mcp.Implementation{Name: "test", Version: "test"}
	srv := mcp.NewServer(impl, nil)
	for _, name := range []string{"zvec_grep_find_definition", "zvec_grep_search", "zvec_grep_callers", "zvec_grep_callees"} {
		srv.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			text := string(r.Params.Arguments)
			return &mcp.CallToolResult{IsError: strings.Contains(text, "missing-index"), Content: []mcp.Content{&mcp.TextContent{Text: r.Params.Name + " " + text}}}, nil
		})
	}
	a, b := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, a, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(impl, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := listAllTools(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{session: session, tools: tools}
	reg := tool.NewRegistry()
	root := t.TempDir()
	if err := client.RegisterZG(reg, root); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		remote     string
		args, want map[string]any
	}{
		{"semantic_search", "zvec_grep_search", map[string]any{"query": "configuration defaults"}, map[string]any{"query": "configuration defaults", "root": root, "autoUpdate": false}},
		{"find_definition", "zvec_grep_find_definition", map[string]any{"symbol": "Repo.get"}, map[string]any{"symbol": "Repo.get", "root": root}},
		{"caller", "zvec_grep_callers", map[string]any{"symbol": "run", "globs": `["*.go"]`}, map[string]any{"symbol": "run", "root": root, "globs": []any{"*.go"}}},
		{"callee", "zvec_grep_callees", map[string]any{"symbol": "run", "limit": 1}, map[string]any{"symbol": "run", "root": root, "limit": float64(1)}},
	} {
		p, ok := reg.Get(tc.name)
		if !ok || p.Tool() != tool.OfName(tc.name) {
			t.Fatalf("missing built-in %s", tc.name)
		}
		reply, err := p.Execute(ctx, tc.args)
		if err != nil {
			t.Fatal(err)
		}
		remote, raw, _ := strings.Cut(reply, " ")
		var got map[string]any
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatal(err)
		}
		if remote != tc.remote || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("got %s %v; want %s %v", remote, got, tc.remote, tc.want)
		}
		if _, err := p.Execute(ctx, map[string]any{"root": "other"}); err == nil {
			t.Fatal("model overrode root")
		}
	}
	p, _ := reg.Get("semantic_search")
	if _, err := p.Execute(ctx, map[string]any{"query": "missing-index"}); err == nil {
		t.Fatal("server error recorded as success")
	}
	for _, args := range []map[string]any{{"globs": "*.go"}, {"side": "old"}, {"autoUpdate": true}} {
		if _, err := p.Execute(ctx, args); err == nil {
			t.Errorf("accepted invalid arguments: %v", args)
		}
	}
	reg = tool.NewRegistry()
	client.tools = tools[:1]
	if err := client.RegisterZG(reg, root); err == nil {
		t.Fatal("partial toolset accepted")
	}
	if _, ok := reg.Get("find_definition"); ok {
		t.Fatal("partial registration")
	}
}
