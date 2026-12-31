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
-- announcement copy in the linked tenant. Deleting is a soft delete — an
-- UPDATE of deletion_timestamp — so the ON DELETE cascades of the foreign
-- keys below fire only on the physical removal of the archive step, never at
-- the archive transition itself; the archive_announcement_copies trigger owns
-- that transition instead: archiving a master archives every live linked copy
-- under the master's row lock — each the way a direct delete archives it,
-- through the archive table down to the physical removal, because reads do
-- not filter soft-deleted rows and a lingering row would stay readable — and
-- removes the link rows; archiving a copy removes its own link rows, while
-- the copy's own delete request moves it to the archive table. The FOR SHARE
-- locks of the linkage check serialize against that row lock: a pipeline
-- link insert either commits before the archive — and its copy is archived
-- with the master — or waits and finds the master no longer live, rejected
-- with Z0002.
--
-- A master can also leave the table through a physical DELETE that never ran
-- the archive transition — the bulk delete removes rows with a plain DELETE,
-- stamping the archived row in its own insert — so the
-- archive_announcement_copies_on_delete trigger owns that path with the same
-- cascade under the same row lock: it fires only for a master still live,
-- whose removal is its deletion, so the copies archive with now(), the
-- transaction time — the same now() the bulk delete's archive insert stamps
-- the master's row with, one timestamp for master and copies. A master
-- already soft-deleted archived its copies at its transition, so its
-- physical removal fires no cascade.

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

-- Archiving is an UPDATE of deletion_timestamp, so the master-archive
-- cascade lives here, on the archive transition, not in the foreign keys.
-- +goose StatementBegin
create function archive_announcement_copies() returns trigger as $$
declare
  copy_ids text[];
begin
  if old.data #>> '{spec,kind}' != 'NOTIFICATION_KIND_ANNOUNCEMENT' then
    return new;
  end if;

  if coalesce(old.data #>> '{spec,recipient_id}', '') = '' then
    -- The row is a master: archive every live linked copy the way a direct
    -- delete would. Reads do not filter soft-deleted rows, so the copies
    -- must leave the table, not only carry the master's timestamp: first
    -- the archive transition, then the move to the archive table and the
    -- physical removal. The copy updates re-enter this trigger on the copy
    -- branch and remove their own links; the delete below catches the rows
    -- left over after the update.
    with updated as (
      update notifications
      set deletion_timestamp = new.deletion_timestamp
      where id in (
        select copy_id from notification_announcement_copies where master_id = old.id
      )
        and deletion_timestamp = 'epoch'
      returning id
    )
    select array_agg(id) into copy_ids from updated;
    with moved as (
      delete from notifications
      where id = any(coalesce(copy_ids, '{}'::text[]))
      returning id, name, creation_timestamp, deletion_timestamp, creator,
        tenant, project, description, labels, annotations, version, data
    )
    insert into archived_notifications (
      id, name, creation_timestamp, deletion_timestamp, creator, tenant,
      project, description, labels, annotations, version, data
    )
    select id, name, creation_timestamp, deletion_timestamp, creator, tenant,
      project, description, labels, annotations, version, data
    from moved;
    delete from notification_announcement_copies where master_id = old.id;
  else
    -- The row is a copy: no link row may outlive the copy it names. The
    -- copy's own delete request moves it to the archive table, the way the
    -- master branch above moves the copies it takes with it.
    delete from notification_announcement_copies where copy_id = old.id;
  end if;

  return new;
end;
$$ language plpgsql;
-- +goose StatementEnd

-- The WHEN clause fires only on the archive transition, so every other
-- update — inbox read/unread changes, finalizer CAS writes — is untouched.
create trigger archive_announcement_copies
  before update on notifications
  for each row
  when (old.deletion_timestamp = 'epoch' and new.deletion_timestamp != 'epoch')
  execute function archive_announcement_copies();

-- A physical DELETE of a master bypasses the archive transition above and
-- with it the cascade: the bulk delete removes rows with a plain DELETE.
-- This trigger owns the physical removal the way the update trigger owns
-- the transition — same cascade, same row lock — and runs before the row
-- itself goes, so the foreign keys below only mop up the leftover links.
-- +goose StatementBegin
create function archive_announcement_copies_on_delete() returns trigger as $$
declare
  copy_ids text[];
begin
  -- A master with no linked copies has nothing to cascade. Link rows only
  -- name live pairs — the linkage check rejects dead rows and each side's
  -- archive transition removes its links — so this is the live-copies
  -- test, and the copy deletes the cascade below performs re-enter the
  -- WHEN clause as copies, never the cascade.
  perform 1 from notification_announcement_copies where master_id = old.id;
  if not found then
    return old;
  end if;

  -- Archive every live linked copy the way the update trigger above does:
  -- first the archive transition — the copy updates re-enter that trigger
  -- on the copy branch and remove their own links — then the move to the
  -- archive table and the physical removal. The WHEN clause guarantees a
  -- master still live, so its removal is its deletion and now(), the
  -- transaction time, is the deletion timestamp — the same now() the bulk
  -- delete's archive insert stamps the master's row with.
  with updated as (
    update notifications
    set deletion_timestamp = now()
    where id in (
      select copy_id from notification_announcement_copies where master_id = old.id
    )
      and deletion_timestamp = 'epoch'
    returning id
  )
  select array_agg(id) into copy_ids from updated;
  with moved as (
    delete from notifications
    where id = any(coalesce(copy_ids, '{}'::text[]))
    returning id, name, creation_timestamp, deletion_timestamp, creator,
      tenant, project, description, labels, annotations, version, data
  )
  insert into archived_notifications (
    id, name, creation_timestamp, deletion_timestamp, creator, tenant,
    project, description, labels, annotations, version, data
  )
  select id, name, creation_timestamp, deletion_timestamp, creator, tenant,
    project, description, labels, annotations, version, data
  from moved;

  return old;
end;
$$ language plpgsql;
-- +goose StatementEnd

-- The WHEN clause fires only for a live master announcement: a copy carries
-- a recipient and never links other copies, and a master already
-- soft-deleted archived its copies at its transition — so the cascade above
-- only ever meets a master with live linked copies, and every other delete,
-- including the ones the cascade itself performs, is an immediate no-op.
create trigger archive_announcement_copies_on_delete
  before delete on notifications
  for each row
  when (old.deletion_timestamp = 'epoch'
    and old.data #>> '{spec,kind}' = 'NOTIFICATION_KIND_ANNOUNCEMENT'
    and coalesce(old.data #>> '{spec,recipient_id}', '') = '')
  execute function archive_announcement_copies_on_delete();
