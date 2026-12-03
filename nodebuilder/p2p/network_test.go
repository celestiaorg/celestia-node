package p2p

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
)

func TestBlockTimeFor(t *testing.T) {
	require.Equal(t, 2600*time.Millisecond, BlockTimeFor(Mainnet))
	require.Equal(t, 2600*time.Millisecond, BlockTimeFor(Mocha))
	require.Equal(t, 800*time.Millisecond, BlockTimeFor(Corto))
	// unknown and private networks run the compiled-in app version
	require.Equal(t, appconsts.GetConsensusTimeouts(appconsts.Version).BlockInterval(), BlockTimeFor(Private))
	require.Equal(t, appconsts.GetConsensusTimeouts(appconsts.Version).BlockInterval(), BlockTimeFor("custom-1"))
	for _, net := range GetNetworks() {
		require.LessOrEqual(t, BlockTimeFor(net), BlockTime, net)
	}
}
