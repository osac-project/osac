/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package auth

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestAuth(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Auth package")
}

var logger *slog.Logger

var _ = BeforeSuite(func() {
	var err error
	logger, err = logging.NewLogger().
		SetLevel(slog.LevelDebug.String()).
		SetWriter(GinkgoWriter).
		Build()
	Expect(err).ToNot(HaveOccurred())
	container, err := database.NewContainer().SetLogger(logger).Build()
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(container.Stop)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	Expect(container.Start(ctx)).To(Succeed())
	db, err := container.NewInstance().Build()
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(db.Close)
	pool, err := db.Pool(ctx)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(pool.Close)
	testRoleTxManager, err = database.NewTxManager().SetLogger(logger).SetPool(pool).Build()
	Expect(err).NotTo(HaveOccurred())

})

// newTestEvaluator uses the migrated Roles from the test database.
func newTestEvaluator() *EvaluatorBuilder {
	permissions, err := catalog.Build(protoregistry.GlobalFiles)
	Expect(err).NotTo(HaveOccurred())
	return NewEvaluator().SetUserRoleBindings(testRoleIssuer, testUserRoleBindings).SetRolePermissions(func(ctx context.Context, keys []authz.RoleKey) (map[authz.RoleKey][]*privatev1.PermissionRule, error) {
		ctx = database.TxManagerIntoContext(ctx, testRoleTxManager)
		return database.WithNewTx(ctx, func(txCtx context.Context) (map[authz.RoleKey][]*privatev1.PermissionRule, error) {
			return database.LoadRolePermissions(txCtx, keys)
		})
	}, permissions)
}

var testRoleTxManager database.TxManager

// contextWithTokenSubject simulates authn's handoff for a validated-token fixture
// whose subject needs only the identity claims, without configured platform scope.
func contextWithTokenSubject(ctx context.Context, token *jwt.Token) context.Context {
	GinkgoHelper()
	identity, err := ExtractAuthContext(token)
	Expect(err).NotTo(HaveOccurred())
	subject, err := resolveSubject(identity)
	Expect(err).NotTo(HaveOccurred())
	ctx = ContextWithToken(ctx, token)
	ctx = ContextWithAuthenticationMethod(ctx, identity.AuthMethod)
	return ContextWithSubject(ctx, subject)
}

// evaluateAs supplies the base subject normally installed by authn. Invalid
// identities deliberately use an empty subject to exercise fail-closed evaluation.
func evaluateAs(evaluator AuthorizationEvaluator, ctx context.Context, identity *AuthContext, method string) (*AuthzDecision, error) {
	_, err := resolveSubject(identity)
	var subject *Subject
	if err != nil {
		subject = &Subject{}
	} else {
		subject, err = evaluator.(SubjectResolver).ResolveSubject(ctx, identity, method)
		if err != nil {
			return nil, err
		}
	}
	return evaluator.Evaluate(ContextWithSubject(ctx, subject), identity, method)
}

func testBoundRoles(names []string) []serviceaccounts.BoundRole {
	roles := make([]serviceaccounts.BoundRole, 0, len(names))
	for _, name := range names {
		key := authz.RoleKey{ID: humanRoleIDs[name], Tenant: SharedTenant}
		switch name {
		case "tenant-automation":
			key.ID = tenantAutomationRoleID
		case "osac-csi-driver":
			key = authz.RoleKey{ID: csiRoleID, Tenant: SystemTenant}
		case "osac-notifications":
			key = authz.RoleKey{ID: notificationsRoleID, Tenant: SystemTenant}
		}
		roles = append(roles, serviceaccounts.BoundRole{Key: key, Name: name})
	}
	return roles
}

const testRoleIssuer = "https://keycloak.example/realms/osac"

func testUserRoleBindings(_ context.Context, tenants []string, _, subject string) (map[string][]authz.RoleKey, error) {
	result := make(map[string][]authz.RoleKey)
	for role := range strings.SplitSeq(subject, ",") {
		key := authz.RoleKey{ID: humanRoleIDs[role], Tenant: SharedTenant}
		if key.ID == "" {
			continue
		}
		for _, tenant := range tenants {
			result[tenant] = append(result[tenant], key)
		}
	}
	return result, nil
}

func testRoleIdentity(identity *AuthContext, assignedRoles []any) *AuthContext {
	identity.Issuer = testRoleIssuer
	var roles []string
	for _, role := range assignedRoles {
		name := role.(string)
		roles = append(roles, name)
		if name == CloudProviderAdminRole {
			identity.Organization = []any{SystemTenant}
		}
	}
	identity.TokenSubject = "subject," + strings.Join(roles, ",")
	return identity
}
