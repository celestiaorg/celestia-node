package p2p

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/caddyserver/certmagic"
	p2pforge "github.com/ipshipyard/p2p-forge/client"
	p2pconfig "github.com/libp2p/go-libp2p/config"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/celestiaorg/celestia-node/nodebuilder/node"
)

// AutoTLS gives bridge nodes a CA-signed certificate for
// <ip>.<peer-id>.libp2p.direct through the libp2p.direct forge (ACME DNS-01
// with Let's Encrypt). With it the node serves Secure WebSockets on its TCP
// port, which browsers can dial without pinning certificate hashes. This
// removes the need to publish rotating WebTransport certhashes in _dnsaddr
// records by hand.
const (
	// autoTLSDisableEnv turns AutoTLS off when set to a true value.
	autoTLSDisableEnv = "CELESTIA_DISABLE_AUTOTLS"
	// autoTLSCertDir holds the certificate and ACME account inside the node store,
	// so restarts reuse the certificate instead of ordering a new one.
	autoTLSCertDir = "p2p-forge-certs"
)

// autoTLSEnabled reports whether the node should obtain and serve an AutoTLS
// certificate. Only bridge nodes run it: they are the publicly reachable
// nodes browsers bootstrap from. It needs a persistent store and stays off
// when the operator supplies their own certificate via CELESTIA_TLS_PATH.
func autoTLSEnabled(tp node.Type, storePath node.StorePath, customTLS bool) bool {
	if tp != node.Bridge || storePath == "" || customTLS {
		return false
	}
	if v := os.Getenv(autoTLSDisableEnv); v != "" {
		if disabled, err := strconv.ParseBool(v); err == nil && disabled {
			return false
		}
	}
	return true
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
