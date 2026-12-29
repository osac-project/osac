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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/clientcmd"
	clnt "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/network"
	"github.com/osac-project/osac/fulfillment-service/internal/oauth"
	"github.com/osac-project/osac/fulfillment-service/internal/trust"
	registrationpause "github.com/osac-project/osac/fulfillment-service/it/fixtures/registration-pause"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

const ownershipLabel = "test.osac.openshift.io/registration-run"

type ownedVM struct {
	Name      string `json:"name"`
	ID        string `json:"id"`
	Attempted bool   `json:"attempted"`
	VolumeID  string `json:"volumeID"`
	Deleted   bool   `json:"deleted"`
}

type ownedRun struct {
	RunID     string    `json:"runID"`
	Tenant    string    `json:"tenant"`
	Project   string    `json:"project"`
	StartedAt time.Time `json:"startedAt"`
	VMs       []ownedVM `json:"vms"`
}

// This only pins the presented identity; server-side JWT verification still authorizes every RPC.
type observerTokens struct {
	auth.TokenSource
	name string
}

func (s *observerTokens) Token(ctx context.Context) (*auth.Token, error) {
	token, err := s.TokenSource.Token(ctx)
	if err != nil {
		return nil, errors.New("cannot read existing observer token")
	}
	claims := jwt.MapClaims{}
	if _, _, err = jwt.NewParser().ParseUnverified(token.Access, claims); err != nil {
		return nil, errors.New("cannot read existing observer identity claims")
	}
	username, present := claims["preferred_username"]
	if !present {
		username = claims["username"]
	}
	if username != s.name {
		return nil, errors.New("token does not identify the configured existing observer")
	}
	return token, nil
}

type observer struct {
	*grpc.ClientConn
	instances publicv1.ComputeInstancesClient
	volumes   publicv1.VolumesClient
}

func newObserver(config settings) *observer {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	certs := trust.NewCertPool().SetLogger(logger).AddSystemFiles(true)
	if config.CACert != "" {
		certs.AddFile(config.CACert)
	}
	pool, err := certs.Build()
	Expect(err).NotTo(HaveOccurred(), "load public API trust roots")
	var source auth.TokenSource
	if config.CredentialsFile == "" {
		source, err = auth.NewFileTokenSource().SetLogger(logger).SetFile(config.TokenFile).Build()
		Expect(err).NotTo(HaveOccurred(), "load private existing-observer token")
	} else {
		data, readErr := os.ReadFile(config.CredentialsFile)
		Expect(readErr).NotTo(HaveOccurred(), "read existing-observer credentials")
		var credentials struct {
			Password string `json:"password"`
		}
		Expect(json.Unmarshal(data, &credentials)).To(Succeed())
		Expect(credentials.Password).NotTo(BeEmpty(), "existing observer password is required")
		store, storeErr := auth.NewMemoryTokenStore().SetLogger(logger).Build()
		Expect(storeErr).NotTo(HaveOccurred())
		source, err = oauth.NewTokenSource().SetLogger(logger).SetStore(store).SetCaPool(pool).
			SetInsecure(config.InsecureTLS).SetIssuer(config.IssuerURL).SetFlow(oauth.PasswordFlow).
			SetClientId("osac-cli").SetUsername(config.Observer).SetPassword(credentials.Password).
			SetScopes("openid", "organization").Build()
		Expect(err).NotTo(HaveOccurred(), "authenticate existing observer without identity mutation")
	}
	pinned := &observerTokens{TokenSource: source, name: config.Observer}
	_, err = pinned.Token(context.Background())
	Expect(err).NotTo(HaveOccurred(), "verify existing observer identity before public requests")
	conn, err := network.NewGrpcClient().SetLogger(logger).SetCaPool(pool).
		SetAddress(config.APIAddress).SetHost(config.APIHost).SetInsecure(config.InsecureTLS).
		SetTokenSource(pinned).
		AddUnaryInterceptor(func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
			requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if err := invoke(requestCtx, method, req, reply, cc, opts...); err != nil {
				return status.Error(status.Code(err), "public observer request failed")
			}
			return nil
		}).Build()
	Expect(err).NotTo(HaveOccurred(), "construct existing-observer public API connection")
	return &observer{ClientConn: conn, instances: publicv1.NewComputeInstancesClient(conn), volumes: publicv1.NewVolumesClient(conn)}
}

