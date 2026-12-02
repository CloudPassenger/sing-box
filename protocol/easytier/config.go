package easytier

import (
	"encoding/json"
	"net/netip"
	"os"
	"strings"

	"github.com/sagernet/sing-box/option"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/json/badoption"
)

// DefaultMTU matches the overlay MTU of the native EasyTier core.
const DefaultMTU = 1380

func parseAddresses(prefixes []netip.Prefix) ([]netip.Prefix, error) {
	var inet4Address, inet6Address netip.Prefix
	for _, prefix := range prefixes {
		if prefix.Addr().Is4() {
			if inet4Address.IsValid() {
				return nil, E.New("only one IPv4 address is supported")
			}
			if prefix.Bits() == 32 {
				return nil, E.New("IPv4 address must include a network prefix shorter than /32")
			}
			inet4Address = prefix
		} else {
			if inet6Address.IsValid() {
				return nil, E.New("only one IPv6 address is supported")
			}
			if prefix.Addr().IsLinkLocalUnicast() {
				return nil, E.New("IPv6 address must not be link-local")
			}
			if prefix.Bits() == 128 {
				return nil, E.New("IPv6 address must include a network prefix shorter than /128")
			}
			inet6Address = prefix
		}
	}
	// shortcut: no DHCP, the device addresses are fixed at construction; add a status watcher to support DHCP.
	if !inet4Address.IsValid() {
		return nil, E.New("missing IPv4 address")
	}
	addresses := []netip.Prefix{inet4Address}
	if inet6Address.IsValid() {
		addresses = append(addresses, inet6Address)
	}
	return addresses, nil
}

// buildConfig renders the options as the native EasyTier TOML configuration.
func buildConfig(options option.EasyTierEndpointOptions, addresses []netip.Prefix, mtu uint32) (string, error) {
	if options.NetworkName == "" {
		return "", E.New("missing network_name")
	}
	if len(options.Peers) == 0 && len(options.Listeners) == 0 {
		return "", E.New("at least one of peers or listeners is required")
	}
	for _, uri := range append(append([]string(nil), options.Peers...), options.Listeners...) {
		scheme, _, found := strings.Cut(uri, "://")
		if !found || strings.TrimSpace(uri) != uri {
			return "", E.New("invalid peer or listener URL: ", quote(uri))
		}
		// The embedded core has no WebSocket, QUIC or WireGuard transport; it would
		// skip such listeners and retry such peers without reporting an error.
		if !strings.EqualFold(scheme, "tcp") && !strings.EqualFold(scheme, "udp") {
			return "", E.New("unsupported peer or listener URL: ", quote(uri), ", only tcp:// and udp:// are supported")
		}
	}
	hostname := options.Hostname
	if hostname == "" {
		hostname, _ = os.Hostname()
	}
	var builder strings.Builder
	if hostname != "" {
		writeField(&builder, "hostname", quote(hostname))
	}
	for _, address := range addresses {
		if address.Addr().Is4() {
			writeField(&builder, "ipv4", quote(address.String()))
		} else {
			writeField(&builder, "ipv6", quote(address.String()))
		}
	}
	// An absent listeners key makes the core open its default listeners. Listable
	// marshals a single item as a plain string, so encode a plain slice instead.
	writeField(&builder, "listeners", quote(append([]string{}, options.Listeners...)))
	if options.DisableSTUN && (len(options.STUNServers) > 0 || len(options.STUNServersV6) > 0 || len(options.TCPSTUNServers) > 0) {
		return "", E.New("disable_stun conflicts with STUN servers")
	}
	// Absent keys keep the public servers of the core; empty lists disable them.
	for _, field := range []struct {
		key     string
		servers badoption.Listable[string]
	}{
		{"stun_servers", options.STUNServers},
		{"stun_servers_v6", options.STUNServersV6},
		{"tcp_stun_servers", options.TCPSTUNServers},
	} {
		if options.DisableSTUN || len(field.servers) > 0 {
			writeField(&builder, field.key, quote(append([]string{}, field.servers...)))
		}
	}
	builder.WriteString("\n[network_identity]\n")
	writeField(&builder, "network_name", quote(options.NetworkName))
	writeField(&builder, "network_secret", quote(options.NetworkSecret))
	for _, peer := range options.Peers {
		builder.WriteString("\n[[peer]]\n")
		writeField(&builder, "uri", quote(peer))
	}
	builder.WriteString("\n[flags]\n")
	writeField(&builder, "mtu", quote(mtu))
	writeField(&builder, "enable_encryption", quote(!options.DisableEncryption))
	if options.EncryptionAlgorithm != "" {
		writeField(&builder, "encryption_algorithm", quote(options.EncryptionAlgorithm))
	}
	writeField(&builder, "disable_p2p", quote(options.DisableP2P))
	return builder.String(), nil
}

func writeField(builder *strings.Builder, key string, value string) {
	builder.WriteString(key)
	builder.WriteString(" = ")
	builder.WriteString(value)
	builder.WriteByte('\n')
}

// quote renders a value as TOML; JSON strings, numbers, booleans and string
// arrays are valid TOML values.
func quote(value any) string {
	content, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(content)
}
