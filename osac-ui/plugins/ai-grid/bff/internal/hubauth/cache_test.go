package hubauth

import (
	"testing"
	"time"
)

func TestTokenCacheExpiry(t *testing.T) {
	c := NewTokenCache()
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }
	caller := Caller{Subject: "sub", Username: "user"}
	c.Set(caller, "tok", time.Minute)
	if got, ok := c.Get(caller); !ok || got != "tok" {
		t.Fatalf("Get = %q %v", got, ok)
	}
	now = now.Add(2 * time.Minute)
	if _, ok := c.Get(caller); ok {
		t.Fatal("expected expired")
	}
}

func TestTokenCacheSeparatesCallers(t *testing.T) {
	c := NewTokenCache()
	caller := Caller{Subject: "sub", Username: "Provider-admin"}
	c.Set(caller, "tok", time.Minute)
	for _, other := range []Caller{
		{Subject: "other", Username: "Provider-admin"},
		{Subject: "sub", Username: "provider-admin"},
	} {
		if _, ok := c.Get(other); ok {
			t.Fatalf("returned a token for a different caller: %+v", other)
		}
	}
	c.Invalidate(caller, "prior-token")
	if _, ok := c.Get(caller); !ok {
		t.Fatal("removed a newer token after an older token was rejected")
	}
	c.Invalidate(caller, "tok")
	if _, ok := c.Get(caller); ok {
		t.Fatal("retained the rejected token")
	}
}
