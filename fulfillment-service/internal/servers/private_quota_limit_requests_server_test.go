/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private quota limit request decisions", func() {
	var server *PrivateQuotaLimitRequestsServer

	BeforeEach(func() {
		var err error
		server, err = NewPrivateQuotaLimitRequestsServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
	})

	// seedPendingRequest stores a pending limit request created by creator.
	seedPendingRequest := func(id, creator string) {
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		_, err = tx.Exec(ctx, `
			insert into quota_limit_requests (id, name, tenant, creator, data)
			values ($1, $2, $3, $4, $5::jsonb)`,
			id, quotaNameFromDimension("compute.vcpus"), testTenant, creator,
			`{"spec":{"dimension":"compute.vcpus","requested_value":20},`+
				`"status":{"state":"QUOTA_LIMIT_REQUEST_STATE_PENDING"}}`)
		Expect(err).ToNot(HaveOccurred())
	}

	review := func(id string, state privatev1.QuotaLimitRequestState) error {
		_, err := server.Update(ctx, privatev1.QuotaLimitRequestsUpdateRequest_builder{
			Object: privatev1.QuotaLimitRequest_builder{
				Id:     id,
				Status: privatev1.QuotaLimitRequestStatus_builder{State: state}.Build(),
			}.Build(),
			UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.state"}},
		}.Build())
		return err
	}

	decisionEvents := func() []map[string]any {
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		rows, err := tx.Query(ctx,
			`select data from notification_outbox where tenant = $1 order by created_at, id`, testTenant)
		Expect(err).ToNot(HaveOccurred())
		defer rows.Close()
		var result []map[string]any
		for rows.Next() {
			var data []byte
			Expect(rows.Scan(&data)).To(Succeed())
			payload := map[string]any{}
			Expect(json.Unmarshal(data, &payload)).To(Succeed())
			result = append(result, payload)
		}
		Expect(rows.Err()).To(Succeed())
		return result
	}

	It("notifies the creator when a request is approved", func() {
		seedPendingRequest("decision-approved", "request-creator")
		Expect(review("decision-approved",
			privatev1.QuotaLimitRequestState_QUOTA_LIMIT_REQUEST_STATE_APPROVED)).To(Succeed())

		events := decisionEvents()
		Expect(events).To(HaveLen(1))
		Expect(events[0]["kind"]).To(Equal("quota"))
		Expect(events[0]["type_name"]).To(Equal("request_decision"))
		Expect(events[0]["severity"]).To(Equal("info"))
		Expect(events[0]["recipients"]).To(Equal([]any{"request-creator"}))
		Expect(events[0]["match_subscriptions"]).To(BeTrue())
		details, ok := events[0]["details"].(map[string]any)
		Expect(ok).To(BeTrue())
		Expect(details["decision"]).To(Equal("approved"))
		Expect(details["dimension"]).To(Equal("compute.vcpus"))
		Expect(details["requested_value"]).To(Equal("20"))
		Expect(details["request_id"]).To(Equal("decision-approved"))
		Expect(details["request_name"]).To(Equal(quotaNameFromDimension("compute.vcpus")))
	})

	It("notifies the creator when a request is denied", func() {
		seedPendingRequest("decision-denied", "request-creator")
		Expect(review("decision-denied",
			privatev1.QuotaLimitRequestState_QUOTA_LIMIT_REQUEST_STATE_DENIED)).To(Succeed())

		events := decisionEvents()
		Expect(events).To(HaveLen(1))
		Expect(events[0]["kind"]).To(Equal("quota"))
		Expect(events[0]["type_name"]).To(Equal("request_decision"))
		Expect(events[0]["severity"]).To(Equal("warning"))
		Expect(events[0]["recipients"]).To(Equal([]any{"request-creator"}))
		details, ok := events[0]["details"].(map[string]any)
		Expect(ok).To(BeTrue())
		Expect(details["decision"]).To(Equal("denied"))
		Expect(details["request_id"]).To(Equal("decision-denied"))
	})

	It("resolves a creator stored as a user id to the login username", func() {
		tx, err := database.TxFromContext(ctx)
		Expect(err).ToNot(HaveOccurred())
		_, err = tx.Exec(ctx, `
			insert into users (id, name, tenant, data)
			values ('decision-creator-id', 'request-creator', $1,
			jsonb_build_object('spec', jsonb_build_object('username', 'request_creator')))`,
			testTenant)
		Expect(err).ToNot(HaveOccurred())
		seedPendingRequest("decision-resolved", "decision-creator-id")
		Expect(review("decision-resolved",
			privatev1.QuotaLimitRequestState_QUOTA_LIMIT_REQUEST_STATE_APPROVED)).To(Succeed())

		events := decisionEvents()
		Expect(events).To(HaveLen(1))
		Expect(events[0]["type_name"]).To(Equal("request_decision"))
		Expect(events[0]["recipients"]).To(Equal([]any{"request_creator"}))
		details, ok := events[0]["details"].(map[string]any)
		Expect(ok).To(BeTrue())
		Expect(details["request_id"]).To(Equal("decision-resolved"))
	})

	It("keeps the request reviewable without leaving a decision event behind", func() {
		// A second review of the same request is refused, and the refusal must
		// not enqueue a second event.
		seedPendingRequest("decision-terminal", "request-creator")
		Expect(review("decision-terminal",
			privatev1.QuotaLimitRequestState_QUOTA_LIMIT_REQUEST_STATE_APPROVED)).To(Succeed())
		err := review("decision-terminal",
			privatev1.QuotaLimitRequestState_QUOTA_LIMIT_REQUEST_STATE_DENIED)
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
		Expect(grpcstatus.Convert(err).Message()).To(
			ContainSubstring("only a pending request can be changed"))
		Expect(decisionEvents()).To(HaveLen(1))
	})
})
