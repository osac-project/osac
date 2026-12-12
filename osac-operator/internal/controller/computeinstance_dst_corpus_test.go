/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"flag"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2" //nolint:revive,staticcheck
	. "github.com/onsi/gomega"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var dstCorpus = flag.Bool("dst-corpus", false, "replay each selected VM lifecycle scenario with all checked-in seeds")

// Stable inputs for local exploration. Scenario definitions supply the fixed
// regressions. A corpus run varies the ordering of events at equal virtual time.
var dstCorpusSeeds = [...]uint64{
	1, 2, 3, 4, 5, 6, 7, 8, 9, 10,
	11, 12, 13, 14, 15, 16, 17, 18, 19, 20,
	21, 22, 23, 24, 25, 26, 27, 28, 29, 30,
	31, 32, 33, 34, 35, 36, 37, 38, 39, 40,
	41, 42, 43, 44, 45, 46, 47, 48, 49, 50,
	51, 52, 53, 54, 55, 56, 57, 58, 59, 60,
	61, 62, 63, 64, 65, 66, 67, 68, 69, 70,
	71, 72, 73, 74, 75, 76, 77, 78, 79, 80,
	81, 82, 83, 84, 85, 86, 87, 88, 89, 90,
	91, 92, 93, 94, 95, 96, 97, 98, 99, 100,
}

type dstBudget struct {
	maxEvents      int
	maxVirtualTime time.Duration
}

var dstDefaultBudget = dstBudget{maxEvents: 2_000, maxVirtualTime: time.Hour}

type dstReplay struct {
	trace                                                 []string
	ready, deleted                                        bool
	eventsRun, pendingEvents, acceptedJobs, liveResources int
}

func replayDSTScenario(ctx SpecContext, name string, run func(*dstSimulation)) {
	GinkgoHelper()
	seeds := []uint64{*dstSeed}
	if *dstCorpus {
		seeds = dstCorpusSeeds[:]
	}
	for _, seed := range seeds {
		replay := func() dstReplay {
			sim := newDSTSimulation(ctx, name, seed, dstSourceRevision())
			defer func() {
				if failure := recover(); failure != nil {
					GinkgoWriter.Printf("failed replay:\n%s\n", sim.traceText())
					panic(failure)
				}
			}()
			run(sim)
			return dstReplay{
				trace: sim.trace, ready: sim.ready, deleted: sim.deleted, eventsRun: sim.eventsRun,
				pendingEvents: len(sim.events), acceptedJobs: len(sim.evidence.accepted), liveResources: len(sim.resources),
			}
		}
		first, second := replay(), replay()
		Expect(second).To(Equal(first), "scenario %s seed %d did not replay", name, seed)
		if !*dstCorpus {
			GinkgoWriter.Printf("trace:\n%s\n", strings.Join(first.trace, "\n"))
		}
	}
	if *dstCorpus {
		GinkgoWriter.Printf("scenario=%s replayed %d seeds twice\n", name, len(seeds))
	}
}

func (s *dstSimulation) trackFault(name string) func() {
	s.pendingFaults[name] = true
	return func() { delete(s.pendingFaults, name) }
}

func (s *dstSimulation) outstandingFaults() []string {
	return slices.Sorted(maps.Keys(s.pendingFaults))
}

func (s *dstSimulation) recordPhase() {
	phase := "fault-free-drain"
	if len(s.pendingFaults) != 0 {
		phase = "fault-injection"
	}
	if phase != s.phase {
		s.phase = phase
		s.record("simulation phase=%s pendingFaults=%v", phase, s.outstandingFaults())
	}
}

func (s *dstSimulation) budgetFailure(limit string) error {
	pending := make([]string, 0, min(len(s.events), 10))
	for _, event := range s.events[:min(len(s.events), 10)] {
		pending = append(pending, fmt.Sprintf("%s@%s", event.name, event.at.Sub(s.start)))
	}
	resources := make([]string, 0, len(s.resources))
	for _, resource := range s.resources {
		resources = append(resources, fmt.Sprintf("%T:%s uid=%s owner=%s", resource, client.ObjectKeyFromObject(resource),
			resource.GetUID(), resource.GetLabels()[computeInstanceIDVMLabel]))
	}
	var liveJobs []int
	for _, op := range s.evidence.accepted {
		if op.creates && !s.evidence.settled[op.id] {
			liveJobs = append(liveJobs, op.id)
		}
	}
	return fmt.Errorf("%s budget exhausted (%s): events=%d/%d virtualTime=%s/%s pendingWork=%d %v pendingFaults=%v liveResources=%v createCapableJobs=%v",
		s.phase, limit, s.eventsRun, s.budget.maxEvents, s.clock.Since(s.start), s.budget.maxVirtualTime,
		len(s.events), pending, s.outstandingFaults(), resources, liveJobs)
}

var _ = Describe("ComputeInstance DST budgets", Label(computeInstanceDSTLabel), func() {
	It("reports pending work and resources at the cumulative event limit", func(ctx SpecContext) {
		replayDSTScenario(ctx, "event-budget-exhaustion", func(s *dstSimulation) {
			s.reconcile()
			s.drain(func() {})
			Expect(s.resources).NotTo(BeEmpty())
			// Give the next drain two events. The budget includes work already run.
			s.budget.maxEvents = s.eventsRun + 2
			var run func()
			run = func() { s.schedule(0, "continuously requeued test work", run) }
			s.schedule(0, "continuously requeued test work", run)
			err := s.runEvents(func() {})
			Expect(err).To(MatchError(ContainSubstring("fault-free-drain budget exhausted (event limit)")))
			Expect(err.Error()).To(ContainSubstring("pendingWork=1"))
			Expect(err.Error()).To(ContainSubstring("continuously requeued test work"))
			Expect(err.Error()).To(ContainSubstring("liveResources=["))
			Expect(err.Error()).To(ContainSubstring("owner=" + dstAPIID))
			Expect(s.eventsRun).To(Equal(s.budget.maxEvents))
			s.record("expected failure: %v", err)
		})
	})

	It("rejects work scheduled beyond one hour of virtual time", func(ctx SpecContext) {
		replayDSTScenario(ctx, "virtual-time-budget-exhaustion", func(s *dstSimulation) {
			atLimitRan, beyondLimitRan := false, false
			s.schedule(time.Hour, "last allowed event", func() { atLimitRan = true })
			s.schedule(time.Hour+time.Second, "beyond virtual deadline", func() { beyondLimitRan = true })
			err := s.runEvents(func() {})
			Expect(err).To(MatchError(ContainSubstring("fault-free-drain budget exhausted (virtual time limit)")))
			Expect(err.Error()).To(ContainSubstring("beyond virtual deadline@1h0m1s"))
			Expect(atLimitRan).To(BeTrue())
			Expect(beyondLimitRan).To(BeFalse())
			Expect(s.clock.Since(s.start)).To(Equal(time.Hour))
			s.record("expected failure: %v", err)
		})
	})
})
