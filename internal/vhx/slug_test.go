package vhx

import (
	"testing"
	"time"
)

func TestParseSlugDateReadsRealSlugShapes(t *testing.T) {
	tests := []struct {
		slug string
		want time.Time
	}{
		{"110326-vimeo-sandra-lemke", time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)},
		{"121125-vimeo-archuleta", time.Date(2025, 12, 11, 0, 0, 0, 0, time.UTC)},
		// Re-uploads carry a vN marker straight after the date.
		{"062326v2-finch", time.Date(2026, 6, 23, 0, 0, 0, 0, time.UTC)},
		{"072426v3-doerner-vimeo", time.Date(2026, 7, 24, 0, 0, 0, 0, time.UTC)},
	}
	for _, tt := range tests {
		got, ok := ParseSlugDate(tt.slug)
		if !ok {
			t.Errorf("ParseSlugDate(%q) not ok, want %v", tt.slug, tt.want)
			continue
		}
		if !got.Equal(tt.want) {
			t.Errorf("ParseSlugDate(%q) = %v, want %v", tt.slug, got, tt.want)
		}
	}
}

func TestParseSlugDateRejectsNonDates(t *testing.T) {
	slugs := []string{
		"no-date-here",
		"",
		// Month 13 and day 32 are not calendar dates.
		"130126-bad-month",
		"013226-bad-day",
		// February 31st would silently normalize into March without the check.
		"023126-impossible",
		// Seven leading digits are an id, not a date.
		"1234567-video",
	}
	for _, slug := range slugs {
		if _, ok := ParseSlugDate(slug); ok {
			t.Errorf("ParseSlugDate(%q) ok, want rejection", slug)
		}
	}
}
