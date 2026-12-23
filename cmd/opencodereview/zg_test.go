// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/alibaba/open-code-review/internal/gitcmd"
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
	if err := os.WriteFile(filepath.Join(dir, "live.rs"), []byte("fn target() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "add", "live.rs"); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(ctx, dir, "-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "-qm", "first"); err != nil {
		t.Fatal(err)
	}
	rev, err := git.Run(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	reader := &tool.FileReader{RepoDir: dir, Mode: tool.ModeCommit, Ref: strings.TrimSpace(rev), Runner: git}
	if root, err := zgCheckout(ctx, reader, t.TempDir()); err != nil || root != dir {
		t.Fatalf("clean checkout: %q, %v", root, err)
	}
	storage := filepath.Join(dir, ".zvec-grep")
	if err := os.Mkdir(storage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, "manifest.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := zgCheckout(ctx, reader, t.TempDir()); err != nil {
		t.Fatalf("untracked ZG storage blocked review: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "info", "exclude"), []byte("ignored.rs\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ignored := filepath.Join(dir, "ignored.rs")
	if err := os.WriteFile(ignored, []byte("fn stale() {}"), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := zgCheckout(ctx, reader, t.TempDir())
	if err != nil || root == dir {
		t.Fatalf("expected isolated TARGET: %q, %v", root, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "live.rs")); err != nil || string(data) != "fn target() {}" {
		t.Fatalf("exported source: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(root, "ignored.rs")); !os.IsNotExist(err) {
		t.Fatalf("ignored file in TARGET: %v", err)
	}
	if _, err := os.Stat(ignored); err != nil {
		t.Fatal(err)
	}
	reader.Ref = "different"
	if _, err := zgCheckout(ctx, reader, t.TempDir()); err == nil {
		t.Fatal("wrong revision accepted")
	}
	reader.Ref = strings.TrimSpace(rev)
	if err := os.WriteFile(filepath.Join(dir, "untracked"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := zgCheckout(ctx, reader, t.TempDir()); err == nil {
		t.Fatal("dirty snapshot accepted")
	}
	reader.Mode = tool.ModeWorkspace
	if _, err := zgCheckout(ctx, reader, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OCR_ZG_BINARY", "")
	reg := tool.NewRegistry()
	if c, err := startZG(ctx, reader, nil, reg); err != nil || c != nil {
		t.Fatalf("disabled backend: started=%t, error=%v", c != nil, err)
	}
	defs, err := loadToolDefs([]string{"file_read", "zvec_grep_rg", "zvec_grep_find_definition"})
	if err != nil {
		t.Fatal(err)
	}
	if got := tool.AvailableZGTools(defs, reg); len(got) != 1 || got[0].Function.Name != "file_read" {
		t.Fatalf("offered unavailable tools: %v", got)
	}
}

func TestZGCheckoutSpecialIndex(t *testing.T) {
	for _, scenario := range []string{"assume-unchanged", "skip-worktree", "sparse", "submodule"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, dir := t.Context(), initTestGitRepo(t)
			runner := gitcmd.New(1)
			git := func(args ...string) string {
				t.Helper()
				out, err := runner.Run(ctx, dir, args...)
				if err != nil {
					t.Fatalf("git %v: %v, %s", args, err, out)
				}
				return strings.TrimSpace(out)
			}
			if err := os.Mkdir(filepath.Join(dir, "lib"), 0700); err != nil {
				t.Fatal(err)
			}
			const file = "lib/live.rs"
			path := filepath.Join(dir, file)
			if err := os.WriteFile(path, []byte("fn target() {}"), 0600); err != nil {
				t.Fatal(err)
			}
			git("add", file)
			if scenario == "submodule" {
				git("clone", "-q", "--local", ".", "dep")
				git("update-index", "--add", "--cacheinfo", "160000,"+git("rev-parse", "HEAD")+",dep")
			}
			git("commit", "-qm", "target")
			ref := git("rev-parse", "HEAD")
			switch scenario {
			case "assume-unchanged", "skip-worktree":
				git("update-index", "--"+scenario, file)
				if err := os.WriteFile(path, []byte("fn stale() {}"), 0600); err != nil {
					t.Fatal(err)
				}
			case "sparse":
				git("sparse-checkout", "set", "--cone", "--sparse-index", "src")
			}
			before := git("ls-files", "--stage", "--sparse", "-v")
			reader := &tool.FileReader{RepoDir: dir, Mode: tool.ModeCommit, Ref: ref, Runner: runner}
			root, err := zgCheckout(ctx, reader, t.TempDir())
			if err != nil || root == dir {
				t.Fatalf("expected private TARGET, got %q, %v", root, err)
			}
			if data, err := os.ReadFile(filepath.Join(root, file)); err != nil || string(data) != "fn target() {}" {
				t.Fatalf("exported file: %q, %v", data, err)
			}
			if _, err := os.Stat(filepath.Join(root, "dep", "README.md")); !os.IsNotExist(err) {
				t.Fatalf("submodule content in TARGET: %v", err)
			}
			if git("ls-files", "--stage", "--sparse", "-v") != before {
				t.Fatal("checkout index changed")
			}
		})
	}
}

func TestEmbeddedZGPolicy(t *testing.T) {
	if bundledZG == nil {
		t.Skip("requires an embedded ZG payload (-tags zg_embedded)")
	}
	ctx := t.Context()
	home, parent := t.TempDir(), t.TempDir()
	root := filepath.Join(parent, "repo")
	if err := os.MkdirAll(filepath.Join(root, "src"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		".ignore":             "live.rs\n",
		"repo/.gitignore":     "ignored.rs\n",
		"repo/src/live.rs":    "fn target() {} // --pre\n",
		"repo/src/ignored.rs": "fn target() {}\n",
	} {
		if err := os.WriteFile(filepath.Join(parent, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(parent, filepath.Join(root, "outside")); err != nil {
		t.Fatal(err)
	}
	if err := unpackZG(*bundledZG, home); err != nil {
		t.Fatal(err)
	}
	reg := tool.NewRegistry()
	if err := tool.RegisterZG(ctx, reg, filepath.Join(home, "zg"), root, home, nil); err != nil {
		t.Fatal(err)
	}
	rg, ok := reg.Get("zvec_grep_rg")
	if !ok {
		t.Fatal("rg not registered")
	}
	for command, want := range map[string]string{
		"rg --debug target src | head -1":                              "fn target()",
		"rg --trace missing src | head -1":                             "No matches.",
		"rg -il TARGET src":                                            "src/live.rs",
		"rg -F -- '--pre' src":                                         "fn target()",
		"rg -rn target src/live.rs":                                    "fn n()",
		"rg --regex-size-limit 100M --dfa-size-limit=1000M target src": "fn target()",
		"rg --block-buffered -j99 target src | head -1":                "fn target()",
	} {
		got, err := rg.Execute(ctx, map[string]any{"command": command})
		if err != nil || !strings.Contains(got, want) || strings.Contains(got, "ignored.rs") {
			t.Errorf("%s: %q, %v", command, got, err)
		}
	}
	t.Run("read failure before a later match", func(t *testing.T) {
		denied := filepath.Join(root, "denied.rs")
		if err := os.WriteFile(denied, []byte("target"), 0000); err != nil {
			t.Fatal(err)
		}
		if _, err := os.ReadFile(denied); err == nil {
			t.Skip("current user can read mode 0000 files")
		} else if !os.IsPermission(err) {
			t.Fatal(err)
		}
		for _, command := range []string{
			"rg target denied.rs src/live.rs | head -1",
			"rg --no-messages target denied.rs src/live.rs | head -1",
		} {
			if got, err := rg.Execute(t.Context(), map[string]any{"command": command}); err == nil || !strings.Contains(err.Error(), "exit status 2") {
				t.Errorf("%s: expected search error before the match, got %q, %v", command, got, err)
			}
		}
	})
	for _, command := range []string{
		"rg --pre=cat x", "rg -z x", "rg --hostname-bin=cat x", "rg --rev HEAD x",
		"rg -iL x", "rg -ifsrc/live.rs", "rg --ignore-file=src/live.rs x", "rg --in0=src/live.rs x",
		"rg --regex-size-limit=101M x", "rg --dfa-size-limit 1001M x | head -1", "rg -j99 x",
		"rg -e x ../", "rg --files /", "rg x .git", "rg x .zvec-grep", "rg x outside/repo",
	} {
		if got, err := rg.Execute(ctx, map[string]any{"command": command}); err == nil || !strings.Contains(err.Error(), "OCR") {
			t.Errorf("%s: expected OCR policy rejection, got %q, %v", command, got, err)
		}
	}
}

func TestZGComparisonSides(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX CLI fixture")
	}
	ctx := t.Context()
	repo := initResumeRepo(t)
	commitFile(t, repo, "deleted.go", "package old\n", "base")
	base := revParse(t, repo, "HEAD")
	commitFile(t, repo, "deleted.go", "package unrelated\n", "advance from")
	from := revParse(t, repo, "HEAD")
	gitIn(t, repo, "checkout", "-q", "--detach", base)
	gitIn(t, repo, "rm", "deleted.go")
	commitFile(t, repo, ".gitignore", "ignored\n", "remove old file")
	// Force a private export for new, so reusing its directory for old would fail.
	if err := os.WriteFile(filepath.Join(repo, "ignored"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	setup, err := prepareReviewCodeTools(ctx, analysisTestContext(t, repo), reviewOptions{from: from, to: "HEAD"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "zg")
	script := `#!/bin/sh
set -eu
if [ "$1" = --version ]; then echo 0.3.1+ocr-cli-v6; exit; fi
test "$OCR_ZG_SOURCE_ONLY" = 1
test "$OCR_ZG_ROOT" = "$(pwd -P)"
if [ -n "${OCR_ZG_REVISION-}" ]; then
    test "$2" = --rev && test "$3" = "$OCR_ZG_REVISION" || exit 2
    if [ "$1" = --find-definition ]; then echo "[commit $3]"; fi
    git show "$3:deleted.go"
else
    test ! -e .git
    test ! -e deleted.go
fi
printf '%s\n' "$@"
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OCR_ZG_BINARY", bin)
	t.Setenv("OCR_ZG_REVISION", from)
	reg := tool.NewRegistry()
	closeZG, err := startZG(ctx, setup.reader, setup.access, reg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeZG()
	if !tool.ZGSupportsSides(reg) {
		t.Fatal("missing comparison support")
	}
	prefix := "SIDE: old\nREVISION: " + base + "\npackage old\n"
	for _, tc := range []struct {
		name       string
		args       map[string]any
		flag, rest string
	}{
		{"zvec_grep_rg", map[string]any{"command": "rg -n old deleted.go"}, "--rg", "--no-config\n-n\nold\ndeleted.go\n"},
		{"zvec_grep_find_definition", map[string]any{"symbol": "--rev", "globs": []string{"*.go"}}, "--find-definition", "--preview\nnone\n--mode\ndirect\n--glob=*.go\n--\n--rev\n.\n"},
	} {
		p, _ := reg.Get(tc.name)
		for _, side := range []string{"old", "new", "", "old"} {
			want := tc.flag + "\n" + tc.rest
			tc.args["side"] = side
			if side == "old" {
				want = prefix + tc.flag + "\n--rev\n" + base + "\n" + tc.rest
			} else if side == "" {
				delete(tc.args, "side")
			}
			got, err := p.Execute(ctx, tc.args)
			if err != nil || got != want {
				t.Fatalf("%s %q: %q, want %q, err %v", tc.name, side, got, want, err)
			}
		}
		tc.args["side"] = "base"
		if _, err := p.Execute(ctx, tc.args); err == nil {
			t.Fatal("accepted invalid side")
		}
		tc.args["side"] = "old"
		tc.args["rev"] = from
		if _, err := p.Execute(ctx, tc.args); err == nil {
			t.Fatal("accepted model revision")
		}
	}
}

func TestEmbeddedZGComparison(t *testing.T) {
	if bundledZG == nil {
		t.Skip("requires an embedded ZG payload")
	}
	repo := initResumeRepo(t)
	for i := range 129 {
		path := filepath.Join(repo, fmt.Sprintf("candidate%d.py", i))
		if err := os.WriteFile(path, []byte("# CandidateOnly\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	commitFile(t, repo, "gone.go", "package main\nfunc OldOnly() {}\n", "base")
	base := revParse(t, repo, "HEAD")
	gitIn(t, repo, "rm", "gone.go")
	gitIn(t, repo, "commit", "-qm", "delete")
	ctx := t.Context()
	setup, err := prepareReviewCodeTools(ctx, analysisTestContext(t, repo), reviewOptions{commit: "HEAD"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := unpackZG(*bundledZG, home); err != nil {
		t.Fatal(err)
	}
	reg := tool.NewRegistry()
	if err := tool.RegisterZG(ctx, reg, filepath.Join(home, "zg"), repo, home, setup.access); err != nil {
		t.Fatal(err)
	}
	if !tool.ZGSupportsSides(reg) {
		t.Fatal("embedded ZG must support --find-definition --rev")
	}
	for name, args := range map[string]map[string]any{
		"zvec_grep_rg":              {"command": "rg -n OldOnly gone.go", "side": "old"},
		"zvec_grep_find_definition": {"symbol": "OldOnly", "side": "old"},
	} {
		p, _ := reg.Get(name)
		got, err := p.Execute(ctx, args)
		if err != nil || !strings.HasPrefix(got, "SIDE: old\nREVISION: "+base+"\n") || !strings.Contains(got, "gone.go") || !strings.Contains(got, "OldOnly") {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	rg, _ := reg.Get("zvec_grep_rg")
	fd, _ := reg.Get("zvec_grep_find_definition")
	for _, side := range []string{"new", "old"} {
		prefix := ""
		if side == "old" {
			prefix = "SIDE: old\nREVISION: " + base + "\n"
		}
		for command, want := range map[string]string{
			"rg -iq candidateonly candidate0.py": "Match found.",
			"rg --quiet Absent candidate0.py":    "No matches.",
			"rg -g '*.py' -- '-g' .":             "No matches.",
		} {
			got, err := rg.Execute(ctx, map[string]any{"side": side, "command": command})
			if err != nil || got != prefix+want {
				t.Errorf("%s %q: %q, %v", side, command, got, err)
			}
		}
		for _, command := range []string{"rg -- CandidateOnly -g '*.py'", "rg -- CandidateOnly --glob '*.py'"} {
			got, err := rg.Execute(ctx, map[string]any{"side": side, "command": command})
			if err == nil || !strings.Contains(err.Error(), "exit status 2") || !strings.Contains(err.Error(), "Move all flags and their values before --") {
				t.Errorf("%s %q: expected option ordering hint, got %q, %v", side, command, got, err)
			}
		}
		for _, command := range []string{
			"rg --files missing.py", "rg CandidateOnly *.py", "rg -m0 x missing.py",
			"rg -q CandidateOnly candidate0.py missing.py",
			"rg CandidateOnly candidate0.py missing.py | head -1",
		} {
			got, err := rg.Execute(ctx, map[string]any{"side": side, "command": command})
			if err == nil || !strings.Contains(err.Error(), "exit status 2") || !strings.Contains(err.Error(), ".py") {
				t.Errorf("%s %q: expected path error, got %q, %v", side, command, got, err)
			}
		}
		args := map[string]any{"symbol": "CandidateOnly", "side": side}
		got, err := fd.Execute(ctx, args)
		if err != nil || !strings.Contains(got, "scan incomplete") || !strings.Contains(got, "zvec_grep_rg") || strings.Contains(got, "No matches.") || strings.Contains(got, "index") {
			t.Errorf("%s incomplete scan: %q, %v", side, got, err)
		}
		args["globs"] = []string{"candidate0.py"}
		got, err = fd.Execute(ctx, args)
		if err != nil || strings.TrimSpace(got) != prefix+"No matches." {
			t.Errorf("%s complete scan: %q, %v", side, got, err)
		}
	}
	files, err := rg.Execute(ctx, map[string]any{"command": "rg --files gone.go", "side": "old"})
	if err != nil || files != "SIDE: old\nREVISION: "+base+"\ngone.go\n" {
		t.Errorf("expected a repository-relative old path: %q, %v", files, err)
	}
	for _, command := range []string{"rg --rev HEAD OldOnly", "rg --rev=HEAD OldOnly", "rg OldOnly ../", "rg OldOnly .git"} {
		if got, err := rg.Execute(ctx, map[string]any{"command": command, "side": "old"}); err == nil {
			t.Errorf("accepted %q: %q", command, got)
		}
	}
}
