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

-- HostType is no longer an OSAC API resource. Its historical tables and the
-- active-object mirror can be removed after the compatibility migrations have
-- discarded all active references.
-- +goose Up
drop trigger if exists check_host_type_not_in_use on host_types;
drop function if exists check_host_type_not_in_use();
drop table active_host_types;
drop table archived_host_types;
drop table host_types;
