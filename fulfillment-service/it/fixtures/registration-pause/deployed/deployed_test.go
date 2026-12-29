/*
Copyright (c) 2026 Red Hat, Inc.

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

package deployed

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	registrationpause "github.com/osac-project/osac/fulfillment-service/it/fixtures/registration-pause"
)

func TestDeployedRegistrationHold(t *testing.T) {
	if os.Getenv("OSAC_REGISTRATION_HOLD_TEST") != "true" {
		t.Skip("Not run: requires explicit OSAC_REGISTRATION_HOLD_TEST=true and an authorized controller")
	}
	RegisterFailHandler(Fail)
	RunSpecs(t, "Existing-observer deployed registration hold")
}

var _ = Describe("existing observer preflight", Label("registration-hold", "area:storage"), func() {
	It("checks permissions and existing VM prerequisites without writes", func(ctx SpecContext) {
		if os.Getenv("OSAC_REGISTRATION_HOLD_PREFLIGHT") != "true" {
			Skip("preflight-only check requires explicit opt-in")
		}
		config, err := loadSettings(os.Getenv("OSAC_REGISTRATION_HOLD_CONFIG"))
		Expect(err).NotTo(HaveOccurred())
		client := newObserver(config)
		DeferCleanup(client.Close)
		client.checkPermissions(ctx, config.Tenant)
		_ = loadSpec(config.SpecFile)
	}, SpecTimeout(time.Minute))
})

var _ = Describe("baseline provisioning health", Serial, Label("registration-hold", "area:storage"), func() {
	// A pre-hold gate for the live scenarios: one plain, never-held VM from the
	// same reviewed spec and observer must register its boot Volume, reach the
	// Running state and tear down normally. Run it with the explicit opt-in
	// below before the hold scenarios; it installs no fixture and holds nothing.
	It("runs a plain VM to Running and removes it", func(ctx SpecContext) {
		if os.Getenv("OSAC_REGISTRATION_HOLD_BASELINE") != "true" {
			Skip("baseline check requires explicit opt-in")
		}
		config, err := loadSettings(os.Getenv("OSAC_REGISTRATION_HOLD_CONFIG"))
		Expect(err).NotTo(HaveOccurred())
		client := newObserver(config)
		DeferCleanup(client.Close)
		client.checkPermissions(ctx, config.Tenant)
		spec := loadSpec(config.SpecFile)
		runID := "rh-" + uuid.New()
		directory, err := os.MkdirTemp(config.JournalDirectory, runID+"-")
		Expect(err).NotTo(HaveOccurred(), "create private run journal directory")
		run := &ownedRun{RunID: runID, Tenant: config.Tenant, Project: config.Project, StartedAt: time.Now().UTC(),
			VMs: []ownedVM{{Name: runID + "-baseline"}}}
		journal := filepath.Join(directory, "vms.json")
		Expect(writeCheckpoint(journal, run)).To(Succeed())
		client.expectNameAbsent(ctx, run, run.VMs[0].Name)
		DeferCleanup(func(cleanupCtx SpecContext) {
			client.cleanupVM(cleanupCtx, run, 0, journal)
			AddReportEntry("baseline VM cleanup", map[string]any{"runID": runID, "vmID": run.VMs[0].ID, "ownedVMAbsent": true})
		}, NodeTimeout(7*time.Minute))
		client.create(ctx, run, 0, spec, journal)
		Eventually(func(g Gomega) { client.expectRegistered(ctx, g, run, 0, config) }, 5*time.Minute, time.Second).Should(Succeed())
		By("waiting for the never-held VM to reach Running")
		Eventually(func(g Gomega) { client.expectRunning(ctx, g, run, 0) }, 15*time.Minute, 15*time.Second).Should(Succeed())
		Expect(writeCheckpoint(journal, run)).To(Succeed())
		AddReportEntry("baseline", map[string]any{"runID": runID, "vmID": run.VMs[0].ID, "bootVolumeID": run.VMs[0].VolumeID, "reachedRunning": true, "held": false})
	}, SpecTimeout(25*time.Minute))
})

var _ = DescribeTable("real public registration hold", Serial, Label("registration-hold", "area:storage"),
	func(ctx SpecContext, expire bool) {
		config, err := loadSettings(os.Getenv("OSAC_REGISTRATION_HOLD_CONFIG"))
		Expect(err).NotTo(HaveOccurred())
		client := newObserver(config)
		DeferCleanup(client.Close)
		client.checkPermissions(ctx, config.Tenant)
		spec := loadSpec(config.SpecFile)
		runID := "rh-" + uuid.New()
		directory, err := os.MkdirTemp(config.JournalDirectory, runID+"-")
		Expect(err).NotTo(HaveOccurred(), "create private run journal directory")
		run := &ownedRun{RunID: runID, Tenant: config.Tenant, Project: config.Project, StartedAt: time.Now().UTC(),
			VMs: []ownedVM{{Name: runID + "-held"}, {Name: runID + "-control"}}}
		journal := filepath.Join(directory, "vms.json")
		Expect(writeCheckpoint(journal, run)).To(Succeed())
		for _, vm := range run.VMs {
			client.expectNameAbsent(ctx, run, vm.Name)
		}
		options := fixtureOptions(config)
		options.RunID, options.Tenant, options.Project, options.VMName = runID, config.Tenant, config.Project, run.VMs[0].Name
		options.Lifetime = 5 * time.Minute
		if expire {
			options.Lifetime = 3 * time.Minute
		}
		options.Save = func(state registrationpause.State) error {
			return writeCheckpoint(filepath.Join(directory, "lease.json"), state)
		}
		var fixture *registrationpause.Fixture
		DeferCleanup(func(cleanupCtx SpecContext) {
			if fixture != nil {
				for _, vm := range run.VMs {
					if vm.Attempted {
						Expect(vm.Deleted).To(BeTrue(), "preserving released fixture until owned VM cleanup completes")
					}
				}
				Eventually(func() error { return fixture.Cleanup(cleanupCtx) }, 2*time.Minute, time.Second).Should(Succeed())
			}
			AddReportEntry("fixture cleanup", map[string]any{"runID": runID, "fixtureRemoved": true})
		}, NodeTimeout(3*time.Minute))
		for index := range run.VMs {
			DeferCleanup(func(cleanupCtx SpecContext) {
				client.cleanupVM(cleanupCtx, run, index, journal)
				AddReportEntry("VM cleanup", map[string]any{"runID": runID, "vmID": run.VMs[index].ID, "ownedVMAbsent": true})
			}, NodeTimeout(7*time.Minute))
		}
		DeferCleanup(func(cleanupCtx SpecContext) {
			if fixture != nil {
				Expect(fixture.Release(cleanupCtx)).To(Succeed())
			}
		}, NodeTimeout(time.Minute))
		fixture, err = registrationpause.Install(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		Eventually(func() (bool, error) { return fixture.Ready(ctx, true) }, 90*time.Second, time.Second).Should(BeTrue())
		deadline := leaseExpiry(fixture.Snapshot().LeaseJSON)
		Expect(time.Until(deadline)).To(BeNumerically(">", 45*time.Second), "insufficient lease lifetime after rollout; do not admit")
		client.create(ctx, run, 0, spec, journal)
		Eventually(func() error { return fixture.Bind(ctx, run.VMs[0].ID) }, 30*time.Second, time.Second).Should(Succeed())
		Eventually(func(g Gomega) { client.expectPending(ctx, g, run, 0) }, 30*time.Second, time.Second).Should(Succeed())
		Consistently(func(g Gomega) { client.expectPending(ctx, g, run, 0) }, 5*time.Second, time.Second).Should(Succeed())
		By("registering an unrelated control VM while the selected VM remains pending")
		client.create(ctx, run, 1, spec, journal)
		Eventually(func(g Gomega) {
			client.expectPending(ctx, g, run, 0)
			client.expectRegistered(ctx, g, run, 1, config)
		}, 30*time.Second, time.Second).Should(Succeed())
		Consistently(func(g Gomega) { client.expectPending(ctx, g, run, 0) }, 5*time.Second, time.Second).Should(Succeed())
		AddReportEntry("hold", map[string]any{"runID": runID, "vmID": run.VMs[0].ID, "publicVolumes": 0, "reason": "VolumeRegistrationPending", "controlVMID": run.VMs[1].ID, "controlRegistered": true})
		if expire {
			remaining := time.Until(deadline) - 2*time.Second
			Expect(remaining).To(BeNumerically(">", 0), "expiry scenario lost its observation window")
			Consistently(func(g Gomega) { client.expectPending(ctx, g, run, 0) }, remaining, time.Second).Should(Succeed())
			Expect(leaseReleased(ctx, options.Client, fixture.Snapshot())).To(BeFalse(), "expiry must not use explicit release")
		} else {
			Expect(fixture.Release(ctx)).To(Succeed())
			Expect(fixture.Release(ctx)).To(Succeed())
		}
		Eventually(func(g Gomega) { client.expectRegistered(ctx, g, run, 0, config) }, time.Minute, time.Second).Should(Succeed())
		Consistently(func(g Gomega) {
			client.expectRegistered(ctx, g, run, 0, config)
			client.expectRegistered(ctx, g, run, 1, config)
		}, 10*time.Second, time.Second).Should(Succeed())
		By("continuing to Running after the hold is gone")
		// Registration resuming does not prove the VM is usable: wait for both
		// the released and the control VM to finish provisioning. A control-VM
		// Running failure indicates broken provisioning health; a held-VM-only
		// failure needs investigating against the hold.
		Eventually(func(g Gomega) {
			client.expectRunning(ctx, g, run, 0)
			client.expectRunning(ctx, g, run, 1)
		}, 10*time.Minute, 15*time.Second).Should(Succeed())
		Expect(writeCheckpoint(journal, run)).To(Succeed())
		AddReportEntry("recovery", map[string]any{"runID": runID, "vmID": run.VMs[0].ID, "bootVolumeID": run.VMs[0].VolumeID, "exactlyOneVolume": true, "expired": expire, "reachedRunning": true})
	},
	Entry("explicit release resumes once", false, SpecTimeout(25*time.Minute)),
	Entry("absolute expiry resumes once", true, SpecTimeout(25*time.Minute)),
)
