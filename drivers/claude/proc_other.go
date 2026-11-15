// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: LicenseRef-NimbleTerminal-TBD

//go:build !unix

package claude

import "os/exec"

// Without process groups only the CLI itself can be stopped; processes it
// started may outlive it.

func ownProcessGroup(*exec.Cmd) {}

func terminateGroup(cmd *exec.Cmd) { killGroup(cmd) }

func killGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
