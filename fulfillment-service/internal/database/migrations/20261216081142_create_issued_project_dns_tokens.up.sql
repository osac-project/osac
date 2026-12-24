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

-- Deployment-wide registry of issued project DNS tokens. Each row is the
-- permanent reservation of one opaque token drawn on first use by the
-- assignment that runs inside the caller's transaction. Rows are never
-- deleted: project deletion, archival and history pruning keep retired
-- tokens reserved so that recreated projects receive fresh values and DNS
-- names never collide with retired ones.

-- +goose Up
-- +goose StatementBegin
create table issued_project_dns_tokens (
  token text not null primary key,
  constraint issued_project_dns_tokens_token_check check (token ~ '^[a-z2-7]{5}$')
);
-- +goose StatementEnd
