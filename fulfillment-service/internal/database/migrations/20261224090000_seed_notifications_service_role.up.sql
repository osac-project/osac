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

-- Seed the platform role bound to the osac-notifications ingest client.
-- The client authenticates as the osac-notifications service account and is
-- bound to this role through its Keycloak realm role of the same name. The
-- ingest needs to create inbox notifications and to read subscriptions and
-- deliveries for subscription matching and webhook fan-out.
-- +goose Up
insert into roles (id, name, tenant, data) values
(
  '9e0a1b2c-3d4e-4f5a-6b7c-8d9e0f1a2b3e',
  'osac-notifications',
  'system',
  '{"spec":{"title":"OSAC notifications","description":"Platform-scoped permissions for the osac-notifications ingest: create inbox notifications, read subscriptions and deliveries.","permissions":[{"service":"osac.private.notifications","methods":["create"]},{"service":"osac.private.notificationsubscriptions","methods":["get","list"]},{"service":"osac.private.notificationsubscriptiondeliveries","methods":["get","list","update"]}]},"status":{"state":"ROLE_STATE_READY"}}'
);
