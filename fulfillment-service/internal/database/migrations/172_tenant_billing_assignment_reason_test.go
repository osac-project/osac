/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package migrations

import (
	"context"

	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Tenant billing assignment reason", func() {
	It("backfills the reason only for matching open pending assignments", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, 171)).To(Succeed())

		_, err := conn.Exec(ctx, `
			insert into tenants (id, name, tenant, creation_timestamp, data) values
				('backfill-tenant', 'backfill-tenant', 'backfill-tenant', '2026-01-01Z', '{}'),
				('other-tenant', 'other-tenant', 'other-tenant', '2026-01-01Z', '{}');
			insert into billing_accounts (id, name, tenant, data) values
				('backfill-account', 'ba-' || left(encode(sha256(convert_to('backfill-account', 'UTF8')), 'hex'), 60), 'system',
				'{"spec":{},"status":{"provider_key":"m360","provider_account_reference":"native-backfill",
				"state":"BILLING_ACCOUNT_STATE_ACTIVE","state_observation_timestamp":"2026-01-01T00:00:00Z"}}'),
				('other-account', 'ba-' || left(encode(sha256(convert_to('other-account', 'UTF8')), 'hex'), 60), 'system',
				'{"spec":{},"status":{"provider_key":"m360","provider_account_reference":"native-other",
				"state":"BILLING_ACCOUNT_STATE_ACTIVE","state_observation_timestamp":"2026-01-01T00:00:00Z"}}');
			insert into tenant_billing_assignments (id, name, tenant, annotations, data) values
				('backfill-interval', 'backfill-assignment', 'backfill-tenant',
				'{"osac.openshift.io/tenant":"backfill-tenant"}',
				jsonb_build_object('spec', jsonb_build_object('billing_account', jsonb_build_object(
					'id', 'backfill-account', 'name', 'ba-' || left(encode(sha256(convert_to('backfill-account', 'UTF8')), 'hex'), 60))),
					'status', jsonb_build_object('connection_state', 'TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_PENDING',
					'effective_from_timestamp', '2026-01-01T00:00:00Z',
					'message', 'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED: remediation'))),
				('other-interval', 'other-assignment', 'other-tenant',
				'{"osac.openshift.io/tenant":"other-tenant"}',
				jsonb_build_object('spec', jsonb_build_object('billing_account', jsonb_build_object(
					'id', 'other-account', 'name', 'ba-' || left(encode(sha256(convert_to('other-account', 'UTF8')), 'hex'), 60))),
					'status', jsonb_build_object('connection_state', 'TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_PENDING',
					'effective_from_timestamp', '2026-01-01T00:00:00Z', 'message', 'provider is still processing')));`)
		Expect(err).NotTo(HaveOccurred())

		var previousVersion int
		Expect(conn.QueryRow(ctx, `select version from tenant_billing_assignments where id = 'backfill-interval'`).
			Scan(&previousVersion)).To(Succeed())
		Expect(tool.Migrate(ctx, 172)).To(Succeed())

		var reason *string
		var version int
		Expect(conn.QueryRow(ctx, `select data#>>'{status,reason}', version
			from tenant_billing_assignments where id = 'backfill-interval'`).Scan(&reason, &version)).To(Succeed())
		Expect(reason).To(Equal(ptr("TENANT_BILLING_ASSIGNMENT_REASON_PROVIDER_CORRELATION_WRITE_UNSUPPORTED")))
		Expect(version).To(BeNumerically(">", previousVersion))

		Expect(conn.QueryRow(ctx, `select data#>>'{status,reason}'
			from tenant_billing_assignments where id = 'other-interval'`).Scan(&reason)).To(Succeed())
		Expect(reason).To(BeNil())
	})

	It("persists a reason and clears it when tenant deletion closes the interval", func(ctx context.Context) {
		Expect(tool.Migrate(ctx, 172)).To(Succeed())

		_, err := conn.Exec(ctx, `
			insert into tenants (id, name, tenant, creation_timestamp, data)
				values ('reason-tenant', 'reason-tenant', 'reason-tenant', '2026-01-01Z', '{}');
			insert into billing_accounts (id, name, tenant, data)
				values ('reason-account', 'ba-' || left(encode(sha256(convert_to('reason-account', 'UTF8')), 'hex'), 60), 'system',
				'{"spec":{},"status":{"provider_key":"m360","provider_account_reference":"native-account",
				"state":"BILLING_ACCOUNT_STATE_ACTIVE","state_observation_timestamp":"2026-01-01T00:00:00Z"}}');
			insert into tenant_billing_assignments (id, name, tenant, annotations, data)
				values ('reason-interval', 'reason-assignment', 'reason-tenant',
				'{"osac.openshift.io/tenant":"reason-tenant"}',
				jsonb_build_object('spec', jsonb_build_object(
				  'billing_account', jsonb_build_object('id', 'reason-account', 'name',
				    'ba-' || left(encode(sha256(convert_to('reason-account', 'UTF8')), 'hex'), 60))),
				  'status', jsonb_build_object('connection_state',
				    'TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_PENDING',
				    'effective_from_timestamp', '2026-01-01T00:00:00Z',
				    'message', 'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED: remediation',
				    'reason', 'TENANT_BILLING_ASSIGNMENT_REASON_PROVIDER_CORRELATION_WRITE_UNSUPPORTED')));`)
		Expect(err).NotTo(HaveOccurred())

		var reason string
		Expect(conn.QueryRow(ctx, `select data#>>'{status,reason}' from tenant_billing_assignments where id = 'reason-interval'`).
			Scan(&reason)).To(Succeed())
		Expect(reason).To(Equal("TENANT_BILLING_ASSIGNMENT_REASON_PROVIDER_CORRELATION_WRITE_UNSUPPORTED"))

		_, err = conn.Exec(ctx, `update tenants set deletion_timestamp = '2026-01-02Z' where id = 'reason-tenant'`)
		Expect(err).NotTo(HaveOccurred())

		var deletedReason, message *string
		Expect(conn.QueryRow(ctx, `select data#>>'{status,reason}', data#>>'{status,message}'
			from tenant_billing_assignments where id = 'reason-interval'`).Scan(&deletedReason, &message)).To(Succeed())
		Expect(deletedReason).To(BeNil(), "a deleted assignment has the unspecified reason")
		Expect(message).To(Equal(ptr("TENANT_DELETED: tenant deleted; assignment retained as billing history")))
	})
})
