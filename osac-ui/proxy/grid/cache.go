package grid

import (
	"sync"
	"time"
)

// cacheKey identifies a cached hub token: one token per OSAC session per grid.
// session is an opaque key derived from the OSAC access-token cookie (sha256),
// not preferred_username — see Handler.sessionKey.
type cacheKey struct {
	session string
	gridID  string
}

type tokenEntry struct {
	token     string
	expiresAt time.Time
}

// TokenCache is an in-memory (session, grid) → hub-token cache.
//
// Hub tokens are opaque with a 24 h lifetime and no refresh grant, so entries
// carry a conservative TTL and are also invalidated on any upstream 401 —
// wall-clock expiry alone is never trusted (see OSAC-8173 spike notes).
type TokenCache struct {
	mu      sync.RWMutex
	entries map[cacheKey]tokenEntry
	now     func() time.Time
}

// NewTokenCache returns an empty token cache.
func NewTokenCache() *TokenCache {
	return &TokenCache{
		entries: map[cacheKey]tokenEntry{},
		now:     time.Now,
	}
}

// Get returns the cached token for (session, gridID) if present and not expired.
// Expired entries are deleted so the map does not grow without bound.
func (c *TokenCache) Get(session, gridID string) (string, bool) {
	key := cacheKey{session, gridID}
	c.mu.RLock()
	e, ok := c.entries[key]
	c.mu.RUnlock()
	if !ok {
		return "", false
	}
	if !c.now().Before(e.expiresAt) {
		c.mu.Lock()
		if cur, still := c.entries[key]; still && !c.now().Before(cur.expiresAt) {
			delete(c.entries, key)
		}
		c.mu.Unlock()
		return "", false
	}
	return e.token, true
}

// Set stores a token for (session, gridID) with the given TTL. Expired
// entries are swept here too: Get only reclaims an entry whose exact key is
// requested again, which a rotated session cookie may never do.
func (c *TokenCache) Set(session, gridID, token string, ttl time.Duration) {
	if ttl <= 0 || session == "" {
		return
	}
	c.mu.Lock()
	now := c.now()
	for key, entry := range c.entries {
		if !now.Before(entry.expiresAt) {
			delete(c.entries, key)
		}
	}
	c.entries[cacheKey{session, gridID}] = tokenEntry{token: token, expiresAt: now.Add(ttl)}
	c.mu.Unlock()
}

// Invalidate drops the cached token for (session, gridID), e.g. after a 401.
func (c *TokenCache) Invalidate(session, gridID string) {
	c.mu.Lock()
	delete(c.entries, cacheKey{session, gridID})
	c.mu.Unlock()
}
