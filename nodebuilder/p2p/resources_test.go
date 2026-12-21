package p2p

import (
	"testing"

	rcmgr "github.com/libp2p/go-libp2p/p2p/host/resource-manager"
	"github.com/stretchr/testify/require"

	"github.com/celestiaorg/celestia-node/nodebuilder/node"
)

// TestBridgeResourcesAdmitConnManagerHigh checks that the resource manager admits at least
// ConnManager.High connections, so connmgr trims unprotected peers before rcmgr rejects.
func TestBridgeResourcesAdmitConnManagerHigh(t *testing.T) {
	cfg := DefaultConfig(node.Bridge)
	defaults := autoscaleResources().ToPartialLimitConfig().System
	cfg.ConnManager.High = int(max(defaults.Conns, defaults.ConnsInbound, defaults.ConnsOutbound)) + 1
	limits := bridgeResources(&cfg, Mainnet).ToPartialLimitConfig().System
	high := cfg.ConnManager.High

	require.GreaterOrEqual(t, int(limits.Conns), high)
	require.GreaterOrEqual(t, int(limits.ConnsInbound), high)
	require.GreaterOrEqual(t, int(limits.ConnsOutbound), high)
}

// hostMemories are the host RAM sizes the bridge limit tests scale to. They
// span small test machines up to large public bridges. Like AutoScale, the
// tests give libp2p 1/8 of the host RAM.
var hostMemories = []int64{8 << 30, 16 << 30, 64 << 30, 128 << 30, 512 << 30}

const testFDs = 1 << 16

func scaledBridgeLimits(t *testing.T, memory int64) rcmgr.PartialLimitConfig {
	t.Helper()
	cfg := DefaultConfig(node.Bridge)
	limits := bridgeScalingLimits(&cfg, Mainnet)
	return limits.Scale(memory/8, testFDs).ToPartialLimitConfig()
}

// TestBridgeTransientOutlastsOneSourceIP checks that the peers behind one IP
// address cannot fill the transient inbound stream budget. Streams wait in the
// transient scope until their protocol is negotiated. If one source could fill
// that scope, it could make the bridge reject new streams from every peer.
func TestBridgeTransientOutlastsOneSourceIP(t *testing.T) {
	for _, memory := range hostMemories {
		limits := scaledBridgeLimits(t, memory)
		perSource := maxConnsPerIP * int(limits.PeerDefault.StreamsInbound)
		require.Greater(t, int(limits.Transient.StreamsInbound), perSource,
			"memory=%d GiB", memory>>30)
		require.GreaterOrEqual(t, int(limits.Transient.Streams), int(limits.Transient.StreamsInbound),
			"memory=%d GiB", memory>>30)
	}
}

// TestBridgeSystemRoomBeyondTransient checks that a full transient scope still
// leaves system capacity for streams that finished protocol negotiation.
func TestBridgeSystemRoomBeyondTransient(t *testing.T) {
	for _, memory := range hostMemories {
		limits := scaledBridgeLimits(t, memory)
		require.GreaterOrEqual(t, int(limits.System.StreamsInbound), 2*int(limits.Transient.StreamsInbound),
			"memory=%d GiB", memory>>30)
		require.GreaterOrEqual(t, int(limits.System.Streams), int(limits.System.StreamsInbound),
			"memory=%d GiB", memory>>30)
	}
}

// TestBridgePeerAdmitsHonestConcurrency checks that the per-peer inbound stream
// cap stays above what one honest peer can use: the shrex per-peer service cap
// plus the default per-peer protocol cap that header-ex uses.
func TestBridgePeerAdmitsHonestConcurrency(t *testing.T) {
	for _, memory := range hostMemories {
		limits := scaledBridgeLimits(t, memory)
		shrexPeer := int(limits.ServicePeer["shrex"].StreamsInbound)
		require.Positive(t, shrexPeer)
		honest := shrexPeer + int(limits.ProtocolPeerDefault.StreamsInbound)
		require.GreaterOrEqual(t, int(limits.PeerDefault.StreamsInbound), honest,
			"memory=%d GiB", memory>>30)
	}
}
