// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package tool

import (
	"errors"
	"slices"
	"strconv"
	"strings"
)

// Keep native option order, clusters, and -- intact. The patched rg parser
// checks the resolved options and paths before opening search inputs.
func zgRGArgs(command string) ([]string, int, error) {
	words, limit, err := splitZGCommand(command)
	if err != nil {
		return nil, 0, err
	}
	if len(words) < 2 || words[0] != "rg" {
		return nil, 0, errors.New("expected one rg command with a pattern or --files")
	}
	return append([]string{"--rg", "--no-config"}, words[1:]...), limit, nil
}

// Let rg distinguish option values, patterns and paths before suggesting a fix.
func zgRGDiagnostic(argv []string, message string) string {
	const base = "rg: No such file or directory in the comparison base: "
	const current = "rg: checking "
	for line := range strings.SplitSeq(message, "\n") {
		if strings.HasPrefix(line, "rg: unrecognized flag --exclude-dir") {
			return message + "\nUse an exclusion glob such as -g '!vendor/**' with rg."
		}
		path, old := strings.CutPrefix(line, base)
		if old {
			path = strings.TrimSuffix(path, ". Use -g for globs.")
		} else {
			name, _, missing := strings.Cut(line, ": No such file or directory")
			if !missing || !strings.HasPrefix(name, current) {
				continue
			}
			path = strings.TrimPrefix(name, current)
		}
		if zgRGFlagAfterSeparator(argv, path) {
			return message + "\nrg stops parsing options at --. Move all flags and their values before --. Use ./ for literal paths starting with a dash.\nExample: rg -n -g '*.go' -- 'pattern' ."
		}
		if old {
			return message + "\nUse a path that exists on the old side or . to search from the root."
		}
		return message + "\nUse an existing repository-relative path or . to search from the root. Pass globs with -g.\nExample: rg -g '*.go' 'pattern' ."
	}
	return message
}

func zgRGFlagAfterSeparator(argv []string, path string) bool {
	i := slices.Index(argv, "--")
	if i < 0 || !strings.HasPrefix(path, "-") {
		return false
	}
	// Path checks strip ./ even when the caller explicitly named a literal file.
	args := argv[i+1:]
	return slices.Contains(args, path) && !slices.Contains(args, "./"+path)
}

func splitZGCommand(command string) ([]string, int, error) {
	if strings.ContainsAny(command, "\n\r\x00") {
		return nil, 0, errors.New("expected a single-line rg command")
	}
	var words []string
	var word strings.Builder
	var quote byte
	started := false
	flush := func() {
		if started {
			words = append(words, word.String())
			word.Reset()
			started = false
		}
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case c == '\\' && quote != '\'':
			if i+1 == len(command) {
				return nil, 0, errors.New("incomplete escape in rg command")
			}
			if quote == 0 || strings.ContainsRune("\\\"$`", rune(command[i+1])) {
				i++
				c = command[i]
			}
			started = true
			word.WriteByte(c)
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				word.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote = c
			started = true
		case c == ' ' || c == '\t':
			flush()
		case c == '|':
			flush()
			limit, err := zgHeadLimit(command[i+1:])
			return words, limit, err
		case !started && strings.HasPrefix(command[i:], "2>/dev/null"):
			// Accept the legacy suffix as syntax only. Never hide a CLI failure.
			tail := strings.TrimSpace(command[i+len("2>/dev/null"):])
			if tail == "" {
				return words, 0, nil
			}
			if !strings.HasPrefix(tail, "|") {
				return nil, 0, errors.New("unexpected arguments after 2>/dev/null")
			}
			limit, err := zgHeadLimit(tail[1:])
			return words, limit, err
		case strings.ContainsRune(";&<>`", rune(c)) || strings.HasPrefix(command[i:], "$("):
			return nil, 0, errors.New("shell operators are not supported. Send one rg search per tool call")
		default:
			started = true
			word.WriteByte(c)
		}
	}
	if quote != 0 {
		return nil, 0, errors.New("unterminated quote in rg command")
	}
	flush()
	return words, 0, nil
}

func zgHeadLimit(tail string) (int, error) {
	fields := strings.Fields(tail)
	if len(fields) > 0 && fields[0] == "head" {
		if len(fields) == 1 {
			return 10, nil
		}
		var count string
		if len(fields) == 2 && strings.HasPrefix(fields[1], "-") {
			count = fields[1][1:]
		} else if len(fields) == 3 && fields[1] == "-n" {
			count = fields[2]
		}
		if n, err := strconv.Atoi(count); err == nil && n > 0 {
			return min(n, zgMaxLines), nil
		}
	}
	return 0, errors.New("send one rg command per call. Only a trailing | head -N or | head -n N with a positive line count is supported")
}
