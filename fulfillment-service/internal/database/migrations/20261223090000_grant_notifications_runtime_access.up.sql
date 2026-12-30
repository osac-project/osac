--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
-- the License. You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
-- "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
-- specific language governing permissions and limitations under the License.
--

-- Grants the osac-notifications runtime role the access its durable
-- notification_intent outbox needs: insert on Kafka ingest, select and
-- update for the drain loop and status transitions. Insert is column-scoped
-- to the nine columns AcceptIntent writes
-- (osac-notifications/internal/intent/store.go): attempts and
-- creation_timestamp take their defaults, so the runtime never inserts
-- them. Select stays table-level: the drain loop reads every column, orders
-- by creation_timestamp, and ON CONFLICT inference needs it. Update is
-- column-scoped to status and attempts: the runtime only transitions the
-- status and counts attempts, and the accepted-event columns are immutable
-- once written. No delete: a row is the record of what was accepted, and
-- it is kept. The role itself is created by the installer's db-init hook
-- (see osac-installer charts/osac/files/db-init.sh), like the audit
-- consumer role.

-- +goose Up
grant usage on schema public to osac_notifications;

grant select on notification_intent to osac_notifications;
grant insert (tenant, source, id, kind, type, severity, topic, payload, status) on notification_intent to osac_notifications;
grant update (status, attempts) on notification_intent to osac_notifications;
