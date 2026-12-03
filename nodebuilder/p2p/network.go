package p2p

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
)

// NOTE: Every time we add a new long-running network, it has to be added here.
const (
	// DefaultNetwork is the default network of the current build.
	DefaultNetwork = Mainnet
	// Mocha testnet. See: celestiaorg/networks.
	Mocha Network = "mocha-5"
	// Private can be used to set up any private network, including local testing setups.
	Private Network = "private"
	// Celestia mainnet. See: celestiaorg/networks.
	Mainnet Network = "celestia"
	// Corto testnet.
	Corto Network = "corto-1"
	// BlockTime is an upper bound of the block time across all networks.
	// Use it only to size timeouts. Use BlockTimeFor to convert time to heights.
	BlockTime = 3 * time.Second
)

// blockTimeList is the expected block interval per network: the consensus
// timeout floor of the app version the network runs. Real blocks are never
// faster than this, so time-to-height estimates derived from it err old, which
// the header syncer corrects. Move a network to the next app version here when
// it upgrades.
var blockTimeList = map[Network]time.Duration{
	Mainnet: appconsts.GetConsensusTimeouts(11).BlockInterval(),
	Mocha:   appconsts.GetConsensusTimeouts(11).BlockInterval(),
	Corto:   appconsts.GetConsensusTimeouts(12).BlockInterval(),
}

// BlockTimeFor reports the expected block interval for a given network.
// Private and custom networks run the app version this binary is built against.
func BlockTimeFor(net Network) time.Duration {
	if bt, ok := blockTimeList[net]; ok {
		return bt
	}
	return appconsts.GetConsensusTimeouts(appconsts.Version).BlockInterval()
}

// Network is a type definition for DA network run by Celestia Node.
type Network string

// Bootstrappers is a type definition for nodes that will be used as bootstrappers.
type Bootstrappers []peer.AddrInfo

// ErrInvalidNetwork is thrown when unknown network is used.
var ErrInvalidNetwork = errors.New("params: invalid network")

// Validate the network.
func (n Network) Validate() (Network, error) {
	// return actual network if alias was provided
	if net, ok := networkAliases[string(n)]; ok {
		return net, nil
	}
	if _, ok := networksList[n]; !ok {
		return "", ErrInvalidNetwork
	}
	return n, nil
}

// String returns string representation of the Network.
func (n Network) String() string {
	return string(n)
}

// networksList is a strict list of all known long-standing networks.
var networksList = map[Network]struct{}{
	Mainnet: {},
	Mocha:   {},
	Corto:   {},
	Private: {},
}

// networkAliases is a strict list of all known long-standing networks
// mapped from the string representation of their *alias* (rather than
// their actual value) to the Network.
var networkAliases = map[string]Network{
	"mainnet": Mainnet,
	"mocha":   Mocha,
	"corto":   Corto,
	"private": Private,
}

// GetNetwork returns the Network for the given string representation.
func GetNetwork(networkStr string) Network {
	return networkAliases[networkStr]
}

// orderedNetworks is a list of all known networks in order of priority.
var orderedNetworks = []Network{Mainnet, Mocha, Corto, Private}

// GetNetworks provides a list of all known networks in order of priority.
func GetNetworks() []Network {
	return slices.Clone(orderedNetworks)
}

// listAvailableNetworks provides a string listing all known long-standing networks for things
// like CLI hints. It also lists the network aliases as valid arguments.
func listAvailableNetworks() string {
	var networks []string

	for _, net := range orderedNetworks {
		// "private" networks are configured via env vars, so skip
		if net != Private {
			networks = append(networks, net.String())
		}
	}
	for net := range networkAliases {
		if net != "private" {
			networks = append(networks, net)
		}
	}

	return strings.Join(networks, ", ")
}

// addCustomNetwork adds a custom network to the list of known networks.
func addCustomNetwork(network Network) {
	networksList[network] = struct{}{}
	networkAliases[network.String()] = network
	orderedNetworks = append(orderedNetworks, network)
}
