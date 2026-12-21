package servers

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestReserveClusterOrderNameRequiresControllerIdentity(t *testing.T) {
	ctx := context.Background()
	request := privatev1.ClustersReserveOrderNameRequest_builder{ClusterId: "cluster-1"}.Build()
	server := &PrivateClustersServer{}
	if _, err := server.ReserveOrderName(ctx, request); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("unauthorized reservation error = %v", err)
	}

	tx := database.NewMockTx(gomock.NewController(t))
	tx.EXPECT().Exec(gomock.Any(), gomock.Any(), gomock.Any(), "cluster-1").Return(pgconn.NewCommandTag("INSERT 0 1"), nil)
	ctx = auth.ContextWithSubject(ctx, &auth.Subject{User: "service-account-osac-controller"})
	ctx = auth.ContextWithAuthenticationMethod(ctx, "serviceaccount")
	ctx = database.TxIntoContext(ctx, tx)
	reply, err := server.ReserveOrderName(ctx, request)
	if err != nil || len(reply.GetName()) != len("order-xxxxx") {
		t.Fatalf("controller reservation = %q, %v", reply.GetName(), err)
	}
}

func TestSyncClusterOrderNameActivityRequiresControllerIdentity(t *testing.T) {
	ctx := context.Background()
	request := privatev1.ClustersSyncOrderNameActivityRequest_builder{ClusterId: "cluster-1", ActiveName: "order-bcdfg"}.Build()
	server := &PrivateClustersServer{}
	if _, err := server.SyncOrderNameActivity(ctx, request); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("unauthorized activity update error = %v", err)
	}
	tx := database.NewMockTx(gomock.NewController(t))
	gomock.InOrder(
		tx.EXPECT().Exec(gomock.Any(), gomock.Any(), "cluster-1", "order-bcdfg").Return(pgconn.NewCommandTag("INSERT 0 1"), nil),
		tx.EXPECT().Exec(gomock.Any(), gomock.Any(), "cluster-1", "order-bcdfg").Return(pgconn.NewCommandTag("UPDATE 0"), nil),
	)
	ctx = auth.ContextWithSubject(ctx, &auth.Subject{User: "service-account-osac-controller"})
	ctx = auth.ContextWithAuthenticationMethod(ctx, "serviceaccount")
	ctx = database.TxIntoContext(ctx, tx)
	if _, err := server.SyncOrderNameActivity(ctx, request); err != nil {
		t.Fatalf("controller activity update failed: %v", err)
	}
}

func TestOrderNameInventoryRequiresControllerIdentity(t *testing.T) {
	server := &PrivateClustersServer{}
	request := privatev1.ClustersOrderNameInventoryRequest_builder{MarkComplete: true}.Build()
	if _, err := server.OrderNameInventory(context.Background(), request); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("unauthorized inventory completion error = %v", err)
	}
}
