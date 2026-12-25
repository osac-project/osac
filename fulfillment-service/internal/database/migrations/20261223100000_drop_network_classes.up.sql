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

-- +goose Up
-- NetworkClass is no longer an OSAC API resource: the networking settings come from the
-- deployment configuration. Remove the documents that a NetworkClass owned, because the
-- Document owner no longer has a NetworkClass branch, and then the NetworkClass tables.
-- Dropping the tables also drops their indexes and triggers.
delete from documents where data->'spec'->'owner' ? 'network_class';
delete from archived_documents where data->'spec'->'owner' ? 'network_class';

drop table active_network_classes;
drop table archived_network_classes;
drop table network_classes;
