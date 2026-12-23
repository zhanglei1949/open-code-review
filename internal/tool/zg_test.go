// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package tool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestZGCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX CLI fixture")
	}
	ctx := t.Context()
	root, home := t.TempDir(), t.TempDir()
	bin := filepath.Join(home, "zg")
	t.Setenv("OCR_LLM_TOKEN", "private")
	t.Setenv("RIPGREP_CONFIG_PATH", "unexpected")
	t.Setenv("OCR_ZG_HEAD", "unexpected")
	script := `#!/bin/sh
set -eu
test "$OCR_ZG_SOURCE_ONLY" = 1
test "$OCR_ZG_ROOT" = "$(pwd -P)"
test "$ZVEC_GREP_HOME" = "$HOME/runtime"
test -z "${OCR_LLM_TOKEN-}${RIPGREP_CONFIG_PATH-}"
test -f ./target.rs
case "$1" in
--version) echo "0.3.1+ocr-cli-v4" ;;
--rg)
    case " $* " in
    *" missing "*) echo "DEBUG config" >&2; exit 1 ;;
    *" broken "*) echo "invalid pattern" >&2; exit 2 ;;
    *" stream "*) test "$OCR_ZG_HEAD" = 1; printf 'first\nsecond\n'; exec /bin/sleep 30 ;;
    *" warning "*) echo "rg: ignore warning" >&2; printf 'first\nsecond\n'; exec /bin/sleep 30 ;;
    *" partial "*) echo "read error" >&2; printf 'first\n'; exit 2 ;;
    *" silent "*) exit 2 ;;
    *) test -z "${OCR_ZG_HEAD-}"; printf '%s\n' "$@" ;;
    esac ;;
--find-definition) printf '%s\n' "$@" ;;
*) exit 3 ;;
esac
`
	if err := os.WriteFile(filepath.Join(root, "target.rs"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 0.3.1+ocr-cli-v3\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := RegisterZG(ctx, reg, bin, root, home, nil); err == nil || len(reg.providers) != 0 {
		t.Fatal("outdated CLI policy accepted")
	}
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	access, err := NewComparisonCodeAccess(FileReader{Mode: ModeCommit, Ref: "new"}, FileReader{Mode: ModeEmpty})
	if err != nil {
		t.Fatal(err)
	}
	if err := RegisterZG(ctx, reg, bin, root, home, access); err != nil {
		t.Fatal(err)
	}
	if ZGSupportsSides(reg) {
		t.Fatal("v4 cannot read historical definitions")
	}
	rg, ok := reg.Get("zvec_grep_rg")
	def, found := reg.Get("zvec_grep_find_definition")
	if !ok || !found || len(reg.providers) != 2 {
		t.Fatalf("unexpected providers: %v", reg.providers)
	}
	if _, err := rg.Execute(ctx, map[string]any{"command": "rg target", "side": "old"}); err == nil {
		t.Fatal("v4 accepted an old-side query")
	}
	got, err := rg.Execute(ctx, map[string]any{"command": "rg -il 'two words' target.rs"})
	if err != nil || !strings.HasPrefix(got, "--rg\n") || !strings.HasSuffix(got, "-il\ntwo words\ntarget.rs\n") {
		t.Fatalf("rg: %q, %v", got, err)
	}
	for _, globs := range []any{[]string{"*.rs", "!vendor/**"}, `["*.rs","!vendor/**"]`} {
		got, err = def.Execute(ctx, map[string]any{"symbol": "target", "globs": globs})
		if err != nil || got != "--find-definition\n--mode\ndirect\n--glob=*.rs\n--glob=!vendor/**\n--\ntarget\n.\n" {
			t.Fatalf("definition: %q, %v", got, err)
		}
	}
	if got, err := rg.Execute(ctx, map[string]any{"command": "rg missing"}); err != nil || got != "No matches." {
		t.Fatalf("no match: %q, %v", got, err)
	}
	if _, err := rg.Execute(ctx, map[string]any{"command": "rg broken"}); err == nil || !strings.Contains(err.Error(), "invalid pattern") {
		t.Fatalf("expected search error, got %v", err)
	}
	if _, err := rg.Execute(ctx, map[string]any{"command": "rg target", "root": ".."}); err == nil {
		t.Fatal("accepted root override")
	}
	short, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	got, err = rg.Execute(short, map[string]any{"command": "rg stream | head -1"})
	if err != nil || !strings.HasPrefix(got, "first\n[Output limit reached") || strings.Contains(got, "second") {
		t.Fatalf("stream was not stopped at head: %q, %v", got, err)
	}
	got, err = rg.Execute(short, map[string]any{"command": "rg --debug warning | head -1"})
	if err != nil || !strings.HasPrefix(got, "first\n[Output limit reached") || strings.Contains(got, "second") {
		t.Fatalf("non-fatal diagnostic discarded matches: %q, %v", got, err)
	}
	if _, err := rg.Execute(short, map[string]any{"command": "rg --no-messages silent | head -1"}); err == nil {
		t.Fatal("silent search error reported as success")
	}
	if _, err := rg.Execute(short, map[string]any{"command": "rg partial | head -2"}); err == nil || !strings.Contains(err.Error(), "read error") {
		t.Fatalf("lost diagnostic before head: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := rg.Execute(canceled, map[string]any{"command": "rg target"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

func TestZGEmptyComparison(t *testing.T) {
	access, err := NewComparisonCodeAccess(FileReader{Mode: ModeCommit, Ref: "new"}, FileReader{Mode: ModeEmpty})
	if err != nil {
		t.Fatal(err)
	}
	for kind, args := range map[Tool]map[string]any{
		ZGRipgrep:      {"command": "rg test", "side": "old"},
		FindDefinition: {"symbol": "test", "side": "old"},
	} {
		p := zgProvider{kind: kind, access: access}
		got, err := p.Execute(t.Context(), args)
		if err != nil || got != "SIDE: old\nSOURCE: empty-tree\nNo matches." || args["side"] != "old" {
			t.Fatalf("%s: %q, %v, args %v", kind.Name(), got, err, args)
		}
	}
}

func TestZGDefinitionArgs(t *testing.T) {
	for _, args := range []map[string]any{
		{}, {"symbol": ""}, {"symbol": "foo", "root": ".."}, {"symbol": "foo", "globs": "*.rs"},
		{"symbol": "foo", "globs": []string{""}}, {"symbol": "foo", "globs": []int{42}},
	} {
		if _, err := zgDefinitionArgs(args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	got, err := zgDefinitionArgs(map[string]any{"symbol": "--index"})
	if err != nil || !slices.Equal(got, []string{"--find-definition", "--mode", "direct", "--", "--index", "."}) {
		t.Fatalf("symbol must be a literal operand: %v, %v", got, err)
	}
}

func TestZGOutput(t *testing.T) {
	stops := 0
	stop := func() error { stops++; return nil }
	out := zgOutput{lines: 2, stop: stop}
	out.Write([]byte("a\nb"))
	if stops != 0 || out.text() != "a\nb" {
		t.Fatal("stopped before second line")
	}
	out.Write([]byte("\nc\n"))
	out.Write([]byte("ignored"))
	if got := out.text(); stops != 1 || !strings.HasPrefix(got, "a\nb\n[Output limit reached") {
		t.Fatalf("head: %q, stops=%d", got, stops)
	}
	large := zgOutput{lines: zgMaxLines, stop: stop}
	data := []byte(strings.Repeat("\u20ac", zgMaxBytes))
	for _, chunk := range [][]byte{data[:100], data[100:]} {
		if n, err := large.Write(chunk); err != nil || n != len(chunk) {
			t.Fatal(n, err)
		}
	}
	got := large.text()
	if stops != 2 || len(got) > zgMaxBytes || !utf8.ValidString(got) || !strings.Contains(got, "Output limit reached") {
		t.Fatalf("invalid truncated output (%d bytes)", len(got))
	}
}
