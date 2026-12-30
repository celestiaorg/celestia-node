package p2p

import (
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	flag "github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParseNetwork_matchesByAlias checks to ensure flag parsing
// correctly matches the network's alias to the network name.
func TestParseNetwork_matchesByAlias(t *testing.T) {
	cmd := createCmdWithNetworkFlag()

	err := cmd.Flags().Set(networkFlag, "mocha")
	require.NoError(t, err)

	net, err := ParseNetwork(cmd)
	require.NoError(t, err)
	assert.Equal(t, Mocha, net)
}

// TestParseNetwork_matchesByValue checks to ensure flag parsing
// correctly matches the network's actual value to the network name.
func TestParseNetwork_matchesByValue(t *testing.T) {
	cmd := createCmdWithNetworkFlag()

	err := cmd.Flags().Set(networkFlag, string(Mocha))
	require.NoError(t, err)

	net, err := ParseNetwork(cmd)
	require.NoError(t, err)
	assert.Equal(t, Mocha, net)
}

// TestParseNetwork_parsesFromEnv checks to ensure flag parsing
// correctly fetches the value from the environment variable.
func TestParseNetwork_parsesFromEnv(t *testing.T) {
	cmd := createCmdWithNetworkFlag()

	t.Setenv(EnvCustomNetwork, "testing")

	net, err := ParseNetwork(cmd)
	require.NoError(t, err)
	assert.Equal(t, Network("testing"), net)
}

// Bootstrapper multiaddrs may contain ':' (e.g. IPv6) and must not be dropped.
// Also pins how empty <genesisHash> and <bootstrapPeerList> segments are handled.
func TestParseNetwork_parsesIPv6BootstrappersFromEnv(t *testing.T) {
	const (
		netID = "custom-ipv6"
		ip6   = "/ip6/::1/tcp/2121/p2p/12D3KooWSqZaLcn5Guypo2mrHr297YPJnV8KMEMXNjs3qAS8msw8"
		bs    = ip6 + ",/ip4/127.0.0.1/tcp/2121/p2p/12D3KooWQpuTFELgsUypqp9N4a1rKBccmrmQVY8Em9yhqppTJcXf"
	)
	tests := []struct {
		name        string
		env         string
		wantGenesis string
		wantBS      []string
		wantErr     bool
	}{
		{
			name:        "genesis and IPv6 bootstrappers",
			env:         netID + ":abcdef:" + bs,
			wantGenesis: "ABCDEF",
			wantBS:      strings.Split(bs, ","),
		},
		{
			// empty genesis hash is kept as "" (GenesisFor returns it without error)
			name:        "empty genesis with IPv6 bootstrapper",
			env:         netID + "::" + ip6,
			wantGenesis: "",
			wantBS:      []string{ip6},
		},
		{
			// trailing ':' yields an empty bootstrapper segment, which is rejected
			name:    "trailing colon",
			env:     netID + ":abcdef:",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// parsing registers the custom network globally; undo that afterwards.
			orderedBefore := slices.Clone(orderedNetworks)
			t.Cleanup(func() {
				delete(networksList, netID)
				delete(networkAliases, netID)
				delete(bootstrapList, netID)
				delete(genesisList, netID)
				orderedNetworks = orderedBefore
			})
			t.Setenv(EnvCustomNetwork, tt.env)

			net, err := parseNetworkFromEnv()
			if tt.wantErr {
				require.ErrorContains(t, err, "invalid multiaddress")
				assert.NotContains(t, bootstrapList, Network(netID))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, Network(netID), net)

			genesis, err := GenesisFor(net)
			require.NoError(t, err)
			assert.Equal(t, tt.wantGenesis, genesis)
			assert.Equal(t, tt.wantBS, bootstrapList[net])
		})
	}
}

func TestParsedNetwork_invalidNetwork(t *testing.T) {
	cmd := createCmdWithNetworkFlag()

	err := cmd.Flags().Set(networkFlag, "invalid")
	require.NoError(t, err)

	net, err := ParseNetwork(cmd)
	assert.Error(t, err)
	assert.Equal(t, Network(""), net)
}

func createCmdWithNetworkFlag() *cobra.Command {
	cmd := &cobra.Command{}
	flags := &flag.FlagSet{}
	flags.String(
		networkFlag,
		"",
		"",
	)
	cmd.Flags().AddFlagSet(flags)
	return cmd
}

// Set empty network flag and ensure error returned
func TestParseNetwork_emptyFlag(t *testing.T) {
	cmd := createCmdWithNetworkFlag()

	err := cmd.Flags().Set(networkFlag, "")
	require.NoError(t, err)

	_, err = ParseNetwork(cmd)
	assert.Error(t, err)
}

// Set empty network flag and ensure error returned
func TestParseNetwork_emptyEnvEmptyFlag(t *testing.T) {
	t.Setenv(EnvCustomNetwork, "")

	cmd := createCmdWithNetworkFlag()
	err := cmd.Flags().Set(networkFlag, "")
	require.NoError(t, err)

	_, err = ParseNetwork(cmd)
	require.Error(t, err)
}

// Env overrides empty flag to take precedence
func TestParseNetwork_envOverridesEmptyFlag(t *testing.T) {
	t.Setenv(EnvCustomNetwork, "custom-network")

	cmd := createCmdWithNetworkFlag()
	err := cmd.Flags().Set(networkFlag, "")
	require.NoError(t, err)

	network, err := ParseNetwork(cmd)
	require.NoError(t, err)
	assert.Equal(t, Network("custom-network"), network)
}

// Explicitly set flag but env should still override
func TestParseNetwork_envOverridesFlag(t *testing.T) {
	t.Setenv(EnvCustomNetwork, "custom-network")

	cmd := createCmdWithNetworkFlag()
	err := cmd.Flags().Set(networkFlag, string(Mocha))
	require.NoError(t, err)

	network, err := ParseNetwork(cmd)
	require.NoError(t, err)
	assert.Equal(t, Network("custom-network"), network)
}
