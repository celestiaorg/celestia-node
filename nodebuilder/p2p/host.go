package p2p

import (
	"context"
	"fmt"
	"strings"
	"time"

	p2pforge "github.com/ipshipyard/p2p-forge/client"
	"github.com/libp2p/go-libp2p"
	p2pconfig "github.com/libp2p/go-libp2p/config"
	"github.com/libp2p/go-libp2p/core/connmgr"
	"github.com/libp2p/go-libp2p/core/crypto"
	hst "github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/metrics"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	"github.com/libp2p/go-libp2p/core/routing"
	routedhost "github.com/libp2p/go-libp2p/p2p/host/routed"
	"github.com/libp2p/go-libp2p/p2p/net/conngater"
	quic "github.com/libp2p/go-libp2p/p2p/transport/quic"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"
	libp2pwebrtc "github.com/libp2p/go-libp2p/p2p/transport/webrtc"
	ws "github.com/libp2p/go-libp2p/p2p/transport/websocket"
	webtransport "github.com/libp2p/go-libp2p/p2p/transport/webtransport"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/fx"

	"github.com/celestiaorg/celestia-node/nodebuilder/node"
)

// routedHost constructs a wrapped Host that may fallback to address discovery,
// if any top-level operation on the Host is provided with PeerID(Hash(PbK)) only.
func routedHost(base HostBase, r routing.PeerRouting) hst.Host {
	return routedhost.Wrap(base, r)
}

func newUserAgent() *UserAgent {
	return &UserAgent{
		network:  "",
		nodeType: 0,
		build:    node.GetBuildInfo(),
	}
}

func (ua *UserAgent) WithNetwork(net Network) *UserAgent {
	ua.network = net
	return ua
}

func (ua *UserAgent) WithNodeType(tp node.Type) *UserAgent {
	ua.nodeType = tp
	return ua
}

type UserAgent struct {
	network  Network
	nodeType node.Type
	build    *node.BuildInfo
}

func (ua *UserAgent) String() string {
	return fmt.Sprintf(
		"celestia-node/%s/%s/%s/%s",
		ua.network,
		strings.ToLower(ua.nodeType.String()),
		ua.build.GetSemanticVersion(),
		ua.build.CommitShortSha(),
	)
}

// newHost returns constructor for Host.
func newHost(params hostParams) (HostBase, error) {
	ua := newUserAgent().WithNetwork(params.Net).WithNodeType(params.Tp)

	tlsCfg, isEnabled, err := tlsEnabled()
	if err != nil {
		return nil, err
	}

	if isEnabled {
		params.Cfg.Upgrade()
	}

	addrF := params.AddrF
	wsOpt := wsTransport(tlsCfg)
	var extra []libp2p.Option
	var certMgr *p2pforge.P2PForgeCertMgr
	id, err := peer.IDFromPrivateKey(params.Key)
	if err != nil {
		return nil, err
	}
	if autoTLSEnabled(params.Tp, params.StorePath, isEnabled, params.Net, id) {
		// AutoTLS is an extra transport: if its setup fails, run without it.
		certMgr, err = newAutoTLSCertMgr(params.StorePath, ua.String())
		if err != nil {
			log.Warnw("AutoTLS setup failed; running without Secure WebSockets", "err", err)
			certMgr = nil
		}
	}
	if certMgr != nil {
		params.Cfg.ListenAddresses = append(params.Cfg.ListenAddresses, forgeListenAddrs(params.Cfg.ListenAddresses)...)
		tlsCfg := certMgr.TLSConfig()
		forgeAddrF := dropExpiredForgeAddrs(certMgr.AddressFactory(),
			func() (time.Time, bool) { return forgeCertExpiry(tlsCfg, id) }, time.Now)
		addrF = chainAddrsFactory(params.AddrF, forgeAddrF)
		wsOpt = libp2p.Transport(ws.New, ws.WithTLSConfig(tlsCfg))
		// TCP and Secure WebSockets share the TCP port: no new port to open.
		extra = append(extra, libp2p.ShareTCPListener())
		log.Info("AutoTLS enabled: serving Secure WebSockets on the TCP port once a libp2p.direct certificate is issued")
	}

	opts := []libp2p.Option{
		libp2p.NoListenAddrs, // do not listen automatically
		libp2p.AddrsFactory(addrF),
		libp2p.Identity(params.Key),
		libp2p.Peerstore(params.PStore),
		libp2p.ConnectionManager(params.ConnMngr),
		libp2p.ConnectionGater(params.ConnGater),
		libp2p.UserAgent(ua.String()),
		libp2p.NATPortMap(), // enables upnp
		libp2p.DisableRelay(),
		libp2p.BandwidthReporter(params.Bandwidth),
		libp2p.ResourceManager(params.ResourceManager),
		libp2p.ChainOptions(
			libp2p.Transport(tcp.NewTCPTransport),
			libp2p.Transport(quic.NewTransport),
			libp2p.Transport(webtransport.New),
			libp2p.Transport(libp2pwebrtc.New),
			wsOpt,
		),
		// to clearly define what defaults we rely upon
		libp2p.DefaultSecurity,
		libp2p.DefaultMuxers,
	}

	opts = append(opts, extra...)
	opts = append(opts, libp2pMetricsOpt(params.Registerer))

	// All node types except light (bridge, full) will enable NATService
	if params.Tp != node.Light {
		opts = append(opts, libp2p.EnableNATService())
	}

	h, err := libp2p.NewWithoutDefaults(opts...)
	if err != nil {
		return nil, err
	}

	if certMgr != nil {
		certMgr.ProvideHost(h)
		params.Lc.Append(fx.Hook{
			OnStart: func(context.Context) error {
				// Like a setup failure, a start failure must not stop the node.
				// Without a certificate no WSS address is announced.
				if err := certMgr.Start(); err != nil {
					log.Warnw("AutoTLS failed to start; running without Secure WebSockets", "err", err)
				}
				return nil
			},
			OnStop: func(context.Context) error {
				certMgr.Stop()
				return nil
			},
		})
	}

	params.Lc.Append(fx.Hook{OnStop: func(context.Context) error {
		return h.Close()
	}})

	return h, nil
}

type HostBase hst.Host

type hostParams struct {
	fx.In

	Cfg             *Config
	Net             Network
	Lc              fx.Lifecycle
	ID              peer.ID
	Key             crypto.PrivKey
	AddrF           p2pconfig.AddrsFactory
	PStore          peerstore.Peerstore
	ConnMngr        connmgr.ConnManager
	ConnGater       *conngater.BasicConnectionGater
	Bandwidth       *metrics.BandwidthCounter
	ResourceManager network.ResourceManager
	Registerer      prometheus.Registerer `optional:"true"`
	StorePath       node.StorePath        `optional:"true"`

	Tp node.Type
}
