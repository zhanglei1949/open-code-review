// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/alibaba/open-code-review/internal/gitcmd"
	"github.com/alibaba/open-code-review/internal/mcp"
	"github.com/alibaba/open-code-review/internal/tool"
)

func TestUnpackZG(t *testing.T) {
	dir := t.TempDir()
	files := fstest.MapFS{
		"zg-payload-linux-amd64/zg":                         {Data: []byte("executable")},
		"zg-payload-linux-amd64/libzvec_c_api.so":           {Data: []byte("native library")},
		"zg-payload-linux-amd64/licenses/zvec-grep-LICENSE": {Data: []byte("license")},
	}
	if err := unpackZG(zgBundle{files: files, root: "zg-payload-linux-amd64"}, dir); err != nil {
		t.Fatal(err)
	}
	bin, err := os.Stat(filepath.Join(dir, "zg"))
	if err != nil {
		t.Fatal(err)
	}
	if bin.Mode().Perm() != 0700 {
		t.Fatalf("ZG executable mode = %o", bin.Mode().Perm())
	}
	library, err := os.ReadFile(filepath.Join(dir, "libzvec_c_api.so"))
	if err != nil || string(library) != "native library" {
		t.Fatalf("embedded library = %q, error = %v", library, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "licenses", "zvec-grep-LICENSE"))
	if err != nil || string(got) != "license" {
		t.Fatalf("embedded license = %q, error = %v", got, err)
	}
}

func TestZGCheckoutAndAvailability(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	git := gitcmd.New(1)
	if _, err := git.Run(ctx, dir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "-qm", "first", "--allow-empty"); err != nil {
		t.Fatal(err)
	}
	rev, err := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	reader := &tool.FileReader{RepoDir: dir, Mode: tool.ModeCommit, Ref: strings.TrimSpace(rev), Runner: git}
	if err := checkZGCheckout(ctx, reader); err != nil {
		t.Fatal(err)
	}
	storage := filepath.Join(dir, ".zvec-grep")
	if err := os.Mkdir(storage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, "manifest.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkZGCheckout(ctx, reader); err != nil {
		t.Fatalf("untracked ZG storage blocked review: %v", err)
	}
	reader.Ref = "different"
	if err := checkZGCheckout(ctx, reader); err == nil {
		t.Fatal("wrong revision accepted")
	}
	reader.Ref = strings.TrimSpace(rev)
	if err := os.WriteFile(filepath.Join(dir, "untracked"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkZGCheckout(ctx, reader); err == nil {
		t.Fatal("dirty snapshot accepted")
	}
	reader.Mode = tool.ModeWorkspace
	if err := checkZGCheckout(ctx, reader); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OCR_ZG_BINARY", "")
	reg := tool.NewRegistry()
	if c, err := startZG(ctx, reader, reg); err != nil || c != nil {
		t.Fatalf("disabled backend: started=%t, error=%v", c != nil, err)
	}
	defs, err := loadToolDefs([]string{"file_read", "zvec_grep_rg", "zvec_grep_find_definition"})
	if err != nil {
		t.Fatal(err)
	}
	if got := mcp.AvailableZGTools(defs, reg); len(got) != 1 || got[0].Function.Name != "file_read" {
		t.Fatalf("offered unavailable tools: %v", got)
	}
}
