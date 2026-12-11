package p2p

import (
	"crypto/rand"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ipfs/go-datastore"
	dssync "github.com/ipfs/go-datastore/sync"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/metrics"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/p2p/host/peerstore/pstoremem"
	"github.com/libp2p/go-libp2p/p2p/net/conngater"
	"github.com/libp2p/go-libp2p/p2p/net/connmgr"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx/fxtest"

	"github.com/celestiaorg/celestia-node/nodebuilder/node"
)

func TestForgeListenAddrs(t *testing.T) {
	cfg := DefaultConfig(node.Bridge)
	got := forgeListenAddrs(cfg.ListenAddresses)
	// Only the plain TCP listeners get a WSS twin, on the same port.
	require.Equal(t, []string{
		"/ip4/0.0.0.0/tcp/2121/tls/sni/*.libp2p.direct/ws",
		"/ip6/::/tcp/2121/tls/sni/*.libp2p.direct/ws",
	}, got)
}

func TestForgeListenAddrsSkipsNonTCPAndDuplicates(t *testing.T) {
	got := forgeListenAddrs([]string{
		"/ip4/0.0.0.0/udp/2121/quic-v1",
		"/ip4/0.0.0.0/tcp/2122/wss",
		"/ip4/1.2.3.4/tcp/3000",
		"/ip4/1.2.3.4/tcp/3000",
		"not-a-multiaddr",
	})
	require.Equal(t, []string{"/ip4/1.2.3.4/tcp/3000/tls/sni/*.libp2p.direct/ws"}, got)
}

func TestAutoTLSEnabled(t *testing.T) {
	const store node.StorePath = "/store"
	tests := []struct {
		name      string
		tp        node.Type
		storePath node.StorePath
		customTLS bool
		env       string
		want      bool
	}{
		{name: "bridge with store", tp: node.Bridge, storePath: store, want: true},
		{name: "light node", tp: node.Light, storePath: store, want: false},
		{name: "in-memory store", tp: node.Bridge, storePath: "", want: false},
		{name: "operator TLS cert", tp: node.Bridge, storePath: store, customTLS: true, want: false},
		{name: "opted out", tp: node.Bridge, storePath: store, env: "true", want: false},
		{name: "opt-out env not truthy", tp: node.Bridge, storePath: store, env: "false", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(autoTLSDisableEnv, tt.env)
			require.Equal(t, tt.want, autoTLSEnabled(tt.tp, tt.storePath, tt.customTLS))
		})
	}
}

// TestNewHostAutoTLS checks that a bridge host serves Secure WebSockets on its
// TCP port and announces no WSS address before it holds a certificate.
func TestNewHostAutoTLS(t *testing.T) {
	t.Setenv(tlsPath, "")
	t.Setenv(autoTLSDisableEnv, "")

	port := freeTCPPort(t)
	cfg := DefaultConfig(node.Bridge)
	cfg.ListenAddresses = []string{fmt.Sprintf("/ip4/127.0.0.1/tcp/%d", port)}
	cfg.NoAnnounceAddresses = nil

	store := t.TempDir()
	h := newTestHost(t, &cfg, node.Bridge, node.StorePath(store))
	require.NoError(t, Listen(&cfg)(h))

	var tcp, wss bool
	for _, a := range h.Network().ListenAddresses() {
		s := a.String()
		switch {
		case s == fmt.Sprintf("/ip4/127.0.0.1/tcp/%d", port):
			tcp = true
		case strings.HasPrefix(s, fmt.Sprintf("/ip4/127.0.0.1/tcp/%d/tls/sni/", port)) && strings.HasSuffix(s, "/ws"):
			wss = true
		}
	}
	require.True(t, tcp, "plain TCP listener missing: %v", h.Network().ListenAddresses())
	require.True(t, wss, "WSS listener must share the TCP port: %v", h.Network().ListenAddresses())

	for _, a := range h.Addrs() {
		require.NotContains(t, a.String(), "*.libp2p.direct", "wildcard WSS address must never be announced")
		require.NotContains(t, a.String(), "/ws", "no WSS address may be announced before a cert exists")
	}
	require.DirExists(t, filepath.Join(store, autoTLSCertDir))
}

func TestNewHostAutoTLSDisabledForLight(t *testing.T) {
	t.Setenv(tlsPath, "")
	port := freeTCPPort(t)
	cfg := DefaultConfig(node.Light)
	cfg.ListenAddresses = []string{fmt.Sprintf("/ip4/127.0.0.1/tcp/%d", port)}

	h := newTestHost(t, &cfg, node.Light, node.StorePath(t.TempDir()))
	require.NoError(t, Listen(&cfg)(h))
	for _, a := range h.Network().ListenAddresses() {
		require.NotContains(t, a.String(), "/ws")
	}
}

func newTestHost(t *testing.T, cfg *Config, tp node.Type, store node.StorePath) HostBase {
	t.Helper()
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	require.NoError(t, err)
	ps, err := pstoremem.NewPeerstore()
	require.NoError(t, err)
	cm, err := connmgr.NewConnManager(10, 20)
	require.NoError(t, err)
	gater, err := conngater.NewBasicConnectionGater(dssync.MutexWrap(datastore.NewMapDatastore()))
	require.NoError(t, err)
	af, err := addrsFactory(cfg.AnnounceAddresses, cfg.NoAnnounceAddresses)()
	require.NoError(t, err)

	lc := fxtest.NewLifecycle(t)
	h, err := newHost(hostParams{
		Cfg:             cfg,
		Net:             "test",
		Lc:              lc,
		Key:             priv,
		AddrF:           af,
		PStore:          ps,
		ConnMngr:        cm,
		ConnGater:       gater,
		Bandwidth:       metrics.NewBandwidthCounter(),
		ResourceManager: &network.NullResourceManager{},
		Tp:              tp,
		StorePath:       store,
	})
	require.NoError(t, err)
	lc.RequireStart()
	t.Cleanup(func() { lc.RequireStop() })
	return h
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
