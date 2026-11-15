// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: LicenseRef-NimbleTerminal-TBD

package ntbrainbox

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	copyrightLine = "Copyright (c) 2026 Neomantra Corp. All rights reserved."
	// spdxExpr is a placeholder until a license is chosen (DECISIONS.md D1).
	// Changing the license is this constant plus one search-and-replace.
	spdxExpr = "SPDX-License-Identifier: LicenseRef-NimbleTerminal-TBD"
)

// Every file we author carries the copyright line and the one SPDX
// expression. JSON has no comments, and recordings are data, so those are
// exempt.
func TestSPDXHeaders(t *testing.T) {
	checked := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == ".git" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		switch filepath.Ext(path) {
		case ".go", ".md", ".yml", ".yaml":
		default:
			if d.Name() != ".gitignore" {
				return nil
			}
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		head := string(b[:min(len(b), 600)])
		if !strings.Contains(head, copyrightLine) || !strings.Contains(head, spdxExpr) {
			t.Errorf("%s: missing copyright or SPDX header", path)
		}
		checked++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 10 {
		t.Fatalf("only %d files checked; the walk is not finding the source tree", checked)
	}
}
