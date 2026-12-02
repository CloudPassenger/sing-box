package easytier

import (
	"net/netip"
	"testing"

	"github.com/sagernet/sing-box/option"

	"github.com/stretchr/testify/require"
)

func TestParseAddresses(t *testing.T) {
	t.Parallel()
	addresses, err := parseAddresses([]netip.Prefix{netip.MustParsePrefix("fd00::1/64"), netip.MustParsePrefix("10.144.0.1/24")})
	require.NoError(t, err)
	require.Equal(t, []netip.Prefix{netip.MustParsePrefix("10.144.0.1/24"), netip.MustParsePrefix("fd00::1/64")}, addresses)
	for _, invalid := range [][]string{
		{"fd00::1/64"},
		{"10.144.0.1/24", "10.144.1.1/24"},
		{"10.144.0.1/32"},
		{"10.144.0.1/24", "fe80::1/64"},
	} {
		var prefixes []netip.Prefix
		for _, prefix := range invalid {
			prefixes = append(prefixes, netip.MustParsePrefix(prefix))
		}
		_, err = parseAddresses(prefixes)
		require.Error(t, err, invalid)
	}
}

func TestBuildConfig(t *testing.T) {
	t.Parallel()
	config, err := buildConfig(option.EasyTierEndpointOptions{
		NetworkName:   "office",
		NetworkSecret: `se"cret`,
		Hostname:      "node",
		Listeners:     []string{"udp://0.0.0.0:11010"},
		Peers:         []string{"tcp://198.51.100.1:11010"},
		DisableSTUN:   true,
	}, []netip.Prefix{netip.MustParsePrefix("10.144.0.1/24"), netip.MustParsePrefix("fd00::1/64")}, DefaultMTU)
	require.NoError(t, err)
	require.Equal(t, `hostname = "node"
ipv4 = "10.144.0.1/24"
ipv6 = "fd00::1/64"
listeners = ["udp://0.0.0.0:11010"]
stun_servers = []
stun_servers_v6 = []
tcp_stun_servers = []

[network_identity]
network_name = "office"
network_secret = "se\"cret"

[[peer]]
uri = "tcp://198.51.100.1:11010"

[flags]
mtu = 1380
enable_encryption = true
disable_p2p = false
`, config)
	_, err = buildConfig(option.EasyTierEndpointOptions{NetworkName: "office"}, nil, DefaultMTU)
	require.Error(t, err)
	for _, uri := range []string{"ws://198.51.100.1:11011", "wss://198.51.100.1:11012", "quic://198.51.100.1:11012", "wg://198.51.100.1:11011", "txt://peer.example.com", "198.51.100.1:11010", " tcp://198.51.100.1:11010"} {
		_, err = buildConfig(option.EasyTierEndpointOptions{NetworkName: "office", Peers: []string{uri}}, nil, DefaultMTU)
		require.Error(t, err, uri)
		_, err = buildConfig(option.EasyTierEndpointOptions{NetworkName: "office", Listeners: []string{uri}}, nil, DefaultMTU)
		require.Error(t, err, uri)
	}
}
