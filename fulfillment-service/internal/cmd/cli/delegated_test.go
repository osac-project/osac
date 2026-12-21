/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/zalando/go-keyring"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/delegation"
	"github.com/osac-project/osac/fulfillment-service/internal/exit"
	test "github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type cliReads struct {
	calls  *atomic.Int32
	filter *atomic.Value
}

func (p cliReads) List(ctx context.Context, target string, r *publicv1.ComputeInstancesListRequest) (*publicv1.ComputeInstancesListResponse, error) {
	p.calls.Add(1)
	p.filter.Store(r.GetFilter())
	if !slices.Equal(metadata.ValueFromIncomingContext(ctx, "authorization"), []string{"Bearer test-actor"}) {
		return nil, status.Error(codes.Unauthenticated, "expected test credential")
	}
	if target != "a" {
		return nil, status.Error(codes.PermissionDenied, "not granted")
	}
	return publicv1.ComputeInstancesListResponse_builder{Items: []*publicv1.ComputeInstance{
		publicv1.ComputeInstance_builder{Id: "vm-a", Spec: publicv1.ComputeInstanceSpec_builder{
			Template: publicv1.ComputeInstanceTemplateReference_builder{Id: "template-id"}.Build(),
		}.Build()}.Build(),
	}}.Build(), nil
}

func (p cliReads) Get(context.Context, string, *publicv1.ComputeInstancesGetRequest) (*publicv1.ComputeInstancesGetResponse, error) {
	p.calls.Add(1)
	return nil, status.Error(codes.PermissionDenied, "not granted")
}

func (p cliReads) Review(ctx context.Context, target string, r *publicv1.SelfSubjectAccessReviewsCreateRequest) (*publicv1.SelfSubjectAccessReviewsCreateResponse, error) {
	p.calls.Add(1)
	review := r.GetObject()
	method := review.GetSpec().GetMethod()
	if review.GetMetadata().GetTenant() != target ||
		review.GetSpec().GetService() != "osac.public.v1.ComputeInstances" || (method != "List" && method != "Get") {
		return nil, status.Error(codes.InvalidArgument, "wrong review")
	}
	if !slices.Equal(metadata.ValueFromIncomingContext(ctx, "authorization"), []string{"Bearer test-actor"}) {
		return nil, status.Error(codes.Unauthenticated, "expected test credential")
	}
	return publicv1.SelfSubjectAccessReviewsCreateResponse_builder{Object: publicv1.SelfSubjectAccessReview_builder{
		Status: publicv1.SelfSubjectAccessReviewStatus_builder{Allowed: target == "a"}.Build(),
	}.Build()}.Build(), nil
}

