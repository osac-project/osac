// Package txtexpect derives expected external-dns ownership names and
// values independently of the pinned publisher code. It re-implements
// the qualified registry configuration's naming rules so the contract
// suite can verify emitted markers without importing them from the
// implementation under test.
package txtexpect

import (
	"errors"
	"fmt"
	"strings"
)

// ErrNotHeritage identifies a TXT value that is not an external-dns
// ownership marker.
var ErrNotHeritage = errors.New("value is not external-dns heritage")

const heritage = "external-dns"

// Heritage is the decoded content of an ownership TXT value.
type Heritage struct {
	Owner       string
	Resource    string
	OwnedRecord string
}

// ServiceName splits a resource label of the form
// service/<namespace>/<name> into its namespace and name.
func (h Heritage) ServiceName() (namespace, name string, ok bool) {
	parts := strings.Split(h.Resource, "/")
	if len(parts) != 3 || parts[0] != "service" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// MarkerNames independently derives the expected legacy and typed
// ownership TXT FQDNs for an allocation FQDN under the qualified registry
// prefix. DNS names compare case-insensitively, so the input is
// normalized to lower case before derivation.
func MarkerNames(fqdn, prefix string) (legacy, typed string, err error) {
	p := strings.ToLower(prefix)
	name := strings.ToLower(strings.TrimSuffix(fqdn, "."))
	if !strings.Contains(name, ".") {
		return "", "", fmt.Errorf("allocation %q needs at least one dot", fqdn)
	}
	if err := FitsWireLimits(name); err != nil {
		return "", "", err
	}
	first, rest, _ := strings.Cut(name, ".")
	legacy = p + first + "." + rest + "."
	typed = p + "a-" + first + "." + rest + "."
	for _, marker := range []string{legacy, typed} {
		if err := FitsWireLimits(marker); err != nil {
			return "", "", err
		}
	}
	return legacy, typed, nil
}

// MarkerDecodesTo reports whether marker maps back to fqdn under the
// configured prefix. It mirrors the pinned mapper's decode precedence:
// after the prefix, a known record-type segment (a-, aaaa-, cname-, ns-)
// is stripped first and only the typed interpretation remains; any other
// first segment decodes as the legacy shape.
func MarkerDecodesTo(marker, prefix, fqdn string) bool {
	p := strings.ToLower(prefix)
	m := strings.ToLower(strings.TrimSuffix(marker, "."))
	if !strings.HasPrefix(m, p) {
		return false
	}
	f := strings.ToLower(strings.TrimSuffix(fqdn, "."))
	first, rest, found := strings.Cut(f, ".")
	if !found {
		return false
	}
	seg, nameRest, found := strings.Cut(strings.TrimPrefix(m, p), ".")
	if !found || nameRest != rest {
		return false
	}
	base, rtype := decodeFirstLabel(seg)
	if base != first {
		return false
	}
	// The qualified configuration publishes A records, so the decoded
	// marker must be the typed A shape or the untyped legacy shape.
	return rtype == "a" || rtype == ""
}

// decodeFirstLabel strips a leading record-type segment the way the
// pinned mapper does and returns the original first label and type.
func decodeFirstLabel(seg string) (base, rtype string) {
	head, _, found := strings.Cut(seg, "-")
	if !found {
		return seg, ""
	}
	for _, t := range []string{"a", "aaaa", "cname", "ns"} {
		if head == t {
			return strings.TrimPrefix(seg, t+"-"), t
		}
	}
	return seg, ""
}

// ParseHeritage decodes an ownership TXT value. It returns
// ErrNotHeritage for values without an external-dns heritage token.
// Token acceptance mirrors the pinned parser: only well-formed
// key=value tokens are considered, anything else is skipped.
func ParseHeritage(txt string) (Heritage, error) {
	var h Heritage
	found := false
	for _, token := range strings.Split(strings.Trim(txt, "\""), ",") {
		parts := strings.Split(token, "=")
		if len(parts) != 2 {
			continue
		}
		key, val := parts[0], parts[1]
		if key == "heritage" {
			if val != heritage {
				return Heritage{}, ErrNotHeritage
			}
			found = true
			continue
		}
		if strings.HasPrefix(key, heritage+"/") {
			switch strings.TrimPrefix(key, heritage+"/") {
			case "owner":
				h.Owner = val
			case "resource":
				h.Resource = val
			case "ownedRecord":
				h.OwnedRecord = val
			}
		}
	}
	if !found {
		return Heritage{}, ErrNotHeritage
	}
	return h, nil
}

// FitsWireLimits reports whether fqdn fits the DNS wire format: every
// label at most 63 octets and the wire encoding at most 255 octets. The
// wire encoding carries one length octet per label plus the terminating
// root octet, so it is the presentation length plus two after the
// trailing dot is stripped.
func FitsWireLimits(fqdn string) error {
	name := strings.TrimSuffix(fqdn, ".")
	for _, label := range strings.Split(name, ".") {
		if label == "" {
			return fmt.Errorf("%q: empty label", fqdn)
		}
		if len(label) > 63 {
			return fmt.Errorf("%q: label %q exceeds 63 octets", fqdn, label)
		}
	}
	if wire := len(name) + 2; wire > 255 {
		return fmt.Errorf("%q: name exceeds 255 wire octets (%d)", fqdn, wire)
	}
	return nil
}

// OwnerNameCollision reports whether two allocation first labels produce
// overlapping ownership marker names under the configured prefix, meaning
// one name could claim the other's marker. It compares marker names only;
// an allocation whose first label begins with the prefix can also collide
// with another allocation's A record name, which callers must check
// separately.
func OwnerNameCollision(a, b, prefix string) bool {
	p := strings.ToLower(prefix)
	aSet := map[string]bool{
		p + strings.ToLower(a):        true,
		p + "a-" + strings.ToLower(a): true,
	}
	for _, m := range []string{
		p + strings.ToLower(b),
		p + "a-" + strings.ToLower(b),
	} {
		if aSet[m] {
			return true
		}
	}
	return false
}
