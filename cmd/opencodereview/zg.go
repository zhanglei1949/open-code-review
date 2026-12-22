// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/alibaba/open-code-review/internal/mcp"
	"github.com/alibaba/open-code-review/internal/tool"
)

type zgBundle struct {
	files fs.FS
	root  string
}

var bundledZG *zgBundle

// A range review can read any git object, but ZG indexes a checkout.
func checkZGCheckout(ctx context.Context, reader *tool.FileReader) error {
	if reader.Mode == tool.ModeWorkspace {
		return nil
	}
	head, err := reader.Runner.Output(ctx, reader.RepoDir, "rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("read checkout HEAD: %w", err)
	}
	if strings.TrimSpace(string(head)) != reader.Ref {
		return fmt.Errorf("checkout HEAD differs from reviewed revision %s", reader.Ref)
	}
	status, err := reader.Runner.Output(ctx, reader.RepoDir, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return fmt.Errorf("read checkout status: %w", err)
	}
	if len(status) != 0 {
		return fmt.Errorf("checkout has local changes outside reviewed revision %s", reader.Ref)
	}
	return nil
}

func startZG(ctx context.Context, reader *tool.FileReader, reg *tool.Registry) (_ func(), retErr error) {
	bin, configured := os.LookupEnv("OCR_ZG_BINARY")
	useBundle := !configured && bundledZG != nil && reader.Mode != tool.ModeWorkspace
	if !configured && !useBundle {
		var err error
		bin, err = exec.LookPath("zg")
		if errors.Is(err, exec.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	if bin == "" && !useBundle {
		return nil, nil
	}
	if err := checkZGCheckout(ctx, reader); err != nil {
		return nil, err
	}
	var env []string
	var runDir string
	var client *mcp.Client
	cleanup := func() error {
		var err error
		if client != nil {
			err = client.Close()
		}
		if runDir != "" {
			err = errors.Join(err, os.RemoveAll(runDir))
		}
		return err
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, cleanup())
		}
	}()
	args := []string{"--server", "--stdio", "--mcp-toolset", "agent"}
	if useBundle {
		var err error
		runDir, err = os.MkdirTemp("", "ocr-zg-")
		if err != nil {
			return nil, fmt.Errorf("create bundled ZG workspace: %w", err)
		}
		if err := unpackZG(*bundledZG, runDir); err != nil {
			return nil, fmt.Errorf("unpack bundled ZG: %w", err)
		}
		bin = filepath.Join(runDir, "zg")
		// ZG stores the external index mapping in its per-user configuration.
		env = []string{
			"HOME=" + runDir,
			"ZVEC_GREP_HOME=" + filepath.Join(runDir, "runtime"),
			"ZVEC_GREP_MODEL_CACHE=" + filepath.Join(runDir, "models"),
		}
		if err := runBundledZG(ctx, bin, reader.RepoDir, env, "--index", "--mode", "direct",
			"--index-dir", filepath.Join(runDir, "index"), "--graph",
			"--embedding", "local/potion-code-16m-v2", "--device", "cpu"); err != nil {
			return nil, fmt.Errorf("index reviewed revision %s: %w", reader.Ref, err)
		}
		if err := checkZGCheckout(ctx, reader); err != nil {
			return nil, err
		}
		// Direct stdio makes the MCP transport own the ZG process.
		args = []string{"--server", "stdio-direct"}
	}

	startCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var err error
	client, err = mcp.NewClient(startCtx, "builtin-zg", bin, args, env, reader.RepoDir, Version)
	if err != nil {
		return nil, err
	}
	if err := client.RegisterZG(reg, reader.RepoDir); err != nil {
		return nil, err
	}
	return func() {
		if err := cleanup(); err != nil {
			fmt.Fprintf(os.Stderr, "[ocr] WARNING: clean up built-in ZG: %v\n", err)
		}
	}, nil
}

func unpackZG(bundle zgBundle, dir string) error {
	payload, err := fs.Sub(bundle.files, bundle.root)
	if err != nil {
		return err
	}
	return fs.WalkDir(payload, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		destination := filepath.Join(dir, filepath.FromSlash(path))
		if entry.IsDir() {
			return os.MkdirAll(destination, 0700)
		}
		source, err := payload.Open(path)
		if err != nil {
			return err
		}
		defer source.Close()
		mode := os.FileMode(0600)
		if path == "zg" {
			mode = 0700
		}
		file, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(file, source)
		return errors.Join(copyErr, file.Close())
	})
}

func runBundledZG(ctx context.Context, bin, dir string, env []string, args ...string) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("zg %s: %w: %s", args[0], err, strings.TrimSpace(string(output)))
	}
	return nil
}
