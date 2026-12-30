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
-- insert with a concurrent subscription soft-delete. The trigger fires only on
-- insert because 'spec.subscription', 'spec.event' and the 'tenant' column are
-- immutable (20261212122456): a stored delivery can never retarget its reference,
-- while its status updates and its own soft-delete must keep working once the
-- subscription is gone.

-- +goose Up
-- +goose StatementBegin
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
-- +goose StatementEnd

create trigger check_delivery_subscription_tenant
  before insert on notification_subscription_deliveries
  for each row execute function check_delivery_subscription_tenant();

-- A subscription cannot be soft-deleted while a delivery that still needs it exists,
-- the same protection billing accounts get from check_billing_account_not_in_use_by_assignments.
-- Only PENDING and RETAINED deliveries still need a live parent: the worker never deletes
-- deliveries, so a terminal DELIVERED or FAILED row must not block teardown forever. The
-- state list keeps the shape of the pending-retry index predicate (20261212122456), and the
-- lookup stays served by notification_subscription_deliveries_by_subscription.
-- +goose StatementBegin
create function check_subscription_not_in_use_by_deliveries() returns trigger as $$
begin
  if exists (
    select 1
    from notification_subscription_deliveries
    where deletion_timestamp = 'epoch'
      and data #>> '{spec,subscription,id}' = old.id
      and coalesce(data #>> '{status,state}', '') in (
        'NOTIFICATION_SUBSCRIPTION_DELIVERY_STATE_PENDING',
        'NOTIFICATION_SUBSCRIPTION_DELIVERY_STATE_RETAINED'
      )
  ) then
    raise exception using
      errcode = 'Z0003',
      message = format(
        'cannot delete subscription ''%s'': it has pending deliveries',
        old.id
      );
  end if;

  return new;
end;
$$ language plpgsql;
-- +goose StatementEnd

create trigger check_subscription_not_in_use_by_deliveries
  before update on notification_subscriptions
  for each row
  when (old.deletion_timestamp = 'epoch' and new.deletion_timestamp != 'epoch')
  execute function check_subscription_not_in_use_by_deliveries();
