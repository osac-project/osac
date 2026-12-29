/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/IBM/sarama"
	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	"github.com/osac-project/osac/fulfillment-service/internal/cmd/cli"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/delegation"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
	"github.com/osac-project/osac/fulfillment-service/internal/reflection"
	"github.com/osac-project/osac/fulfillment-service/internal/servers/audit"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	test "github.com/osac-project/osac/fulfillment-service/internal/testing"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	v1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func serveDelegatedTestServer(server *grpc.Server, listener net.Listener) {
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	DeferCleanup(func() {
		server.Stop()
		Eventually(done).Should(Receive(BeNil()))
	})
}

// Only Kafka is substituted. Exercise the actual non-blocking publisher,
// serialized message, consumer, database, authorization and List API.
type delegatedAuditBroker chan *sarama.ConsumerMessage

func (b delegatedAuditBroker) Close() error { return nil }

func (b delegatedAuditBroker) CreateTopic(string, *sarama.TopicDetail, bool) error { return nil }

func (b delegatedAuditBroker) SendMessageContext(ctx context.Context, m *sarama.ProducerMessage) (int32, int64, error) {
	data, err := m.Value.Encode()
	if err != nil {
		return 0, 0, err
	}
	select {
	case b <- &sarama.ConsumerMessage{Topic: m.Topic, Value: data}:
		return 0, 0, nil
	case <-ctx.Done():
		return 0, 0, ctx.Err()
	}
}

