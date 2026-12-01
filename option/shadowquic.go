package option

import "github.com/sagernet/sing/common/json/badoption"

type ShadowQUICInboundOptions struct {
	ListenOptions
	Users       []ShadowQUICUser           `json:"users,omitempty"`
	JLSUpstream ShadowQUICUpstreamOptions  `json:"jls_upstream,omitempty"`
	ServerName  string                     `json:"server_name,omitempty"`
	ALPN        badoption.Listable[string] `json:"alpn,omitempty"`
}

type ShadowQUICUser struct {
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

type ShadowQUICUpstreamOptions struct {
	ServerOptions
	DialerOptions
	RateLimit uint64 `json:"rate_limit,omitempty"`
}

type ShadowQUICOutboundOptions struct {
	DialerOptions
	ServerOptions
	Username          string                     `json:"username,omitempty"`
	Password          string                     `json:"password,omitempty"`
	ServerName        string                     `json:"server_name,omitempty"`
	ALPN              badoption.Listable[string] `json:"alpn,omitempty"`
	CongestionControl string                     `json:"congestion_control,omitempty" enum:"bbr,cubic,new_reno"`
	UDPOverStream     bool                       `json:"udp_over_stream,omitempty"`
	Network           NetworkList                `json:"network,omitempty"`
}
