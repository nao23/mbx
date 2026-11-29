package mcpgateway

import (
	"sync"
	"time"
)

// tokenCache keeps a source's token until shortly before it expires.
type tokenCache struct {
	src     source
	mu      sync.Mutex
	token   string
	expires time.Time
}

func (c *tokenCache) get() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expires.Add(-30*time.Second)) {
		return c.token, nil
	}
	tok, expires, err := c.src.token()
	if err != nil {
		return "", err
	}
	if expires.IsZero() {
		expires = time.Now().Add(5 * time.Minute) // no expiry given; get it again in a while
	}
	c.token, c.expires = tok, expires
	return c.token, nil
}
