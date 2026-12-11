-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License");
-- you may not use this file except in compliance with the License.
-- You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--
-- Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
-- "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
-- specific language governing permissions and limitations under the License.

begin;

-- The assignment status is stored as JSONB. Keep the database's explicit JSON contract aligned with the proto.
create or replace function validate_tenant_billing_assignment_data() returns trigger as $$
declare
  spec jsonb := new.data->'spec';
  s jsonb := new.data->'status';
  field text;
  billing_account_id text;
  effective_from timestamptz;
  effective_to timestamptz;
  connection_state text;
  assignment_reason text;
begin
  -- Tenant deletion retains interval history but clears any current remediation reason.
  if new.data #>> '{status,message}' = 'TENANT_DELETED: tenant deleted; assignment retained as billing history' then
    new.data := jsonb_set(new.data, '{status}', (new.data->'status') - 'reason');
    s := new.data->'status';
  end if;

  if jsonb_typeof(new.data) is distinct from 'object' or new.data - 'spec' - 'status' <> '{}'::jsonb
    or jsonb_typeof(spec) is distinct from 'object' or spec - 'billing_account' <> '{}'::jsonb
    or jsonb_typeof(s) is distinct from 'object'
    or s - array['connection_state', 'effective_from_timestamp', 'effective_to_timestamp', 'message', 'reason'] <> '{}'::jsonb
  then
    raise exception 'invalid billing assignment payload' using errcode = '23514';
  end if;

  foreach field in array array['billing_account'] loop
    if jsonb_typeof(spec->field) is distinct from 'object' or (spec->field) - 'id' - 'name' <> '{}'::jsonb
      or jsonb_typeof(spec->field->'id') is distinct from 'string'
      or jsonb_typeof(spec->field->'name') is distinct from 'string'
      or spec->field->>'id' = '' or spec->field->>'name' = ''
    then
      raise exception 'invalid canonical billing reference' using errcode = '23514';
    end if;
  end loop;

  foreach field in array array['connection_state', 'effective_from_timestamp', 'effective_to_timestamp', 'message', 'reason'] loop
    if s ? field and jsonb_typeof(s->field) is distinct from 'string' then
      raise exception 'invalid billing assignment field type' using errcode = '23514';
    end if;
  end loop;

  billing_account_id := spec#>>'{billing_account,id}';
  effective_from := project_billing_timestamp(s->>'effective_from_timestamp', true);
  effective_to := project_billing_timestamp(s->>'effective_to_timestamp', true);
  connection_state := case coalesce(s->>'connection_state',
      'TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_UNSPECIFIED')
    when 'TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_UNSPECIFIED' then 'UNSPECIFIED'
    when 'TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_PENDING' then 'PENDING'
    when 'TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED' then 'CONNECTED'
    when 'TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_FAILED' then 'FAILED' end;
  assignment_reason := case coalesce(s->>'reason', 'TENANT_BILLING_ASSIGNMENT_REASON_UNSPECIFIED')
    when 'TENANT_BILLING_ASSIGNMENT_REASON_UNSPECIFIED' then 'UNSPECIFIED'
    when 'TENANT_BILLING_ASSIGNMENT_REASON_PROVIDER_CORRELATION_WRITE_UNSUPPORTED' then 'PROVIDER_CORRELATION_WRITE_UNSUPPORTED' end;

  if new.tenant = '' or new.annotations->>'osac.openshift.io/tenant' is distinct from new.tenant
    or spec#>>'{billing_account,name}' is distinct from
      ('ba-' || left(encode(sha256(convert_to(billing_account_id, 'UTF8')), 'hex'), 60))
    or connection_state is null or assignment_reason is null or effective_from is null
  then
    raise exception 'inconsistent canonical billing assignment' using errcode = '23514';
  end if;

  return new;
end;
$$ language plpgsql;

-- Backfill open PENDING assignments that predate status.reason. Closed history is immutable.
update tenant_billing_assignments
  set data = jsonb_set(data, '{status,reason}', '"TENANT_BILLING_ASSIGNMENT_REASON_PROVIDER_CORRELATION_WRITE_UNSUPPORTED"'),
      version = version + 1
  where data->'status'->>'connection_state' = 'TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_PENDING'
    and starts_with(data->'status'->>'message', 'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED:')
    and data->'status'->>'effective_to_timestamp' is null;

commit;
