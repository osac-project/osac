package txtexpect

import (
	"errors"
	"strings"
	"testing"
)

const (
	testSuffix = "k4m7s.access.example.test"
	testPrefix = "external-dns-"
)

var (
	long48 = strings.Repeat("w", 48)
	long55 = strings.Repeat("w", 55)
	long63 = strings.Repeat("w", 63)
	long64 = strings.Repeat("w", 64)
)

func TestMarkerNames(t *testing.T) {
	tests := []struct {
		fqdn    string
		legacy  string
		typed   string
		wantErr string
	}{
		{fqdn: "web." + testSuffix, legacy: testPrefix + "web." + testSuffix + ".", typed: testPrefix + "a-web." + testSuffix + "."},
		{fqdn: "team-a-web." + testSuffix, legacy: testPrefix + "team-a-web." + testSuffix + ".", typed: testPrefix + "a-team-a-web." + testSuffix + "."},
		{fqdn: long48 + "." + testSuffix, legacy: testPrefix + long48 + "." + testSuffix + ".", typed: testPrefix + "a-" + long48 + "." + testSuffix + "."},
		{fqdn: "web." + testSuffix + ".", legacy: testPrefix + "web." + testSuffix + ".", typed: testPrefix + "a-web." + testSuffix + "."},
		{fqdn: "web", wantErr: "at least one dot"},
		{fqdn: ".web." + testSuffix, wantErr: "empty label"},
		{fqdn: long64 + "." + testSuffix, wantErr: "63"},
		{fqdn: long55 + "." + testSuffix, wantErr: "63"},
		{fqdn: "web." + strings.Repeat(long63+".", 4) + testSuffix, wantErr: "255"},
	}
	for _, tc := range tests {
		legacy, typed, err := MarkerNames(tc.fqdn, testPrefix)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("MarkerNames(%q): want error mentioning %q, got %v", tc.fqdn, tc.wantErr, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("MarkerNames(%q): %v", tc.fqdn, err)
			continue
		}
		if legacy != tc.legacy || typed != tc.typed {
			t.Errorf("MarkerNames(%q): want (%s, %s), got (%s, %s)", tc.fqdn, tc.legacy, tc.typed, legacy, typed)
		}
		if err := FitsWireLimits(legacy); err != nil {
			t.Errorf("legacy marker %q exceeds wire limits: %v", legacy, err)
		}
		if err := FitsWireLimits(typed); err != nil {
			t.Errorf("typed marker %q exceeds wire limits: %v", typed, err)
		}
	}
}

func TestMarkerDecodesTo(t *testing.T) {
	fqdn := "web." + testSuffix
	tests := []struct {
		marker string
		fqdn   string
		want   bool
	}{
		{marker: testPrefix + "web." + testSuffix + ".", fqdn: fqdn, want: true},
		{marker: testPrefix + "a-web." + testSuffix + ".", fqdn: fqdn, want: true},
		{marker: testPrefix + "a-team-a-web." + testSuffix + ".", fqdn: "team-a-web." + testSuffix, want: true},
		{marker: testPrefix + "a-" + long48 + "." + testSuffix + ".", fqdn: long48 + "." + testSuffix, want: true},
		{marker: testPrefix + "web." + testSuffix + ".", fqdn: "other." + testSuffix, want: false},
		{marker: testPrefix + "a-web." + testSuffix + ".", fqdn: "team-a-web." + testSuffix, want: false},
		// The typed marker of "web" never decodes to the reserved name
		// "a-web": the pinned mapper strips the type segment first.
		{marker: testPrefix + "a-web." + testSuffix + ".", fqdn: "a-web." + testSuffix, want: false},
		// The legacy marker of a type-prefixed name decodes only after
		// the type strip, so it does not decode to the literal name.
		{marker: testPrefix + "cname-web." + testSuffix + ".", fqdn: "cname-web." + testSuffix, want: false},
		{marker: "other-prefix-web." + testSuffix + ".", fqdn: fqdn, want: false},
		{marker: testPrefix + "web." + testSuffix + ".", fqdn: fqdn + "x", want: false},
	}
	for _, tc := range tests {
		if got := MarkerDecodesTo(tc.marker, testPrefix, tc.fqdn); got != tc.want {
			t.Errorf("MarkerDecodesTo(%q, %q) = %v, want %v", tc.marker, tc.fqdn, got, tc.want)
		}
	}
}

