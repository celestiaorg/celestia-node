package p2p

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/caddyserver/certmagic"
	p2pforge "github.com/ipshipyard/p2p-forge/client"
	p2pconfig "github.com/libp2p/go-libp2p/config"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	"github.com/multiformats/go-multibase"

	"github.com/celestiaorg/celestia-node/nodebuilder/node"
)

// AutoTLS gives bridge nodes a CA-signed certificate for
// <ip>.<peer-id>.libp2p.direct through the libp2p.direct forge (ACME DNS-01
// with Let's Encrypt). With it the node serves Secure WebSockets on its TCP
// port, which browsers can dial without pinning certificate hashes. This
// removes the need to publish rotating WebTransport certhashes in _dnsaddr
// records by hand.
const (
	// autoTLSEnableEnv turns AutoTLS on for a bridge node that is not a
	// bootstrapper, when set to a true value.
	autoTLSEnableEnv = "CELESTIA_ENABLE_AUTOTLS"
	// autoTLSDisableEnv turns AutoTLS off when set to a true value. It wins
	// over every other setting.
	autoTLSDisableEnv = "CELESTIA_DISABLE_AUTOTLS"
	// autoTLSCertDir holds the certificate and ACME account inside the node store,
	// so restarts reuse the certificate instead of ordering a new one.
	autoTLSCertDir = "p2p-forge-certs"
)

// autoTLSEnabled reports whether the node should obtain and serve an AutoTLS
// certificate. It runs on bridge nodes only, and by default only on the
// network's bootstrappers: the nodes browsers bootstrap from. A bridge counts
// as one when its peer ID is in the hardcoded bootstrap list, so listed
// operators need no config. CELESTIA_BOOTSTRAPPER=true counts too. Other
// bridges opt in with CELESTIA_ENABLE_AUTOTLS=true, so they make no calls to
// the registration service unless the operator asks.
// It needs a persistent store and stays off when the operator supplies a
// valid certificate via CELESTIA_TLS_PATH.
func autoTLSEnabled(tp node.Type, storePath node.StorePath, customTLS bool, net Network, id peer.ID) bool {
	if tp != node.Bridge || storePath == "" || customTLS {
		return false
	}
	if envTrue(autoTLSDisableEnv) {
		return false
	}
	return isListedBootstrapper(net, id) || isBootstrapper() || envTrue(autoTLSEnableEnv)
}

// envTrue reports whether the environment variable holds a true value.
func envTrue(key string) bool {
	v, err := strconv.ParseBool(os.Getenv(key))
	return err == nil && v
}

// forgeListenAddrs returns a Secure WebSocket listen address for each plain TCP
// listen address, on the same port. The TCP listener is shared, so no new
// port has to be opened.
func forgeListenAddrs(listen []string) []string {
	sni := fmt.Sprintf("/tls/sni/*.%s/ws", p2pforge.DefaultForgeDomain)
	seen := make(map[string]bool)
	out := make([]string, 0, len(listen))
	for _, s := range listen {
		addr, err := ma.NewMultiaddr(s)
		if err != nil || len(addr) != 2 {
			continue
		}
		if code := addr[0].Protocol().Code; code != ma.P_IP4 && code != ma.P_IP6 {
			continue
		}
		if addr[1].Protocol().Code != ma.P_TCP {
			continue
		}
		forge := addr.String() + sni
		if !seen[forge] {
			seen[forge] = true
			out = append(out, forge)
		}
	}
	return out
}

// newAutoTLSCertMgr builds the forge certificate manager, storing its state in
// the node store.
func newAutoTLSCertMgr(storePath node.StorePath, userAgent string) (*p2pforge.P2PForgeCertMgr, error) {
	dir := filepath.Join(string(storePath), autoTLSCertDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating AutoTLS cert dir: %w", err)
	}
	return p2pforge.NewP2PForgeCertMgr(
		p2pforge.WithCertificateStorage(&certmagic.FileStorage{Path: dir}),
		p2pforge.WithUserAgent(userAgent),
		// /dns4/<ip>.<peer-id>.libp2p.direct/tcp/<port>/tls/ws: the form browser
		// WebSocket transports (e.g. rust-libp2p websocket-websys) can dial.
		p2pforge.WithShortForgeAddrs(true),
		p2pforge.WithLogger(log.Desugar().Named("autotls").Sugar()),
	)
}

