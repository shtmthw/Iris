// Package licence maps what a source says about a licence onto the allowlist
// in PIPELINE.md section 4.3. Anything not on the list is dropped; the pipeline
// never guesses a licence from free text.
package licence

import (
	"regexp"
	"strings"

	clipcut "github.com/shtmthw/Iris"
	"github.com/shtmthw/Iris/iris/internal/sources"
)

// Drop reasons.
const (
	ReasonUnknown         = "unknown_licence"
	ReasonNCND            = "nc_nd_client_mode"
	ReasonRightsStatement = "rights_statement"
	ReasonThirdParty      = "third_party_check"
	ReasonUseRestricted   = "use_restricted" // a National Archives record that isn't Unrestricted
)

// Fixed licence URLs.
const (
	PexelsURL   = "https://www.pexels.com/license/" // [CONFIRM] PIPELINE.md 4.3
	PixabayURL  = "https://pixabay.com/service/terms/"
	NASAURL     = "https://www.nasa.gov/nasa-brand-center/images-and-media/"
	NoCUSURL    = "https://rightsstatements.org/vocab/NoC-US/1.0/"
	CoverrURL   = "https://coverr.co/license"
	UnsplashURL = "https://unsplash.com/license"
	DVIDSURL    = "https://api.dvidshub.net/docs/copyright" // [CONFIRM] a public www.dvidshub.net page would be nicer
)

// NARAUnrestricted is the LicenseRaw.Text the National Archives adapter
// writes for a record whose use and access restrictions are both
// "Unrestricted"; every other text is dropped (SOURCES-US-GOV.md 5.4).
const NARAUnrestricted = "use: Unrestricted; access: Unrestricted"

// NARAText builds the LicenseRaw.Text for a record's two status values.
func NARAText(use, access string) string {
	return "use: " + strings.TrimSpace(use) + "; access: " + strings.TrimSpace(access)
}

// Decision is the outcome of classifying one candidate's licence.
type Decision struct {
	Keep    bool
	Reason  string // drop reason when !Keep
	License clipcut.License
	Flags   []string // flags to add to the candidate
}

var (
	trailingLang = regexp.MustCompile(`/(deed\.[a-z]{2,3}(?:[-_][a-z0-9]+)*|legalcode(?:\.[a-z]{2,3}(?:[-_][a-z0-9]+)*)?)$`)
	ccLicense    = regexp.MustCompile(`^creativecommons\.org/licenses/(by|by-sa|by-nc|by-nc-sa|by-nd|by-nc-nd)/(1\.0|2\.0|2\.5|3\.0|4\.0)(?:/([a-z]{2}))?$`)
)

// Normalize lowercases a licence URL, maps http to https, strips "www.", a
// trailing slash and a trailing deed.<lang>, legalcode or legalcode.<lang>.
// The result has no scheme, for matching: "creativecommons.org/licenses/by/4.0".
func Normalize(u string) string {
	u = strings.ToLower(strings.TrimSpace(u))
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	switch {
	case strings.HasPrefix(u, "https://"):
		u = u[len("https://"):]
	case strings.HasPrefix(u, "http://"):
		u = u[len("http://"):]
	case strings.HasPrefix(u, "//"):
		u = u[2:]
	default:
		return ""
	}
	u = strings.TrimPrefix(u, "www.")
	u = strings.TrimRight(u, "/")
	u = trailingLang.ReplaceAllString(u, "")
	return strings.TrimRight(u, "/")
}

