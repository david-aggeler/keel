// Package keel exposes the version-of-record of the keel module.
//
// The version has two parts. The semantic version comes from the VERSION file
// at the module root, which is embedded at compile time, so it is always
// present and always matches the source tree. The build number is optional:
// a release build stamps BuildNumber through -ldflags, and an unstamped build
// leaves it empty. Semver returns the semantic version alone; Version returns
// MAJOR.MINOR.PATCH.BUILD when a numeric build number is stamped and the
// semantic version otherwise.
//
// Use Semver to compare against a tag or a go.mod requirement, and Version
// for display and logs. The package reads no files and runs no commands at
// run time, holds no mutable state besides BuildNumber, and returns no
// errors. Its functions are safe for concurrent use.
package keel

import (
	_ "embed"
	"strings"
)

//go:embed VERSION
var versionFile string

// BuildNumber carries the monotonic build number — the commit count since the
// repository's first commit — stamped at build time with
// -ldflags "-X github.com/david-aggeler/keel.BuildNumber=<n>".
// Package keel never executes git; an unstamped build leaves it empty.
// DHF-REQ: keel/requirement-110
var BuildNumber string

// Semver returns the module's semantic version string from the embedded
// VERSION file with surrounding whitespace removed. It does not include
// [BuildNumber].
// DHF-REQ: keel/requirement-110
func Semver() string {
	return strings.TrimSpace(versionFile)
}

// Version returns the dotted MAJOR.MINOR.PATCH.BUILD form when a build number
// was stamped, and the bare VERSION semver otherwise. A stamp that is not a
// plain digit string is ignored so the surface stays 4-part numeric.
//
// DHF-REQ: keel/requirement-110 (keel/ac-688, keel/ac-689)
func Version() string {
	base := Semver()
	if isDigits(BuildNumber) {
		return base + "." + BuildNumber
	}
	return base
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
