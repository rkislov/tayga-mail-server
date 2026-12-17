package auth

import (
	"crypto/sha256"
	"sync"
	"time"
)

type cacheEntry struct {
	ok        bool
	checked   int64
	userID    string
	expiresAt time.Time
}

// authCache is a simple in-memory TTL cache for LDAP auth results.
type authCache struct {
	mu     sync.RWMutex
	ttl    time.Duration
	negTTL time.Duration
	items  map[string]cacheEntry
}

func newAuthCache(ttl time.Duration) *authCache {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	ttl = min(ttl, 5*time.Minute)
	neg := ttl / 10
	if neg < 30*time.Second {
		neg = 30 * time.Second
	}
	if neg > ttl {
		neg = ttl
	}
	return &authCache{
		ttl:    ttl,
		negTTL: neg,
		items:  make(map[string]cacheEntry),
	}
}

func cacheKey(email, password string) string {
	// Bind password into key so password changes invalidate cache.
	// Not stored in cleartext beyond process memory of the map key.
	sum := sha256.Sum256([]byte(email + "\x00" + password))
	return string(sum[:])
}

func (c *authCache) get(email, password string) (cacheEntry, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	e, exists := c.items[cacheKey(email, password)]
	if !exists || time.Now().After(e.expiresAt) {
		return cacheEntry{}, false
	}
	return e, true
}

func (c *authCache) setOK(email, password string, userID string, checked time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items[cacheKey(email, password)] = cacheEntry{
		ok: true, checked: checked.UnixMilli(),
		userID:    userID,
		expiresAt: time.Now().Add(c.ttl),
	}
}

func (c *authCache) setFail(email, password string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items[cacheKey(email, password)] = cacheEntry{
		ok:        false,
		expiresAt: time.Now().Add(c.negTTL),
	}
}
