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

-- Every delivery must reference a live subscription in its own tenant. The worker
-- writes on behalf of every tenant, so visibility checks cannot enforce the match:
-- the database owns the invariant, and the FOR SHARE lock serializes the delivery
-- write with a concurrent subscription soft-delete.

-- +goose Up
create function check_delivery_subscription_tenant() returns trigger as $$
declare
  subscription_id text;
  found_id text;
begin
  subscription_id := new.data #>> '{spec,subscription,id}';
  if coalesce(subscription_id, '') <> '' then
    select id into found_id
    from notification_subscriptions
    where id = subscription_id
      and deletion_timestamp = 'epoch'
      and tenant = new.tenant
    for share;

    if found_id is null then
      raise exception using
        errcode = 'Z0002',
        message = format('subscription ''%s'' does not exist in tenant ''%s''', subscription_id, new.tenant);
    end if;
  end if;

  return new;
end;
$$ language plpgsql;

create trigger check_delivery_subscription_tenant
  before insert or update on notification_subscription_deliveries
  for each row execute function check_delivery_subscription_tenant();
