package p2p

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/ipfs/go-datastore"
	dssync "github.com/ipfs/go-datastore/sync"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/metrics"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/host/peerstore/pstoremem"
	"github.com/libp2p/go-libp2p/p2p/net/conngater"
	"github.com/libp2p/go-libp2p/p2p/net/connmgr"
	ma "github.com/multiformats/go-multiaddr"
	"github.com/multiformats/go-multibase"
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
	// Listed in bootstrapList for Mocha only.
	listed := mustPeerID(t, "12D3KooWPHgLgPTtPjuKtZjXbZRiUSVMvFpqek8T1we93auG3uoK")
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	require.NoError(t, err)
	unlisted, err := peer.IDFromPrivateKey(priv)
	require.NoError(t, err)
	tests := []struct {
		name         string
		tp           node.Type
		storePath    node.StorePath
		customTLS    bool
		net          Network
		id           peer.ID
		bootstrapper string
		enable       string
		disable      string
		want         bool
	}{
		{name: "listed bootstrapper", tp: node.Bridge, storePath: store, net: Mocha, id: listed, want: true},
		{name: "listed on another network", tp: node.Bridge, storePath: store, net: Mainnet, id: listed, want: false},
		{name: "custom network", tp: node.Bridge, storePath: store, net: "private-net", id: listed, want: false},
		{name: "unlisted bridge", tp: node.Bridge, storePath: store, net: Mocha, id: unlisted, want: false},
		{
			name: "CELESTIA_BOOTSTRAPPER bridge", tp: node.Bridge, storePath: store, net: Mocha, id: unlisted,
			bootstrapper: "true", want: true,
		},
		{
			name: "bridge that opted in", tp: node.Bridge, storePath: store, net: Mocha, id: unlisted,
			enable: "true", want: true,
		},
		{
			name: "opt-in env not truthy", tp: node.Bridge, storePath: store, net: Mocha, id: unlisted,
			enable: "false", want: false,
		},
		{name: "light node", tp: node.Light, storePath: store, net: Mocha, id: listed, want: false},
		{name: "in-memory store", tp: node.Bridge, net: Mocha, id: listed, want: false},
		{
			name: "operator TLS cert", tp: node.Bridge, storePath: store, net: Mocha, id: listed,
			customTLS: true, want: false,
		},
		{
			name: "bootstrapper opted out", tp: node.Bridge, storePath: store, net: Mocha, id: listed,
			disable: "true", want: false,
		},
		{
			name: "opt-out env not truthy", tp: node.Bridge, storePath: store, net: Mocha, id: listed,
			disable: "false", want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvKeyCelestiaBootstrapper, tt.bootstrapper)
			t.Setenv(autoTLSEnableEnv, tt.enable)
			t.Setenv(autoTLSDisableEnv, tt.disable)
			require.Equal(t, tt.want, autoTLSEnabled(tt.tp, tt.storePath, tt.customTLS, tt.net, tt.id))
		})
	}
}

// TestListedBootstrapperCoversEveryEntry checks that every hardcoded
// bootstrapper carries a peer ID, so each one gets AutoTLS without config.
func TestListedBootstrapperCoversEveryEntry(t *testing.T) {
	for _, net := range []Network{Mainnet, Mocha} {
		addrs, err := bootstrappersFor(net)
		require.NoError(t, err)
		require.NotEmpty(t, addrs)
		for _, a := range addrs {
			info, err := peer.AddrInfoFromString(a)
			require.NoError(t, err, a)
			require.True(t, isListedBootstrapper(net, info.ID), a)
		}
	}
}

func mustPeerID(t *testing.T, s string) peer.ID {
	t.Helper()
	id, err := peer.Decode(s)
	require.NoError(t, err)
	return id
}

