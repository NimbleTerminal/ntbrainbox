// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package claude

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The driver tests run internal/fakecli in place of the real CLI. It replays
// the recordings in testdata/streams, so the tests are deterministic and
// never call a model. These must match the constants in that program.
const (
	envFake      = "NTB_FAKE_CLI"
	envDir       = "NTB_FAKE_DIR"
	envLoggedOut = "NTB_FAKE_LOGGED_OUT"
	envArgvOut   = "NTB_FAKE_ARGV_OUT"
	envPIDOut    = "NTB_FAKE_PID_OUT"
	envStubborn  = "NTB_FAKE_STUBBORN"
)

var (
	fakeBinary string // path to the built fake CLI
	streamsDir string // absolute path to testdata/streams
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "ntbrainbox-fakecli-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakeBinary = filepath.Join(dir, "fakecli")
	build := exec.Command("go", "build", "-o", fakeBinary, "./internal/fakecli")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "building the fake CLI:", err)
		os.Exit(1)
	}
	streamsDir, err = filepath.Abs(filepath.Join("testdata", "streams"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
