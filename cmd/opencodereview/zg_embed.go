//go:build darwin && zg_embedded

// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 alibaba/open-code-review Contributors

package main

import "embed"

//go:embed zg-payload
var zgPayload embed.FS

func init() {
	bundledZG = &zgBundle{files: zgPayload, root: "zg-payload"}
}
