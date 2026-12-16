package database

import (
	"context"
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/util/rand"
)

const clusterOrderNameAttempts = 128

var ErrClusterOrderNameUnavailable = errors.New("could not allocate an unused ClusterOrder name")

// ReserveClusterOrderName reserves a name in the caller's transaction. Commit
// the reservation before attempting a Kubernetes create and never recycle it.
func ReserveClusterOrderName(ctx context.Context, tx Tx, clusterID string) (string, error) {
	// Kubernetes' GenerateName uses the same alphabet and suffix length.
	return reserveClusterOrderName(ctx, tx, clusterID, func() string { return "order-" + rand.String(5) })
}

func reserveClusterOrderName(ctx context.Context, tx Tx, clusterID string, generateName func() string) (string, error) {
	const insert = `insert into cluster_order_name_reservations (name, cluster_id) values ($1, $2) on conflict (name) do nothing`
	for range clusterOrderNameAttempts {
		candidate := generateName()
		result, err := tx.Exec(ctx, insert, candidate, clusterID)
		if err != nil {
			return "", fmt.Errorf("reserve ClusterOrder name: %w", err)
		}
		if result.RowsAffected() == 1 {
			return candidate, nil
		}
	}
	return "", ErrClusterOrderNameUnavailable
}

// SyncClusterOrderNameActivity registers an observed order and updates activity
// without freeing any name or changing which Cluster owns a reservation.
// An empty activeName records that the Cluster no longer has an order.
func SyncClusterOrderNameActivity(ctx context.Context, tx Tx, clusterID, activeName string) error {
	if activeName != "" {
		if _, err := tx.Exec(ctx, `insert into cluster_order_name_reservations (name, cluster_id, active)
			values ($2, $1, true) on conflict (name) do nothing`, clusterID, activeName); err != nil {
			return fmt.Errorf("register observed ClusterOrder name: %w", err)
		}
	}
	_, err := tx.Exec(ctx, `update cluster_order_name_reservations
		set active = (name = $2)
		where cluster_id = $1 and active is distinct from (name = $2)`, clusterID, activeName)
	return err
}

// ClusterOrderNameInventory reads or sets the installation's one-way
// inventory checkpoint. The caller marks completion only after registration.
func ClusterOrderNameInventory(ctx context.Context, tx Tx, markComplete bool) (bool, error) {
	query := `select cluster_order_name_inventory_complete from installation_settings where id = 1`
	if markComplete {
		query = `update installation_settings set cluster_order_name_inventory_complete = true
			where id = 1 returning cluster_order_name_inventory_complete`
	}
	var complete bool
	err := tx.QueryRow(ctx, query).Scan(&complete)
	return complete, err
}
