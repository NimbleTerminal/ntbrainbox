// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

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
	// spdxExpr is the one license expression every file carries (DECISIONS.md B2).
	spdxExpr = "SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial"
)

// Every file we author carries the copyright line and the one SPDX
// expression. JSON has no comments, recordings are data, and the license
// texts speak for themselves, so those are exempt.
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
		if strings.HasPrefix(d.Name(), "LICENSE") {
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
