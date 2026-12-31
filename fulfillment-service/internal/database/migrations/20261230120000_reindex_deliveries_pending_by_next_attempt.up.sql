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

-- The API renamed status.next_attempt_time to status.next_attempt_timestamp, and the DAO stores
-- proto field names in the data JSONB, so the pending-retry index created by 20261212122456 no
-- longer matches the key the worker writes. Rebuild it on the renamed key; the index name and the
-- pending-state predicate stay exactly as they were.
-- +goose Up
drop index notification_subscription_deliveries_pending_by_next_attempt;

create index notification_subscription_deliveries_pending_by_next_attempt
  on notification_subscription_deliveries ((data #>> '{status,next_attempt_timestamp}'))
  where deletion_timestamp = 'epoch'
    and coalesce(data #>> '{status,state}', '') = 'NOTIFICATION_SUBSCRIPTION_DELIVERY_STATE_PENDING';
