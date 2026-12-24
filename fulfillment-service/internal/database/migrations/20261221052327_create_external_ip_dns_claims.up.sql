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

-- Create the internal ExternalIP DNS claims table. One row represents the live
-- claim one allocation holds on a normalized FQDN. The unique index spans the
-- deployment: different views, tenants or allocations cannot partition a name.
-- The index normalizes case and a trailing root dot, so claim keys that differ
-- only in ASCII case folding or a trailing dot cannot coexist. History is kept
-- on the allocation, outside this table, and survives claim release.

-- +goose Up
create table external_ip_dns_claims (
  id text not null primary key,
  claim_key text not null,
  allocation_id text not null,
  tenant text not null default '',
  creation_timestamp timestamp with time zone not null default now()
);

create unique index external_ip_dns_claims_by_normalized_key
  on external_ip_dns_claims (lower(rtrim(claim_key, '.') collate "C"));

create index external_ip_dns_claims_by_allocation
  on external_ip_dns_claims (allocation_id);