func (c *observer) checkPermissions(ctx context.Context, tenant string) {
	GinkgoHelper()
	reviews := publicv1.NewSelfSubjectAccessReviewsClient(c.ClientConn)
	for _, check := range []struct {
		service, method string
		allowed         bool
	}{
		{"ComputeInstances", "Create", true}, {"ComputeInstances", "Get", true}, {"ComputeInstances", "List", true},
		{"ComputeInstances", "Delete", true}, {"Volumes", "Get", true}, {"Volumes", "List", true}, {"Roles", "Create", false},
	} {
		response, err := reviews.Create(ctx, publicv1.SelfSubjectAccessReviewsCreateRequest_builder{Object: publicv1.SelfSubjectAccessReview_builder{
			Metadata: publicv1.Metadata_builder{Name: "registration-observer", Tenant: tenant}.Build(),
			Spec:     publicv1.SelfSubjectAccessReviewSpec_builder{Service: "osac.public.v1." + check.service, Method: check.method}.Build(),
		}.Build()}.Build())
		Expect(err).NotTo(HaveOccurred(), "permission review %s/%s", check.service, check.method)
		Expect(response.GetObject().GetStatus().GetAllowed()).To(Equal(check.allowed), "existing observer permission %s/%s", check.service, check.method)
	}
	AddReportEntry("observer", map[string]any{"identityPinned": true, "roleCreationDenied": true, "publicReadAndVMLifecycleAllowed": true})
}

func fixtureOptions(config settings) registrationpause.Options {
	kubeconfig, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		&clientcmd.ClientConfigLoadingRules{ExplicitPath: config.Kubeconfig}, &clientcmd.ConfigOverrides{CurrentContext: config.Context},
	).ClientConfig()
	Expect(err).NotTo(HaveOccurred(), "load explicit fixture kubeconfig and context")
	kubeconfig.Timeout = 5 * time.Second
	client, err := clnt.New(kubeconfig, clnt.Options{})
	Expect(err).NotTo(HaveOccurred(), "construct fixture Kubernetes client")
	return registrationpause.Options{Client: client, Namespace: config.Namespace, Deployment: config.Deployment, Container: config.Container,
		ServiceAccount: config.ServiceAccount, Now: time.Now}
}

func loadSpec(path string) *publicv1.ComputeInstanceSpec {
	data, err := os.ReadFile(path)
	Expect(err).NotTo(HaveOccurred(), "read VM spec with existing prerequisites")
	spec := &publicv1.ComputeInstanceSpec{}
	Expect(protojson.Unmarshal(data, spec)).To(Succeed(), "parse VM spec")
	Expect(spec.GetAdditionalDisks().GetItems()).To(BeEmpty(), "boot-only fixture requires no additional disks")
	// Explicit empty overrides catalog defaults; no networking or prerequisite objects are written here.
	spec.SetAdditionalDisks(publicv1.ComputeInstanceDiskList_builder{}.Build())
	Expect(spec.GetAutoExternalIpAttachment()).To(BeFalse(), "fixture must not request external addressing")
	return spec
}

func leaseExpiry(data string) time.Time {
	var lease struct {
		ExpiresAt time.Time `json:"expiresAt"`
	}
	Expect(json.Unmarshal([]byte(data), &lease)).To(Succeed())
	return lease.ExpiresAt
}

func leaseReleased(ctx context.Context, client clnt.Client, state registrationpause.State) bool {
	object := &corev1.ConfigMap{}
	Expect(client.Get(ctx, clnt.ObjectKey{Namespace: state.Namespace, Name: state.LeaseName}, object)).To(Succeed(), "read owned fixture lease")
	Expect(object.UID).To(Equal(state.LeaseUID), "verify owned lease identity")
	var lease struct {
		Released bool `json:"released"`
	}
	Expect(json.Unmarshal([]byte(object.Data["lease.json"]), &lease)).To(Succeed())
	return lease.Released
}

func scopeFilter(run *ownedRun) string {
	return fmt.Sprintf("this.metadata.tenant == %q && this.metadata.project == %q", run.Tenant, run.Project)
}

func ownsVM(run *ownedRun, vm ownedVM, instance *publicv1.ComputeInstance) bool {
	metadata := instance.GetMetadata()
	created := metadata.GetCreationTimestamp()
	return vm.Attempted && instance.GetId() != "" && (vm.ID == "" || vm.ID == instance.GetId()) && metadata.GetName() == vm.Name &&
		metadata.GetTenant() == run.Tenant && metadata.GetProject() == run.Project && metadata.GetLabels()[ownershipLabel] == run.RunID &&
		created != nil && created.CheckValid() == nil && !created.AsTime().Before(run.StartedAt.Truncate(time.Second)) &&
		created.AsTime().Before(run.StartedAt.Add(10*time.Minute))
}

