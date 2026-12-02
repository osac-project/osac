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

begin;

-- The selection's encoding changes without a change to the resource, its metadata, or its status.
alter table clusters disable trigger enqueue_change;

update clusters
set data = jsonb_set(data, '{spec,add_on_operators}',
  jsonb_build_object('items', data #> '{spec,add_on_operators}'), false)
where jsonb_typeof(data #> '{spec,add_on_operators}') = 'array';

update archived_clusters
set data = jsonb_set(data, '{spec,add_on_operators}',
  jsonb_build_object('items', data #> '{spec,add_on_operators}'), false)
where jsonb_typeof(data #> '{spec,add_on_operators}') = 'array';

-- The outbox stores the resource JSON inside a snapshot of the database row.
update changes
set data = jsonb_set(data, '{data,spec,add_on_operators}',
  jsonb_build_object('items', data #> '{data,spec,add_on_operators}'), false)
where "table" = 'clusters'
  and jsonb_typeof(data #> '{data,spec,add_on_operators}') = 'array';

alter table clusters enable trigger enqueue_change;

commit;