var _ = Describe("CLI delegated reads", func() {
	var dir string
	var settings map[string]any
	var ordinaryCalls, delegatedCalls, templateCalls atomic.Int32
	var listFilter atomic.Value
	var stdout, stderr bytes.Buffer
	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		GinkgoT().Setenv("SHELL", "/bin/sh")
		GinkgoT().Setenv("NO_COLOR", "1")
		keyring.MockInit()
		ordinaryCalls.Store(0)
		delegatedCalls.Store(0)
		templateCalls.Store(0)
		listFilter.Store("")
		server := test.NewTLSServer()
		publicv1.RegisterComputeInstancesServer(server.Registrar(), &test.ComputeInstancesServerFuncs{
			ListFunc: func(context.Context, *publicv1.ComputeInstancesListRequest) (*publicv1.ComputeInstancesListResponse, error) {
				ordinaryCalls.Add(1)
				return publicv1.ComputeInstancesListResponse_builder{Items: []*publicv1.ComputeInstance{
					publicv1.ComputeInstance_builder{Id: "ordinary-vm"}.Build(),
				}}.Build(), nil
			},
		})
		Expect(delegation.RegisterReads(server.Registrar(), cliReads{calls: &delegatedCalls, filter: &listFilter})).To(Succeed())
		publicv1.RegisterComputeInstanceTemplatesServer(server.Registrar(), &test.ComputeInstanceTemplatesServerFuncs{
			ListFunc: func(context.Context, *publicv1.ComputeInstanceTemplatesListRequest) (*publicv1.ComputeInstanceTemplatesListResponse, error) {
				templateCalls.Add(1)
				return nil, status.Error(codes.PermissionDenied, "not a delegated VM method")
			},
		})
		server.Start()
		DeferCleanup(server.Stop)
		cert := test.LocalhostCertificate()
		ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}))
		settings = map[string]any{
			"address": server.Address(), "tenant": "saved-b",
			"token_script": "echo test-actor",
			"ca_files":     []map[string]string{{"name": filepath.Join(dir, "ca.crt"), "content": ca}},
		}
	})
	run := func(args ...string) error {
		GinkgoHelper()
		data, err := json.Marshal(settings)
		Expect(err).NotTo(HaveOccurred())
		file := filepath.Join(dir, "config.json")
		Expect(os.WriteFile(file, data, 0600)).To(Succeed())
		c, err := Root()
		Expect(err).NotTo(HaveOccurred())
		stdout.Reset()
		stderr.Reset()
		c.SetOut(&stdout)
		c.SetErr(&stderr)
		c.SetArgs(append([]string{"--config", dir, "--cache", dir}, args...))
		err = c.Execute()
		after, readErr := os.ReadFile(file)
		Expect(readErr).NotTo(HaveOccurred())
		Expect(after).To(Equal(data))
		return err
	}

	It("uses the delegated route for a VM name lookup without changing stdout or the saved tenant", func() {
		Expect(run("get", "computeinstance", "vm-a", "-o", "json", "--as-tenant", "a")).To(Succeed())
		Expect(stdout.String()).To(MatchJSON(`{"@type":"type.googleapis.com/osac.public.v1.ComputeInstance","id":"vm-a","spec":{"template":{"id":"template-id"}}}`))
		Expect(stderr.String()).To(Equal("Delegated tenant: a\n"))
		Expect(listFilter.Load()).To(ContainSubstring(`this.metadata.tenant == "a"`))
		Expect(listFilter.Load()).To(ContainSubstring(`this.metadata.name in ["vm-a"]`))
		Expect(ordinaryCalls.Load()).To(BeZero())
	})
	It("renders the VM table without fetching template names from either route", func() {
		Expect(run("get", "computeinstances", "--as-tenant", "a")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("vm-a"))
		Expect(stdout.String()).To(ContainSubstring("template-id"))
		Expect(templateCalls.Load()).To(BeZero())
		Expect(ordinaryCalls.Load()).To(BeZero())
	})
	It("uses public VM methods even when the ordinary profile prefers private types", func() {
		settings["private"] = true
		Expect(run("get", "computeinstances", "--tenant", "a", "--as-tenant", "a", "-o", "json")).To(Succeed())
		Expect(ordinaryCalls.Load()).To(BeZero())
	})
	It("checks can-i in the selected tenant, not the saved tenant", func() {
		Expect(run("--as-tenant", "a", "can-i", "list", "computeinstances", "--quiet")).To(Succeed())
		Expect(stdout.String()).To(BeEmpty())
	})
	It("returns a negative preview with exit code 1", func() {
		Expect(run("can-i", "get", "computeinstances", "--as-tenant", "b")).To(MatchError(exit.Error(1)))
		Expect(stdout.String()).To(Equal("no\n"))
		Expect(stderr.String()).To(Equal("Delegated tenant: b\n"))
		Expect(ordinaryCalls.Load()).To(BeZero())
	})
	It("switches routes on one login without leaking the previous tenant", func() {
		Expect(run("get", "computeinstances", "--as-tenant", "a", "-o", "json")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("vm-a"))
		Expect(run("get", "computeinstances", "-o", "json")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("ordinary-vm"))
		Expect(stdout.String()).NotTo(ContainSubstring("vm-a"))
		Expect(stderr.String()).To(BeEmpty())
		Expect(ordinaryCalls.Load()).To(Equal(int32(1)))
		Expect(delegatedCalls.Load()).To(Equal(int32(1)))
	})
	It("does not retry ordinary VM reads on a delegated denial", func() {
		Expect(status.Code(run("get", "computeinstances", "--as-tenant", "b"))).To(Equal(codes.PermissionDenied))
		Expect(stdout.String()).To(BeEmpty())
		Expect(ordinaryCalls.Load()).To(BeZero())
	})
	It("does not retry an ordinary RPC when the server lacks delegated routes", func() {
		old := test.NewTLSServer()
		publicv1.RegisterComputeInstancesServer(old.Registrar(), &test.ComputeInstancesServerFuncs{
			ListFunc: func(context.Context, *publicv1.ComputeInstancesListRequest) (*publicv1.ComputeInstancesListResponse, error) {
				ordinaryCalls.Add(1)
				return &publicv1.ComputeInstancesListResponse{}, nil
			},
		})
		old.Start()
		DeferCleanup(old.Stop)
		settings["address"] = old.Address()
		Expect(status.Code(run("get", "computeinstances", "--as-tenant", "a"))).To(Equal(codes.Unimplemented))
		Expect(ordinaryCalls.Load()).To(BeZero())
		Expect(stdout.String()).To(BeEmpty())
	})
	DescribeTable("requires verified TLS for delegation", func(mode string) {
		settings[mode] = true
		Expect(run("get", "computeinstances", "--as-tenant", "a")).To(MatchError(ContainSubstring("delegated")))
		Expect(ordinaryCalls.Load()).To(BeZero())
		Expect(delegatedCalls.Load()).To(BeZero())
		Expect(stdout.String()).To(BeEmpty())
	}, Entry("plaintext", "plaintext"), Entry("unverified TLS", "insecure"))
	DescribeTable("rejects unsupported and conflicting selections", func(args ...string) {
		Expect(run(args...)).NotTo(Succeed())
		Expect(delegatedCalls.Load()).To(BeZero())
		Expect(ordinaryCalls.Load()).To(BeZero())
		Expect(stdout.String()).To(BeEmpty())
	}, Entry("conflicting explicit tenant", "get", "computeinstances", "--as-tenant", "a", "--tenant", "b"),
		Entry("duplicate selector", "get", "computeinstances", "--as-tenant", "a", "--as-tenant", "a"),
		Entry("empty selector", "get", "computeinstances", "--as-tenant="),
		Entry("missing resource", "get", "--as-tenant", "a"),
		Entry("private resource", "get", "osac.private.v1.ComputeInstance", "--as-tenant", "a"),
		Entry("watch", "get", "computeinstances", "--watch", "--as-tenant", "a"),
		Entry("other object", "get", "clusters", "--as-tenant", "a"),
		Entry("volume on the shared get command", "get", "volumes", "--as-tenant", "a"),
		Entry("typed capabilities command", "get", "capabilities", "--as-tenant", "a"),
		Entry("other service with a supported verb", "can-i", "list", "clusters", "--as-tenant", "a"),
		Entry("unscoped subcommand", "get", "token", "--as-tenant", "a"),
		Entry("unrelated preview", "can-i", "delete", "computeinstances", "--as-tenant", "a"))
})
