package servers

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
)

// lockTenantForCreate locks the Tenant record of a create, so a create and the Tenant delete never both succeed, and
// rejects creates in a Tenant that is being deleted. GenericServer.Create takes it for every tenant-scoped kind, before
// the candidate is prepared; servers don't need to take it themselves. Tenants without a record (system, shared)
// aren't locked.
//
// The lock is FOR KEY SHARE, the mode the foreign key checks take. It conflicts with the FOR UPDATE that the Tenant
// delete takes on the same row, which is all the serialization the race needs: a create that loses waits for the delete
// and then sees the deletion timestamp, and a create that wins makes the delete wait and count its row. Because key
// share doesn't conflict with itself, or with the FOR NO KEY UPDATE of the quota check, creates in the same Tenant
// don't block each other, and the Tenant lock never inverts the lock order of the rows a request references.
func lockTenantForCreate(ctx context.Context, tenant string) error {
	return lockTenantRowClause(ctx, tenant, "for key share", true)
}

// lockTenantRowClause locks the tenant's row in the given mode and, when refuseDeleting is true,
// refuses a tenant whose deletion was accepted. The mode is one of the constant tailor-made
// clauses above; it is never built from caller data.
func lockTenantRowClause(
	ctx context.Context, tenant, mode string, refuseDeleting bool,
) error {
	if tenant == "" || tenant == auth.SystemTenant || tenant == auth.SharedTenant {
		return nil
	}
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return err
	}
	row := tx.QueryRow(ctx,
		`select deletion_timestamp <> 'epoch' from tenants where id = $1 `+mode, tenant,
	)
	return checkParentLock(row, "tenant", tenant, refuseDeleting)
}

func checkParentLock(row pgx.Row, kind, name string, refuseDeleting bool) error {
	var deleting bool
	err := row.Scan(&deleting)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && (pgErr.Code == pgerrcode.DeadlockDetected ||
			pgErr.Code == pgerrcode.LockNotAvailable) {
			return grpcstatus.Error(grpccodes.Aborted, "concurrent modification detected, please retry")
		}
		// The caller's context, not the request, ended: a canceled or timed out client sees
		// the cancellation, not an Internal failure:
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return grpcstatus.FromContextError(err).Err()
		}
		return grpcstatus.Errorf(grpccodes.Internal, "failed to lock %s '%s'", kind, name)
	}
	if deleting && refuseDeleting {
		return grpcstatus.Errorf(grpccodes.FailedPrecondition, "%s '%s' is being deleted", kind, name)
	}
	return nil
}

func lockProjectForCreate(ctx context.Context, metadata metadataIface) error {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return err
	}
	tenant, project := metadata.GetTenant(), metadata.GetProject()
	row := tx.QueryRow(ctx, `select deletion_timestamp <> 'epoch' from projects
		where tenant = $1 and name = $2::ltree for key share`, tenant, project)
	if project == "" {
		project = "<root>"
	}
	return checkParentLock(row, "project", fmt.Sprintf("%s/%s", tenant, project), true)
}
