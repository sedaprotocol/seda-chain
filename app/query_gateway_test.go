package app

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"cosmossdk.io/log"

	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/server/api"
	sdkconfig "github.com/cosmos/cosmos-sdk/server/config"
	"github.com/cosmos/cosmos-sdk/types/module"
)

const testValidatorAddress = "seda1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqnz0q0g"

type stubQueryServer struct{}

func (stubQueryServer) SEDASignerStatus(context.Context, *QuerySEDASignerStatusRequest) (*QuerySEDASignerStatusResponse, error) {
	return &QuerySEDASignerStatusResponse{ValidatorAddress: testValidatorAddress}, nil
}

// TestRegisterAPIRoutesRegistersSEDASignerStatus checks that the app's own
// query service is mounted on the gRPC gateway. Without that registration the
// REST endpoint answers "Not Implemented" even though the gRPC method exists.
func TestRegisterAPIRoutesRegistersSEDASignerStatus(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}

	grpcSrv := grpc.NewServer()
	RegisterQueryServer(grpcSrv, stubQueryServer{})
	go func() {
		_ = grpcSrv.Serve(listener)
	}()
	t.Cleanup(grpcSrv.Stop)

	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("failed to create gRPC client: %v", err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
	})

	apiSvr := api.New(client.Context{}.WithGRPCClient(conn), log.NewNopLogger(), nil)

	app := &App{bmm: module.NewBasicManager()}
	app.RegisterAPIRoutes(apiSvr, sdkconfig.APIConfig{})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/seda-chain/pubkey/seda_signer", nil)
	apiSvr.GRPCGatewayRouter.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected the SEDA signer REST route to be served, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), testValidatorAddress) {
		t.Fatalf("expected the request to reach the query service, got: %s", rec.Body.String())
	}
}
