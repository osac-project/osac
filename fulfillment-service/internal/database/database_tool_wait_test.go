package database

import (
	"net/url"
	"testing"
)

func TestDatabaseWaitURLDropsPoolOptions(t *testing.T) {
	got, err := databaseWaitURL(
		"postgres://svc@postgres:5432/svc?sslmode=verify-full&pool_max_conns=8&pool_min_conns=1",
	)
	if err != nil {
		t.Fatalf("databaseWaitURL: %v", err)
	}
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("parse %q: %v", got, err)
	}
	query := parsed.Query()
	for _, key := range []string{"pool_max_conns", "pool_min_conns"} {
		if query.Has(key) {
			t.Errorf("wait URL kept %q: %s", key, got)
		}
	}
	if query.Get("connect_timeout") != "1" {
		t.Errorf("wait URL lost connect_timeout: %s", got)
	}
	if query.Get("sslmode") != "verify-full" {
		t.Errorf("wait URL lost sslmode: %s", got)
	}
}

func TestDatabaseWaitURLRejectsMalformedURL(t *testing.T) {
	if _, err := databaseWaitURL("postgres://svc@postgres:not-a-port/svc"); err == nil {
		t.Fatal("expected an error for a malformed URL")
	}
}
