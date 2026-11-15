// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package ntbrainbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The protocol, the session and the worker framework are harness-agnostic:
// they may not import a driver or name a particular harness. Only the code
// under drivers/ knows which harness it drives.
func TestCoreNamesNoHarness(t *testing.T) {
	banned := []string{"claude", "anthropic", "antigravity", "codex", "/drivers/"}
	checked := 0
	for _, dir := range []string{".", "wire", "worker"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			if path == "boundary_test.go" {
				continue
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lower := strings.ToLower(string(b))
			for _, word := range banned {
				if strings.Contains(lower, word) {
					t.Errorf("%s mentions %q; harness-specific code belongs under drivers/", path, word)
				}
			}
			checked++
		}
	}
	if checked < 8 {
		t.Fatalf("only %d core files checked", checked)
	}
}
