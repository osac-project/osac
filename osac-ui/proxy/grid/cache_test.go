package grid

import (
	"testing"
	"time"
)

func TestTokenCache_SetGet(t *testing.T) {
	c := NewTokenCache()
	c.Set("alice", "grid1", "sha256~token", time.Hour)

	token, ok := c.Get("alice", "grid1")
	if !ok || token != "sha256~token" {
		t.Fatalf("expected cached token, got %q ok=%v", token, ok)
	}

	// Per-session, per-grid isolation.
	if _, ok := c.Get("bob", "grid1"); ok {
		t.Error("expected no token for another session")
	}
	if _, ok := c.Get("alice", "grid2"); ok {
		t.Error("expected no token for another grid")
	}
}

func TestTokenCache_Expiry(t *testing.T) {
	c := NewTokenCache()
	now := time.Now()
	c.now = func() time.Time { return now }

	c.Set("alice", "grid1", "t", time.Minute)
	if _, ok := c.Get("alice", "grid1"); !ok {
		t.Fatal("expected token before expiry")
	}

	c.now = func() time.Time { return now.Add(2 * time.Minute) }
	if _, ok := c.Get("alice", "grid1"); ok {
		t.Error("expected no token after expiry")
	}
}

func TestTokenCache_Invalidate(t *testing.T) {
	c := NewTokenCache()
	c.Set("alice", "grid1", "t", time.Hour)
	c.Invalidate("alice", "grid1")
	if _, ok := c.Get("alice", "grid1"); ok {
		t.Error("expected token to be invalidated")
	}
}

func TestTokenCache_NonPositiveTTLIgnored(t *testing.T) {
	c := NewTokenCache()
	c.Set("alice", "grid1", "t", 0)
	if _, ok := c.Get("alice", "grid1"); ok {
		t.Error("expected zero TTL to be ignored")
	}
}

func TestTokenCache_SetSweepsExpiredEntries(t *testing.T) {
	now := time.Unix(1000, 0)
	c := &TokenCache{entries: map[cacheKey]tokenEntry{}, now: func() time.Time { return now }}

	// An entry whose key is never requested again must still be reclaimed.
	c.entries[cacheKey{"gone-session", "g1"}] = tokenEntry{token: "t", expiresAt: now}
	c.Set("live-session", "g2", "t2", time.Hour)

	// Inspect the map directly: Get returns false for expired entries even
	// when they are still present, so it cannot prove the sweep removed this.
	c.mu.RLock()
	_, swept := c.entries[cacheKey{"gone-session", "g1"}]
	c.mu.RUnlock()
	if swept {
		t.Error("expected expired entry to be removed from the map by the Set sweep")
	}
	if _, ok := c.Get("live-session", "g2"); !ok {
		t.Error("expected live entry to survive the Set sweep")
	}
}
