--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
--

-- Models and Subscriptions were added after migration 97 created active_* companion
-- tables and their materialization triggers. Keep their live rows in sync with the
-- active-object references used by Fulfillment's soft-delete constraints.
create table active_models (
  id text not null primary key references models (id) on delete cascade
);

insert into active_models (id)
select id from models where deletion_timestamp = 'epoch';

create trigger materialize_active_objects
  after insert or update of deletion_timestamp on models
  for each row
  execute function materialize_active_objects();

create table active_subscriptions (
  id text not null primary key references subscriptions (id) on delete cascade
);

insert into active_subscriptions (id)
select id from subscriptions where deletion_timestamp = 'epoch';

create trigger materialize_active_objects
  after insert or update of deletion_timestamp on subscriptions
  for each row
  execute function materialize_active_objects();
