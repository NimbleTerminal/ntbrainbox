// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// agplImport matches an import of a dual-licensed module: the parent
// ntbrainbox module itself, or ntconfine's root module. Their MIT
// sub-modules under pkg/ are fine.
var agplImport = regexp.MustCompile(`"nimbleterminal\.dev/(ntbrainbox|ntconfine|ntmediabox)(/[^"]*)?"`)

// This module is MIT. It must never import the dual-licensed code it sits
// beside, or everything built on it would silently take on those terms.
func TestMITModuleImportsNoAGPLModule(t *testing.T) {
	checked := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".go" {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range agplImport.FindAllStringSubmatch(string(b), -1) {
			if !strings.HasPrefix(m[2], "/pkg/") {
				t.Errorf("%s imports %s, which is not MIT", path, m[0])
			}
		}
		if !strings.Contains(string(b[:min(len(b), 300)]), "SPDX-License-Identifier: MIT\n") {
			t.Errorf("%s does not carry the MIT SPDX header", path)
		}
		checked++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 20 {
		t.Fatalf("only %d files checked", checked)
	}
}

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
