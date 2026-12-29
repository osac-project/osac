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

-- Every VirtualNetwork created before the interface role is primary, and every Subnet created before the address
-- assignment uses DHCP. Storing the defaults makes them visible to reads and filters like those of new records.

-- +goose Up
-- The defaults state what these records already were, so they are not changes to publish.
alter table virtual_networks disable trigger enqueue_change;
alter table subnets disable trigger enqueue_change;

update virtual_networks
set data = jsonb_set(data, '{spec,interface_role}', '"VIRTUAL_NETWORK_INTERFACE_ROLE_PRIMARY"')
where jsonb_typeof(data -> 'spec') = 'object' and data #> '{spec,interface_role}' is null;

update subnets
set data = jsonb_set(data, '{spec,ipv4_address_assignment}', '"SUBNET_IPV4_ADDRESS_ASSIGNMENT_DHCP"')
where jsonb_typeof(data -> 'spec') = 'object' and data #> '{spec,ipv4_address_assignment}' is null;

alter table virtual_networks enable trigger enqueue_change;
alter table subnets enable trigger enqueue_change;
