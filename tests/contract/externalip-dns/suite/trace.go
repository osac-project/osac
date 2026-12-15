package suite

import (
	"fmt"
	"sort"
	"strings"

	"github.com/miekg/dns"

	"github.com/osac-project/osac/tests/contract/externalip-dns/publisher"
)

// opKind classifies one RFC 2136 UPDATE operation.
type opKind string

const (
	opInsert      opKind = "insert"
	opRemoveRRset opKind = "remove-rrset"
	opRemoveName  opKind = "remove-name"
)

// traceOp is one classified operation from an accepted UPDATE message.
// Key is "name|TYPE", lowercase; a whole-name deletion keeps the RR's
// wire form (type ANY) and matches every allowed type of its name.
type traceOp struct {
	Kind opKind
	Key  string
}

func opKey(name string, rtype uint16) string {
	return strings.ToLower(dns.Fqdn(name)) + "|" + dns.TypeToString[rtype]
}

// classifyUpdateOps walks the accepted UPDATE messages in order and
// classifies every operation RR per RFC 2136 section 2.5: class IN with
// rdata is an insertion; class NONE with a concrete type is a
// single-RR/RRset deletion; class ANY with a concrete type is an RRset
// deletion; class ANY with type ANY is a whole-name deletion. Any other
// combination is an error. Operations keep their message order.
func classifyUpdateOps(entries []publisher.TraceEntry) ([]traceOp, error) {
	var ops []traceOp
	for i, e := range entries {
		if e.Err != nil || e.Response == nil || e.Response.Rcode != dns.RcodeSuccess {
			return nil, fmt.Errorf("exchange %d was not an accepted update: %+v", i, e)
		}
		for _, rr := range e.Request.Ns {
			h := rr.Header()
			key := opKey(h.Name, h.Rrtype)
			switch {
			case h.Class == dns.ClassINET:
				ops = append(ops, traceOp{opInsert, key})
			case h.Class == dns.ClassNONE:
				ops = append(ops, traceOp{opRemoveRRset, key})
			case h.Class == dns.ClassANY && h.Rrtype == dns.TypeANY:
				ops = append(ops, traceOp{opRemoveName, key})
			case h.Class == dns.ClassANY:
				ops = append(ops, traceOp{opRemoveRRset, key})
			default:
				return nil, fmt.Errorf("exchange %d carries an unclassifiable operation: class %s type %s for %s",
					i, dns.ClassToString[h.Class], dns.TypeToString[h.Rrtype], key)
			}
		}
	}
	return ops, nil
}

// inspectUpdateOps proves every accepted operation stays within the
// allowed records ("name|TYPE" keys) and that each allowed record was
// both inserted and removed through the publisher's own updates.
// Whole-name deletions count as removing every allowed type of their
// name. The ordered operations are returned for evidence.
func inspectUpdateOps(entries []publisher.TraceEntry, allowed map[string]bool) ([]traceOp, error) {
	ops, err := classifyUpdateOps(entries)
	if err != nil {
		return nil, err
	}
	inserted := map[string]bool{}
	removed := map[string]bool{}
	for i, op := range ops {
		switch op.Kind {
		case opInsert:
			if !allowed[op.Key] {
				return nil, fmt.Errorf("operation %d (%s) inserted the unexpected record %s", i, op.Kind, op.Key)
			}
			inserted[op.Key] = true
		case opRemoveRRset:
			if !allowed[op.Key] {
				return nil, fmt.Errorf("operation %d (%s) removed the unexpected record %s", i, op.Kind, op.Key)
			}
			removed[op.Key] = true
		case opRemoveName:
			name := strings.TrimSuffix(op.Key, "|"+dns.TypeToString[dns.TypeANY])
			matched := false
			for key := range allowed {
				if strings.SplitN(key, "|", 2)[0] == name {
					matched = true
					removed[key] = true
				}
			}
			if !matched {
				return nil, fmt.Errorf("operation %d (%s) removed the unexpected name %s", i, op.Kind, name)
			}
		}
	}
	var missing []string
	for key := range allowed {
		if !inserted[key] {
			missing = append(missing, "inserted "+key)
		}
		if !removed[key] {
			missing = append(missing, "removed "+key)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("the publisher never %s", strings.Join(missing, "; never "))
	}
	return ops, nil
}
