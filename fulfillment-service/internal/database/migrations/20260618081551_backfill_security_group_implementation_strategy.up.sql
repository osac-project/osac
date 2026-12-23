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

-- Backfill implementation_strategy on existing security groups.
-- New security groups get this set at creation time by the server; this migration
-- ensures pre-existing records are consistent.

-- +goose Up
UPDATE security_groups
SET data = jsonb_set(data, '{spec,implementation_strategy}', '"network_policy"')
WHERE NOT (data->'spec' ? 'implementation_strategy')
   OR data->'spec'->>'implementation_strategy' = '';

UPDATE archived_security_groups
SET data = jsonb_set(data, '{spec,implementation_strategy}', '"network_policy"')
WHERE NOT (data->'spec' ? 'implementation_strategy')
   OR data->'spec'->>'implementation_strategy' = '';
