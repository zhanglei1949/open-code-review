// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package tool

import (
	"slices"
	"strings"
	"testing"
)

func TestZGSearchCommands(t *testing.T) {
	for _, tc := range []struct {
		command string
		args    []string
		limit   int
	}{
		{"rg -n -il 'tabview' tests --glob '*.xml' | head -20", []string{"-n", "-il", "tabview", "tests", "--glob", "*.xml"}, 20},
		{"rg -n scale tests -l|head -n 2", []string{"-n", "scale", "tests", "-l"}, 2},
		{"rg --files-with-matches lv_switch tests | head -999", []string{"--files-with-matches", "lv_switch", "tests"}, 200},
		{`rg -o --no-filename -g '*.xml' "a\\b|c\d" tests`, []string{"-o", "--no-filename", "-g", "*.xml", `a\b|c\d`, "tests"}, 0},
		{"rg --files -g '*.rs' | head", []string{"--files", "-g", "*.rs"}, 10},
		{"rg -nC3 -e 'a | b' -e foo tests", []string{"-nC3", "-e", "a | b", "-e", "foo", "tests"}, 0},
		{"rg -F -- '--pre' tests", []string{"-F", "--", "--pre", "tests"}, 0},
		{"rg -rn --crlf -j1 match tests 2>/dev/null | head -3", []string{"-rn", "--crlf", "-j1", "match", "tests"}, 3},
		{"rg --block-buffered -j0 match | head -1", []string{"--block-buffered", "-j0", "match"}, 1},
		{"rg -F 'a|head -5'", []string{"-F", "a|head -5"}, 0},
		{"rg -F '2>/dev/null'", []string{"-F", "2>/dev/null"}, 0},
	} {
		args, limit, err := zgRGArgs(tc.command)
		want := append([]string{"--rg", "--no-config"}, tc.args...)
		if err != nil || limit != tc.limit || !slices.Equal(args, want) {
			t.Errorf("%q: %v, limit=%d, err=%v", tc.command, args, limit, err)
		}
	}
}

func TestZGRGDiagnostic(t *testing.T) {
	for _, tc := range []struct{ command, diagnostic, hint string }{
		{"rg -- x -A 3", "rg: checking -A: No such file or directory (os error 2)", "before --"},
		{"rg -- x --glob '*.go'", "rg: No such file or directory in the comparison base: --glob. Use -g for globs.", "before --"},
		{"rg x src/*.go", "rg: checking src/*.go: No such file or directory (os error 2)", "Pass globs with -g"},
		{"rg x missing.go", "rg: No such file or directory in the comparison base: missing.go. Use -g for globs.", "old side"},
		{"rg x --exclude-dir vendor", "rg: unrecognized flag --exclude-dir", "-g '!vendor/**'"},
		{"rg x ./-g", "rg: checking -g: No such file or directory (os error 2)", "existing repository-relative path"},
		{"rg -- x ./-g", "rg: checking -g: No such file or directory (os error 2)", "existing repository-relative path"},
		{"rg -- '-g' ./-g", "rg: checking -g: No such file or directory (os error 2)", "existing repository-relative path"},
		{"rg -- x ./-g", "rg: No such file or directory in the comparison base: -g. Use -g for globs.", "old side"},
		{"rg --debug -- x -i", "DEBUG|rg|config\nrg: checking -i: No such file or directory (os error 2)", "before --"},
		{"rg --trace -- x -g '*.py'", "TRACE|rg|config\nrg: No such file or directory in the comparison base: -g. Use -g for globs.\nTRACE|rg|done", "before --"},
		{"rg x --exclude-dir vendor", "warning: ignore file\nrg: unrecognized flag --exclude-dir", "-g '!vendor/**'"},
		{"rg --debug x missing", "DEBUG|rg|No such file or directory\nrg: checking missing: Permission denied (os error 13)", ""},
		{"rg -- '(' .", "rg: regex parse error", ""},
		{"rg x --follow", "rg: OCR does not allow --follow", ""},
	} {
		argv, _, err := zgRGArgs(tc.command)
		if err != nil {
			t.Fatal(err)
		}
		got := zgRGDiagnostic(argv, tc.diagnostic)
		if !strings.HasPrefix(got, tc.diagnostic) || !strings.Contains(got, tc.hint) || (tc.hint == "" && got != tc.diagnostic) {
			t.Errorf("%q: unexpected diagnostic %q", tc.command, got)
		}
	}
}

func TestZGRejectsShellCommands(t *testing.T) {
	for _, command := range []string{
		"rg", "grep needle", "rg 'broken", "rg needle; rg other",
		"rg x && pwd", "rg $(pwd)", "rg x | sort | head -4", "rg x | head -0",
		"rg x | head\n-4", "rg x | head -4; pwd", "rg x >file",
		"rg x 2>/dev/null && pwd", "rg x 2>/dev/null | sort",
	} {
		if _, _, err := zgRGArgs(command); err == nil {
			t.Errorf("accepted %q", command)
		}
	}
}
