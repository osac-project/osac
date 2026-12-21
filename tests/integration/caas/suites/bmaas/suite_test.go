// Copyright (c) 2026 Red Hat Inc.
// SPDX-License-Identifier: Apache-2.0

// Package bmaas covers standalone BareMetalInstance networking Kind/AWX scenarios.
package bmaas

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	metal3v1 "github.com/metal3-io/baremetal-operator/apis/metal3.io/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	fulfillmentit "github.com/osac-project/osac/fulfillment-service/it"
	osacv1 "github.com/osac-project/osac/osac-operator/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/tests/integration/caas/internal/awx"
	"github.com/osac-project/osac/tests/integration/caas/internal/harness"
	"github.com/osac-project/osac/tests/integration/caas/suites/fixtures"
)

const inventoryHostsPerGroup = 2

var (
	environment  *harness.Environment
	tenantID     string
	executions   *awx.Installation
	networkClass *osacv1.NetworkClass
	tool         *fulfillmentit.Tool
	catalog      fixtures.StandaloneBMICatalog
	defaultGroup fixtures.InventoryGroup
)

type suiteData struct {
	TenantID string
	Groups   []fixtures.InventoryGroup
	Catalog  fixtures.StandaloneBMICatalog
}

// TestBmaas runs standalone BMaaS networking consumers against the prepared installation.
func TestBmaas(t *testing.T) {
	RegisterFailHandler(Fail)
	fixtures.ConfigureLogging("bmaas")
	SetDefaultEventuallyPollingInterval(time.Second)
	RunSpecs(t, "Networking BMaaS consumer")
}

var _ = SynchronizedBeforeSuite(func(ctx SpecContext) []byte {
	By("connecting to the prepared installation")

	environment = fixtures.OpenKubernetes()
	executions = fixtures.OpenAWX(ctx, environment)
	networkClass = fixtures.ExpectNetworkClassReady(ctx, environment, executions)
	fixtures.ExpectSupportedConsumerProfile(networkClass, executions)

	tool = fixtures.OpenFulfillment(ctx, environment)
	tenantID = fixtures.Tenant(ctx, tool)

	By("requiring a ready simulator and an initially clean installation")

	simulator := &harness.Simulator{Kube: environment.Kube, Namespace: environment.Namespace}
	Expect(simulator.CheckConfiguration(ctx)).To(Succeed())
	Expect(harness.CheckInventoryEmpty(ctx, environment)).To(Succeed())
	fixtures.WaitForAutomationIdle(ctx, environment, executions)
	fixtures.RequireCleanBMaaS(
		ctx, environment, harness.Inventory{}, executions, tool.ExternalView().AdminConn(), tenantID,
	)

	if executions.NetworkingEnabled && networkClass.Spec.FabricManager == "netris" {
		By("ensuring Netris has the BM provisioning V-Net used during attachment teardown")
		fixtures.EnsureNetrisBMProvisioningVNet(ctx, environment)
	}

	var (
		owned             harness.Inventory
		inventoryComplete bool
	)

	DeferCleanup(func(ctx SpecContext) {
		By("requiring global cleanliness before deleting suite inventory")

		if inventoryComplete {
			fixtures.RequireCleanBMaaS(ctx, environment, owned, executions, tool.ExternalView().AdminConn(), tenantID)
		}

		Eventually(func() error {
			return owned.Delete(ctx, environment)
		}).WithContext(ctx).WithTimeout(time.Minute).Should(Succeed())
		Eventually(func(g Gomega) {
			for _, host := range owned.Hosts {
				key := client.ObjectKey{Namespace: host.Namespace, Name: host.Name}
				g.Expect(apierrors.IsNotFound(environment.Client.Get(ctx, key, &metal3v1.BareMetalHost{}))).To(BeTrue())

				if host.HardwareUID != "" {
					g.Expect(apierrors.IsNotFound(environment.Client.Get(ctx, key, &metal3v1.HardwareData{}))).To(BeTrue())
				}
			}
		}).WithContext(ctx).WithTimeout(time.Minute).Should(Succeed())
	}, NodeTimeout(4*time.Minute))

	configuration, _ := GinkgoConfiguration()

	names := make([]string, configuration.ParallelTotal)
	for index := range names {
		names[index] = fmt.Sprintf("bmi-p%d", index+1)
	}

	By("creating original hardware for standalone BMI inventory groups")

	groups, err := fixtures.CreateInventoryGroups(ctx, environment, names, inventoryHostsPerGroup)
	inventoryComplete = err == nil

	for _, group := range groups {
		owned.Namespace = group.Inventory.Namespace
		owned.Hosts = append(owned.Hosts, group.Inventory.Hosts...)
	}

	Expect(err).NotTo(HaveOccurred())
	Eventually(func() error {
		return fixtures.CheckInventoryReleased(ctx, environment, owned)
	}).WithContext(ctx).WithTimeout(3 * time.Minute).Should(Succeed())
	AddReportEntry("Suite inventory", owned)

	By("preparing reusable standalone BMI catalog entries")

	catalog = fixtures.EnsureStandaloneBMICatalog(
		ctx,
		tool.InternalView().AdminConn(),
		tool.ExternalView().UserConn(),
		tenantID,
		groups,
	)

	data, err := json.Marshal(suiteData{TenantID: tenantID, Groups: groups, Catalog: catalog})
	Expect(err).NotTo(HaveOccurred())

	return data
}, func(ctx SpecContext, data []byte) {
	var shared suiteData

	Expect(json.Unmarshal(data, &shared)).To(Succeed())
	tenantID = shared.TenantID
	catalog = shared.Catalog

	if GinkgoParallelProcess() != 1 {
		By("connecting this process to the prepared installation")

		environment = fixtures.OpenKubernetes()
		executions = fixtures.OpenAWX(ctx, environment)
		networkClass = fixtures.ExpectNetworkClassReady(ctx, environment, executions)
		fixtures.ExpectSupportedConsumerProfile(networkClass, executions)

		tool = fixtures.OpenFulfillment(ctx, environment)
	}

	By("selecting this process's inventory group")

	defaultGroup = shared.Groups[GinkgoParallelProcess()-1]
	Expect(defaultGroup.Inventory.Hosts).To(HaveLen(inventoryHostsPerGroup))
	catalog.InstanceTypeName = defaultGroup.InstanceTypeName
}, NodeTimeout(12*time.Minute))
