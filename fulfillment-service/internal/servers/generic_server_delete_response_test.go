/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the
License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and limitations under the
License.
*/

package servers

import (
	"io"
	"log/slog"
	"testing"

	"go.uber.org/mock/gomock"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestResponseWithDeletedObject(t *testing.T) {
	t.Run("fills a response that supports SetObject", func(t *testing.T) {
		template := privatev1.BareMetalInstanceTemplate_builder{
			Id: "delete-response-object",
		}.Build()

		server := &GenericServer[*privatev1.BareMetalInstanceTemplate]{}
		responseMsg := &privatev1.BareMetalInstanceTemplatesDeleteResponse{}

		updated := server.responseWithDeletedObject(responseMsg, template)
		expected := &privatev1.BareMetalInstanceTemplatesDeleteResponse{
			Object: template,
		}
		if !proto.Equal(updated, expected) {
			t.Fatalf("expected response with object, got %v", updated)
		}
	})

	t.Run("leaves an empty response unchanged", func(t *testing.T) {
		notification := privatev1.Notification_builder{
			Id: "delete-response-empty",
		}.Build()

		server := &GenericServer[*privatev1.Notification]{}
		responseMsg := &privatev1.NotificationsDeleteResponse{}

		updated := server.responseWithDeletedObject(responseMsg, notification)
		expected := &privatev1.NotificationsDeleteResponse{}
		if !proto.Equal(updated, expected) {
			t.Fatalf("expected empty response, got %v", updated)
		}
	})
}

func TestBuildValidatesDeleteResponseSetter(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	attribution := auth.NewMockAttributionLogic(ctrl)
	tenancy := auth.NewMockTenancyLogic(ctrl)

	t.Run("accepts an intentionally empty delete response", func(t *testing.T) {
		_, err := NewGenericServer[*privatev1.Notification]().
			SetLogger(logger).
			SetService(privatev1.Notifications_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		if err != nil {
			t.Fatalf("expected empty delete response to be accepted, got %v", err)
		}
	})

	t.Run("rejects a delete response with a mismatched setter", func(t *testing.T) {
		_, err := NewGenericServer[*privatev1.Project]().
			SetLogger(logger).
			SetService(privatev1.BareMetalInstanceTemplates_ServiceDesc.ServiceName).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		if err == nil {
			t.Fatal("expected Build to reject a mismatched delete response setter")
		}
		expected := "invalid Delete response wiring: " +
			"'osac.private.v1.BareMetalInstanceTemplatesDeleteResponse' declares an 'object' field " +
			"but does not provide the server's required SetObject(*privatev1.Project) method"
		if err.Error() != expected {
			t.Fatalf("unexpected error:\n got: %s\nwant: %s", err, expected)
		}
	})
}