var _ = Describe("Delegated VM access with PostgreSQL", func() {
	const issuer = "https://provider.example"
	const group = "/provider-staff"
	const client = "interactive"
	var (
		broker         delegatedAuditBroker
		publisher      *audit.AsyncPublisher
		registry       *prometheus.Registry
		account        string
		management     *grpc.ClientConn
		conn           grpc.ClientConnInterface
		compute        v1.ComputeInstancesClient
		bindings       v1.RoleBindingsClient
		p, q, grantor  context.Context
		login          func(string, string) context.Context
		delegatedLogin func(string, string) context.Context
		setup          func(string, ...string)
		provision      func(database.Tx, string, string)
	)
	BeforeEach(func() {
		accounts, err := NewServiceAccountsServer().SetLogger(logger).SetTenancyLogic(tenancy).SetAttributionLogic(attribution).Build()
		Expect(err).NotTo(HaveOccurred())
		pending, err := accounts.Create(ctx, v1.ServiceAccountsCreateRequest_builder{EnsureTenantSupport: true, Object: v1.ServiceAccount_builder{Metadata: v1.Metadata_builder{Name: "provider-support", Tenant: testTenant}.Build()}.Build()}.Build())
		Expect(err).NotTo(HaveOccurred())
		account = pending.GetObject().GetId()
		// Workload rows and controller-provisioned identity, not permissions.
		_, err = suiteTx.Exec(ctx, `insert into projects(id,tenant,name,project,data) values
 ('blue-id','test-tenant','blue','','{}'),('red-id','test-tenant','red','','{}');
 insert into projects(id,tenant,name,project,data) values ('child-id','test-tenant','blue.child','blue','{}');
 insert into compute_instances(id,name,tenant,project,data) values
 ('blue-vm','blue-vm','test-tenant','blue','{"spec":{
			"template":{"id":"general.small"},"disk_image":{"id":"image"},"instance_type":{"id":"standard"},
			"boot_disk":{"size_gib":20,"storage_tier":{"name":"standard"}},
			"network_attachments":[{"subnet":{"id":"subnet"}}],
			"run_strategy":"COMPUTE_INSTANCE_RUN_STRATEGY_HALTED"}}'),('red-vm','red-vm','test-tenant','red','{}'),
 ('child-vm','child-vm','test-tenant','blue.child','{}'),('default-vm','default-vm','test-tenant','','{}'),
 ('other-vm','other-vm','system','','{}');`)
		Expect(err).NotTo(HaveOccurred())
		provision = func(tx database.Tx, id, tenant string) {
			GinkgoHelper()
			_, err := tx.Exec(ctx, `insert into secrets(id,name,tenant,annotations,data) values
				($1,$1,$2,jsonb_build_object('osac.openshift.io/tenant',$2::text,'osac.openshift.io/owner-reference',$3::text),'{}')`,
				"cred-"+id, tenant, id)
			Expect(err).NotTo(HaveOccurred())
			_, err = tx.Exec(ctx, `update service_accounts set data=jsonb_set(data,'{status}',jsonb_build_object(
				'state','SERVICE_ACCOUNT_STATE_READY','client_secret',jsonb_build_object('id',$1::text),
				'keycloak_client_uuid',uuidv7()::text)) where id=$2`, "cred-"+id, id)
			Expect(err).NotTo(HaveOccurred())
		}
		provision(suiteTx, account, testTenant)
		seedReadyDefaultNetworkingWithNAT(testTenant)
		Expect(createTestBareMetalInstanceType(ctx, "default-type", bareMetalNetworkPort("eth0", "fabric"))).To(Succeed())
		Expect(seedBareMetalCatalogItemTemplate(ctx, auth.SharedTenant, "", "metal-template", bareMetalInstanceTypeReference("default-type"))).To(Succeed())
		Expect(seedClusterCatalogItemTemplate(ctx, auth.SharedTenant, "", "cluster-template")).To(Succeed())
		createAvailableDiskImageInTenant("shared-image", "shared-image", auth.SharedTenant)
		seedClusterVersion(ctx, privatev1.ClusterVersion_builder{
			Id: "release", Metadata: privatev1.Metadata_builder{Name: "release", Tenant: auth.SharedTenant}.Build(),
			Spec: privatev1.ClusterVersionSpec_builder{
				Version: "4.18.0", Image: "example.org/release:4.18.0", Enabled: new(true),
				State:     privatev1.ClusterVersionState_CLUSTER_VERSION_STATE_ACTIVE,
				DiskImage: privatev1.DiskImageReference_builder{Id: "shared-image", Shared: true}.Build(),
			}.Build(),
		}.Build())
		ensureFixtureTenant("other-tenant")
		createAvailableDiskImageInTenant("private-image", "private-image", "other-tenant")
		_, err = suiteTx.Exec(ctx, `insert into compute_instance_templates(id,name,tenant,data) values
  ('general.small','general-small','shared','{"spec_defaults":{"instance_type":{"id":"standard"},"boot_disk":{"size_gib":10,"storage_tier":{"name":"standard"}},"run_strategy":"COMPUTE_INSTANCE_RUN_STRATEGY_HALTED"}}');
  insert into compute_instance_templates(id,name,tenant,data)
  select 'bad-template','bad-template','shared',jsonb_set(data,'{spec_defaults,disk_image}','{"id":"private-image"}')
  from compute_instance_templates where id='general.small';
  insert into instance_types(id,name,tenant,data) values('standard','standard','shared','{"spec":{"vcpus":4,"memory_gib":16,"state":"INSTANCE_TYPE_STATE_ACTIVE"}}');
  insert into storage_tiers(id,name,tenant,data) values('standard','standard','shared','{"status":{"state":"STORAGE_TIER_STATE_ACTIVE"}}');
  insert into volumes(id,name,tenant,project,data) values
    ('blue-item','blue-item','test-tenant','blue','{}'),('red-item','red-item','test-tenant','red','{}');
  insert into clusters(id,name,tenant,project,data) values
    ('blue-item','blue-item','test-tenant','blue','{}'),('red-item','red-item','test-tenant','red','{}');
  insert into bare_metal_instances(id,name,tenant,project,data) values
    ('blue-item','blue-item','test-tenant','blue','{}'),('red-item','red-item','test-tenant','red','{}')`)
		Expect(err).NotTo(HaveOccurred())
		// Only system Users are needed for the two providers. Use the live role
		// evaluator for the ordinary setup login as well as the delegated path.
		seedUser := func(sub, tenant, role string) {
			GinkgoHelper()
			_, err := suiteTx.Exec(ctx, `insert into users(id,name,tenant,data) values($1,$1,$2,
				jsonb_build_object('spec',jsonb_build_object('enabled',true,'username',$1::text),
				'status',jsonb_build_object('keycloak_user_id',$1::text)))`, sub, tenant)
			Expect(err).NotTo(HaveOccurred())
			_, err = suiteTx.Exec(ctx, `insert into role_bindings(id,name,tenant,data)
				select $1,$1,$2,jsonb_build_object('spec',jsonb_build_object('role',jsonb_build_object('id',id),
				'users',jsonb_build_array(jsonb_build_object('id',$1::text)))) from roles where name=$3`, sub, tenant, role)
			Expect(err).NotTo(HaveOccurred())
		}
		for _, sub := range []string{"first", "second", "grant-admin"} {
			seedUser(sub, auth.SystemTenant, auth.CloudProviderAdminRole)
		}
		seedUser("reader", testTenant, "tenant-reader")
		seedUser("local-auditor", testTenant, auth.TenantAdminRole)
		Expect(suiteTx.End(ctx)).To(Succeed())
		suiteTx = nil

		ordinaryTenancy, err := auth.NewDefaultTenancyLogic().SetLogger(logger).Build()
		Expect(err).NotTo(HaveOccurred())
		// Like the deployed server, configure a user resolver. Delegated creators
		// are account IDs and must never require a Users lookup.
		resolver := auth.NewMockUserIDResolver(gomock.NewController(GinkgoT()))
		workloadAttribution, err := auth.NewDefaultAttributionLogic().SetLogger(logger).SetUserIDResolver(resolver).Build()
		Expect(err).NotTo(HaveOccurred())
		vm, err := NewComputeInstancesServer().SetLogger(logger).SetAttributionLogic(workloadAttribution).SetTenancyLogic(ordinaryTenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		cat, err := catalog.Build(protoregistry.GlobalFiles)
		Expect(err).NotTo(HaveOccurred())
		evaluator, err := auth.NewEvaluator().SetUserRoleBindings(issuer, database.LoadUserRoleBindings).SetRolePermissions(database.LoadRolePermissions, cat).Build()
		Expect(err).NotTo(HaveOccurred())
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		Expect(err).NotTo(HaveOccurred())
		jwks := auth.NewMockJwksCache(gomock.NewController(GinkgoT()))
		jwks.EXPECT().Get(gomock.Any(), issuer, "fixture").Return(&key.PublicKey, nil).AnyTimes()
		validator, err := auth.NewJwtValidator().SetLogger(logger).SetJwksCache(jwks).AddAudience("osac-api").Build()
		Expect(err).NotTo(HaveOccurred())
		verify, err := auth.NewGrpcAuthnInterceptor().SetLogger(logger).SetJwtValidator(validator).SetSubjectResolver(evaluator).Build()
		Expect(err).NotTo(HaveOccurred())
		tx, err := database.NewTxInterceptor().SetLogger(logger).SetManager(tm).Build()
		Expect(err).NotTo(HaveOccurred())
		broker = make(delegatedAuditBroker, 64)
		registry = prometheus.NewRegistry()
		publisher, err = audit.NewPublisher().SetLogger(logger).SetRegisterer(registry).
			SetAdmin(broker).SetProducer(broker).SetQueueCapacity(32).
			SetRetryDelay(time.Millisecond).SetRetryCap(time.Millisecond).SetDrainTimeout(2 * time.Second).Build()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(publisher.Close)
		capture, err := audit.NewInterceptor().SetPublisher(publisher).Build()
		Expect(err).NotTo(HaveOccurred())
		refs, err := references.NewReferenceValidator().SetLogger(logger).SetExcludedReferencePaths([]string{
			v1.ComputeInstances_Create_FullMethodName, v1.BareMetalInstances_Create_FullMethodName, v1.Clusters_Create_FullMethodName,
		}, "object.spec.template", "object.spec.catalog_item").Build()
		Expect(err).NotTo(HaveOccurred())
		images, err := dao.NewGenericDAO[*privatev1.DiskImage]().SetLogger(logger).SetTenancyLogic(ordinaryTenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		references.RegisterDAOLookup(refs, "osac.public.v1.DiskImageReference", images)
		types, err := dao.NewGenericDAO[*privatev1.BareMetalInstanceType]().SetLogger(logger).SetTenancyLogic(ordinaryTenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		references.RegisterDAOLookup(refs, "osac.public.v1.BareMetalInstanceTypeReference", types)
		versions, err := dao.NewGenericDAO[*privatev1.ClusterVersion]().SetLogger(logger).SetTenancyLogic(ordinaryTenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		references.RegisterDAOLookup(refs, "osac.public.v1.ClusterVersionReference", versions)
		backend := &delegation.Backend{
			ProviderIssuer: issuer, ProviderGroup: group, HumanClientID: client, Roles: evaluator,
			Billing: NewBillingAvailabilityInterceptor(nil), References: refs.UnaryServer,
		}
		dedicated := grpc.NewServer(grpc.ChainUnaryInterceptor(tx.UnaryServer, verify.UnaryServer, capture.OnBehalfUnaryServer, delegation.Transport(true, backend.Authorize)))
		routes := delegation.Registrar{Delegated: dedicated, Writes: true}
		v1.RegisterComputeInstancesServer(routes, vm)
		v1.RegisterSelfSubjectAccessReviewsServer(routes, backend)
		volumes, err := NewVolumesServer().SetTierResolver(func(context.Context, string) (*TierResolution, error) {
			return &TierResolution{Provider: "test", Protocol: privatev1.StorageProtocol_STORAGE_PROTOCOL_BLOCK}, nil
		}).SetLogger(logger).SetAttributionLogic(workloadAttribution).SetTenancyLogic(ordinaryTenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		v1.RegisterVolumesServer(routes, volumes)
		clusters, err := NewClustersServer().SetLogger(logger).SetAttributionLogic(workloadAttribution).SetTenancyLogic(ordinaryTenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		v1.RegisterClustersServer(routes, clusters)
		metal, err := NewBareMetalInstancesServer().SetLogger(logger).SetAttributionLogic(workloadAttribution).SetTenancyLogic(ordinaryTenancy).Build()
		Expect(err).NotTo(HaveOccurred())
		v1.RegisterBareMetalInstancesServer(routes, metal)
		dial := func(server *grpc.Server) *grpc.ClientConn {
			l := bufconn.Listen(1 << 20)
			serveDelegatedTestServer(server, l)
			conn, err := grpc.NewClient("passthrough:///test", grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return l.Dial() }), grpc.WithTransportCredentials(insecure.NewCredentials()))
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(conn.Close)
			return conn
		}
		conn = &delegation.Client{Conn: dial(dedicated)}
		compute = v1.NewComputeInstancesClient(conn)
		login = func(sub, g string) context.Context {
			t := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"iss": issuer, "sub": sub, "azp": client, "groups": []string{g}, "preferred_username": sub, "organization": []string{testTenant}, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "aud": "osac-api"})
			t.Header["kid"] = "fixture"
			signed, err := t.SignedString(key)
			Expect(err).NotTo(HaveOccurred())
			return metadata.NewOutgoingContext(context.Background(), metadata.Pairs("authorization", "Bearer "+signed))
		}
		delegatedLogin = func(sub, group string) context.Context {
			return metadata.AppendToOutgoingContext(login(sub, group), delegation.TargetKey, testTenant)
		}
		p, q = delegatedLogin("first", group), delegatedLogin("second", group)

		authorize, err := auth.NewGrpcAuthzInterceptor().SetLogger(logger).SetEvaluator(evaluator).Build()
		Expect(err).NotTo(HaveOccurred())
		grantServer, err := NewRoleBindingsServer().SetLogger(logger).SetTenancyLogic(ordinaryTenancy).SetPermissionCatalog(cat).SetAttributionLogic(attribution).Build()
		Expect(err).NotTo(HaveOccurred())
		cert := test.LocalhostCertificate()
		ordinary := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})), grpc.ChainUnaryInterceptor(tx.UnaryServer, verify.UnaryServer, authorize.UnaryServer))
		v1.RegisterRoleBindingsServer(ordinary, grantServer)
		history, err := NewAuditRecordsServer().SetLogger(logger).Build()
		Expect(err).NotTo(HaveOccurred())
		v1.RegisterAuditRecordsServer(ordinary, history)
		privateBindings, err := NewPrivateRoleBindingsServer().SetLogger(logger).SetTenancyLogic(ordinaryTenancy).SetPermissionCatalog(cat).SetAttributionLogic(attribution).Build()
		Expect(err).NotTo(HaveOccurred())
		privatev1.RegisterRoleBindingsServer(ordinary, privateBindings)
		v1.RegisterServiceAccountsServer(ordinary, accounts)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		serveDelegatedTestServer(ordinary, ln)
		dir := GinkgoT().TempDir()
		ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})
		caFile := filepath.Join(dir, "ca.crt")
		Expect(os.WriteFile(caFile, ca, 0600)).To(Succeed())
		creds, err := credentials.NewClientTLSFromFile(caFile, "localhost")
		Expect(err).NotTo(HaveOccurred())
		management, err = grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(creds))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(management.Close)
		bindings = v1.NewRoleBindingsClient(management)
		grantor = login("grant-admin", group)
		grantMD, _ := metadata.FromOutgoingContext(grantor)
		GinkgoT().Setenv("OSAC_TEST_SETUP_BEARER", strings.TrimPrefix(grantMD.Get("authorization")[0], "Bearer "))
		GinkgoT().Setenv("SHELL", "/bin/sh")
		settings, err := json.Marshal(map[string]any{"address": ln.Addr().String(), "token_script": `printf %s "$OSAC_TEST_SETUP_BEARER"`, "ca_files": []map[string]string{{"name": caFile, "content": string(ca)}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(dir, "config.json"), settings, 0600)).To(Succeed())
		setup = func(sub string, flags ...string) {
			GinkgoHelper()
			cmd, err := cli.Root()
			Expect(err).NotTo(HaveOccurred())
			cmd.SetArgs(append([]string{"--config", dir, "--cache", dir, "create", "delegated-access", "--tenant", testTenant, "--issuer", issuer, "--subject", sub, "--project-id", "blue-id"}, flags...))
			Expect(cmd.Execute()).To(Succeed())
		}
	})

	setupGrants := func() (string, string) {
		GinkgoHelper()
		setup("first", "--role", "compute-instance-viewer")
		setup("second")
		setup("second")
		grants, err := bindings.List(grantor, v1.RoleBindingsListRequest_builder{Filter: new(`this.metadata.tenant == "test-tenant" && this.metadata.name != "reader" && this.metadata.name != "local-auditor"`)}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(grants.GetTotal()).To(Equal(int32(3)))
		var id, roleID string
		for _, b := range grants.GetItems() {
			if b.GetSpec().GetAccountUse().GetSubject() == "first" {
				id = b.GetId()
			}
			if b.GetSpec().GetRole().GetId() == serviceaccounts.VMViewerRoleID {
				roleID = b.GetId()
			}
		}
		Expect(id).NotTo(BeEmpty())
		Expect(roleID).NotTo(BeEmpty())
		return id, roleID
	}

	use := func(sub string) *v1.RoleBindingSpec {
		return v1.RoleBindingSpec_builder{AccountUse: v1.AccountUse_builder{Issuer: issuer, Subject: sub, ServiceAccount: v1.ServiceAccountReference_builder{Id: account}.Build(), Projects: []*v1.ProjectReference{v1.ProjectReference_builder{Id: "blue-id"}.Build()}}.Build()}.Build()
	}

	It("keeps use grants private and rejects changes to the grantee or binding form", func() {
		id, _ := setupGrants()
		reader := login("reader", group)
		hidden, err := bindings.List(reader, v1.RoleBindingsListRequest_builder{Filter: new(`this.spec.account_use.subject == "first"`), Limit: new(int32(0))}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(hidden.GetTotal()).To(BeZero())
		_, err = bindings.Get(reader, v1.RoleBindingsGetRequest_builder{Id: id}.Build())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		_, err = bindings.Create(reader, v1.RoleBindingsCreateRequest_builder{Object: v1.RoleBinding_builder{
			Metadata: v1.Metadata_builder{Name: "unauthorized", Tenant: testTenant}.Build(), Spec: use("third")}.Build()}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		for _, tc := range []struct {
			path string
			spec *privatev1.RoleBindingSpec
			code codes.Code
		}{
			{"spec.account_use.projects", privatev1.RoleBindingSpec_builder{AccountUse: privatev1.AccountUse_builder{Projects: []*privatev1.ProjectReference{privatev1.ProjectReference_builder{Id: "unknown"}.Build()}}.Build()}.Build(), codes.InvalidArgument},
			{"spec.account_use.subject", privatev1.RoleBindingSpec_builder{AccountUse: privatev1.AccountUse_builder{Subject: "second"}.Build()}.Build(), codes.InvalidArgument},
			{"spec.role", privatev1.RoleBindingSpec_builder{Role: privatev1.RoleReference_builder{Id: serviceaccounts.VMViewerRoleID}.Build()}.Build(), codes.InvalidArgument},
		} {
			_, err = privatev1.NewRoleBindingsClient(management).Update(grantor, privatev1.RoleBindingsUpdateRequest_builder{
				Object: privatev1.RoleBinding_builder{Id: id, Spec: tc.spec}.Build(), UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{tc.path}},
			}.Build())
			Expect(status.Code(err)).To(Equal(tc.code), tc.path)
		}
		_, err = bindings.Delete(grantor, v1.RoleBindingsDeleteRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = bindings.Get(grantor, v1.RoleBindingsGetRequest_builder{Id: id}.Build())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
	})

	It("adds only the requested roles to the support account and reuses grants on retry", func() {
		roles := func() []string {
			GinkgoHelper()
			page, err := bindings.List(grantor, v1.RoleBindingsListRequest_builder{
				Filter: new(`this.metadata.tenant == "test-tenant"`),
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			var ids []string
			var uses int
			for _, binding := range page.GetItems() {
				spec := binding.GetSpec()
				if spec.HasAccountUse() {
					Expect(spec.GetAccountUse().GetServiceAccount().GetId()).To(Equal(account))
					uses++
					continue
				}
				if len(spec.GetServiceAccounts()) == 0 {
					continue
				}
				Expect(spec.GetServiceAccounts()).To(HaveLen(1))
				Expect(spec.GetServiceAccounts()[0].GetId()).To(Equal(account))
				ids = append(ids, spec.GetRole().GetId())
			}
			Expect(uses).To(Equal(1))
			return ids
		}

		setup("first")
		Expect(roles()).To(BeEmpty())
		setup("first", "--role", "compute-instance-viewer")
		setup("first", "--role", "compute-instance-viewer")
		Expect(roles()).To(ConsistOf(serviceaccounts.VMViewerRoleID))
		setup("first", "--role", "tenant-automation")
		setup("first")
		const automationRoleID = "cd33ed2b-5a5f-4b0a-adcb-5a0a567fa511"
		Expect(roles()).To(ConsistOf(serviceaccounts.VMViewerRoleID, automationRoleID))
	})

	It("accepts the shared VM editor for users and the support account but not other accounts", func() {
		setup("first", "--role", "compute-instance-editor")
		_, err := compute.Get(p, v1.ComputeInstancesGetRequest_builder{Id: "blue-vm"}.Build())
		Expect(err).NotTo(HaveOccurred())

		editor := v1.RoleReference_builder{Name: "compute-instance-editor"}.Build()
		human, err := bindings.Create(grantor, v1.RoleBindingsCreateRequest_builder{Object: v1.RoleBinding_builder{
			Metadata: v1.Metadata_builder{Tenant: testTenant, Name: "human-editor"}.Build(),
			Spec: v1.RoleBindingSpec_builder{
				Role: editor, Users: []*v1.UserReference{v1.UserReference_builder{Id: "reader"}.Build()},
			}.Build(),
		}.Build()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(human.GetObject().GetSpec().GetRole().GetId()).To(Equal(serviceaccounts.VMEditorRoleID))
		other, err := v1.NewServiceAccountsClient(management).Create(grantor, v1.ServiceAccountsCreateRequest_builder{
			Object: v1.ServiceAccount_builder{Metadata: v1.Metadata_builder{Name: "other-account", Tenant: testTenant}.Build()}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		id := other.GetObject().GetId()
		tx, err := tm.Begin(context.Background())
		Expect(err).NotTo(HaveOccurred())
		provision(tx, id, testTenant)
		Expect(tx.End(context.Background())).To(Succeed())
		_, err = bindings.Create(grantor, v1.RoleBindingsCreateRequest_builder{Object: v1.RoleBinding_builder{
			Metadata: v1.Metadata_builder{Tenant: testTenant, Name: "other-editor"}.Build(),
			Spec: v1.RoleBindingSpec_builder{
				Role: editor, ServiceAccounts: []*v1.ServiceAccountReference{v1.ServiceAccountReference_builder{Id: id}.Build()},
			}.Build(),
		}.Build()}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(ContainSubstring("support account"))
	})

	It("checks project management and the live role ceiling independently", func() {
		setup("first", "--role", "compute-instance-viewer")
		_, err := testPool.Exec(ctx, `
			insert into users(id,name,tenant,data) values ('grantor-id','limited','test-tenant',
				'{"spec":{"enabled":true,"username":"limited"},"status":{"keycloak_user_id":"limited"}}');
			insert into roles(id,name,tenant,data) values ('manage','manage','test-tenant',
				'{"spec":{"permissions":[{"service":"osac.public.rolebindings","methods":["*"]}]}}');
			insert into role_bindings(id,name,tenant,data) values ('limited-rb','limited-rb','test-tenant',
				'{"spec":{"role":{"id":"manage"},"users":[{"id":"grantor-id"}]}}');
			insert into project_memberships(id,name,tenant,project,data) values ('members','members','test-tenant','blue',
				'{"spec":{"role":"PROJECT_MEMBERSHIP_ROLE_MANAGER","users":[{"id":"grantor-id"}]}}')`)
		Expect(err).NotTo(HaveOccurred())
		caller := login("limited", group)
		grant := func(projects ...string) error {
			use := v1.AccountUse_builder{Issuer: issuer, Subject: "second", ServiceAccount: v1.ServiceAccountReference_builder{Id: account}.Build()}.Build()
			for _, id := range projects {
				use.SetProjects(append(use.GetProjects(), v1.ProjectReference_builder{Id: id}.Build()))
			}
			_, err := bindings.Create(caller, v1.RoleBindingsCreateRequest_builder{Object: v1.RoleBinding_builder{
				Metadata: v1.Metadata_builder{Name: "limited-use", Tenant: testTenant}.Build(), Spec: v1.RoleBindingSpec_builder{AccountUse: use}.Build(),
			}.Build()}.Build())
			return err
		}
		Expect(status.Code(grant("blue-id"))).To(Equal(codes.PermissionDenied))
		_, err = testPool.Exec(ctx, `update roles set data=jsonb_set(data,'{spec,permissions,1}',
			'{"service":"osac.public.computeinstances","methods":["list"]}') where id='manage'`)
		Expect(err).NotTo(HaveOccurred())
		// List alone cannot be used to delegate the viewer's Get permission.
		Expect(status.Code(grant("blue-id"))).To(Equal(codes.PermissionDenied))
		_, err = testPool.Exec(ctx, `update roles set data=jsonb_set(data,'{spec,permissions,1,methods}',
			'["get","list"]') where id='manage'`)
		Expect(err).NotTo(HaveOccurred())
		Expect(status.Code(grant("blue-id", "red-id"))).To(Equal(codes.PermissionDenied))
		Expect(grant("blue-id")).To(Succeed())
		filter := v1.RoleBindingsListRequest_builder{Filter: new(`this.spec.account_use.subject == "second"`)}.Build()
		page, err := bindings.List(caller, filter)
		Expect(err).NotTo(HaveOccurred())
		Expect(page.GetTotal()).To(Equal(int32(1)))
		id := page.GetItems()[0].GetId()
		_, err = testPool.Exec(ctx, `update project_memberships set deletion_timestamp=now() where id='members'`)
		Expect(err).NotTo(HaveOccurred())
		page, err = bindings.List(caller, filter)
		Expect(err).NotTo(HaveOccurred())
		Expect(page.GetTotal()).To(BeZero())
		_, err = bindings.Delete(caller, v1.RoleBindingsDeleteRequest_builder{Id: id}.Build())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
	})

	It("uses each provider's unchanged signed credential and revokes the two grants independently", func() {
		bind := func(name string, spec *v1.RoleBindingSpec) string {
			GinkgoHelper()
			resp, err := bindings.Create(grantor, v1.RoleBindingsCreateRequest_builder{Object: v1.RoleBinding_builder{Metadata: v1.Metadata_builder{Name: name, Tenant: testTenant}.Build(), Spec: spec}.Build()}.Build())
			Expect(err).NotTo(HaveOccurred())
			return resp.GetObject().GetId()
		}
		revoke := func(id string) {
			GinkgoHelper()
			_, err := bindings.Delete(grantor, v1.RoleBindingsDeleteRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
		}
		list := func(actor context.Context, allowed bool) {
			GinkgoHelper()
			res, err := compute.List(actor, &v1.ComputeInstancesListRequest{})
			if !allowed {
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
				Expect(res).To(BeNil())
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(res.GetTotal()).To(Equal(int32(1)))
			Expect(res.GetSize()).To(Equal(int32(1)))
			Expect(res.GetItems()).To(HaveLen(1))
			Expect(res.GetItems()[0].GetId()).To(Equal("blue-vm"))
		}
		list(p, false)
		id, roleID := setupGrants()
		list(p, true)
		list(q, true)
		list(delegatedLogin("first", "/tenant-group"), false)
		page, err := compute.List(p, v1.ComputeInstancesListRequest_builder{Limit: new(int32(0))}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(page.GetTotal()).To(Equal(int32(1)))
		Expect(page.GetItems()).To(BeEmpty())
		vm, err := compute.Get(p, v1.ComputeInstancesGetRequest_builder{Id: "blue-vm"}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(vm.GetObject().GetId()).To(Equal("blue-vm"))
		_, err = compute.Get(p, v1.ComputeInstancesGetRequest_builder{Id: "red-vm"}.Build())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		review, err := v1.NewSelfSubjectAccessReviewsClient(conn).Create(p, v1.SelfSubjectAccessReviewsCreateRequest_builder{Object: v1.SelfSubjectAccessReview_builder{Spec: v1.SelfSubjectAccessReviewSpec_builder{Service: "osac.public.v1.ComputeInstances", Method: "Get"}.Build()}.Build()}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(review.GetObject().GetStatus().GetAllowed()).To(BeTrue())
		// Replace only scope. The same credential must immediately see the new
		// project instead of retaining a union with the previous grant.
		for _, project := range []string{"red", "blue"} {
			partial := v1.AccountUse_builder{Projects: []*v1.ProjectReference{v1.ProjectReference_builder{Id: project + "-id"}.Build()}}.Build()
			_, err = bindings.Update(grantor, v1.RoleBindingsUpdateRequest_builder{
				Object:     v1.RoleBinding_builder{Id: id, Spec: v1.RoleBindingSpec_builder{AccountUse: partial}.Build()}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.account_use.projects"}},
			}.Build())
			Expect(err).NotTo(HaveOccurred())
			items, err := compute.List(p, &v1.ComputeInstancesListRequest{})
			Expect(err).NotTo(HaveOccurred())
			Expect(items.GetTotal()).To(Equal(int32(1)))
			Expect(items.GetItems()[0].GetId()).To(Equal(project + "-vm"))
		}

		overlap := use("first")
		overlap.GetAccountUse().SetProjects([]*v1.ProjectReference{v1.ProjectReference_builder{Id: "blue-id"}.Build(), v1.ProjectReference_builder{Id: "red-id"}.Build()})
		extra, err := bindings.Create(grantor, v1.RoleBindingsCreateRequest_builder{
			Object: v1.RoleBinding_builder{Metadata: v1.Metadata_builder{Tenant: testTenant, Name: "blue-and-red"}.Build(), Spec: overlap}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		expanded, err := compute.List(p, &v1.ComputeInstancesListRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(expanded.GetTotal()).To(Equal(int32(2)))
		ids := []string{}
		for _, vm := range expanded.GetItems() {
			ids = append(ids, vm.GetId())
		}
		Expect(ids).To(ConsistOf("blue-vm", "red-vm"))
		list(q, true)
		revoke(extra.GetObject().GetId())
		list(p, true)

		revoke(id)
		list(p, false)
		list(q, true)
		bind("restore-first", use("first"))
		list(p, true)
		// A second provisioned account makes the human's selection ambiguous, even
		// if only the original account has a VM capability. The other human is unaffected.
		second, err := v1.NewServiceAccountsClient(management).Create(grantor, v1.ServiceAccountsCreateRequest_builder{
			Object: v1.ServiceAccount_builder{Metadata: v1.Metadata_builder{Name: "other-support", Tenant: testTenant}.Build()}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		otherAccount := second.GetObject().GetId()
		provisionTx, err := tm.Begin(context.Background())
		Expect(err).NotTo(HaveOccurred())
		provision(provisionTx, otherAccount, testTenant)
		Expect(provisionTx.End(context.Background())).To(Succeed())
		other := use("first")
		other.GetAccountUse().GetServiceAccount().SetId(otherAccount)
		_, err = bindings.Create(grantor, v1.RoleBindingsCreateRequest_builder{Object: v1.RoleBinding_builder{Metadata: v1.Metadata_builder{Name: "other", Tenant: testTenant}.Build(), Spec: other}.Build()}.Build())
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		// Simulate a stale use row that could not pass today's write validation.
		_, err = testPool.Exec(ctx, `insert into role_bindings(id,name,tenant,data)
			select 'stale','stale',tenant,jsonb_set(data,'{spec,account_use,service_account,id}',to_jsonb($1::text))
			from role_bindings where name='restore-first'`, otherAccount)
		Expect(err).NotTo(HaveOccurred())
		list(p, false)
		list(q, true)
		revoke("stale")
		list(p, true)

		revoke(roleID)
		list(p, false)
		list(q, false)
		_, err = compute.Get(p, v1.ComputeInstancesGetRequest_builder{Id: "blue-vm"}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
	})

	persistAudit := func() {
		GinkgoHelper()
		Expect(publisher.Close()).To(Succeed())
		writer, err := dao.NewGenericDAO[*privatev1.AuditRecord]().SetLogger(logger).
			SetTenancyLogic(auditTenancyLogic{}).Build()
		Expect(err).NotTo(HaveOccurred())
		processor := auditPartitionProcessor{logger: logger, txManager: tm, topicPrefix: "osac.audit.", recordDAO: writer}
		for len(broker) > 0 {
			msg := <-broker
			Expect(msg.Topic).To(Equal("osac.audit." + testTenant))
			Expect(processor.process(ctx, msg)).To(Succeed())
		}
	}

	history := func(caller context.Context, filter string, offset, limit int32) *v1.AuditRecordsListResponse {
		GinkgoHelper()
		response, err := v1.NewAuditRecordsClient(management).List(caller, v1.AuditRecordsListRequest_builder{
			Filter: &filter, Offset: &offset, Limit: &limit,
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		return response
	}

	checkWriteAudit := func(service string) {
		GinkgoHelper()
		persistAudit()
		for _, verb := range []string{"Create", "Update", "Delete"} {
			filter := `this.action == "/` + service + `/` + verb + `" && this.outcome == "OK"`
			Expect(history(grantor, filter, 0, 0).GetTotal()).To(Equal(int32(1)))
			Expect(history(login("local-auditor", group), filter, 0, 0).GetTotal()).To(Equal(int32(1)))
		}
	}

	DescribeTable("enforces delegated workload CRUD and project isolation",
		func(kind, role, spec string) {
			helper, err := reflection.NewHelper().SetLogger(logger).SetConnection(conn).
				AddPackage("osac.public.v1", 0).SetLockedEdits(true).Build()
			Expect(err).NotTo(HaveOccurred())
			api := helper.Lookup(kind)
			Expect(api).NotTo(BeNil())
			setup("first", "--role", "compute-instance-editor")
			_, err = api.List(p, reflection.ListOptions{})
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

			obj := api.Instance()
			Expect(protojson.Unmarshal([]byte(`{"metadata":{"name":"new-item","project":"blue"},"spec":`+spec+`}`), obj)).To(Succeed())
			setup("first", "--role", role+"-viewer")
			list, err := api.List(p, reflection.ListOptions{})
			Expect(err).NotTo(HaveOccurred())
			Expect(list.Total).To(Equal(int32(1)))
			Expect(list.Items).To(HaveLen(1))
			Expect(api.GetId(list.Items[0])).To(Equal("blue-item"))
			Expect(status.Code(api.Delete(p, "blue-item"))).To(Equal(codes.PermissionDenied))
			_, err = api.Create(p, obj)
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

			setup("first", "--role", role+"-editor")
			api.SetProject(obj, "red")
			_, err = api.Create(p, obj)
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
			api.SetProject(obj, "blue")
			created, err := api.Create(p, obj)
			Expect(err).NotTo(HaveOccurred())
			id := api.GetId(created)
			Expect(id).NotTo(BeEmpty())
			list, err = api.List(p, reflection.ListOptions{})
			Expect(err).NotTo(HaveOccurred())
			Expect(list.Total).To(Equal(int32(2)))
			Expect(list.Items).To(HaveLen(2))
			Expect([]string{api.GetId(list.Items[0]), api.GetId(list.Items[1])}).To(ConsistOf("blue-item", id))
			_, err = api.Get(p, "red-item")
			Expect(status.Code(err)).To(Equal(codes.NotFound))
			Expect(status.Code(api.Delete(p, "red-item"))).To(Equal(codes.NotFound))

			stored, err := api.Get(p, id)
			Expect(err).NotTo(HaveOccurred())
			Expect(api.GetTenant(stored)).To(Equal(testTenant))
			Expect(api.GetProject(stored)).To(Equal("blue"))
			edited := proto.Clone(stored)
			labels := map[string]string{"env": "test"}
			api.GetMetadata(edited).SetLabels(labels)
			_, err = api.UpdateWithMask(p, stored, edited)
			Expect(err).NotTo(HaveOccurred())
			updated, err := api.Get(p, id)
			Expect(err).NotTo(HaveOccurred())
			Expect(api.GetMetadata(updated).GetLabels()).To(Equal(labels))
			// The first update must hold the version lock even when version is zero.
			_, err = api.UpdateWithMask(p, stored, edited)
			Expect(status.Code(err)).To(Equal(codes.Aborted))
			Expect(api.Delete(p, id)).To(Succeed())

			checkWriteAudit(string(api.ServiceName()))
		},
		Entry("volumes", "Volume", "volume", `{"storage_tier":"standard","size_gib":1,"access_mode":"VOLUME_ACCESS_MODE_READ_WRITE_ONCE"}`),
		Entry("bare metal instances", "BareMetalInstance", "bare-metal-instance", `{
			"template":{"id":"metal-template","tenant":"shared"},
			"disk_image":{"id":"shared-image","tenant":"shared"},"user_data_source":{"inline":"#cloud-config"}}`),
		Entry("clusters", "Cluster", "cluster", `{
			"template":{"id":"cluster-template","tenant":"shared"},"version":{"id":"release","tenant":"shared"},
			"node_sets":{"workers":{"size":1,"bare_metal":{"instance_type":{"id":"default-type","tenant":"shared"}}}}}`),
	)

	It("rejects private cross-tenant images and permits shared images throughout VM CRUD", func() {
		setup("first", "--role", "compute-instance-editor")
		obj := &v1.ComputeInstance{}
		Expect(protojson.Unmarshal([]byte(`{"metadata":{"name":"new-vm","project":"blue"},"spec":{"template":{"id":"general.small","tenant":"shared"},"disk_image":{"id":"private-image"}}}`), obj)).To(Succeed())
		req := v1.ComputeInstancesCreateRequest_builder{Object: obj}.Build()
		for _, ref := range []*v1.DiskImageReference{
			v1.DiskImageReference_builder{Id: "private-image"}.Build(),
			v1.DiskImageReference_builder{Name: "private-image", Tenant: "other-tenant"}.Build(),
			v1.DiskImageReference_builder{Id: "private-image", Tenant: "shared"}.Build(),
		} {
			obj.GetSpec().SetDiskImage(ref)
			_, err := compute.Create(p, req)
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument), "%v", err)
			Expect(status.Convert(err).Message()).To(ContainSubstring("disk_image"))
		}
		// A template default bypasses the request interceptor. The scoped DAO
		// must still deny a foreign image during handler-side resolution.
		obj.GetSpec().ClearDiskImage()
		obj.GetSpec().GetTemplate().SetId("bad-template")
		_, err := compute.Create(p, req)
		Expect(status.Code(err)).To(BeElementOf(codes.InvalidArgument, codes.NotFound), "%v", err)
		Expect(status.Convert(err).Message()).To(ContainSubstring("image"))
		obj.GetSpec().GetTemplate().SetId("general.small")
		obj.GetSpec().SetDiskImage(v1.DiskImageReference_builder{Id: "shared-image", Tenant: "shared"}.Build())
		obj.GetMetadata().SetTenant("other-tenant")
		_, err = compute.Create(p, req)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		obj.GetMetadata().SetTenant("")
		obj.GetMetadata().SetProject("red")
		_, err = compute.Create(p, req)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		obj.GetMetadata().SetProject("blue")
		created, err := compute.Create(p, req)
		Expect(err).NotTo(HaveOccurred())
		id := created.GetObject().GetId()
		get, err := compute.Get(p, v1.ComputeInstancesGetRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(get.GetObject().GetMetadata().GetTenant()).To(Equal(testTenant))
		Expect(get.GetObject().GetMetadata().GetCreator()).To(Equal(account))
		Expect(get.GetObject().GetSpec().GetDiskImage().GetId()).To(Equal("shared-image"))
		labels := map[string]string{"env": "test"}
		update, err := compute.Update(p, v1.ComputeInstancesUpdateRequest_builder{
			Object:     v1.ComputeInstance_builder{Id: id, Metadata: v1.Metadata_builder{Labels: labels}.Build()}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"metadata.labels"}},
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(update.GetObject().GetMetadata().GetLabels()).To(Equal(labels))
		_, err = compute.Delete(p, v1.ComputeInstancesDeleteRequest_builder{Id: "red-vm"}.Build())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		_, err = compute.Delete(p, v1.ComputeInstancesDeleteRequest_builder{Id: id}.Build())
		Expect(err).NotTo(HaveOccurred())
		checkWriteAudit("osac.public.v1.ComputeInstances")
	})

	It("checks stored catalog power policy and rejects unsafe edits even for a VM editor", func() {
		setup("first", "--role", "compute-instance-editor")
		_, err := testPool.Exec(ctx, `insert into compute_instance_catalog_items(id,name,tenant,data) values
			('locked-item','locked-item','shared','{"fields":{"run_strategy":{"locked":"COMPUTE_INSTANCE_RUN_STRATEGY_HALTED"}}}');
			insert into compute_instances(id,name,tenant,project,data)
			select 'locked-vm','locked-vm',tenant,project,jsonb_set(data,'{spec,catalog_item}','{"id":"locked-item","tenant":"shared"}')
			from compute_instances where id='blue-vm'`)
		Expect(err).NotTo(HaveOccurred())
		req := v1.ComputeInstancesUpdateRequest_builder{
			Object: v1.ComputeInstance_builder{Id: "locked-vm", Spec: v1.ComputeInstanceSpec_builder{
				RunStrategy: v1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS.Enum(),
			}.Build()}.Build(), UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.run_strategy"}},
		}.Build()
		_, err = compute.Update(p, req)
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition), "%v", err)
		Expect(status.Convert(err).Message()).To(ContainSubstring("locked by"))
		req.GetObject().SetId("blue-vm")
		req.GetObject().GetSpec().SetDiskImage(v1.DiskImageReference_builder{Id: "foreign-image"}.Build())
		_, err = compute.Update(p, req)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		req.GetObject().GetSpec().ClearDiskImage()
		for _, paths := range [][]string{nil, {"*"}, {"spec"}, {"status.state"}, {"metadata.project"}} {
			req.SetUpdateMask(&fieldmaskpb.FieldMask{Paths: paths})
			_, err = compute.Update(p, req)
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		}
	})

	It("scopes delegated power changes, honors revocation and audits both outcomes", func() {
		setup("first", "--role", "compute-instance-viewer")
		get, err := compute.Get(p, v1.ComputeInstancesGetRequest_builder{Id: "blue-vm"}.Build())
		Expect(err).NotTo(HaveOccurred())
		spec := &v1.ComputeInstanceSpec{}
		spec.SetRunStrategy(v1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS)
		object := v1.ComputeInstance_builder{Id: "blue-vm", Metadata: v1.Metadata_builder{Version: get.GetObject().GetMetadata().GetVersion()}.Build(), Spec: spec}.Build()
		req := v1.ComputeInstancesUpdateRequest_builder{Object: object, Lock: true, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.run_strategy"}}}.Build()
		_, err = compute.Update(p, req)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		setup("first", "--role", "compute-instance-editor")
		_, err = compute.Update(q, req)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		for _, id := range []string{"child-vm", "other-vm", "red-vm", "default-vm"} {
			object.SetId(id)
			_, err = compute.Update(p, req)
			Expect(status.Code(err)).To(Equal(codes.NotFound), id)
		}
		object.SetId("blue-vm")
		start, err := compute.Update(p, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(start.GetObject().GetSpec().GetRunStrategy()).To(Equal(spec.GetRunStrategy()))
		_, err = compute.Update(p, req)
		Expect(status.Code(err)).To(Equal(codes.Aborted))
		object.GetMetadata().SetVersion(start.GetObject().GetMetadata().GetVersion())
		spec.ClearRunStrategy()
		spec.SetRestartRequestedAt(timestamppb.Now())
		req.GetUpdateMask().Paths = []string{"spec.restart_requested_at"}
		restart, err := compute.Update(p, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(restart.GetObject().GetSpec().GetRestartRequestedAt()).NotTo(BeNil())
		object.GetMetadata().SetVersion(restart.GetObject().GetMetadata().GetVersion())
		spec.ClearRestartRequestedAt()
		spec.SetRunStrategy(v1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED)
		req.GetUpdateMask().Paths = []string{"spec.run_strategy"}
		stop, err := compute.Update(p, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(stop.GetObject().GetSpec().GetRunStrategy()).To(Equal(spec.GetRunStrategy()))
		Expect(stop.GetObject().GetSpec().GetRestartRequestedAt()).To(BeNil())
		object.GetMetadata().SetVersion(stop.GetObject().GetMetadata().GetVersion())
		page, err := bindings.List(grantor, v1.RoleBindingsListRequest_builder{Filter: new(`this.spec.role.name == "compute-instance-editor"`)}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(page.GetItems()).To(HaveLen(1))
		_, err = bindings.Delete(grantor, v1.RoleBindingsDeleteRequest_builder{Id: page.GetItems()[0].GetId()}.Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = compute.Update(p, req)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		persistAudit()
		const successful = `this.action == "/osac.public.v1.ComputeInstances/Update" && this.outcome == "OK"`
		const denied = `this.action == "/osac.public.v1.ComputeInstances/Update" && this.outcome == "PermissionDenied"`
		Expect(history(grantor, denied, 0, 0).GetTotal()).To(Equal(int32(3)))
		Expect(history(login("local-auditor", group), denied, 0, 0).GetTotal()).To(Equal(int32(2)))
		provider := history(grantor, successful, 0, 10)
		Expect(provider.GetTotal()).To(Equal(int32(3)))
		for _, row := range provider.GetItems() {
			Expect(row.GetActor().GetOnBehalf().GetEffectiveAccountId()).To(Equal(account))
			Expect(row.GetActor().GetOnBehalf().GetSubject()).To(Equal("first"))
		}
		local := history(login("local-auditor", group), successful, 0, 10)
		Expect(local.GetTotal()).To(Equal(int32(3)))
		for _, row := range local.GetItems() {
			Expect(row.GetActor().GetCategory()).To(Equal("Cloud Provider Admin"))
			Expect(row.GetActor().GetOnBehalf()).To(BeNil())
		}
	})

	It("publishes one pair per call and filters only the caller's permitted view", func() {
		_, viewerID := setupGrants()
		for _, caller := range []context.Context{p, q} {
			_, err := compute.List(caller, &v1.ComputeInstancesListRequest{})
			Expect(err).NotTo(HaveOccurred())
		}
		_, revokeErr := bindings.Delete(grantor, v1.RoleBindingsDeleteRequest_builder{Id: viewerID}.Build())
		Expect(revokeErr).NotTo(HaveOccurred())
		_, err := compute.Get(p, v1.ComputeInstancesGetRequest_builder{Id: "blue-vm"}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		md, _ := metadata.FromOutgoingContext(p)
		md.Set(delegation.TargetKey, "unverified")
		_, err = compute.List(metadata.NewOutgoingContext(ctx, md), &v1.ComputeInstancesListRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		persistAudit()

		platform := history(grantor, "", 0, 10)
		Expect(platform.GetTotal()).To(Equal(int32(8)))
		actors := map[string]string{}
		completions := map[string]string{}
		var unverified string
		for _, item := range platform.GetItems() {
			who := item.GetActor().GetOnBehalf()
			Expect(who.GetIssuer()).To(Equal(issuer))
			Expect(who.GetUsername()).To(Equal(who.GetSubject()))
			if item.GetOutcome() == "PENDING" {
				Expect(who.GetTargetTenant()).To(BeEmpty())
				actors[item.GetRequestId()] = who.GetSubject()
				continue
			}
			completions[item.GetRequestId()] = who.GetSubject()
			if who.GetTargetTenant() == "" {
				unverified = item.GetRequestId()
				Expect(who.GetEffectiveAccountId()).To(BeEmpty())
				continue
			}
			Expect(who.GetTargetTenant()).To(Equal(testTenant))
			Expect(who.GetEffectiveAccountId()).To(Equal(account))
		}
		Expect(actors).To(HaveLen(4))
		Expect(completions).To(Equal(actors))
		Expect(unverified).NotTo(BeEmpty())
		tenant := login("local-auditor", group)
		const byPerson = `this.actor.on_behalf.subject == "second"`
		Expect(history(grantor, byPerson, 0, 0).GetTotal()).To(Equal(int32(2)))
		Expect(history(tenant, byPerson, 0, 0).GetTotal()).To(BeZero())
		Expect(history(tenant, `this.request_id == "`+unverified+`"`, 0, 1).GetTotal()).To(BeZero())
		page := history(tenant, `this.actor.category == "Cloud Provider Admin"`, 1, 1)
		Expect(page.GetTotal()).To(Equal(int32(3)))
		Expect(page.GetItems()).To(HaveLen(1))
		local := history(tenant, "", 0, 10)
		Expect(local.GetTotal()).To(Equal(int32(3)))
		var outcomes []string
		for _, item := range local.GetItems() {
			Expect(completions).To(HaveKey(item.GetRequestId()))
			Expect(item.GetActor().GetCategory()).To(Equal("Cloud Provider Admin"))
			Expect(item.GetMetadata().GetCreator()).To(BeEmpty())
			outcomes = append(outcomes, item.GetOutcome())
		}
		Expect(outcomes).To(ConsistOf("OK", "OK", "PermissionDenied"))
		raw, err := protojson.Marshal(local)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(raw)).NotTo(Or(ContainSubstring(issuer), ContainSubstring(account), ContainSubstring("first"), ContainSubstring("second")))
	})

	It("preserves allowed and denied outcomes while the shared audit queue is full", func() {
		_, viewerID := setupGrants()
		// Stall the fake broker and fill the publisher. Make room for the
		// bounded drain before cleanup, even if an assertion fails.
		for len(broker) < cap(broker) {
			broker <- nil
		}
		defer func() {
			for range cap(broker) {
				<-broker
			}
		}()
		event := auditTestRecord("filler", testTenant)
		for publisher.Enqueue(event) {
		}
		drops := func() float64 {
			metrics, err := registry.Gather()
			Expect(err).NotTo(HaveOccurred())
			Expect(metrics).To(HaveLen(1))
			return metrics[0].GetMetric()[0].GetCounter().GetValue()
		}
		before := drops()
		page, err := compute.List(p, &v1.ComputeInstancesListRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(page.GetTotal()).To(Equal(int32(1)))
		_, revokeErr := bindings.Delete(grantor, v1.RoleBindingsDeleteRequest_builder{Id: viewerID}.Build())
		Expect(revokeErr).NotTo(HaveOccurred())
		_, err = compute.Get(p, v1.ComputeInstancesGetRequest_builder{Id: "blue-vm"}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(drops()).To(BeNumerically(">=", before+3))
	})

	It("switches targets with one credential and rechecks the provider capability on every request", func() {
		setup("first", "--role", "compute-instance-viewer")
		setup("second")
		const target = "tenant-b"
		_, err := testPool.Exec(ctx, `insert into tenants(id,name,tenant,data) values ('tenant-b','tenant-b','tenant-b','{}');
			insert into projects(id,tenant,name,project,data) values ('blue-b','tenant-b','blue','','{}');
			insert into compute_instances(id,name,tenant,project,data) values
				('vm-b','vm-b','tenant-b','blue','{}'),('hidden-b','hidden-b','tenant-b','','{}')`)
		Expect(err).NotTo(HaveOccurred())
		pending, err := v1.NewServiceAccountsClient(management).Create(grantor, v1.ServiceAccountsCreateRequest_builder{
			EnsureTenantSupport: true, Object: v1.ServiceAccount_builder{Metadata: v1.Metadata_builder{Tenant: target, Name: "provider-support"}.Build()}.Build(),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		id := pending.GetObject().GetId()
		tx, err := tm.Begin(context.Background())
		Expect(err).NotTo(HaveOccurred())
		provision(tx, id, target)
		Expect(tx.End(ctx)).To(Succeed())
		ref := v1.ServiceAccountReference_builder{Id: id}.Build()
		for name, spec := range map[string]*v1.RoleBindingSpec{
			"viewer-b": v1.RoleBindingSpec_builder{Role: v1.RoleReference_builder{Id: serviceaccounts.VMViewerRoleID, Tenant: auth.SharedTenant}.Build(), ServiceAccounts: []*v1.ServiceAccountReference{ref}}.Build(),
			"use-b":    v1.RoleBindingSpec_builder{AccountUse: v1.AccountUse_builder{Issuer: issuer, Subject: "first", ServiceAccount: ref, Projects: []*v1.ProjectReference{v1.ProjectReference_builder{Id: "blue-b"}.Build()}}.Build()}.Build(),
		} {
			_, err := bindings.Create(grantor, v1.RoleBindingsCreateRequest_builder{Object: v1.RoleBinding_builder{Metadata: v1.Metadata_builder{Tenant: target, Name: name}.Build(), Spec: spec}.Build()}.Build())
			Expect(err).NotTo(HaveOccurred())
		}
		md, _ := metadata.FromOutgoingContext(p)
		md.Set(delegation.TargetKey, target)
		b := metadata.NewOutgoingContext(context.Background(), md)
		review := func(actor context.Context, method string) bool {
			GinkgoHelper()
			result, err := v1.NewSelfSubjectAccessReviewsClient(conn).Create(actor, v1.SelfSubjectAccessReviewsCreateRequest_builder{Object: v1.SelfSubjectAccessReview_builder{Spec: v1.SelfSubjectAccessReviewSpec_builder{Service: "osac.public.v1.ComputeInstances", Method: method}.Build()}.Build()}.Build())
			Expect(err).NotTo(HaveOccurred())
			return result.GetObject().GetStatus().GetAllowed()
		}
		check := func(actor context.Context, want string) {
			GinkgoHelper()
			page, err := compute.List(actor, &v1.ComputeInstancesListRequest{})
			if want == "" {
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
				Expect(page).To(BeNil())
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(page.GetTotal()).To(Equal(int32(1)))
			Expect(page.GetItems()).To(HaveLen(1))
			Expect(page.GetItems()[0].GetId()).To(Equal(want))
		}
		check(p, "blue-vm")
		Expect(review(p, "Get")).To(BeTrue())
		check(b, "vm-b")
		Expect(review(b, "Get")).To(BeTrue())
		_, err = compute.Get(b, v1.ComputeInstancesGetRequest_builder{Id: "vm-b"}.Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = compute.Get(b, v1.ComputeInstancesGetRequest_builder{Id: "blue-vm"}.Build())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		check(p, "blue-vm")
		Expect(review(p, "List")).To(BeTrue())
		// Revoke just the first provider assignment without changing the login.
		_, err = testPool.Exec(ctx, `update role_bindings set deletion_timestamp=now() where id='first'`)
		Expect(err).NotTo(HaveOccurred())
		check(p, "")
		check(b, "")
		Expect(review(p, "List")).To(BeFalse())
		Expect(review(p, "Get")).To(BeFalse())
		check(q, "blue-vm")
		_, err = testPool.Exec(ctx, `update role_bindings set deletion_timestamp='epoch' where id='first'`)
		Expect(err).NotTo(HaveOccurred())
		check(b, "vm-b")
		check(p, "blue-vm")
		// A wildcard method grant alone must not restore the missing capability.
		_, err = testPool.Exec(ctx, `delete from role_capabilities where capability='impersonate'`)
		Expect(err).NotTo(HaveOccurred())
		check(p, "")
		persistAudit()
		const successfulGet = `this.action == "/osac.public.v1.ComputeInstances/Get" && this.outcome == "OK"`
		items := history(grantor, successfulGet, 0, 10).GetItems()
		Expect(items).To(HaveLen(1))
		Expect(items[0].GetActor().GetOnBehalf().GetTargetTenant()).To(Equal(target))
		// The provider's home tenant must not see an operation in tenant-b.
		Expect(history(login("local-auditor", group), successfulGet, 0, 0).GetTotal()).To(BeZero())
	})
})
