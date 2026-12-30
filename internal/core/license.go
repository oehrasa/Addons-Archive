package core

import "strings"

// publishLicenses is the allowlist of SPDX identifiers (lowercased) that are
// clearly redistributable and therefore eligible for public Zenodo publication.
var publishLicenses = map[string]bool{
	"mit":               true,
	"apache-2.0":        true,
	"bsd-2-clause":      true,
	"bsd-3-clause":      true,
	"isc":               true,
	"mpl-2.0":           true,
	"lgpl-2.1-only":     true,
	"lgpl-2.1-or-later": true,
	"lgpl-3.0-only":     true,
	"lgpl-3.0-or-later": true,
	"gpl-2.0-only":      true,
	"gpl-2.0-or-later":  true,
	"gpl-3.0-only":      true,
	"gpl-3.0-or-later":  true,
	"agpl-3.0-only":     true,
	"agpl-3.0-or-later": true,
	"unlicense":         true,
	"cc0-1.0":           true,
	"wtfpl":             true,
	"zlib":              true,
	"bsl-1.0":           true,
	// GitHub's license API commonly returns these deprecated SPDX forms.
	"gpl-2.0":   true,
	"gpl-3.0":   true,
	"gpl-2.0+":  true,
	"gpl-3.0+":  true,
	"lgpl-2.1":  true,
	"lgpl-3.0":  true,
	"lgpl-2.1+": true,
	"lgpl-3.0+": true,
	"agpl-3.0":  true,
	"agpl-3.0+": true,
}

// ClassifyLicense reports whether spdx is on the publish allowlist and gives a
// short human-readable reason.
func ClassifyLicense(spdx string) (bool, string) {
	s := strings.ToLower(strings.TrimSpace(spdx))
	if s == "" || s == "noassertion" || s == "other" || s == "none" {
		if s == "" {
			return false, "missing license"
		}
		return false, "unknown license (" + spdx + ")"
	}
	if publishLicenses[s] {
		return true, "allowlisted license " + strings.TrimSpace(spdx)
	}
	return false, "non-allowlisted license " + strings.TrimSpace(spdx)
}

func LicenseEligible(spdx string) bool {
	ok, _ := ClassifyLicense(spdx)
	return ok
}

// FamilyPublishEligible applies the conservative family rule: a family is
// publishable only when it has repo metadata and every repo uses an allowlisted
// license.
func FamilyPublishEligible(sidecars []SidecarMeta) (bool, string) {
	if len(sidecars) == 0 {
		return false, "no repo license metadata"
	}
	var held []string
	for _, sc := range sidecars {
		if ok, _ := ClassifyLicense(sc.LicenseSPDX); !ok {
			held = append(held, sc.Name+" ("+licenseDisplay(sc.LicenseSPDX)+")")
		}
	}
	if len(held) > 0 {
		return false, "needs review: non-allowlisted or unknown license for " + strings.Join(held, ", ")
	}
	return true, "all repo licenses allowlisted"
}

func licenseDisplay(spdx string) string {
	if strings.TrimSpace(spdx) == "" {
		return "unknown"
	}
	return strings.TrimSpace(spdx)
}
