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
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/zalando/go-keyring"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/delegation"
	"github.com/osac-project/osac/fulfillment-service/internal/exit"
	test "github.com/osac-project/osac/fulfillment-service/internal/testing"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type cliReads struct {
	publicv1.UnimplementedComputeInstancesServer
	calls  *atomic.Int32
	filter *atomic.Value
}

func (p cliReads) List(ctx context.Context, r *publicv1.ComputeInstancesListRequest) (*publicv1.ComputeInstancesListResponse, error) {
	target := metadata.ValueFromIncomingContext(ctx, delegation.TargetKey)[0]
	p.calls.Add(1)
	p.filter.Store(r.GetFilter())
	if !slices.Equal(metadata.ValueFromIncomingContext(ctx, "authorization"), []string{"Bearer test-actor"}) {
		return nil, status.Error(codes.Unauthenticated, "expected test credential")
	}
	if target != "a" && target != "list-only" {
		return nil, status.Error(codes.PermissionDenied, "not granted")
	}
	if strings.Contains(r.GetFilter(), "blue-vm") || strings.Contains(r.GetFilter(), "vm-id") {
		if !strings.Contains(r.GetFilter(), `this.metadata.tenant == "a"`) {
			return nil, status.Error(codes.InvalidArgument, "missing tenant filter")
		}
		id := "vm-id"
		if strings.Contains(r.GetFilter(), "halted-vm-id") {
			id = "halted-vm-id"
		}
		return publicv1.ComputeInstancesListResponse_builder{Items: []*publicv1.ComputeInstance{
			publicv1.ComputeInstance_builder{Id: id}.Build(),
		}}.Build(), nil
	}
	return publicv1.ComputeInstancesListResponse_builder{Items: []*publicv1.ComputeInstance{
		publicv1.ComputeInstance_builder{Id: "vm-a", Spec: publicv1.ComputeInstanceSpec_builder{
			Template: publicv1.ComputeInstanceTemplateReference_builder{Id: "template-id"}.Build(),
		}.Build()}.Build(),
	}}.Build(), nil
}

func (p cliReads) Get(ctx context.Context, req *publicv1.ComputeInstancesGetRequest) (*publicv1.ComputeInstancesGetResponse, error) {
	target := metadata.ValueFromIncomingContext(ctx, delegation.TargetKey)[0]
	p.calls.Add(1)
	if target != "a" || !slices.Equal(metadata.ValueFromIncomingContext(ctx, "authorization"), []string{"Bearer test-actor"}) {
		return nil, status.Error(codes.PermissionDenied, "not granted")
	}
	if req.GetId() == "vm-a" {
		return publicv1.ComputeInstancesGetResponse_builder{Object: publicv1.ComputeInstance_builder{
			Id: req.GetId(), Metadata: publicv1.Metadata_builder{Name: "from-get"}.Build(),
		}.Build()}.Build(), nil
	}
	if req.GetId() == "vm-id" || req.GetId() == "halted-vm-id" {
		strategy := publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS
		if req.GetId() == "halted-vm-id" {
			strategy = publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED
		}
		return publicv1.ComputeInstancesGetResponse_builder{Object: publicv1.ComputeInstance_builder{
			Id: req.GetId(), Metadata: publicv1.Metadata_builder{Name: "blue-vm", Tenant: target, Project: "blue", Version: 7}.Build(),
			Spec: publicv1.ComputeInstanceSpec_builder{
				Template:           publicv1.ComputeInstanceTemplateReference_builder{Id: "template-id"}.Build(),
				RunStrategy:        strategy.Enum(),
				RestartRequestedAt: timestamppb.New(time.Unix(0, 0)),
			}.Build(),
		}.Build()}.Build(), nil
	}
	return nil, status.Error(codes.PermissionDenied, "not granted")
}

func (p cliReads) Create(ctx context.Context, req *publicv1.ComputeInstancesCreateRequest) (*publicv1.ComputeInstancesCreateResponse, error) {
	p.calls.Add(1)
	md := req.GetObject().GetMetadata()
	if md.GetTenant() != "a" || md.GetProject() != "blue" || metadata.ValueFromIncomingContext(ctx, delegation.TargetKey)[0] != "a" {
		return nil, status.Error(codes.InvalidArgument, "missing delegated scope")
	}
	req.GetObject().SetId("vm-id")
	return publicv1.ComputeInstancesCreateResponse_builder{Object: req.GetObject()}.Build(), nil
}

func (p cliReads) Delete(ctx context.Context, req *publicv1.ComputeInstancesDeleteRequest) (*publicv1.ComputeInstancesDeleteResponse, error) {
	p.calls.Add(1)
	if req.GetId() != "vm-id" || metadata.ValueFromIncomingContext(ctx, delegation.TargetKey)[0] != "a" {
		return nil, status.Error(codes.InvalidArgument, "wrong target")
	}
	return &publicv1.ComputeInstancesDeleteResponse{}, nil
}

