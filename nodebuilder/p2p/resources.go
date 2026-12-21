package p2p

import (
	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/network"
	rcmgr "github.com/libp2p/go-libp2p/p2p/host/resource-manager"
	"go.uber.org/fx"

	"github.com/celestiaorg/celestia-node/share/shwap/p2p/shrex"
)

func resourceManager(params resourceManagerParams) (network.ResourceManager, error) {
	return rcmgr.NewResourceManager(rcmgr.NewFixedLimiter(params.Limits), params.Opts...)
}

// maxConnsPerIP mirrors the default per-subnet connection limit of the libp2p
// resource manager: one IPv4 address (/32) or IPv6 /56 prefix may hold this many
// connections at once, so it may act as this many peers.
const maxConnsPerIP = 8

// Bridge inbound stream limits. A new inbound stream counts against the peer
// scope and the shared transient scope until its protocol is negotiated, and
// libp2p has no per-peer limit inside the transient scope. With the libp2p
// defaults, the transient inbound limit is smaller than the per-peer limit, so
// one peer that opens streams and never negotiates them can fill the transient
// scope. Then the bridge rejects new streams from all peers, for every protocol.
//
// These limits make the transient scope larger than what the peers behind one
// source IP can hold, and keep the system scope larger than the transient scope.
// Many source IPs can still fill the transient scope; only a per-peer transient
// limit in libp2p can prevent that.
const (
	// bridgePeerStreamsInbound caps the inbound streams of one peer. It stays
	// above what one honest peer can use: the shrex per-peer service limit
	// plus the default per-peer protocol limit that header-ex uses.
	bridgePeerStreamsInbound = 512
	// bridgePeerStreamsInboundIncrease is added per 1 GiB of memory given to
	// libp2p (1/8 of the host RAM).
	bridgePeerStreamsInboundIncrease = 16
	// bridgeTransientHeadroom is the part of the transient inbound limit that
	// stays free when the peers behind one source IP use their full limit.
	bridgeTransientHeadroom = 512
	// bridgeSystemToTransientRatio keeps room in the system scope for
	// negotiated streams when the transient scope is full.
	bridgeSystemToTransientRatio = 2
)

// setBridgeStreamLimits applies the bridge inbound stream limits to limits.
func setBridgeStreamLimits(limits *rcmgr.ScalingLimitConfig) {
	limits.PeerBaseLimit.StreamsInbound = bridgePeerStreamsInbound
	limits.PeerLimitIncrease.StreamsInbound = bridgePeerStreamsInboundIncrease

	transient := &limits.TransientBaseLimit
	transient.StreamsInbound = maxConnsPerIP*bridgePeerStreamsInbound + bridgeTransientHeadroom
	transient.Streams = transient.StreamsInbound + transient.StreamsOutbound
	transientInc := &limits.TransientLimitIncrease
	transientInc.StreamsInbound = (maxConnsPerIP + 1) * bridgePeerStreamsInboundIncrease
	transientInc.Streams = transientInc.StreamsInbound + transientInc.StreamsOutbound

	system := &limits.SystemBaseLimit
	system.StreamsInbound = max(system.StreamsInbound, bridgeSystemToTransientRatio*transient.StreamsInbound)
	system.Streams = max(system.Streams, system.StreamsInbound+system.StreamsOutbound)
	systemInc := &limits.SystemLimitIncrease
	systemInc.StreamsInbound = max(systemInc.StreamsInbound, bridgeSystemToTransientRatio*transientInc.StreamsInbound)
	systemInc.Streams = max(systemInc.Streams, systemInc.StreamsInbound+systemInc.StreamsOutbound)
}

// bridgeResources returns resource manager limits for bridge nodes.
// instead of infinite limits, it uses auto-scaled defaults derived from available
// system resources, augmented with explicit service-level and per-protocol limits
// for the shrex protocol to prevent resource exhaustion attacks.
func bridgeResources(cfg *Config, network Network) rcmgr.ConcreteLimitConfig {
	limits := bridgeScalingLimits(cfg, network)
	return limits.AutoScale()
}

// bridgeScalingLimits returns the bridge limits before they are scaled to the
// host's memory and file descriptors.
func bridgeScalingLimits(cfg *Config, network Network) rcmgr.ScalingLimitConfig {
	limits := rcmgr.DefaultLimits
	libp2p.SetDefaultServiceLimits(&limits)
	shrex.SetResourceLimits(&limits, network.String())
	// rcmgr must admit at least ConnManager.High connections. If it rejects
	// first, connmgr never trims unprotected peers and cm.Protect has no effect.
	limits.SystemBaseLimit.Conns = cfg.ConnManager.High
	limits.SystemBaseLimit.ConnsInbound = cfg.ConnManager.High
	limits.SystemBaseLimit.ConnsOutbound = cfg.ConnManager.High
	setBridgeStreamLimits(&limits)
	return limits
}

func autoscaleResources() rcmgr.ConcreteLimitConfig {
	limits := rcmgr.DefaultLimits
	libp2p.SetDefaultServiceLimits(&limits)
	return limits.AutoScale()
}

func traceReporter() rcmgr.Option {
	str, err := rcmgr.NewStatsTraceReporter()
	if err != nil {
		panic(err) // err is always nil as per sources
	}

	return rcmgr.WithTraceReporter(str)
}

type resourceManagerParams struct {
	fx.In

	Limits rcmgr.ConcreteLimitConfig
	Opts   []rcmgr.Option `group:"rcmgr-opts"`
}

func resourceManagerOpt(opt any) fx.Annotated {
	return fx.Annotated{
		Group:  "rcmgr-opts",
		Target: opt,
	}
}
