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
	"errors"
	"flag"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

var (
	dstSeed     = flag.Uint64("dst-seed", 1, "seed for VM lifecycle simulation")
	dstRevision = flag.String("dst-revision", "", "source revision label for VM lifecycle simulation")
)

func TestComputeInstanceDST(t *testing.T) {
	revision := "working-tree"
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				revision = setting.Value
			}
		}
	}
	if *dstRevision != "" {
		revision = *dstRevision
	}
	for _, scenario := range []string{"create-delete", "delete-before-launch"} {
		t.Run(scenario, func(t *testing.T) {
			replay := func() []string {
				sim := newDSTSimulation(t, scenario, *dstSeed, revision)
				var sawReady bool
				if scenario == "delete-before-launch" {
					sim.schedule(0, "request delete", sim.delete)
					sim.schedule(time.Second, "stale create observation", sim.reconcile)
				} else {
					sim.schedule(0, "observe create", sim.reconcile)
				}
				sim.drain(func() {
					if sim.ready && !sawReady {
						if !sim.provisionAccepted || sim.provisionLive || len(sim.resources) == 0 {
							sim.fail("ready without completed provisioning and modeled resources")
						}
						sawReady = true
						sim.schedule(0, "request delete", sim.delete)
					}
				})
				if !sim.deleted || len(sim.resources) != 0 {
					sim.fail("delete did not converge")
				}
				if scenario == "create-delete" && (!sawReady || len(sim.aap.launches) != 2) {
					sim.fail("expected readiness, provisioning, and deprovisioning")
				}
				if scenario == "delete-before-launch" && len(sim.aap.launches) != 0 {
					sim.fail("provider job accepted after early delete")
				}
				return sim.trace
			}
			first, second := replay(), replay()
			if !slices.Equal(first, second) {
				t.Fatalf("replay diverged\nfirst: %v\nsecond: %v", first, second)
			}
			t.Logf("trace:\n%s", strings.Join(first, "\n"))
		})
	}
}

func TestComputeInstanceDSTScheduler(t *testing.T) {
	t.Run("retry and requeue timing", func(t *testing.T) {
		sim := newDSTSimulation(t, "scheduler", 1, "test")
		var times []time.Duration
		var run func()
		run = func() {
			times = append(times, sim.clock.Since(sim.start))
			switch len(times) {
			case 1, 2, 4:
				sim.scheduleRequeue(reconcile.Result{RequeueAfter: time.Hour}, errors.New("test error"), run)
			case 3:
				sim.scheduleRequeue(reconcile.Result{RequeueAfter: 4 * time.Second}, nil, run)
			}
		}
		sim.schedule(0, "initial", run)
		sim.drain(func() {})
		want := []time.Duration{0, time.Second, 3 * time.Second, 7 * time.Second, 8 * time.Second}
		if !slices.Equal(times, want) {
			t.Fatalf("event times %v, want %v", times, want)
		}
	})

	t.Run("same-time events and descendants all run", func(t *testing.T) {
		replay := func() []string {
			sim := newDSTSimulation(t, "scheduler", 7, "test")
			var ran []string
			sim.schedule(0, "parent", func() {
				ran = append(ran, "parent")
				sim.schedule(0, "child", func() { ran = append(ran, "child") })
			})
			sim.schedule(0, "peer", func() { ran = append(ran, "peer") })
			sim.drain(func() {})
			return ran
		}
		first, second := replay(), replay()
		if !slices.Equal(first, second) || len(first) != 3 ||
			slices.Index(first, "peer") < 0 || slices.Index(first, "parent") >= slices.Index(first, "child") {
			t.Fatalf("events did not drain in replayable order: %v and %v", first, second)
		}
	})
}
