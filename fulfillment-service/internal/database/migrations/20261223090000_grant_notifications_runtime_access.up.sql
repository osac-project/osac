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
-- update for the drain loop and status transitions. No delete: a row is
-- the record of what was accepted, and it is kept. The role itself is
-- created by the installer's db-init hook (see osac-installer
-- charts/osac/files/db-init.sh), like the audit consumer role.

-- +goose Up
grant usage on schema public to osac_notifications;

grant select, insert, update on notification_intent to osac_notifications;
