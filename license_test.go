// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package ntbrainbox

import (
	"crypto/ed25519"
	"errors"
	"testing"
	"time"
)

// The license functions are ntconfine's, under this module's names. A key
// scoped to this module passes; no key, another module's key and an expired
// key each fail with their own error.
func TestCheckCommercialLicense(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	key := func(scope string, exp time.Time) string {
		k, err := SignLicenseKey(LicenseClaims{Licensee: "Example Corp.", Tier: "oem", Scope: []string{scope}, IssuedAt: now.Add(-time.Hour), ExpiresAt: exp}, priv)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}

	t.Setenv(LicenseEnvVar, "")
	if _, err := CheckCommercialLicenseWithKey(LicenseModule, pub, now); !errors.Is(err, ErrNoLicenseKey) {
		t.Errorf("no key: %v", err)
	}
	if HasCommercialLicense(LicenseModule) {
		t.Error("HasCommercialLicense is true with no key")
	}

	t.Setenv(LicenseEnvVar, key(LicenseModule, now.Add(time.Hour)))
	claims, err := CheckCommercialLicenseWithKey(LicenseModule, pub, now)
	if err != nil || claims.Licensee != "Example Corp." {
		t.Errorf("valid key: %+v, %v", claims, err)
	}
	if _, err := CheckCommercialLicense(LicenseModule); !errors.Is(err, ErrInvalidLicenseKey) {
		t.Errorf("a key signed by another party, against the built-in key: %v", err)
	}

	t.Setenv(LicenseEnvVar, key("ntmediabox", now.Add(time.Hour)))
	if _, err := CheckCommercialLicenseWithKey(LicenseModule, pub, now); !errors.Is(err, ErrLicenseScope) {
		t.Errorf("another module's key: %v", err)
	}

	t.Setenv(LicenseEnvVar, key(LicenseModule, now.Add(-time.Minute)))
	if _, err := CheckCommercialLicenseWithKey(LicenseModule, pub, now); !errors.Is(err, ErrExpiredLicenseKey) {
		t.Errorf("expired key: %v", err)
	}
}
