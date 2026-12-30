package core

import "testing"

func TestClassifyLicense(t *testing.T) {
	eligible := []string{
		"MIT", "mit", "Apache-2.0", "BSD-2-Clause", "BSD-3-Clause", "ISC", "MPL-2.0",
		"LGPL-2.1-only", "LGPL-2.1-or-later", "LGPL-3.0-only", "LGPL-3.0-or-later",
		"GPL-2.0-only", "GPL-2.0-or-later", "GPL-3.0-only", "GPL-3.0-or-later",
		"AGPL-3.0-only", "AGPL-3.0-or-later", "Unlicense", "CC0-1.0", "WTFPL", "Zlib", "BSL-1.0",
		"GPL-3.0", "GPL-2.0+", "LGPL-3.0",
	}
	for _, spdx := range eligible {
		if ok, reason := ClassifyLicense(spdx); !ok {
			t.Errorf("expected eligible %q: %s", spdx, reason)
		}
	}
	held := []string{"", "NOASSERTION", "Other", "none", "Proprietary", "CC-BY-4.0", "EPL-2.0"}
	for _, spdx := range held {
		if ok, _ := ClassifyLicense(spdx); ok {
			t.Errorf("expected held %q", spdx)
		}
	}
}

func TestFamilyPublishEligible(t *testing.T) {
	if ok, _ := FamilyPublishEligible(nil); ok {
		t.Fatal("empty family must be held")
	}
	if ok, _ := FamilyPublishEligible([]SidecarMeta{{Name: "a/b", LicenseSPDX: "MIT"}}); !ok {
		t.Fatal("MIT family should be eligible")
	}
	if ok, _ := FamilyPublishEligible([]SidecarMeta{
		{Name: "a/b", LicenseSPDX: "MIT"},
		{Name: "a/c", LicenseSPDX: "NOASSERTION"},
	}); ok {
		t.Fatal("family with unknown license must be held")
	}
}
