package cookies

import (
	"strings"
	"testing"
	"time"
)

func TestWriteRoundTripsThroughParse(t *testing.T) {
	original := Jar{
		{Domain: "www.ewuplus.com", Path: "/", Secure: true,
			Expires: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Name: "_session", Value: "abc123"},
		{Domain: ".vhx.tv", Path: "/", Secure: false, Name: "pref", Value: "x"},
	}

	var buf strings.Builder
	if err := Write(&buf, original); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	parsed, err := Parse(strings.NewReader(buf.String()))
	if err != nil {
		t.Fatalf("Parse(Write()) error = %v", err)
	}
	if len(parsed) != len(original) {
		t.Fatalf("round trip count = %d, want %d", len(parsed), len(original))
	}
	for i := range original {
		if parsed[i] != original[i] {
			t.Errorf("cookie %d round-tripped to %+v, want %+v", i, parsed[i], original[i])
		}
	}
}

func TestWriteEmitsNetscapeHeaderFirst(t *testing.T) {
	var buf strings.Builder
	if err := Write(&buf, Jar{{Domain: "a.example", Path: "/", Name: "n", Value: "v"}}); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if !strings.HasPrefix(buf.String(), "# Netscape HTTP Cookie File\n") {
		t.Errorf("output must start with the Netscape header, got:\n%s", buf.String())
	}
}

func TestWriteMarksSubdomainCookiesByLeadingDot(t *testing.T) {
	var buf strings.Builder
	jar := Jar{
		{Domain: ".vhx.tv", Path: "/", Name: "wide", Value: "v"},
		{Domain: "www.ewuplus.com", Path: "/", Name: "narrow", Value: "v"},
	}
	if err := Write(&buf, jar); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if !strings.HasPrefix(lines[1], ".vhx.tv\tTRUE\t") {
		t.Errorf("dotted domain should set includeSubdomains TRUE: %q", lines[1])
	}
	if !strings.HasPrefix(lines[2], "www.ewuplus.com\tFALSE\t") {
		t.Errorf("bare domain should set includeSubdomains FALSE: %q", lines[2])
	}
}
