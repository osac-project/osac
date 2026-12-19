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

create unique index subscriptions_unique_name
  on subscriptions (name)
  where deletion_timestamp = 'epoch' and name != '';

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
