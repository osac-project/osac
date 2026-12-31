--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License")
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software
-- distributed under the License is distributed on an "AS IS" BASIS,
-- WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
-- See the License for the specific language governing permissions and
-- limitations under the License.
--

-- Seed the platform roles bound to the osac-notifications client. The
-- evaluator binds them to the verified client identity (deployment issuer,
-- service-account client claims, and API audience); no Keycloak realm role
-- is involved. The ingest role covers the private API surface the runtime
-- calls: inbox fan-out, subscription matching, and webhook delivery worker
-- status writes. Announcement fan-out resolves its recipients through the
-- private Users/List API, so the ingest role also reads users across
-- tenants. The signing-secret read and the subscription status write
-- are kept in dedicated one-method roles that the evaluator assigns only on
-- Secrets/Get and NotificationSubscriptions/Update, mirroring the
-- aap-secret-reader grant, so the ingest role alone never widens Secret or
-- subscription-spec access.
-- +goose Up
insert into roles (id, name, tenant, data) values
(
  '9e0a1b2c-3d4e-4f5a-6b7c-8d9e0f1a2b3e',
  'osac-notifications',
  'system',
  '{"spec":{"title":"OSAC notifications","description":"Platform-scoped permissions for the osac-notifications runtime: create inbox notifications, match webhook subscriptions, and update deliveries across tenants.","permissions":[{"service":"osac.private.notifications","methods":["create"]},{"service":"osac.private.notificationsubscriptions","methods":["get","list"]},{"service":"osac.private.notificationsubscriptiondeliveries","methods":["create","list","update"]},{"service":"osac.private.users","methods":["list"]}]},"status":{"state":"ROLE_STATE_READY"}}'
),
(
  '5a5b5c5d-6e6f-4a5b-8c5d-9e5f0a5b5c5d',
  'osac-notifications-secret-reader',
  'system',
  '{"spec":{"title":"OSAC notifications Secret reader","description":"Method-scoped grant for the osac-notifications client: read webhook signing Secrets through private Secrets/Get. The Secret server still denies it protected credential classes.","permissions":[{"service":"osac.private.secrets","methods":["get"]}]},"status":{"state":"ROLE_STATE_READY"}}'
),
(
  '7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d',
  'osac-notifications-subscription-status-writer',
  'system',
  '{"spec":{"title":"OSAC notifications subscription status writer","description":"Method-scoped grant for the osac-notifications client: the webhook worker''s subscription status writes (status.auto_paused, status.last_delivery_status) through private NotificationSubscriptions/Update. The subscription server still denies every other update path.","permissions":[{"service":"osac.private.notificationsubscriptions","methods":["update"]}]},"status":{"state":"ROLE_STATE_READY"}}'
);
