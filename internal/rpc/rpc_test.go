//nolint:testpackage
package rpc

import (
	"context"
	"net"
	"testing"

	"github.com/cirruslabs/tart-guest-agent/pkg/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

func TestRunClosesConnections(t *testing.T) {
	for _, cancelContext := range []bool{false, true} {
		name := "accept failure"
		if cancelContext {
			name = "context cancellation"
		}

		t.Run(name, func(t *testing.T) {
			listener := bufconn.Listen(1024)
			agent, err := New(listener)
			require.NoError(t, err)
			t.Cleanup(agent.grpcServer.Stop)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			runResult := make(chan error, 1)
			go func() { runResult <- agent.Run(ctx) }()

			conn, err := grpc.NewClient("passthrough:///rpc-test",
				grpc.WithTransportCredentials(insecure.NewCredentials()),
				grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
					return listener.DialContext(ctx)
				}),
			)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, conn.Close()) })
			client := v1.NewAgentClient(conn)
			requestCtx, requestCancel := context.WithTimeout(t.Context(), execTestTimeout)
			defer requestCancel()

			_, err = client.Signal(requestCtx, &v1.SignalRequest{ExecId: "missing"})
			require.Equal(t, codes.Unknown, status.Code(err))
			require.Equal(t, `exec "missing" is not running`, status.Convert(err).Message())

			if cancelContext {
				cancel()
			} else {
				require.NoError(t, listener.Close())
			}

			select {
			case err := <-runResult:
				if cancelContext {
					require.NoError(t, err)
				} else {
					require.Error(t, err)
				}
			case <-requestCtx.Done():
				t.Fatal("Run did not finish after shutdown")
			}

			_, err = client.Signal(requestCtx, &v1.SignalRequest{ExecId: "missing"})
			require.Equal(t, codes.Unavailable, status.Code(err), "Run must close established connections")
		})
	}
}
