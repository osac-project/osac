-- ClusterOrder names are never recycled, including after a failed create
-- or deletion of the associated Cluster. There is deliberately no foreign key.
-- +goose Up
create table cluster_order_name_reservations (
  name text primary key,
  cluster_id text not null,
  active boolean not null default false
);

create index cluster_order_name_reservations_by_cluster on cluster_order_name_reservations (cluster_id);

alter table installation_settings
  add column cluster_order_name_inventory_complete boolean not null default false;