func (p cliReads) Update(ctx context.Context, req *publicv1.ComputeInstancesUpdateRequest) (*publicv1.ComputeInstancesUpdateResponse, error) {
	target := metadata.ValueFromIncomingContext(ctx, delegation.TargetKey)[0]
	p.calls.Add(1)
	expectedID := "vm-id"
	if req.GetObject().GetSpec().GetRunStrategy() == publicv1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS {
		expectedID = "halted-vm-id"
	}
	if !slices.Equal(metadata.ValueFromIncomingContext(ctx, "authorization"), []string{"Bearer test-actor"}) ||
		target != "a" || !req.GetLock() || req.GetObject().GetMetadata().GetVersion() != 7 ||
		req.GetObject().GetId() != expectedID {
		return nil, status.Error(codes.InvalidArgument, "unexpected power update")
	}
	spec := req.GetObject().GetSpec()
	path := "spec.run_strategy"
	if spec.GetRestartRequestedAt().IsValid() {
		path = "spec.restart_requested_at"
	}
	if !slices.Equal(req.GetUpdateMask().GetPaths(), []string{path}) || spec.HasTemplate() ||
		req.GetObject().GetMetadata().GetName() != "" || req.GetObject().GetMetadata().GetTenant() != "" {
		return nil, status.Error(codes.InvalidArgument, "unexpected power update mask")
	}
	p.filter.Store(spec.GetRunStrategy().String())
	return publicv1.ComputeInstancesUpdateResponse_builder{Object: req.GetObject()}.Build(), nil
}

func (p cliReads) Review(ctx context.Context, target string, r *publicv1.SelfSubjectAccessReviewsCreateRequest) (*publicv1.SelfSubjectAccessReviewsCreateResponse, error) {
	p.calls.Add(1)
	review := r.GetObject()
	method := review.GetSpec().GetMethod()
	if review.GetMetadata().GetTenant() != target ||
		review.GetSpec().GetService() != "osac.public.v1.ComputeInstances" || (method != "List" && method != "Get" && method != "Delete") {
		return nil, status.Error(codes.InvalidArgument, "wrong review")
	}
	if !slices.Equal(metadata.ValueFromIncomingContext(ctx, "authorization"), []string{"Bearer test-actor"}) {
		return nil, status.Error(codes.Unauthenticated, "expected test credential")
	}
	return publicv1.SelfSubjectAccessReviewsCreateResponse_builder{Object: publicv1.SelfSubjectAccessReview_builder{
		Status: publicv1.SelfSubjectAccessReviewStatus_builder{Allowed: target == "a"}.Build(),
	}.Build()}.Build(), nil
}

func (p *cliReads) authorize(ctx context.Context, target string, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
	if review, ok := req.(*publicv1.SelfSubjectAccessReviewsCreateRequest); ok {
		return p.Review(ctx, target, review)
	}
	return next(ctx, req)
}

