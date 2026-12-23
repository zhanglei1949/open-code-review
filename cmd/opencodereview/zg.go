// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/alibaba/open-code-review/internal/tool"
)

type zgBundle struct {
	files fs.FS
	root  string
}

var bundledZG *zgBundle

// A range review can read any git object, but ZG reads source files from the checkout.
func zgCheckout(ctx context.Context, reader *tool.FileReader, runDir string) (string, error) {
	if reader.Mode == tool.ModeWorkspace {
		return reader.RepoDir, nil
	}
	head, err := reader.Runner.Output(ctx, reader.RepoDir, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read checkout HEAD: %w", err)
	}
	if strings.TrimSpace(string(head)) != reader.Ref {
		return "", fmt.Errorf("checkout HEAD differs from reviewed revision %s", reader.Ref)
	}
	status, err := reader.Runner.Output(ctx, reader.RepoDir, "status", "--porcelain", "-z", "--untracked-files=normal", "--ignored")
	if err != nil {
		return "", fmt.Errorf("read checkout status: %w", err)
	}
	export := false
	for entry := range strings.SplitSeq(string(status), "\x00") {
		switch {
		case entry == "", entry == "?? .zvec-grep/", strings.HasPrefix(entry, "!! .zvec-grep/"):
			continue
		case strings.HasPrefix(entry, "!! "):
			export = true
		default:
			return "", fmt.Errorf("checkout has local changes outside reviewed revision %s", reader.Ref)
		}
	}
	if !export {
		// A clean status can hide local edits, missing sparse paths or a
		// populated submodule whose files don't belong to the reviewed tree.
		tracked, err := reader.Runner.Output(ctx, reader.RepoDir, "ls-files", "--stage", "--sparse", "-v", "-z")
		if err != nil {
			return "", fmt.Errorf("read checkout index: %w", err)
		}
		for entry := range bytes.SplitSeq(tracked, []byte{0}) {
			if len(entry) != 0 && (!bytes.HasPrefix(entry, []byte("H ")) || bytes.HasPrefix(entry, []byte("H 160000 "))) {
				export = true
				break
			}
		}
	}
	if !export {
		return reader.RepoDir, nil
	}
	root := filepath.Join(runDir, "target")
	if err := reader.Runner.ExportTree(ctx, reader.RepoDir, reader.Ref, root); err != nil {
		return "", fmt.Errorf("export reviewed TARGET: %w", err)
	}
	return root, nil
}

func startZG(ctx context.Context, reader *tool.FileReader, access *tool.CodeAccess, reg *tool.Registry) (_ func(), retErr error) {
	bin, configured := os.LookupEnv("OCR_ZG_BINARY")
	useBundle := !configured && bundledZG != nil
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
	runDir, err := os.MkdirTemp("", "ocr-zg-")
	if err != nil {
		return nil, fmt.Errorf("create ZG workspace: %w", err)
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, os.RemoveAll(runDir))
		}
	}()
	root, err := zgCheckout(ctx, reader, runDir)
	if err != nil {
		return nil, err
	}
	if useBundle {
		if err := unpackZG(*bundledZG, runDir); err != nil {
			return nil, fmt.Errorf("unpack bundled ZG: %w", err)
		}
		bin = filepath.Join(runDir, "zg")
	}
	if err := tool.RegisterZG(ctx, reg, bin, root, runDir, access); err != nil {
		return nil, err
	}
	return func() {
		if err := os.RemoveAll(runDir); err != nil {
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
