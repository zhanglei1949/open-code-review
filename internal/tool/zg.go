// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alibaba/open-code-review/internal/llm"
	"github.com/alibaba/open-code-review/internal/pathutil"
)

const (
	zgMaxBytes = 32 * 1024
	zgMaxLines = 200
)

type zgProvider struct {
	kind      Tool
	bin, root string
	env       []string
	access    *CodeAccess
}

func RegisterZG(ctx context.Context, reg *Registry, bin, root, home string, access *CodeAccess) error {
	root, err := pathutil.CanonicalPath(root)
	if err != nil {
		return fmt.Errorf("resolve ZG checkout: %w", err)
	}
	bin, err = exec.LookPath(bin)
	if err != nil {
		return err
	}
	bin, err = filepath.Abs(bin)
	if err != nil {
		return err
	}
	p := zgProvider{bin: bin, root: root, env: []string{
		"HOME=" + home,
		"ZVEC_GREP_HOME=" + filepath.Join(home, "runtime"),
		"OCR_ZG_SOURCE_ONLY=1",
	}}
	// Stock ZG accepts --mode direct but can still read an existing index.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	version, err := p.run(ctx, []string{"--version"}, 0)
	if err != nil {
		return fmt.Errorf("check ZG CLI: %w", err)
	}
	version = strings.TrimSpace(version)
	switch {
	case strings.HasSuffix(version, "+ocr-cli-v6"), strings.HasSuffix(version, "+ocr-cli-v5"):
		p.access = access
	case strings.HasSuffix(version, "+ocr-cli-v4"):
		// Existing v4 evaluation binaries support only the checked-out source.
	default:
		return errors.New("ZG requires OCR's CLI v4, v5 or v6 patch for source-only searches and argument validation")
	}
	for _, kind := range []Tool{ZGRipgrep, FindDefinition} {
		p.kind = kind
		reg.Register(p)
	}
	return nil
}

func ZGSupportsSides(reg *Registry) bool {
	provider, _ := reg.Get(ZGRipgrep.Name())
	p, ok := provider.(zgProvider)
	return ok && p.access != nil
}

func AvailableZGTools(defs []llm.ToolDef, reg *Registry) []llm.ToolDef {
	return slices.DeleteFunc(defs, func(def llm.ToolDef) bool {
		name := def.Function.Name
		if name != ZGRipgrep.Name() && name != FindDefinition.Name() {
			return false
		}
		_, registered := reg.Get(name)
		return !registered
	})
}

func (p zgProvider) Tool() Tool { return p.kind }

func (p zgProvider) Execute(ctx context.Context, args map[string]any) (string, error) {
	return p.access.execute(ctx, args, nil, func(reader *FileReader) (string, error) {
		side, supplied := args["side"]
		if supplied {
			args = maps.Clone(args)
			delete(args, "side")
		}
		var argv []string
		var err error
		var head int
		if p.kind == ZGRipgrep {
			command, ok := args["command"].(string)
			if !ok || len(args) != 1 || utf8.RuneCountInString(command) > 4000 {
				return "", errors.New("expected only an rg command of up to 4000 characters")
			}
			argv, head, err = zgRGArgs(command)
		} else {
			argv, err = zgDefinitionArgs(args)
		}
		if err != nil {
			return "", err
		}
		if p.kind == FindDefinition && p.access != nil {
			// Keep the signature-only output used by the source-only review tools.
			argv = slices.Insert(argv, 1, "--preview", "none")
		}
		if side == "old" {
			if reader.Mode == ModeEmpty {
				return "No matches.", nil
			}
			// A private TARGET export has no .git. Read BASE from the original repository.
			p.root, err = pathutil.CanonicalPath(reader.RepoDir)
			if err != nil {
				return "", fmt.Errorf("resolve ZG repository: %w", err)
			}
			argv = slices.Insert(argv, 1, "--rev", reader.Ref)
			p.env = append(slices.Clone(p.env), "OCR_ZG_REVISION="+reader.Ref)
		}
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		output, err := p.run(ctx, argv, head)
		if err != nil || side != "old" || p.kind != FindDefinition {
			return output, err
		}
		// CodeAccess adds the revision header for both tools.
		content, ok := strings.CutPrefix(output, "[commit "+reader.Ref+"]\n")
		if !ok {
			return "", errors.New("ZG did not confirm the requested comparison base")
		}
		return content, nil
	})
}

