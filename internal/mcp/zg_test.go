// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package mcp

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/alibaba/open-code-review/internal/tool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBuiltinZGRouting(t *testing.T) {
	ctx := t.Context()
	impl := &mcp.Implementation{Name: "test", Version: "test"}
	srv := mcp.NewServer(impl, nil)
	for _, name := range []string{
		"zvec_grep_rg", "zvec_grep_find_definition", "zvec_grep_search",
		"zvec_grep_callers", "zvec_grep_callees", "zvec_grep_index",
	} {
		srv.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			text := string(r.Params.Arguments)
			if strings.Contains(text, "large-output") {
				text = strings.Repeat("\u754c", zgRGMaxBytes)
			} else {
				text = r.Params.Name + " " + text
			}
			return &mcp.CallToolResult{
				IsError: strings.Contains(text, "invalid-pattern"),
				Content: []mcp.Content{&mcp.TextContent{Text: text}},
			}, nil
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
	for _, remote := range tools {
		_, registered := reg.Get(remote.Name)
		if registered != (remote.Name == "zvec_grep_rg" || remote.Name == "zvec_grep_find_definition") {
			t.Fatalf("unexpected registration for %s: %t", remote.Name, registered)
		}
	}
	for _, tc := range []struct {
		name       string
		args, want map[string]any
	}{
		{"zvec_grep_rg", map[string]any{"command": "rg -n target"}, map[string]any{"command": "rg -n target", "root": root}},
		{"zvec_grep_find_definition", map[string]any{"symbol": "Repo.get"}, map[string]any{"symbol": "Repo.get", "root": root}},
		{"zvec_grep_find_definition", map[string]any{"symbol": "run", "globs": `["*.go"]`}, map[string]any{"symbol": "run", "root": root, "globs": []any{"*.go"}}},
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
		if remote != tc.name || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("got %s %v; want %s %v", remote, got, tc.name, tc.want)
		}
		if _, err := p.Execute(ctx, map[string]any{"root": "other"}); err == nil {
			t.Fatal("model overrode root")
		}
	}
	p, _ := reg.Get("zvec_grep_rg")
	large, err := p.Execute(ctx, map[string]any{"command": "rg large-output"})
	if err != nil || len(large) > zgRGMaxBytes || !utf8.ValidString(large) || !strings.Contains(large, "Output truncated") {
		t.Fatalf("invalid bounded rg result: bytes=%d, error=%v", len(large), err)
	}
	if _, err := p.Execute(ctx, map[string]any{"command": "rg invalid-pattern"}); err == nil {
		t.Fatal("server error recorded as success")
	}
	if _, err := p.Execute(ctx, map[string]any{"command": "rg target", "globs": []string{"*.go"}}); err == nil {
		t.Fatal("rg accepted globs outside command")
	}
	p, _ = reg.Get("zvec_grep_find_definition")
	for _, args := range []map[string]any{{"globs": "*.go"}, {"side": "old"}, {"limit": 1}, {"command": "rg target"}} {
		if _, err := p.Execute(ctx, args); err == nil {
			t.Errorf("accepted invalid arguments: %v", args)
		}
	}
	reg = tool.NewRegistry()
	client.tools = []*mcp.Tool{{Name: "zvec_grep_rg"}}
	if err := client.RegisterZG(reg, root); err == nil {
		t.Fatal("partial toolset accepted")
	}
	if _, ok := reg.Get("zvec_grep_rg"); ok {
		t.Fatal("partial registration")
	}
}