var _ = Describe("CLI delegated requests", func() {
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
		probe := &cliReads{calls: &delegatedCalls, filter: &listFilter}
		transport := delegation.Transport(true, probe.authorize)
		server := test.NewTLSServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
			if method, _ := grpc.Method(ctx); strings.HasPrefix(method, "/osac.delegated.") {
				return transport(ctx, req, info, next)
			}
			return next(ctx, req)
		}))
		publicv1.RegisterComputeInstancesServer(server.Registrar(), &test.ComputeInstancesServerFuncs{
			ListFunc: func(context.Context, *publicv1.ComputeInstancesListRequest) (*publicv1.ComputeInstancesListResponse, error) {
				ordinaryCalls.Add(1)
				return publicv1.ComputeInstancesListResponse_builder{Items: []*publicv1.ComputeInstance{
					publicv1.ComputeInstance_builder{Id: "ordinary-vm"}.Build(),
				}}.Build(), nil
			},
		})
		routes := delegation.Registrar{Delegated: server.Registrar(), Writes: true}
		publicv1.RegisterComputeInstancesServer(routes, probe)
		publicv1.RegisterSelfSubjectAccessReviewsServer(routes, &publicv1.UnimplementedSelfSubjectAccessReviewsServer{})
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

	It("creates from a public file and deletes by ID without using saved scope", func() {
		settings["project"] = "saved-project"
		path := filepath.Join(dir, "vm.json")
		const input = `{"@type":"type.googleapis.com/osac.public.v1.ComputeInstance","metadata":{"name":"new-vm","project":"blue"}}`
		Expect(os.WriteFile(path, []byte(input), 0600)).To(Succeed())
		Expect(run("create", "-f", path, "--as-tenant", "a")).To(Succeed())
		Expect(run("can-i", "delete", "computeinstances", "--as-tenant", "a")).To(Succeed())
		Expect(run("delete", "computeinstance", "vm-id", "--as-tenant", "a")).To(Succeed())
		Expect(delegatedCalls.Load()).To(Equal(int32(4)))
		Expect(ordinaryCalls.Load()).To(BeZero())
		// Reject conflicts before creating the first object in a batch.
		foreign := strings.Replace(input, `"name"`, `"tenant":"other","name"`, 1)
		Expect(os.WriteFile(path, []byte("["+input+","+foreign+"]"), 0600)).To(Succeed())
		Expect(run("create", "-f", path, "--as-tenant", "a")).To(MatchError(ContainSubstring("conflicts with --as-tenant")))
		Expect(delegatedCalls.Load()).To(Equal(int32(4)))
	})

	editor := func(script string) {
		GinkgoHelper()
		file := filepath.Join(dir, "editor")
		Expect(os.WriteFile(file, []byte("#!/bin/sh\nset -eu\nsed '"+script+"' \"$1\" > \"$1.new\"\nmv \"$1.new\" \"$1\"\n"), 0700)).To(Succeed())
		GinkgoT().Setenv("EDITOR", file)
	}

	DescribeTable("sends only the changed VM field with the original version", func(key, format, script, strategy string) {
		editor(script)
		Expect(run("edit", "computeinstance", key, "--as-tenant", "a", "-o", format)).To(Succeed())
		Expect(listFilter.Load()).To(Equal("COMPUTE_INSTANCE_RUN_STRATEGY_" + strategy))
		Expect(delegatedCalls.Load()).To(Equal(int32(3))) // Find by ID or name, Get, Update.
		Expect(ordinaryCalls.Load()).To(BeZero())
		Expect(stdout.String()).To(BeEmpty())
	}, Entry("stop by name", "blue-vm", "yaml", "s/STRATEGY_ALWAYS/STRATEGY_HALTED/", "HALTED"),
		Entry("start by ID", "halted-vm-id", "yaml", "s/STRATEGY_HALTED/STRATEGY_ALWAYS/", "ALWAYS"),
		Entry("restart by ID", "vm-id", "json", "s/1970-01-01/2026-01-01/", "UNSPECIFIED"))

	DescribeTable("does not submit edits to identity or scope", func(script string) {
		editor(script)
		Expect(run("edit", "computeinstance", "blue-vm", "--as-tenant", "a")).To(MatchError(ContainSubstring("cannot edit")))
		Expect(delegatedCalls.Load()).To(Equal(int32(2)))
		Expect(ordinaryCalls.Load()).To(BeZero())
	}, Entry("tenant", "s/tenant: a/tenant: foreign/"),
		Entry("changed ID and power", "s/vm-id/other-id/;s/STRATEGY_ALWAYS/STRATEGY_HALTED/"),
		Entry("version", "s/version: 7/version: 8/"))

	DescribeTable("fetches each resolved VM by ID through delegated Get", func(key, format string) {
		Expect(run("get", "computeinstance", key, "-o", format, "--as-tenant", "a")).To(Succeed())
		Expect(stdout.String()).To(ContainSubstring("from-get"))
		Expect(stderr.String()).To(Equal("Delegated tenant: a\n"))
		Expect(listFilter.Load()).To(ContainSubstring(`this.metadata.tenant == "a"`))
		Expect(listFilter.Load()).To(ContainSubstring(`this.metadata.name in ["` + key + `"]`))
		Expect(delegatedCalls.Load()).To(Equal(int32(2)))
		Expect(ordinaryCalls.Load()).To(BeZero())
	}, Entry("name, JSON", "blue", "json"), Entry("ID, table", "vm-a", "table"), Entry("name, YAML", "blue", "yaml"))
	It("does not render a List match when Get is denied", func() {
		err := run("get", "computeinstance", "vm-a", "--as-tenant", "list-only", "-o", "json")
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(stdout.String()).To(BeEmpty())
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
	}, Entry("other resource edit", "edit", "roles", "vm-id", "--as-tenant", "a"),
		Entry("missing VM ID or name", "edit", "computeinstance", "--as-tenant", "a"),
		Entry("conflicting explicit tenant", "get", "computeinstances", "--as-tenant", "a", "--tenant", "b"),
		Entry("duplicate selector", "get", "computeinstances", "--as-tenant", "a", "--as-tenant", "a"),
		Entry("empty selector", "get", "computeinstances", "--as-tenant="),
		Entry("missing resource", "get", "--as-tenant", "a"),
		Entry("private resource", "get", "osac.private.v1.ComputeInstance", "--as-tenant", "a"),
		Entry("watch", "get", "computeinstances", "--watch", "--as-tenant", "a"),
		Entry("other object", "get", "roles", "--as-tenant", "a"),
		Entry("secret on the shared get command", "get", "secrets", "--as-tenant", "a"),
		Entry("typed capabilities command", "get", "capabilities", "--as-tenant", "a"),
		Entry("other service with a supported verb", "can-i", "list", "roles", "--as-tenant", "a"),
		Entry("unscoped subcommand", "get", "token", "--as-tenant", "a"),
		Entry("unrelated preview", "can-i", "delete", "roles", "--as-tenant", "a"))
})