// chainAddrsFactory applies the node's factory (announce/no-announce rules)
// and then the forge factory, which rewrites wildcard forge addresses into
// concrete ones and drops them until a certificate is ready.
func chainAddrsFactory(node, forge p2pconfig.AddrsFactory) p2pconfig.AddrsFactory {
	return func(addrs []ma.Multiaddr) []ma.Multiaddr {
		return forge(node(addrs))
	}
}

// dropExpiredForgeAddrs removes forge addresses once the forge certificate has
// expired or cannot be found. p2p-forge keeps announcing them after a failed
// renewal lets the certificate expire, but no browser accepts it then.
// The expiry is looked up only when a forge address is present.
func dropExpiredForgeAddrs(
	f p2pconfig.AddrsFactory,
	expiry func() (time.Time, bool),
	now func() time.Time,
) p2pconfig.AddrsFactory {
	var warned atomic.Bool
	return func(addrs []ma.Multiaddr) []ma.Multiaddr {
		out := f(addrs)
		if !slices.ContainsFunc(out, isForgeAddr) {
			return out
		}
		if exp, ok := expiry(); ok && now().Before(exp) {
			warned.Store(false)
			return out
		}
		if !warned.Swap(true) {
			log.Warn("AutoTLS certificate expired or missing; not announcing Secure WebSocket addresses until it is renewed")
		}
		return slices.DeleteFunc(slices.Clone(out), isForgeAddr)
	}
}

// isForgeAddr reports whether addr is a Secure WebSocket address on a
// libp2p.direct name.
func isForgeAddr(addr ma.Multiaddr) bool {
	if len(addr) == 0 {
		return false
	}
	switch addr[0].Protocol().Code {
	case ma.P_DNS, ma.P_DNS4, ma.P_DNS6:
	default:
		return false
	}
	if !strings.HasSuffix(addr[0].Value(), "."+p2pforge.DefaultForgeDomain) {
		return false
	}
	_, err := addr.ValueForProtocol(ma.P_WS)
	return err == nil
}

// forgeCertExpiry returns the expiry of the forge certificate that tlsCfg
// serves for the peer, if it holds one.
func forgeCertExpiry(tlsCfg *tls.Config, id peer.ID) (time.Time, bool) {
	if tlsCfg == nil || tlsCfg.GetCertificate == nil {
		return time.Time{}, false
	}
	name := fmt.Sprintf("probe.%s.%s", peer.ToCid(id).Encode(multibase.MustNewEncoder(multibase.Base36)),
		p2pforge.DefaultForgeDomain)
	cert, err := tlsCfg.GetCertificate(&tls.ClientHelloInfo{ServerName: name, Conn: probeConn{}})
	if err != nil || cert == nil || len(cert.Certificate) == 0 {
		return time.Time{}, false
	}
	leaf := cert.Leaf
	if leaf == nil {
		if leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return time.Time{}, false
		}
	}
	return leaf.NotAfter, true
}

// probeConn stands in for the connection of a TLS handshake when the
// certificate is looked up outside one. certmagic only reads its addresses.
type probeConn struct{ net.Conn }

func (probeConn) LocalAddr() net.Addr  { return &net.TCPAddr{IP: net.IPv4zero} }
func (probeConn) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.IPv4zero} }

// isListedBootstrapper reports whether id is one of the hardcoded bootstrap
// peers of the network. Every entry in bootstrapList carries a peer ID.
func isListedBootstrapper(net Network, id peer.ID) bool {
	addrs, err := bootstrappersFor(net)
	if err != nil {
		return false
	}
	for _, a := range addrs {
		info, err := peer.AddrInfoFromString(a)
		if err == nil && info.ID == id {
			return true
		}
	}
	return false
}