func TestParseHeritage(t *testing.T) {
	value := `"heritage=external-dns,external-dns/owner=fixture-publisher,external-dns/resource=service/ns1/svc-web"`
	h, err := ParseHeritage(value)
	if err != nil {
		t.Fatalf("ParseHeritage: %v", err)
	}
	if h.Owner != "fixture-publisher" {
		t.Errorf("owner: got %q", h.Owner)
	}
	if h.Resource != "service/ns1/svc-web" {
		t.Errorf("resource: got %q", h.Resource)
	}
	ns, name, ok := h.ServiceName()
	if !ok || ns != "ns1" || name != "svc-web" {
		t.Errorf("ServiceName: got (%q, %q, %v)", ns, name, ok)
	}

	unquoted := "heritage=external-dns,external-dns/owner=fixture-publisher"
	h, err = ParseHeritage(unquoted)
	if err != nil || h.Owner != "fixture-publisher" {
		t.Errorf("unquoted value: got (%v, %v)", h, err)
	}

	foreign := "heritage=other-system,external-dns/owner=x"
	if _, err := ParseHeritage(foreign); !errors.Is(err, ErrNotHeritage) {
		t.Errorf("foreign heritage: want ErrNotHeritage, got %v", err)
	}
	noHeritage := "external-dns/owner=x"
	if _, err := ParseHeritage(noHeritage); !errors.Is(err, ErrNotHeritage) {
		t.Errorf("missing heritage: want ErrNotHeritage, got %v", err)
	}
	// Tokens without a key=value shape are ignored, not fatal.
	noisy := `"heritage=external-dns,garbage,external-dns/owner=fixture-publisher"`
	h, err = ParseHeritage(noisy)
	if err != nil || h.Owner != "fixture-publisher" {
		t.Errorf("noisy value: got (%v, %v)", h, err)
	}

	// A resource that is not service/<ns>/<name> does not parse as one.
	bad := "heritage=external-dns,external-dns/owner=x,external-dns/resource=not-a-service"
	h, err = ParseHeritage(bad)
	if err != nil {
		t.Fatalf("malformed resource: %v", err)
	}
	if _, _, ok := h.ServiceName(); ok {
		t.Fatal("a non-service resource must not parse as a service")
	}
}

func TestFitsWireLimits(t *testing.T) {
	if err := FitsWireLimits("web." + testSuffix + "."); err != nil {
		t.Errorf("valid name rejected: %v", err)
	}
	if err := FitsWireLimits(long63 + "." + testSuffix + "."); err != nil {
		t.Errorf("63-octet label rejected: %v", err)
	}
	if err := FitsWireLimits(long64 + "." + testSuffix + "."); err == nil {
		t.Error("64-octet label accepted")
	}
	longRest := strings.Repeat("y", 240) + "." + testSuffix + "."
	if err := FitsWireLimits("web." + strings.TrimSuffix(longRest, ".")); err == nil {
		t.Error("name exceeding 255 wire octets accepted")
	}

	// Wire-format boundary: the encoding carries one length octet per
	// label plus the root octet, so a presentation length of 253 is
	// wire 255 (accepted) and 254 is wire 256 (rejected).
	base := strings.Repeat(long63+".", 3) // three 63-octet labels
	if err := FitsWireLimits(base + strings.Repeat("a", 35) + "." + testSuffix); err != nil {
		t.Errorf("presentation 253 (wire 255) rejected: %v", err)
	}
	if err := FitsWireLimits(base + strings.Repeat("a", 36) + "." + testSuffix); err == nil {
		t.Error("presentation 254 (wire 256) accepted")
	}
}

func TestOwnerNameCollision(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{a: "web", b: "team-a-web", want: false},
		{a: "web", b: long48, want: false},
		{a: "web", b: "a-web", want: true},
		{a: "web", b: "web", want: true},
		{a: "team-a-web", b: "a-team-a-web", want: true},
	}
	for _, tc := range tests {
		if got := OwnerNameCollision(tc.a, tc.b, testPrefix); got != tc.want {
			t.Errorf("OwnerNameCollision(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}
