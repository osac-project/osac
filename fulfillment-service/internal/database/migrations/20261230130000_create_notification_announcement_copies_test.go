/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package migrations

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
)

var _ = DescribeMigration("Create notification announcement copies", func() {
	const insertLink = `insert into notification_announcement_copies (master_id, copy_id, tenant)
		values ($1, $2, $3)`

	// announcementData is the stored spec of a master announcement (no
	// recipient) or of one copy carrying the given recipient id.
	announcementData := func(recipientID string) string {
		recipient := ""
		if recipientID != "" {
			recipient = `,"recipient_id":"` + recipientID + `","state":"NOTIFICATION_STATE_UNREAD"`
		}
		return `{"spec":{"kind":"NOTIFICATION_KIND_ANNOUNCEMENT",` +
			`"severity":"NOTIFICATION_SEVERITY_INFO",` +
			`"type":"osac.notification.announcement.maintenance",` +
			`"scope":"NOTIFICATION_SCOPE_TENANT","title":"Maintenance"` + recipient + `}}`
	}

	// inboxData is the stored spec of an EVENT inbox row, which must never
	// link as either side of an announcement master↔copy pair.
	inboxData := `{"spec":{"kind":"NOTIFICATION_KIND_EVENT",` +
		`"severity":"NOTIFICATION_SEVERITY_INFO",` +
		`"type":"osac.notification.event.resource_created",` +
		`"source":"osac-fulfillment","title":"Resource ready",` +
		`"recipient_id":"alice"}}`

	insertNotification := func(ctx context.Context, id, name, tenant, data string) {
		_, err := conn.Exec(ctx, `insert into notifications (id, name, tenant, data)
			values ($1, $2, $3, $4)`, id, name, tenant, data)
		Expect(err).ToNot(HaveOccurred())
	}

	expectMasterRejection := func(err error, masterID string) {
		GinkgoHelper()
		var pgErr *pgconn.PgError
		Expect(errors.As(err, &pgErr)).To(BeTrue(), "expected PostgreSQL rejection: %v", err)
		Expect(pgErr.Code).To(Equal("Z0002"))
		Expect(pgErr.Message).To(Equal(
			fmt.Sprintf("master announcement '%s' does not exist or is being deleted", masterID)))
	}

	expectCopyRejection := func(err error, copyID, tenant string) {
		GinkgoHelper()
		var pgErr *pgconn.PgError
		Expect(errors.As(err, &pgErr)).To(BeTrue(), "expected PostgreSQL rejection: %v", err)
		Expect(pgErr.Code).To(Equal("Z0002"))
		Expect(pgErr.Message).To(Equal(
			fmt.Sprintf("announcement copy '%s' does not exist in tenant '%s'", copyID, tenant)))
	}

	countLinks := func(ctx context.Context, masterID string) int {
		var count int
		Expect(conn.QueryRow(ctx,
			`select count(*) from notification_announcement_copies where master_id = $1`,
			masterID).Scan(&count)).To(Succeed())
		return count
	}

	BeforeEach(func(ctx context.Context) {
		Expect(tool.Migrate(ctx, migrationVersion)).To(Succeed())
		_, err := conn.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ('copies-tenant', 'copies-tenant', 'copies-tenant', 'system', '{}')`)
		Expect(err).ToNot(HaveOccurred())
		insertNotification(ctx, "master-1", "master-row", "copies-tenant", announcementData(""))
		insertNotification(ctx, "copy-1", "copy-row", "copies-tenant", announcementData("alice"))
		insertNotification(ctx, "event-1", "event-row", "copies-tenant", inboxData)
	})

	It("stores a link between a live master announcement and its copy", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertLink, "master-1", "copy-1", "copies-tenant")
		Expect(err).ToNot(HaveOccurred())

		var masterID, copyID, tenant string
		Expect(conn.QueryRow(ctx, `select master_id, copy_id, tenant
			from notification_announcement_copies
			where master_id = 'master-1' and copy_id = 'copy-1'`).
			Scan(&masterID, &copyID, &tenant)).To(Succeed())
		Expect(masterID).To(Equal("master-1"))
		Expect(copyID).To(Equal("copy-1"))
		Expect(tenant).To(Equal("copies-tenant"))
	})

	It("rejects a link naming a missing master", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertLink, "no-such-master", "copy-1", "copies-tenant")
		expectMasterRejection(err, "no-such-master")
	})

	It("rejects a link naming a soft-deleted master", func(ctx context.Context) {
		_, err := conn.Exec(ctx,
			`update notifications set deletion_timestamp = '2026-12-01T00:00:00Z' where id = 'master-1'`)
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, insertLink, "master-1", "copy-1", "copies-tenant")
		expectMasterRejection(err, "master-1")
	})

	It("rejects a link naming an inbox row as the master", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertLink, "event-1", "copy-1", "copies-tenant")
		expectMasterRejection(err, "event-1")
	})

	It("rejects a link naming a copy as the master", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertLink, "copy-1", "copy-1", "copies-tenant")
		expectMasterRejection(err, "copy-1")
	})

	It("rejects a link naming a missing copy", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertLink, "master-1", "no-such-copy", "copies-tenant")
		expectCopyRejection(err, "no-such-copy", "copies-tenant")
	})

	It("rejects a link whose tenant differs from the copy's tenant", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertLink, "master-1", "copy-1", "other-tenant")
		expectCopyRejection(err, "copy-1", "other-tenant")
	})

	It("rejects a link naming a master-shaped row as the copy", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertLink, "master-1", "master-1", "copies-tenant")
		expectCopyRejection(err, "master-1", "copies-tenant")
	})

	It("removes the link when the master row is deleted", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertLink, "master-1", "copy-1", "copies-tenant")
		Expect(err).ToNot(HaveOccurred())
		Expect(countLinks(ctx, "master-1")).To(Equal(1))

		_, err = conn.Exec(ctx, `delete from notifications where id = 'master-1'`)
		Expect(err).ToNot(HaveOccurred())
		Expect(countLinks(ctx, "master-1")).To(BeZero())
	})

	It("removes the link when the copy row is deleted", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertLink, "master-1", "copy-1", "copies-tenant")
		Expect(err).ToNot(HaveOccurred())
		Expect(countLinks(ctx, "master-1")).To(Equal(1))

		_, err = conn.Exec(ctx, `delete from notifications where id = 'copy-1'`)
		Expect(err).ToNot(HaveOccurred())
		Expect(countLinks(ctx, "master-1")).To(BeZero())
	})

	It("archives every live linked copy and removes the link rows when a live master row is deleted", func(ctx context.Context) {
		insertNotification(ctx, "copy-2", "copy-row-2", "copies-tenant", announcementData("bob"))
		_, err := conn.Exec(ctx, insertLink, "master-1", "copy-1", "copies-tenant")
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, insertLink, "master-1", "copy-2", "copies-tenant")
		Expect(err).ToNot(HaveOccurred())

		_, err = conn.Exec(ctx, `delete from notifications where id = 'master-1'`)
		Expect(err).ToNot(HaveOccurred())

		var masterGone bool
		Expect(conn.QueryRow(ctx,
			`select not exists (select 1 from notifications where id = 'master-1')`).
			Scan(&masterGone)).To(Succeed())
		Expect(masterGone).To(BeTrue())

		// Every live copy leaves the table with the master, the way the
		// archive transition takes them. A physical delete never ran that
		// transition, so the delete-side trigger stamps the deletion
		// itself: now() of the deleting transaction, the same time the
		// archive insert records in archival_timestamp.
		for _, copyID := range []string{"copy-1", "copy-2"} {
			var gone bool
			Expect(conn.QueryRow(ctx,
				`select not exists (select 1 from notifications where id = $1)`, copyID).
				Scan(&gone)).To(Succeed())
			Expect(gone).To(BeTrue())
			var archivedWithDelete bool
			Expect(conn.QueryRow(ctx, `select deletion_timestamp = archival_timestamp
				from archived_notifications where id = $1`, copyID).
				Scan(&archivedWithDelete)).To(Succeed())
			Expect(archivedWithDelete).To(BeTrue())
		}
		Expect(countLinks(ctx, "master-1")).To(BeZero())
	})

	It("archives nothing when a master without linked copies is deleted", func(ctx context.Context) {
		_, err := conn.Exec(ctx, `delete from notifications where id = 'master-1'`)
		Expect(err).ToNot(HaveOccurred())

		var gone bool
		Expect(conn.QueryRow(ctx,
			`select not exists (select 1 from notifications where id = 'master-1')`).
			Scan(&gone)).To(Succeed())
		Expect(gone).To(BeTrue())
		for _, id := range []string{"copy-1", "event-1"} {
			var live bool
			Expect(conn.QueryRow(ctx, `select deletion_timestamp = 'epoch'
				from notifications where id = $1`, id).Scan(&live)).To(Succeed())
			Expect(live).To(BeTrue())
		}
		var archived int
		Expect(conn.QueryRow(ctx, `select count(*) from archived_notifications`).
			Scan(&archived)).To(Succeed())
		Expect(archived).To(BeZero())
	})

	It("keeps the linked pair live when a row without linked copies is deleted", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertLink, "master-1", "copy-1", "copies-tenant")
		Expect(err).ToNot(HaveOccurred())

		_, err = conn.Exec(ctx, `delete from notifications where id = 'event-1'`)
		Expect(err).ToNot(HaveOccurred())

		Expect(countLinks(ctx, "master-1")).To(Equal(1))
		var masterLive, copyLive bool
		Expect(conn.QueryRow(ctx, `select deletion_timestamp = 'epoch'
			from notifications where id = 'master-1'`).Scan(&masterLive)).To(Succeed())
		Expect(masterLive).To(BeTrue())
		Expect(conn.QueryRow(ctx, `select deletion_timestamp = 'epoch'
			from notifications where id = 'copy-1'`).Scan(&copyLive)).To(Succeed())
		Expect(copyLive).To(BeTrue())
	})

	It("archives every live linked copy and removes the link rows when the master archives", func(ctx context.Context) {
		insertNotification(ctx, "copy-2", "copy-row-2", "copies-tenant", announcementData("bob"))
		_, err := conn.Exec(ctx, insertLink, "master-1", "copy-1", "copies-tenant")
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx, insertLink, "master-1", "copy-2", "copies-tenant")
		Expect(err).ToNot(HaveOccurred())

		_, err = conn.Exec(ctx,
			`update notifications set deletion_timestamp = '2026-12-01T00:00:00Z' where id = 'master-1'`)
		Expect(err).ToNot(HaveOccurred())

		// Every live copy leaves the table the way a direct delete would:
		// archived under the master's own timestamp, not left behind as a
		// soft-deleted row reads can still return.
		for _, copyID := range []string{"copy-1", "copy-2"} {
			var gone bool
			Expect(conn.QueryRow(ctx,
				`select not exists (select 1 from notifications where id = $1)`, copyID).
				Scan(&gone)).To(Succeed())
			Expect(gone).To(BeTrue())
			var archivedWithMaster bool
			Expect(conn.QueryRow(ctx, `select deletion_timestamp = '2026-12-01T00:00:00Z'
				from archived_notifications where id = $1`, copyID).
				Scan(&archivedWithMaster)).To(Succeed())
			Expect(archivedWithMaster).To(BeTrue())
		}
		Expect(countLinks(ctx, "master-1")).To(BeZero())
	})

	It("removes the link rows when the copy archives", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertLink, "master-1", "copy-1", "copies-tenant")
		Expect(err).ToNot(HaveOccurred())

		_, err = conn.Exec(ctx,
			`update notifications set deletion_timestamp = '2026-12-01T00:00:00Z' where id = 'copy-1'`)
		Expect(err).ToNot(HaveOccurred())

		Expect(countLinks(ctx, "master-1")).To(BeZero())
		var masterLive bool
		Expect(conn.QueryRow(ctx, `select deletion_timestamp = 'epoch'
			from notifications where id = 'master-1'`).Scan(&masterLive)).To(Succeed())
		Expect(masterLive).To(BeTrue())
	})

	It("rejects a copy linked after the master archived and leaves the copy live", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertLink, "master-1", "copy-1", "copies-tenant")
		Expect(err).ToNot(HaveOccurred())
		_, err = conn.Exec(ctx,
			`update notifications set deletion_timestamp = '2026-12-01T00:00:00Z' where id = 'master-1'`)
		Expect(err).ToNot(HaveOccurred())
		Expect(countLinks(ctx, "master-1")).To(BeZero())

		// The pipeline's in-flight insert lands after the archive: the
		// linkage check sees the archived master and rejects the link.
		insertNotification(ctx, "copy-2", "copy-row-2", "copies-tenant", announcementData("bob"))
		_, err = conn.Exec(ctx, insertLink, "master-1", "copy-2", "copies-tenant")
		expectMasterRejection(err, "master-1")
		Expect(countLinks(ctx, "master-1")).To(BeZero())
		var copyLive bool
		Expect(conn.QueryRow(ctx, `select deletion_timestamp = 'epoch'
			from notifications where id = 'copy-2'`).Scan(&copyLive)).To(Succeed())
		Expect(copyLive).To(BeTrue())
	})

	It("keeps the link rows of a copy that only changes state", func(ctx context.Context) {
		_, err := conn.Exec(ctx, insertLink, "master-1", "copy-1", "copies-tenant")
		Expect(err).ToNot(HaveOccurred())

		_, err = conn.Exec(ctx, `update notifications
			set data = jsonb_set(data, '{spec,state}', '"NOTIFICATION_STATE_READ"')
			where id = 'copy-1'`)
		Expect(err).ToNot(HaveOccurred())

		Expect(countLinks(ctx, "master-1")).To(Equal(1))
		var copyLive bool
		Expect(conn.QueryRow(ctx, `select deletion_timestamp = 'epoch'
			from notifications where id = 'copy-1'`).Scan(&copyLive)).To(Succeed())
		Expect(copyLive).To(BeTrue())
	})
})
