package version

import (
	"regexp"
	"strconv"
)

// Appliance version formats, all stamped from the same build arg (ADR:
// appliance version reporting). Cross-channel pairs never occur in one
// environment and are not comparable.
//
//	prod:  v<major>.<minor>.<patch>          e.g. v0.31.0
//	dev:   main-release-<major>.<minor>-<sha> e.g. main-release-0.31-25fcb31
//	stage: stable-release-<major>.<minor>-<sha>
//	pr:    on-pr-<sha>
//
// The bash-side validation lives in hack/appliance-version-regex.sh — keep the
// two in sync when a format changes.
var (
	prodVersionRe  = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)$`)
	devVersionRe   = regexp.MustCompile(`^main-release-(\d+)\.(\d+)-([0-9a-f]{7})$`)
	stageVersionRe = regexp.MustCompile(`^stable-release-(\d+)\.(\d+)-([0-9a-f]{7})$`)
	prVersionRe    = regexp.MustCompile(`^on-pr-([0-9a-f]{7})$`)
)

type parsedVersion struct {
	channel string
	major   int
	minor   int
	patch   int
	sha     string
	// hasNumerics is false for pr-channel versions (sha only), which cannot
	// be ordered against a minimum.
	hasNumerics bool
}

// parseApplianceVersion returns the parsed version and whether it is a known
// format. "v0.0.0" is permanently invalid: appliances deployed before agent
// PR #571 keep reporting it until updated.
func parseApplianceVersion(v string) (parsedVersion, bool) {
	switch v {
	case "", "unknown", "DEV", "v0.0.0":
		return parsedVersion{}, false
	}
	if m := prodVersionRe.FindStringSubmatch(v); m != nil {
		n, ok := atoi(m[1], m[2], m[3])
		if !ok {
			return parsedVersion{}, false
		}
		return parsedVersion{
			channel:     "prod",
			major:       n[0],
			minor:       n[1],
			patch:       n[2],
			hasNumerics: true,
		}, true
	}
	if m := devVersionRe.FindStringSubmatch(v); m != nil {
		n, ok := atoi(m[1], m[2])
		if !ok {
			return parsedVersion{}, false
		}
		return parsedVersion{channel: "dev", major: n[0], minor: n[1], sha: m[3], hasNumerics: true}, true
	}
	if m := stageVersionRe.FindStringSubmatch(v); m != nil {
		n, ok := atoi(m[1], m[2])
		if !ok {
			return parsedVersion{}, false
		}
		return parsedVersion{channel: "stage", major: n[0], minor: n[1], sha: m[3], hasNumerics: true}, true
	}
	if m := prVersionRe.FindStringSubmatch(v); m != nil {
		return parsedVersion{channel: "pr", sha: m[1]}, true
	}
	return parsedVersion{}, false
}

// IsKnownFormat reports whether v parses as one of the four appliance version
// formats — the same validity rule UpdateAvailable uses, unlike the looser
// IsValidAgentVersion which accepts anything non-empty and non-"unknown".
func IsKnownFormat(v string) bool {
	_, ok := parseApplianceVersion(v)
	return ok
}

// HasNumericVersion reports whether v is a known appliance version format that
// carries numeric major/minor components. PR-channel versions (on-pr-<sha>)
// have no numeric ordering and return false — they cannot serve as a minimum
// upgrade gate.
func HasNumericVersion(v string) bool {
	p, ok := parseApplianceVersion(v)
	return ok && p.hasNumerics
}

// SameChannel reports whether both versions have a known appliance format and
// belong to the same release channel. Invalid versions are never comparable.
func SameChannel(a, b string) bool {
	first, ok := parseApplianceVersion(a)
	if !ok {
		return false
	}
	second, ok := parseApplianceVersion(b)
	return ok && first.channel == second.channel
}

// UpdateAvailable reports whether the served appliance version differs from
// the deployed one per the channel-aware rule: any difference within a
// channel (numbers or sha) is an update; anything not comparable gives no
// signal. The served version is only ever what the SaaS distributes, so a
// differing sha means the served generation is newer.
func UpdateAvailable(served, deployed string) bool {
	s, ok := parseApplianceVersion(served)
	if !ok {
		return false
	}
	d, ok := parseApplianceVersion(deployed)
	if !ok || s.channel != d.channel {
		return false
	}
	return s != d
}

// IsUpdateSupported reports whether the running appliance version can be
// updated in place to the served image: not older than the minimum in
// major.minor. The minimum always comes from the branch-format config value
// while the running version may be a prod tag, so major.minor is all that is
// comparable across channels. An unparseable running version fails closed —
// an in-place update cannot be performed safely without version metadata.
// An unparseable or numeric-less minimum still fails open: the gate only
// blocks on a proven shortfall.
func IsUpdateSupported(runningVersion, minVersionUpdateSupported string) bool {
	d, ok := parseApplianceVersion(runningVersion)
	if !ok {
		return false
	}
	m, ok := parseApplianceVersion(minVersionUpdateSupported)
	if !ok || !d.hasNumerics || !m.hasNumerics {
		return true
	}
	return d.major > m.major || (d.major == m.major && d.minor >= m.minor)
}

// atoi converts digit-only regex groups. The regexes guarantee digits, so the
// only failure is integer overflow — which makes the version unparseable so
// every comparison fails open instead of ordering saturated values.
func atoi(ss ...string) ([]int, bool) {
	out := make([]int, len(ss))
	for i, s := range ss {
		n, err := strconv.Atoi(s)
		if err != nil {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}
