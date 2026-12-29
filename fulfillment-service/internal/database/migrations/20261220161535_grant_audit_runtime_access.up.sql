--
-- Copyright (c) 2026 Red Hat Inc.
--
-- Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
-- the License. You may obtain a copy of the License at
--
--   http://www.apache.org/licenses/LICENSE-2.0
--

-- +goose Up
grant usage on schema public to osac_audit_consumer;

grant insert on audit_records to osac_audit_consumer;
grant select (name, creation_timestamp, deletion_timestamp, version) on audit_records to osac_audit_consumer;
grant insert on active_audit_records to osac_audit_consumer;