func zgDefinitionArgs(args map[string]any) ([]string, error) {
	symbol, ok := args["symbol"].(string)
	if !ok || strings.TrimSpace(symbol) == "" || utf8.RuneCountInString(symbol) > 1024 {
		return nil, errors.New("expected a symbol of 1-1024 characters")
	}
	for key := range args {
		if key != "symbol" && key != "globs" {
			return nil, fmt.Errorf("unsupported definition argument %q", key)
		}
	}
	argv := []string{"--find-definition", "--mode", "direct"}
	if value, hasGlobs := args["globs"]; hasGlobs {
		var globs []string
		// Some model clients serialize array arguments as JSON strings.
		raw, encoded := value.(string)
		if !encoded {
			data, err := json.Marshal(value)
			if err != nil {
				return nil, err
			}
			raw = string(data)
		}
		if err := json.Unmarshal([]byte(raw), &globs); err != nil || globs == nil || len(globs) > 128 {
			return nil, errors.New("globs must be an array of up to 128 strings")
		}
		for _, glob := range globs {
			if strings.TrimSpace(glob) == "" || utf8.RuneCountInString(glob) > 1024 {
				return nil, errors.New("each glob must contain 1-1024 characters")
			}
			argv = append(argv, "--glob="+glob)
		}
	}
	return append(argv, "--", symbol, "."), nil
}

func (p zgProvider) run(ctx context.Context, argv []string, head int) (string, error) {
	cmd := exec.CommandContext(ctx, p.bin, argv...)
	cmd.Dir = p.root
	cmd.Env = append(slices.Clone(p.env), "OCR_ZG_ROOT="+p.root)
	limit := zgMaxLines
	if head > 0 {
		cmd.Env = append(cmd.Env, "OCR_ZG_HEAD=1")
		limit = head
	}
	var stderr zgOutput
	stdout := zgOutput{lines: limit, stop: func() error { return cmd.Process.Kill() }}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		var exit *exec.ExitError
		diagnostic := strings.TrimSpace(stderr.text())
		if errors.As(err, &exit) {
			if stdout.stopped && exit.ExitCode() == -1 {
				// Patched rg exits on search errors before emitting later matches.
				// Debug logs and ignore warnings can still be present on stderr.
				if argv[0] != "--rg" && stderr.buf.Len() > 0 {
					return "", fmt.Errorf("zg %s stopped at output limit with diagnostics: %s", argv[0], diagnostic)
				}
				return stdout.text(), nil
			}
			if argv[0] == "--rg" {
				switch exit.ExitCode() {
				case 1:
					return "No matches.", nil
				case 2:
					diagnostic = zgRGDiagnostic(argv, diagnostic)
				}
			}
		}
		if diagnostic == "" {
			return "", fmt.Errorf("zg %s: %w", argv[0], err)
		}
		return "", fmt.Errorf("zg %s: %w: %s", argv[0], err, diagnostic)
	}
	// rg -q reports a match by exit status alone. Keep it visible to the model.
	if argv[0] == "--rg" && stdout.buf.Len() == 0 {
		return "Match found.", nil
	}
	return stdout.text(), nil
}

// os/exec streams stdout and stderr independently. Only stdout stops the
// search. cmd.Run still waits for the child and both pipe readers to finish.
type zgOutput struct {
	buf              bytes.Buffer
	lines            int
	stop             func() error
	limited, stopped bool
}

func (o *zgOutput) Write(data []byte) (int, error) {
	if o.limited {
		return len(data), nil
	}
	part := data[:min(len(data), zgMaxBytes-o.buf.Len())]
	if o.stop != nil {
		for i, b := range part {
			if b == '\n' {
				o.lines--
				if o.lines == 0 {
					part = part[:i+1]
					break
				}
			}
		}
	}
	o.buf.Write(part)
	o.limited = o.buf.Len() == zgMaxBytes || (o.stop != nil && o.lines == 0)
	if o.limited && o.stop != nil {
		err := o.stop()
		if err != nil && !errors.Is(err, os.ErrProcessDone) {
			return 0, fmt.Errorf("stop ZG at output limit: %w", err)
		}
		o.stopped = err == nil
	}
	return len(data), nil
}

func (o *zgOutput) text() string {
	text := strings.ToValidUTF8(o.buf.String(), "?")
	if !o.limited {
		return text
	}
	const notice = "\n[Output limit reached. Narrow the path or pattern.]"
	text = strings.TrimSuffix(text, "\n")
	end := min(len(text), zgMaxBytes-len(notice))
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + notice
}
