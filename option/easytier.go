package option

import (
	"net/netip"

	"github.com/sagernet/sing/common/json/badoption"
)

type EasyTierEndpointOptions struct {
	DialerOptions
	System              bool                             `json:"system,omitempty"`
	Name                string                           `json:"name,omitempty"`
	MTU                 uint32                           `json:"mtu,omitempty"`
	UDPTimeout          UDPTimeoutCompat                 `json:"udp_timeout,omitempty"`
	UDPMapping          UDPNATBehavior                   `json:"udp_mapping,omitempty"`
	UDPFiltering        UDPNATBehavior                   `json:"udp_filtering,omitempty"`
	UDPNATMax           uint32                           `json:"udp_nat_max,omitempty"`
	NetworkName         string                           `json:"network_name,omitempty"`
	NetworkSecret       string                           `json:"network_secret,omitempty"`
	Hostname            string                           `json:"hostname,omitempty"`
	Address             badoption.Listable[netip.Prefix] `json:"address,omitempty"`
	Peers               badoption.Listable[string]       `json:"peers,omitempty"`
	Listeners           badoption.Listable[string]       `json:"listeners,omitempty"`
	STUNServers         badoption.Listable[string]       `json:"stun_servers,omitempty"`
	STUNServersV6       badoption.Listable[string]       `json:"stun_servers_v6,omitempty"`
	TCPSTUNServers      badoption.Listable[string]       `json:"tcp_stun_servers,omitempty"`
	DisableSTUN         bool                             `json:"disable_stun,omitempty"`
	DisableP2P          bool                             `json:"disable_p2p,omitempty"`
	DisableEncryption   bool                             `json:"disable_encryption,omitempty"`
	EncryptionAlgorithm string                           `json:"encryption_algorithm,omitempty"`
}
