--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
--

-- +goose Up

-- Subscription records are platform-scoped; spec.organization identifies the
-- tenant whose users and groups receive the MaaS entitlement.
create table subscriptions (
  id text not null primary key,
  name text not null default '',
  creation_timestamp timestamp with time zone not null default now(),
  deletion_timestamp timestamp with time zone not null default 'epoch',
  finalizers text[] not null default '{}',
  creator text not null default '',
  tenant text not null default '',
  project ltree not null default ''::ltree,
  labels jsonb not null default '{}'::jsonb,
  annotations jsonb not null default '{}'::jsonb,
  description text,
  data jsonb not null,
  version integer not null default 0
);

create table archived_subscriptions (
  id text not null,
  name text not null default '',
  creation_timestamp timestamp with time zone not null,
  deletion_timestamp timestamp with time zone not null,
  archival_timestamp timestamp with time zone not null default now(),
  creator text not null default '',
  tenant text not null default '',
  project ltree not null default ''::ltree,
  labels jsonb not null default '{}'::jsonb,
  annotations jsonb not null default '{}'::jsonb,
  description text,
  data jsonb not null,
  version integer not null default 0
);

create index subscriptions_by_creator on subscriptions (creator);
create index subscriptions_by_tenant on subscriptions (tenant);
create index subscriptions_by_label on subscriptions using gin (labels);

-- Names stay reserved while a soft-deleted row exists; they can be reused
-- only after the row is archived.
create unique index subscriptions_unique_name
  on subscriptions (name)
  where name != '';

alter table subscriptions
  add constraint subscriptions_tenant_fk
  foreign key (tenant) references tenants (name);

alter table subscriptions
  add constraint subscriptions_project_fk
  foreign key (tenant, project) references projects (tenant, name);

create trigger check_immutable_columns
  before update on subscriptions
  for each row
  execute function check_immutable_columns('id', 'name', 'tenant', 'project');

-- Enqueue changes so the event publisher can notify the Subscriptions
-- reconciler.
create trigger enqueue_change
  after insert or update or delete on subscriptions
  for each row
  execute function enqueue_change();

-- Keep live rows in sync with the active-object references used by
-- Fulfillment's soft-delete constraints.
create table active_subscriptions (
  id text not null primary key references subscriptions (id) on delete cascade
);

create trigger materialize_active_objects
  after insert or update of deletion_timestamp on subscriptions
  for each row
  execute function materialize_active_objects();

-- Models referenced by live subscriptions. References to the subscription
-- namespace are stored with an empty namespace; references to other
-- namespaces name objects that OSAC does not manage and are not tracked. The
-- rows reference active_models, so the database rejects a reference to a model
-- that is being deleted, and a model deletion that races with a new reference.
create table subscription_models (
  subscription_id text not null references active_subscriptions (id) on delete cascade,
  model_id text not null references active_models (id),
  primary key (subscription_id, model_id)
);

create index subscription_models_by_model on subscription_models (model_id);

-- +goose StatementBegin
create function sync_subscription_models() returns trigger as $$
declare
  model_name text;
begin
  delete from subscription_models where subscription_id = new.id;
  if new.deletion_timestamp != 'epoch' then
    return null;
  end if;
  for model_name in
    select distinct refs.ref->>'name'
    from jsonb_array_elements(coalesce(new.data #> '{spec,model_refs}', '[]'::jsonb)) as refs(ref)
    where coalesce(refs.ref->>'namespace', '') = ''
    order by 1
  loop
    -- The lock waits for a concurrent deletion of the model and then sees
    -- its outcome, so the error names the model in that case too.
    perform 1 from active_models where id = model_name for key share;
    if not found then
      raise exception using
        errcode = 'Z0002',
        message = format('model ''%s'' does not exist or is being deleted', model_name);
    end if;
    insert into subscription_models (subscription_id, model_id) values (new.id, model_name);
  end loop;
  return null;
end;
$$ language plpgsql;
-- +goose StatementEnd

-- These run after materialize_active_objects, so the active_subscriptions row
-- exists. Soft deletion removes the rows through the active_subscriptions
-- cascade.
create trigger sync_subscription_models_on_insert
  after insert on subscriptions
  for each row
  execute function sync_subscription_models();

create trigger sync_subscription_models_on_update
  after update of data on subscriptions
  for each row
  when (old.data #> '{spec,model_refs}' is distinct from new.data #> '{spec,model_refs}')
  execute function sync_subscription_models();

-- Reject the soft deletion of a model that a live subscription references,
-- with the in-use error code that the DAO reports as FailedPrecondition.
-- +goose StatementBegin
create function check_model_not_subscribed() returns trigger as $$
declare
  referencing_id text;
begin
  select sm.subscription_id into referencing_id
  from subscription_models sm
  where sm.model_id = old.id
  order by sm.subscription_id
  limit 1;
  if found then
    raise exception using
      errcode = 'Z0003',
      message = format(
        'cannot delete model ''%s'': it is referenced by subscription ''%s''',
        old.id, referencing_id
      );
  end if;
  return new;
end;
$$ language plpgsql;
-- +goose StatementEnd

create trigger check_model_not_subscribed
  before update on models
  for each row
  when (old.deletion_timestamp = 'epoch' and new.deletion_timestamp != 'epoch')
  execute function check_model_not_subscribed();
