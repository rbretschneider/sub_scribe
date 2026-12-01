package vhx

import (
	"regexp"
	"time"
)

// slugDatePattern matches the EWU-style air date a slug starts with: six
// digits read as MMDDYY (e.g. "110326-vimeo-sandra-lemke" aired 2026-11-03).
// The digits must be followed by a non-digit (or end) so a slug that merely
// starts with a long number is not misread as a date.
var slugDatePattern = regexp.MustCompile(`^(\d{2})(\d{2})(\d{2})(?:[^0-9]|$)`)

// slugCenturyBase maps a slug's two-digit year into the 2000s. VHX did not
// exist before 2000, so the century is unambiguous.
const slugCenturyBase = 2000

// ParseSlugDate reads the air date encoded at the front of a video slug,
// reporting ok=false when the slug does not carry a plausible MMDDYY prefix.
// The date is the only airing information VHX collection pages expose, which
// makes it the upload date used for episode numbering.
func ParseSlugDate(slug string) (time.Time, bool) {
	match := slugDatePattern.FindStringSubmatch(slug)
	if match == nil {
		return time.Time{}, false
	}
	month := atoiTwoDigits(match[1])
	day := atoiTwoDigits(match[2])
	year := slugCenturyBase + atoiTwoDigits(match[3])
	if month < 1 || month > 12 || day < 1 || day > 31 {
		return time.Time{}, false
	}
	date := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	// Reject impossible dates that time.Date would silently normalize,
	// such as February 31st rolling into March.
	if date.Day() != day || date.Month() != time.Month(month) {
		return time.Time{}, false
	}
	return date, true
}

// atoiTwoDigits converts an already-validated two-digit string. The pattern
// guarantees digits, so no error path exists.
func atoiTwoDigits(s string) int {
	return int(s[0]-'0')*10 + int(s[1]-'0')
}
