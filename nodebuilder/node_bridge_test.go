package nodebuilder

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/celestiaorg/celestia-node/core"
	coremodule "github.com/celestiaorg/celestia-node/nodebuilder/core"
	"github.com/celestiaorg/celestia-node/nodebuilder/node"
	"github.com/celestiaorg/celestia-node/nodebuilder/p2p"
)

func TestBridge_WithMockedCoreClient(t *testing.T) {
	t.Skip("skipping") // consult https://github.com/celestiaorg/celestia-core/issues/667 for reasoning
	repo := MockStore(t, DefaultConfig(node.Bridge))

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	_, _, err := net.SplitHostPort(core.StartTestNode(t).GRPCClient.Target())
	require.NoError(t, err)
	con, err := grpc.NewClient(
		core.StartTestNode(t).GRPCClient.Target(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	node, err := New(node.Bridge, p2p.Private, repo, coremodule.WithConnection(con))
	require.NoError(t, err)
	require.NotNil(t, node)
	err = node.Start(ctx)
	require.NoError(t, err)

	err = node.Stop(ctx)
	require.NoError(t, err)
}

// TestBridge_NoCoreEndpoint ensures that a bridge node without a core endpoint
// fails on construction instead of waiting for the startup timeout.
func TestBridge_NoCoreEndpoint(t *testing.T) {
	store := MockStore(t, DefaultConfig(node.Bridge))

	_, err := New(node.Bridge, p2p.Private, store, fx.Replace(node.StorePath(t.TempDir())))
	require.EqualError(t, err, "cannot run bridge node without a core connection, no core IP address specified; "+
		"set it with --core.ip or Core.IP in the config")
}
