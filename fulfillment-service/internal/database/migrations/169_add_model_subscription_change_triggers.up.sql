-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software
-- distributed under the License is distributed on an "AS IS" BASIS,
-- WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
-- See the License for the specific language governing permissions and
-- limitations under the License.

-- Models and Subscriptions were added after migration 117 installed the generic
-- change outbox triggers. Enqueue their changes so the event publisher can
-- notify their reconcilers immediately.
create trigger enqueue_change
  after insert or update or delete on models
  for each row
  execute function enqueue_change();

create trigger enqueue_change
  after insert or update or delete on subscriptions
  for each row
  execute function enqueue_change();
