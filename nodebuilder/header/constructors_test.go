package header

import (
	"context"
	"testing"
	"time"

	"github.com/ipfs/go-datastore"
	"github.com/stretchr/testify/require"

	libhead "github.com/celestiaorg/go-header"
	"github.com/celestiaorg/go-header/headertest"
	"github.com/celestiaorg/go-header/store"

	"github.com/celestiaorg/celestia-node/header"
	nodeheadertest "github.com/celestiaorg/celestia-node/header/headertest"
	"github.com/celestiaorg/celestia-node/nodebuilder/node"
	modp2p "github.com/celestiaorg/celestia-node/nodebuilder/p2p"
)

// TestNewSyncer_TailFollowsNetworkBlockTime checks that the syncer estimates its
// initial tail with the network's block time. On an empty store the syncer
// requests the tail at head - trustingPeriod/blockTime, so the height it asks
// the exchange for reveals the block time it was wired with.
func TestNewSyncer_TailFollowsNetworkBlockTime(t *testing.T) {
	head := nodeheadertest.RandExtendedHeader(t)

	tests := []struct {
		net  modp2p.Network
		tail uint64
	}{
		{modp2p.Corto, head.Height() - 756_000},   // 7d / 800ms
		{modp2p.Mainnet, head.Height() - 232_615}, // 7d / 2.6s
	}
	for _, tt := range tests {
		t.Run(tt.net.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			t.Cleanup(cancel)

			hstore, err := store.NewStore[*header.ExtendedHeader](datastore.NewMapDatastore())
			require.NoError(t, err)
			require.NoError(t, hstore.Start(ctx))
			t.Cleanup(func() { _ = hstore.Stop(ctx) })

			ex := &tailExchange{head: head, tail: make(chan uint64, 1)}
			cfg := DefaultConfig(node.Light)
			syncer, err := newSyncer(node.Light, tt.net, ex, hstore,
				&headertest.Subscriber[*header.ExtendedHeader]{}, cfg, false)
			require.NoError(t, err)

			// Start fails because the exchange does not serve the tail; the
			// requested height is all this test needs.
			_ = syncer.Start(ctx)
			t.Cleanup(func() { _ = syncer.Stop(ctx) })

			select {
			case got := <-ex.tail:
				require.Equal(t, tt.tail, got)
			case <-ctx.Done():
				t.Fatal("syncer never requested a tail")
			}
		})
	}
}

// tailExchange serves one head and records the first height requested by height.
type tailExchange struct {
	head *header.ExtendedHeader
	tail chan uint64
}

func (e *tailExchange) Head(
	context.Context, ...libhead.HeadOption[*header.ExtendedHeader],
) (*header.ExtendedHeader, error) {
	return e.head, nil
}

func (e *tailExchange) Get(context.Context, libhead.Hash) (*header.ExtendedHeader, error) {
	return nil, libhead.ErrNotFound
}

func (e *tailExchange) GetByHeight(_ context.Context, height uint64) (*header.ExtendedHeader, error) {
	select {
	case e.tail <- height:
	default:
	}
	return nil, libhead.ErrNotFound
}

func (e *tailExchange) GetRangeByHeight(
	context.Context, *header.ExtendedHeader, uint64,
) ([]*header.ExtendedHeader, error) {
	return nil, libhead.ErrNotFound
}