func TestDropExpiredForgeAddrs(t *testing.T) {
	tcp := ma.StringCast("/ip4/1.2.3.4/tcp/2121")
	forge := ma.StringCast("/dns4/1-2-3-4.k51qzi5uqu5dl66frjb2so80l5saoxflcc0vmdefj7qzdmetqt8ub6uyp4txou" +
		".libp2p.direct/tcp/2121/tls/ws")
	other := ma.StringCast("/dns4/example.com/tcp/2122/tls/ws")
	in := func([]ma.Multiaddr) []ma.Multiaddr { return []ma.Multiaddr{tcp, forge, other} }
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	tests := []struct {
		name   string
		expiry time.Time
		ok     bool
		want   []ma.Multiaddr
	}{
		{name: "valid certificate", expiry: now.Add(time.Hour), ok: true, want: []ma.Multiaddr{tcp, forge, other}},
		{name: "expired certificate", expiry: now.Add(-time.Hour), ok: true, want: []ma.Multiaddr{tcp, other}},
		{name: "certificate not found", ok: false, want: []ma.Multiaddr{tcp, other}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expiry := func() (time.Time, bool) { return tt.expiry, tt.ok }
			got := dropExpiredForgeAddrs(in, expiry, clock)(nil)
			require.Equal(t, tt.want, got)
		})
	}

	t.Run("no forge address skips the lookup", func(t *testing.T) {
		expiry := func() (time.Time, bool) {
			t.Fatal("expiry must not be looked up without a forge address")
			return time.Time{}, false
		}
		plain := func([]ma.Multiaddr) []ma.Multiaddr { return []ma.Multiaddr{tcp} }
		require.Equal(t, []ma.Multiaddr{tcp}, dropExpiredForgeAddrs(plain, expiry, clock)(nil))
	})
}

// TestNewHostAutoTLS checks that a bridge host serves Secure WebSockets on its
// TCP port and announces no WSS address before it holds a certificate.
func TestNewHostAutoTLS(t *testing.T) {
	t.Setenv(tlsPath, "")
	t.Setenv(autoTLSDisableEnv, "")
	t.Setenv(autoTLSEnableEnv, "true")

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

// TestNewHostAutoTLSSetupFailure checks that a node whose AutoTLS setup fails
// still starts, without a WSS listener.
func TestNewHostAutoTLSSetupFailure(t *testing.T) {
	t.Setenv(tlsPath, "")
	t.Setenv(autoTLSDisableEnv, "")
	t.Setenv(autoTLSEnableEnv, "true")

	// A file where the cert directory must go makes the setup fail.
	store := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(store, autoTLSCertDir), nil, 0o600))

	port := freeTCPPort(t)
	cfg := DefaultConfig(node.Bridge)
	cfg.ListenAddresses = []string{fmt.Sprintf("/ip4/127.0.0.1/tcp/%d", port)}
	cfg.NoAnnounceAddresses = nil

	h := newTestHost(t, &cfg, node.Bridge, node.StorePath(store))
	require.NoError(t, Listen(&cfg)(h))
	for _, a := range h.Network().ListenAddresses() {
		require.NotContains(t, a.String(), "/ws")
	}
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

// TestForgeCertExpiry looks up a wildcard forge certificate in a certmagic
// cache, as the forge certificate manager serves it.
func TestForgeCertExpiry(t *testing.T) {
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	require.NoError(t, err)
	id, err := peer.IDFromPrivateKey(priv)
	require.NoError(t, err)
	b36 := peer.ToCid(id).Encode(multibase.MustNewEncoder(multibase.Base36))

	notAfter := time.Now().Add(48 * time.Hour).Truncate(time.Second).UTC()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		DNSNames:     []string{"*." + b36 + ".libp2p.direct"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)

	cache := certmagic.NewCache(certmagic.CacheOptions{
		GetConfigForCert: func(certmagic.Certificate) (*certmagic.Config, error) {
			return nil, errors.New("unmanaged certificates only")
		},
	})
	t.Cleanup(cache.Stop)
	cm := certmagic.New(cache, certmagic.Config{Storage: &certmagic.FileStorage{Path: t.TempDir()}})
	_, err = cm.CacheUnmanagedTLSCertificate(context.Background(),
		tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil)
	require.NoError(t, err)

	got, ok := forgeCertExpiry(cm.TLSConfig(), id)
	require.True(t, ok)
	require.True(t, notAfter.Equal(got), "got %v, want %v", got, notAfter)

	other, _, err := crypto.GenerateEd25519Key(rand.Reader)
	require.NoError(t, err)
	otherID, err := peer.IDFromPrivateKey(other)
	require.NoError(t, err)
	_, ok = forgeCertExpiry(cm.TLSConfig(), otherID)
	require.False(t, ok, "a certificate for another peer must not match")

	_, ok = forgeCertExpiry(nil, id)
	require.False(t, ok)
}
