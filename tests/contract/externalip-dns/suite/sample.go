package suite

import (
	"context"

	"github.com/miekg/dns"

	"github.com/osac-project/osac/tests/contract/externalip-dns/bind"
)

// Querier is the authority access the collector needs: one question per
// call, preserving AA, truncation, response codes and errors. bind.Server
// implements it; negative tests implement it over deliberately faulty
// responders.
type Querier interface {
	Query(ctx context.Context, name string, qtype uint16) (*bind.Answer, error)
}

// Collector samples an authority for one checkpoint's questions.
type Collector struct {
	Server Querier
}

// Questions derives every question a checkpoint requires: the allocation
// A record, every expected ownership marker and every foreign control.
// Names are canonical (FQDN, lower case) so they key samples the same
// way Check normalizes them.
func Questions(expect Expectation, baseline []ForeignRecord) []Question {
	seen := make(map[Question]bool)
	var out []Question
	add := func(name string, qtype uint16) {
		q := Question{Name: canonical(name), Type: qtype}
		if seen[q] {
			return
		}
		seen[q] = true
		out = append(out, q)
	}
	add(expect.Allocation, dns.TypeA)
	for _, marker := range expect.Markers {
		add(marker, dns.TypeTXT)
	}
	for _, fr := range baseline {
		add(fr.Name, fr.Type)
	}
	return out
}

// Sample queries every question of the checkpoint in one pass under the
// given context. Every question lands in Answers or Errors; a question
// missing from both maps means the pass never asked it, and Check treats
// that as a failure rather than evidence.
func (c *Collector) Sample(ctx context.Context, expect Expectation, baseline []ForeignRecord) Sample {
	s := Sample{
		Answers: make(map[Question]*bind.Answer),
		Errors:  make(map[Question]error),
	}
	for _, q := range Questions(expect, baseline) {
		ans, err := c.Server.Query(ctx, q.Name, q.Type)
		if err != nil {
			s.Errors[q] = err
			continue
		}
		s.Answers[q] = ans
	}
	return s
}
