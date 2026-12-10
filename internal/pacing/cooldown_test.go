package pacing

import (
	"testing"
	"time"
)

var base = time.Date(2026, 12, 10, 21, 0, 0, 0, time.UTC)

func TestCooldownReportsAnActiveWindow(t *testing.T) {
	c := NewCooldown()
	deadline := base.Add(time.Hour)
	c.Trip("youtube.com", deadline)

	got, ok := c.Until("youtube.com", base)
	if !ok {
		t.Fatal("expected youtube.com to be cooling down")
	}
	if !got.Equal(deadline) {
		t.Errorf("deadline = %v, want %v", got, deadline)
	}
}

func TestCooldownIsPerProvider(t *testing.T) {
	c := NewCooldown()
	c.Trip("youtube.com", base.Add(time.Hour))

	if _, ok := c.Until("ewuplus.com", base); ok {
		t.Error("one provider's cooldown must not stall another's")
	}
}

func TestCooldownExpiresAndClears(t *testing.T) {
	c := NewCooldown()
	c.Trip("youtube.com", base.Add(time.Hour))

	if _, ok := c.Until("youtube.com", base.Add(2*time.Hour)); ok {
		t.Error("a past deadline must not report as cooling down")
	}
	// After an elapsed read the key is cleared, so a fresh check at the original
	// time also reports clear — the entry is gone, not merely ignored.
	if _, ok := c.Until("youtube.com", base); ok {
		t.Error("an elapsed cooldown should have been cleared")
	}
}

func TestCooldownOnlyExtends(t *testing.T) {
	c := NewCooldown()
	longer := base.Add(time.Hour)
	c.Trip("youtube.com", longer)
	// A later but shorter backoff must not cut the longer one short.
	c.Trip("youtube.com", base.Add(10*time.Minute))

	got, ok := c.Until("youtube.com", base)
	if !ok || !got.Equal(longer) {
		t.Errorf("deadline = %v (ok=%v), want the longer %v", got, ok, longer)
	}
}

func TestCooldownIgnoresEmptyKey(t *testing.T) {
	c := NewCooldown()
	c.Trip("", base.Add(time.Hour))
	if _, ok := c.Until("", base); ok {
		t.Error("an empty provider key must never be treated as cooling down")
	}
}
