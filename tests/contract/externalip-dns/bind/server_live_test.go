//go:build bindlive

package bind

import (
	"context"
	"os"
	"testing"
	"time"
)

const testZone = "k4m7s.access.example.test"

func TestIsolatedServers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	s1, err := Start(ctx, testZone)
	if err != nil {
		t.Fatalf("start first server: %v", err)
	}
	t.Cleanup(func() { _ = s1.Stop() })

	s2, err := Start(ctx, testZone)
	if err != nil {
		t.Fatalf("start second server: %v", err)
	}
	t.Cleanup(func() { _ = s2.Stop() })

	if s1.Addr() == s2.Addr() {
		t.Fatalf("expected distinct addresses, both %s", s1.Addr())
	}
	k1, k2 := s1.Key(), s2.Key()
	if k1.Name == k2.Name || k1.SecretB64 == k2.SecretB64 {
		t.Fatal("expected distinct ephemeral keys")
	}

	for _, s := range []*Server{s1, s2} {
		if err := s.authoritative(ctx); err != nil {
			t.Fatalf("server %s not authoritative before stop: %v", s.Addr(), err)
		}
	}

	if err := s1.Stop(); err != nil {
		t.Fatalf("stop first server: %v", err)
	}
	if _, err := os.Stat(s1.dir); !os.IsNotExist(err) {
		t.Fatalf("stop left files behind: %s", s1.dir)
	}
	if err := s1.Stop(); err != nil {
		t.Fatalf("double cleanup must be safe: %v", err)
	}
	if err := s2.authoritative(ctx); err != nil {
		t.Fatalf("second server unusable after stopping first: %v", err)
	}
}