func (c *observer) listVMs(ctx context.Context, run *ownedRun, name string) []*publicv1.ComputeInstance {
	filter := scopeFilter(run) + fmt.Sprintf(" && this.metadata.name == %q", name)
	response, err := c.instances.List(ctx, publicv1.ComputeInstancesListRequest_builder{Filter: &filter}.Build())
	Expect(err).NotTo(HaveOccurred())
	Expect(int(response.GetTotal())).To(Equal(len(response.GetItems())), "VM ownership query must not be truncated")
	return response.GetItems()
}

func (c *observer) expectNameAbsent(ctx context.Context, run *ownedRun, name string) {
	GinkgoHelper()
	Expect(c.listVMs(ctx, run, name)).To(BeEmpty(), "run-owned VM name must not already exist")
}

func (c *observer) create(ctx context.Context, run *ownedRun, index int, spec *publicv1.ComputeInstanceSpec, journal string) {
	GinkgoHelper()
	vm := &run.VMs[index]
	vm.Attempted = true
	Expect(writeCheckpoint(journal, run)).To(Succeed())
	response, err := c.instances.Create(ctx, publicv1.ComputeInstancesCreateRequest_builder{Object: publicv1.ComputeInstance_builder{
		Metadata: publicv1.Metadata_builder{Name: vm.Name, Tenant: run.Tenant, Project: run.Project, Labels: map[string]string{ownershipLabel: run.RunID}}.Build(),
		Spec:     proto.Clone(spec).(*publicv1.ComputeInstanceSpec),
	}.Build()}.Build())
	Expect(err).NotTo(HaveOccurred(), "uncertain admission is discovered only by the journaled scope/name/label")
	Expect(ownsVM(run, *vm, response.GetObject())).To(BeTrue(), "verify returned VM ownership before recording ID")
	vm.ID = response.GetObject().GetId()
	Expect(writeCheckpoint(journal, run)).To(Succeed())
}

func (c *observer) getVM(ctx context.Context, g Gomega, run *ownedRun, index int) *publicv1.ComputeInstance {
	response, err := c.instances.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: run.VMs[index].ID}.Build())
	g.Expect(err).NotTo(HaveOccurred())
	instance := response.GetObject()
	g.Expect(ownsVM(run, run.VMs[index], instance)).To(BeTrue(), "public VM scope and ownership must remain unchanged")
	return instance
}

func ownerFilter(run *ownedRun, id string) string {
	// Registration inventory uses this name, not a spec.compute_instance reference.
	return scopeFilter(run) + fmt.Sprintf(" && this.metadata.name == %q", "ci-"+id+"-boot")
}

func (c *observer) expectPending(ctx context.Context, g Gomega, run *ownedRun, index int) {
	instance := c.getVM(ctx, g, run, index)
	g.Expect(instance.GetStatus().GetVolumes()).To(BeEmpty())
	found := false
	for _, condition := range instance.GetStatus().GetConditions() {
		if condition.GetType() == publicv1.ComputeInstanceConditionType_COMPUTE_INSTANCE_CONDITION_TYPE_PROVISIONED {
			found = condition.GetReason() == "VolumeRegistrationPending" && condition.GetStatus() == publicv1.ConditionStatus_CONDITION_STATUS_FALSE
		}
	}
	g.Expect(found).To(BeTrue(), "real public PROVISIONED=False/VolumeRegistrationPending is required")
	filter := ownerFilter(run, run.VMs[index].ID)
	response, err := c.volumes.List(ctx, publicv1.VolumesListRequest_builder{Filter: &filter}.Build())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(response.GetTotal()).To(BeZero(), "hold must precede Volume dispatch")
}