// Classify applies the allowlist to one candidate. source is the adapter name,
// flags the candidate's existing flags (adapters set third_party_check).
func Classify(source string, raw sources.LicenseRaw, flags []string, clientMode bool) Decision {
	switch source {
	case sources.Pexels:
		return keep(clipcut.License{ID: "Pexels", Name: "Pexels License", URL: PexelsURL})
	case sources.Pixabay:
		return keep(clipcut.License{ID: "Pixabay", Name: "Pixabay Content License", URL: PixabayURL})
	case sources.Coverr:
		// Free for commercial use; selling unaltered files and using visible
		// brands are not licensed (coverr.co/license, read 2026-12-13).
		return keep(clipcut.License{ID: "Coverr", Name: "Coverr License", URL: CoverrURL})
	case sources.Unsplash:
		// Free for commercial use; selling without significant modification
		// is not (unsplash.com/license, read 2026-12-13). Unsplash+ photos,
		// under a separate licence, are filtered out by the adapter.
		return keep(clipcut.License{ID: "Unsplash", Name: "Unsplash License", URL: UnsplashURL})
	case sources.DVIDS:
		// "Public domain unless other copyright status is indicated"; the API
		// has no copyright field, so the adapter flags notices in the text.
		// Attribution to DVIDS and the producing journalists is required.
		if has(flags, sources.FlagThirdPartyCheck) && clientMode {
			return Decision{Reason: ReasonThirdParty}
		}
		return keep(clipcut.License{ID: "DVIDS-PD", Name: "Public domain (U.S. government work, via DVIDS)", URL: DVIDSURL, AttributionRequired: true})
	case sources.NationalArchive:
		// The record's own restriction fields decide, never free text. Only
		// the exact pair Unrestricted/Unrestricted is kept, so a value the
		// docs didn't show fails safe.
		if raw.Text != NARAUnrestricted {
			return Decision{Reason: ReasonUseRestricted}
		}
		if has(flags, sources.FlagThirdPartyCheck) && clientMode {
			return Decision{Reason: ReasonThirdParty}
		}
		return keep(clipcut.License{ID: "NARA-Unrestricted", Name: "No known restrictions (U.S. National Archives)", URL: strings.TrimSpace(raw.URL)})
	case sources.NASA:
		d := keep(clipcut.License{ID: "NASA-Media", Name: "NASA Images and Media Guidelines", URL: NASAURL})
		if has(flags, sources.FlagThirdPartyCheck) && clientMode {
			return Decision{Reason: ReasonThirdParty}
		}
		return d
	case sources.YouTube:
		// YouTube's only Creative Commons option is CC BY 3.0.
		if raw.Text != "creativeCommon" {
			return Decision{Reason: ReasonUnknown}
		}
		d := keep(clipcut.License{ID: "CC-BY-3.0", Name: "CC BY 3.0", URL: "https://creativecommons.org/licenses/by/3.0/", AttributionRequired: true})
		d.Flags = []string{sources.FlagDiscoveryOnly}
		return d
	}

	n := Normalize(raw.URL)
	switch {
	case n == "creativecommons.org/publicdomain/zero/1.0":
		return keep(clipcut.License{ID: "CC0-1.0", Name: "CC0 1.0", URL: "https://creativecommons.org/publicdomain/zero/1.0/"})
	case n == "creativecommons.org/publicdomain/mark/1.0":
		return keep(clipcut.License{ID: "PDM", Name: "Public Domain Mark 1.0", URL: "https://creativecommons.org/publicdomain/mark/1.0/"})
	case n == "creativecommons.org/licenses/publicdomain":
		// The retired CC Public Domain Dedication (common on the Internet
		// Archive). Added 2026-12-13 at Matt's request; see README.
		return keep(clipcut.License{ID: "PD", Name: "Public domain (CC Public Domain Dedication)", URL: "https://creativecommons.org/licenses/publicdomain/"})
	case n == "rightsstatements.org/vocab/noc-us/1.0":
		return keep(clipcut.License{ID: "NoC-US", Name: "No Copyright - United States", URL: NoCUSURL})
	case strings.HasPrefix(n, "rightsstatements.org/"):
		return Decision{Reason: ReasonRightsStatement}
	}
	if m := ccLicense.FindStringSubmatch(n); m != nil {
		return ccDecision(m[1], m[2], m[3], clientMode)
	}
	if n == "" && source == sources.Commons && strings.EqualFold(strings.TrimSpace(raw.Copyrighted), "false") &&
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw.Text)), "public domain") {
		return keep(clipcut.License{ID: "PD", Name: "Public domain"})
	}
	return Decision{Reason: ReasonUnknown}
}

func ccDecision(kind, version, jur string, clientMode bool) Decision {
	l := clipcut.License{
		AttributionRequired: true,
		ShareAlike:          strings.HasSuffix(kind, "-sa"),
		NonCommercial:       strings.Contains(kind, "-nc"),
		NoDerivatives:       strings.HasSuffix(kind, "-nd"),
	}
	upper := strings.ToUpper(kind)
	l.ID = "CC-" + upper + "-" + version
	l.Name = "CC " + upper + " " + version
	l.URL = "https://creativecommons.org/licenses/" + kind + "/" + version + "/"
	if jur != "" {
		l.ID += "-" + strings.ToUpper(jur)
		l.Name += " " + strings.ToUpper(jur)
		l.URL += jur + "/"
	}
	if clientMode && (l.NonCommercial || l.NoDerivatives) {
		return Decision{Reason: ReasonNCND, License: l}
	}
	d := keep(l)
	if l.ShareAlike {
		d.Flags = []string{sources.FlagShareAlike}
	}
	return d
}

// Unknown is the licence given to a video kept by keep_unknown_licence_videos:
// the source said nothing that maps onto the allowlist. The name says so in
// every credit line; the source's own licence URL, if any, is kept for checking.
func Unknown(raw sources.LicenseRaw) clipcut.License {
	l := clipcut.License{ID: "UNKNOWN", Name: "Licence unknown - verify before use", AttributionRequired: true}
	if Normalize(raw.URL) != "" {
		l.URL = strings.TrimSpace(raw.URL)
	}
	return l
}

func keep(l clipcut.License) Decision { return Decision{Keep: true, License: l} }

func has(flags []string, f string) bool {
	for _, x := range flags {
		if x == f {
			return true
		}
	}
	return false
}
