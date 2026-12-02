--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
-- the License. You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--

-- The metering client reads one tenant's active billing assignment. This is a single-method
-- system Role: it grants no other private method and no reflection.
insert into roles (id, name, tenant, data)
values (
  '01a26171-89d0-7da0-a442-91925195513e',
  'metering-billing-reader',
  'system',
  jsonb_build_object(
    'spec', jsonb_build_object(
      'title', 'Metering billing reader',
      'permissions', '[
        {"service": "osac.private.tenantbillingassignments", "methods": ["getactivebillingassignment"]}
      ]'::jsonb
    ),
    'status', jsonb_build_object('state', 'ROLE_STATE_READY')
  )
);