func (c *observer) expectRegistered(ctx context.Context, g Gomega, run *ownedRun, index int, config settings) {
	instance := c.getVM(ctx, g, run, index)
	g.Expect(instance.GetSpec().GetAdditionalDisks().GetItems()).To(BeEmpty())
	g.Expect(int64(instance.GetSpec().GetBootDisk().GetSizeGib())).To(Equal(config.BootSizeGiB))
	g.Expect(instance.GetSpec().GetBootDisk().GetStorageTier().GetName()).To(Equal(config.StorageTier))
	volumes := instance.GetStatus().GetVolumes()
	g.Expect(volumes).To(HaveLen(1))
	g.Expect(volumes[0].GetDiskKey()).To(Equal("boot"))
	id := volumes[0].GetVolumeId()
	g.Expect(id).NotTo(BeEmpty())
	if run.VMs[index].VolumeID != "" {
		g.Expect(id).To(Equal(run.VMs[index].VolumeID), "boot Volume ID must remain stable")
	}
	for _, condition := range instance.GetStatus().GetConditions() {
		g.Expect(condition.GetReason()).NotTo(Equal("VolumeRegistrationPending"), "registration reason must clear")
	}
	filter := ownerFilter(run, run.VMs[index].ID)
	listed, err := c.volumes.List(ctx, publicv1.VolumesListRequest_builder{Filter: &filter}.Build())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(listed.GetTotal()).To(Equal(int32(1)))
	g.Expect(listed.GetItems()).To(HaveLen(1))
	volume := listed.GetItems()[0]
	g.Expect(volume.GetId()).To(Equal(id))
	g.Expect(volume.GetMetadata().GetTenant()).To(Equal(run.Tenant))
	g.Expect(volume.GetMetadata().GetProject()).To(Equal(run.Project))
	g.Expect(volume.GetMetadata().GetName()).To(Equal("ci-" + run.VMs[index].ID + "-boot"))
	g.Expect(volume.GetSpec().GetStorageTier()).To(Equal(config.StorageTier))
	g.Expect(volume.GetSpec().GetSizeGib()).To(Equal(config.BootSizeGiB))
	visible, err := c.volumes.Get(ctx, publicv1.VolumesGetRequest_builder{Id: id}.Build())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(visible.GetObject().GetId()).To(Equal(id))
	run.VMs[index].VolumeID = id
}

// expectRunning requires the VM to report the Running state through the same
// public API a tenant uses. Volume registration resuming is only half of the
// recovery: the released VM must also finish provisioning, so a hold that
// leaves the instance short of Running fails the scenario. The control VM is
// never held, so its failure points at provisioning health instead; the
// message names the VM to keep that distinction in failure output. Call it
// inside an Eventually; VM startup takes minutes, not seconds.
func (c *observer) expectRunning(ctx context.Context, g Gomega, run *ownedRun, index int) {
	instance := c.getVM(ctx, g, run, index)
	g.Expect(instance.GetStatus().GetState()).
		To(Equal(publicv1.ComputeInstanceState_COMPUTE_INSTANCE_STATE_RUNNING),
			"run VM "+run.VMs[index].Name+" must finish provisioning and report Running")
}

func (c *observer) cleanupVM(ctx context.Context, run *ownedRun, index int, journal string) {
	GinkgoHelper()
	vm := &run.VMs[index]
	if !vm.Attempted {
		return
	}
	listed := c.listVMs(ctx, run, vm.Name)
	Expect(len(listed)).To(BeNumerically("<=", 1), "ambiguous VM ownership; retain for inspection")
	if len(listed) == 1 {
		Expect(ownsVM(run, *vm, listed[0])).To(BeTrue(), "cleanup refuses a reused or changed VM identity")
		vm.ID = listed[0].GetId()
		Expect(writeCheckpoint(journal, run)).To(Succeed())
		_, err := c.instances.Delete(ctx, publicv1.ComputeInstancesDeleteRequest_builder{Id: vm.ID}.Build())
		Expect(err == nil || status.Code(err) == codes.NotFound).To(BeTrue(), "delete owned public VM")
	}
	if vm.ID != "" {
		Eventually(func(g Gomega) {
			_, err := c.instances.Get(ctx, publicv1.ComputeInstancesGetRequest_builder{Id: vm.ID}.Build())
			g.Expect(status.Code(err)).To(Equal(codes.NotFound), "owned VM deletion must complete normally")
			filter := ownerFilter(run, vm.ID)
			volumes, err := c.volumes.List(ctx, publicv1.VolumesListRequest_builder{Filter: &filter}.Build())
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(volumes.GetTotal()).To(BeZero(), "owned Volume GC must complete; never force IDs/finalizers")
			if vm.VolumeID != "" {
				_, volumeErr := c.volumes.Get(ctx, publicv1.VolumesGetRequest_builder{Id: vm.VolumeID}.Build())
				g.Expect(status.Code(volumeErr)).To(Equal(codes.NotFound), "recorded boot Volume must be absent")
			}
		}, 6*time.Minute, time.Second).Should(Succeed())
	}
	c.expectNameAbsent(ctx, run, vm.Name)
	vm.Deleted = true
	Expect(writeCheckpoint(journal, run)).To(Succeed())
}
