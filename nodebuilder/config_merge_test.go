package nodebuilder

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/celestiaorg/celestia-node/nodebuilder/node"
)

// TestUpdateConfigMergeRules pins the merge rules that `celestia <type> config-update` relies on.
// updateConfig keeps every value that the user set and fills only fields that are empty in the
// old config. "Empty" means the Go zero value, so a bool set to false or a number set to 0 is
// also filled from the defaults. A bump or replacement of the merge library that changes these
// rules fails this test.
func TestUpdateConfigMergeRules(t *testing.T) {
	newCfg := DefaultConfig(node.Bridge)
	// Give both address lists non-empty defaults, so the test can see them being filled.
	newCfg.P2P.AnnounceAddresses = []string{"/ip4/5.6.7.8/tcp/2"}
	newCfg.P2P.NoAnnounceAddresses = []string{"/ip4/9.9.9.9/tcp/3"}
	require.True(t, newCfg.P2P.PeerExchange, "test needs a default of true")
	require.NotEmpty(t, newCfg.P2P.ListenAddresses)
	require.NotEmpty(t, newCfg.RPC.Port)
	require.NotZero(t, newCfg.P2P.ConnManager.High)
	require.NotZero(t, newCfg.P2P.ConnManager.GracePeriod)
	require.NotZero(t, newCfg.Header.Store.StoreCacheSize)

	oldCfg := new(Config)
	// Values that the user set.
	oldCfg.RPC.Port = "7979"
	oldCfg.P2P.ConnManager.High = 7
	oldCfg.P2P.ConnManager.GracePeriod = 3 * time.Minute
	oldCfg.P2P.ListenAddresses = []string{"/ip4/1.2.3.4/tcp/1"}
	oldCfg.P2P.MutualPeers = []string{"mutual"}
	oldCfg.State.DefaultKeyName = "my_key"
	// Values that look empty to the merge.
	oldCfg.P2P.PeerExchange = false
	oldCfg.P2P.AnnounceAddresses = []string{}
	oldCfg.P2P.NoAnnounceAddresses = nil

	wantDefaults := DefaultConfig(node.Bridge)
	wantDefaults.P2P.AnnounceAddresses = []string{"/ip4/5.6.7.8/tcp/2"}
	wantDefaults.P2P.NoAnnounceAddresses = []string{"/ip4/9.9.9.9/tcp/3"}
	got, err := updateConfig(oldCfg, newCfg)
	require.NoError(t, err)
	require.Same(t, oldCfg, got, "updateConfig must update the old config in place")

	// Set values are kept.
	require.Equal(t, "7979", got.RPC.Port)
	require.Equal(t, 7, got.P2P.ConnManager.High)
	require.Equal(t, 3*time.Minute, got.P2P.ConnManager.GracePeriod)
	require.Equal(t, []string{"/ip4/1.2.3.4/tcp/1"}, got.P2P.ListenAddresses)
	require.Equal(t, []string{"mutual"}, got.P2P.MutualPeers)
	require.Equal(t, "my_key", got.State.DefaultKeyName)

	// Zero values are filled from the defaults, also in nested structs.
	require.True(t, got.P2P.PeerExchange, "false is treated as empty")
	require.Equal(t, wantDefaults.P2P.ConnManager.Low, got.P2P.ConnManager.Low)
	require.Equal(t, wantDefaults.RPC.Address, got.RPC.Address)
	require.Equal(t, wantDefaults.Header.Store, got.Header.Store)
	require.Equal(t, wantDefaults.Share.PeerManagerParams, got.Share.PeerManagerParams)
	require.Equal(t, []string{"/ip4/5.6.7.8/tcp/2"}, got.P2P.AnnounceAddresses, "empty slice is filled")
	require.Equal(t, []string{"/ip4/9.9.9.9/tcp/3"}, got.P2P.NoAnnounceAddresses, "nil slice is filled")

	// The new config is not changed.
	require.Equal(t, wantDefaults, newCfg)
}
