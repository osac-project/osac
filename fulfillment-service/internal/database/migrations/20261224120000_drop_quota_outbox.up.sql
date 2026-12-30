--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
-- the License. You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
-- an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
-- specific language governing permissions and limitations under the License.
--

-- Quota warnings now enqueue to notification_outbox, whose rows the
-- notification publisher drains to Kafka. No release ever shipped a reader
-- for quota_outbox, so its table is dropped unused. The constraints, indexes,
-- and triggers created in 20261124114839_create_quota_tables drop with it.
-- +goose Up
drop table if exists quota_outbox;
