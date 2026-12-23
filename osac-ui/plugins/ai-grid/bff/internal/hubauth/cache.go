package hubauth

import (
	"sync"
	"time"
)

type tokenEntry struct {
	token     string
	expiresAt time.Time
}

// TokenCache stores hub OAuth tokens for the validated OSAC subject and username.
type TokenCache struct {
	mu      sync.RWMutex
	entries map[Caller]tokenEntry
	now     func() time.Time
}

func NewTokenCache() *TokenCache {
	return &TokenCache{entries: map[Caller]tokenEntry{}, now: time.Now}
}

func (c *TokenCache) Get(caller Caller) (string, bool) {
	if !caller.valid() {
		return "", false
	}
	c.mu.RLock()
	e, ok := c.entries[caller]
	c.mu.RUnlock()
	if !ok {
		return "", false
	}
	if !c.now().Before(e.expiresAt) {
		c.mu.Lock()
		if cur, still := c.entries[caller]; still && !c.now().Before(cur.expiresAt) {
			delete(c.entries, caller)
		}
		c.mu.Unlock()
		return "", false
	}
	return e.token, true
}

func (c *TokenCache) Set(caller Caller, token string, ttl time.Duration) {
	if ttl <= 0 || !caller.valid() || token == "" {
		return
	}
	c.mu.Lock()
	now := c.now()
	for key, entry := range c.entries {
		if !now.Before(entry.expiresAt) {
			delete(c.entries, key)
		}
	}
	c.entries[caller] = tokenEntry{token: token, expiresAt: now.Add(ttl)}
	c.mu.Unlock()
}

func (c *TokenCache) Invalidate(caller Caller, token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, exists := c.entries[caller]; exists && entry.token == token {
		delete(c.entries, caller)
	}
}
