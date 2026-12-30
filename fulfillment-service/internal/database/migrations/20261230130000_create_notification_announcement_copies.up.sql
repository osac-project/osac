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

-- The master↔copy link of every announcement copy, materialized so the
-- database owns it: a JSONB spec field cannot carry a foreign key, so nothing
-- else stops an orphan link or a copy naming a missing master. The fan-out
-- writes the copy and its link row in one transaction, so the insert trigger
-- checks that the link names a live master announcement and a live
-- announcement copy in the linked tenant; the FOR SHARE locks serialize the
-- link with a concurrent master or copy delete. Archiving either side deletes
-- the link row through the foreign-key cascade.

-- +goose Up
create table notification_announcement_copies (
  master_id text not null references notifications (id) on delete cascade,
  copy_id text not null references notifications (id) on delete cascade,
  tenant text not null,
  primary key (master_id, copy_id)
);

create index notification_announcement_copies_by_copy
  on notification_announcement_copies (copy_id);

-- +goose StatementBegin
create function check_announcement_copy_linkage() returns trigger as $$
declare
  copy_tenant text;
begin
  perform 1 from notifications
  where id = new.master_id
    and deletion_timestamp = 'epoch'
    and data #>> '{spec,kind}' = 'NOTIFICATION_KIND_ANNOUNCEMENT'
    and coalesce(data #>> '{spec,recipient_id}', '') = ''
  for share;

  if not found then
    raise exception using
      errcode = 'Z0002',
      message = format('master announcement ''%s'' does not exist or is being deleted', new.master_id);
  end if;

  select tenant into copy_tenant from notifications
  where id = new.copy_id
    and deletion_timestamp = 'epoch'
    and data #>> '{spec,kind}' = 'NOTIFICATION_KIND_ANNOUNCEMENT'
    and coalesce(data #>> '{spec,recipient_id}', '') <> ''
    and tenant = new.tenant
  for share;

  if copy_tenant is null then
    raise exception using
      errcode = 'Z0002',
      message = format('announcement copy ''%s'' does not exist in tenant ''%s''', new.copy_id, new.tenant);
  end if;

  return new;
end;
$$ language plpgsql;
-- +goose StatementEnd

create trigger check_announcement_copy_linkage
  before insert on notification_announcement_copies
  for each row execute function check_announcement_copy_linkage();
