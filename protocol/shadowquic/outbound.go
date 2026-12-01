package shadowquic

import (
	"context"
	"net"
	"runtime"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/common/dialer"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/bufio"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"

	shadowquic "github.com/exclavenetwork/sing-shadowquic"
	quic "github.com/metacubex/jls-quic-go"
	jlstls "github.com/metacubex/jls-tls"
)

func RegisterOutbound(registry *outbound.Registry) {
	outbound.Register[option.ShadowQUICOutboundOptions](registry, C.TypeShadowQUIC, NewOutbound)
}

type Outbound struct {
	outbound.Adapter
	client *shadowquic.Client
	logger log.ContextLogger
}

var (
	_ adapter.InterfaceUpdateListener = (*Outbound)(nil)
	_ adapter.IdleConnectionKeeper    = (*Outbound)(nil)
	_ adapter.OutboundWithMultiplex   = (*Outbound)(nil)
)

func NewOutbound(ctx context.Context, _ adapter.Router, logger log.ContextLogger, tag string, options option.ShadowQUICOutboundOptions) (adapter.Outbound, error) {
	if options.Username == "" || options.Password == "" {
		return nil, E.New("ShadowQUIC requires username and password")
	}
	server := options.ServerOptions.Build()
	if !server.IsValid() || server.Port == 0 {
		return nil, E.New("invalid ShadowQUIC server address")
	}
	outboundDialer, err := dialer.New(ctx, options.DialerOptions, options.ServerIsDomain())
	if err != nil {
		return nil, err
	}
	serverName := options.ServerName
	if serverName == "" {
		serverName = server.AddrString()
	}
	congestion := options.CongestionControl
	switch congestion {
	case "":
		congestion = "bbr"
	case "bbr", "cubic", "new_reno":
	default:
		return nil, E.New("unknown ShadowQUIC congestion control: ", congestion)
	}
	client, err := shadowquic.NewShadowQUICClient(shadowquic.ShadowQUICClientOptions{
		Context:           ctx,
		Dialer:            outboundDialer,
		ServerAddress:     server,
		CongestionControl: congestion,
		UDPOverStream:     options.UDPOverStream,
		TLSConfig: &jlstls.Config{
			ServerName: serverName,
			NextProtos: withDefaultALPN(options.ALPN),
			JLSConfig: &jlstls.JLSConfig{
				Enable: true,
				User:   jlstls.JLSUser{Username: options.Username, Password: options.Password},
			},
			VerifyConnection: func(state jlstls.ConnectionState) error {
				if state.JLS.Status != jlstls.JLSAuthenticated {
					return jlstls.ErrJLSAuthFailed
				}
				return nil
			},
		},
		QUICConfig: &quic.Config{
			EnableDatagrams:         !options.UDPOverStream,
			DisablePathMTUDiscovery: !(runtime.GOOS == "linux" || runtime.GOOS == "windows" || runtime.GOOS == "android" || runtime.GOOS == "darwin"),
		},
	})
	if err != nil {
		return nil, err
	}
	return &Outbound{
		Adapter: outbound.NewAdapterWithDialerOptions(C.TypeShadowQUIC, tag, options.Network.Build(), options.DialerOptions),
		client:  client,
		logger:  logger,
	}, nil
}

func (h *Outbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	switch N.NetworkName(network) {
	case N.NetworkTCP:
		h.logger.InfoContext(ctx, "outbound connection to ", destination)
		if adapter.KeepSessionFromContext(ctx) {
			ctx = shadowquic.ContextWithKeepSession(ctx)
		}
		return h.client.DialConn(ctx, destination)
	case N.NetworkUDP:
		conn, err := h.ListenPacket(ctx, destination)
		if err != nil {
			return nil, err
		}
		return bufio.NewBindPacketConn(conn, destination), nil
	default:
		return nil, E.New("unsupported network: ", network)
	}
}

func (h *Outbound) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	h.logger.InfoContext(ctx, "outbound packet connection to ", destination)
	return h.client.ListenPacket(ctx)
}

func (h *Outbound) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	if stage == adapter.StartStateInitialize {
		scope.Add(h.client.Close)
	}
	return nil
}

func (h *Outbound) InterfaceUpdated(ctx context.Context) {
	_ = h.client.Close()
}

func (h *Outbound) MultiplexEnabled() bool {
	return true
}

func (h *Outbound) SetKeepIdleConnections(keep bool) {
	h.client.SetKeepIdleConnections(keep)
}

func (h *Outbound) CloseIdleConnections() {
	h.client.CloseIdleConnections()
}
