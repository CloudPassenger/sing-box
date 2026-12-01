package shadowquic

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/inbound"
	"github.com/sagernet/sing-box/common/dialer"
	"github.com/sagernet/sing-box/common/listener"
	"github.com/sagernet/sing-box/common/tls"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/bufio"
	"github.com/sagernet/sing/common/canceler"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"

	quic "github.com/metacubex/jls-quic-go"
	jlstls "github.com/metacubex/jls-tls"
)

const (
	commandTCPConnect                 byte = 0x01
	commandUDPAssociationOverDatagram byte = 0x03
	commandUDPAssociationOverStream   byte = 0x04
)

var addressSerializer = M.NewSerializer(
	M.AddressFamilyByte(0x01, M.AddressFamilyIPv4),
	M.AddressFamilyByte(0x03, M.AddressFamilyFqdn),
	M.AddressFamilyByte(0x04, M.AddressFamilyIPv6),
)

func withDefaultALPN(alpn []string) []string {
	if len(alpn) == 0 {
		return []string{"h3"}
	}
	return alpn
}

func RegisterInbound(registry *inbound.Registry) {
	inbound.Register[option.ShadowQUICInboundOptions](registry, C.TypeShadowQUIC, NewInbound)
}

type Inbound struct {
	inbound.Adapter
	ctx        context.Context
	router     adapter.ConnectionRouterEx
	logger     log.ContextLogger
	listener   *listener.Listener
	udpTimeout time.Duration
	quicConfig quic.Config
	tlsConfig  jlstls.Config
	users      atomic.Pointer[jlstls.Config]
}

func NewInbound(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, options option.ShadowQUICInboundOptions) (adapter.Inbound, error) {
	upstream := options.JLSUpstream.Build()
	if !upstream.IsValid() || upstream.Port == 0 {
		return nil, E.New("invalid ShadowQUIC jls_upstream address")
	}
	fallbackDialer, err := dialer.New(ctx, options.JLSUpstream.DialerOptions, upstream.IsDomain())
	if err != nil {
		return nil, E.Cause(err, "create ShadowQUIC jls_upstream dialer")
	}
	serverName := options.ServerName
	if serverName == "" {
		serverName = upstream.Fqdn
	}
	// JLS authenticates the peer; the certificate is only used for the TLS handshake.
	cert, err := tls.GenerateKeyPair(nil, nil, nil, serverName)
	if err != nil {
		return nil, E.Cause(err, "generate ShadowQUIC handshake certificate")
	}
	h := &Inbound{
		Adapter: inbound.NewAdapter(C.TypeShadowQUIC, tag),
		ctx:     ctx,
		router:  router,
		logger:  logger,
		listener: listener.New(listener.Options{
			Context: ctx,
			Logger:  logger,
			Listen:  options.ListenOptions,
		}),
		udpTimeout: time.Duration(options.UDPTimeout),
		quicConfig: quic.Config{
			EnableDatagrams: true,
			JLSConfig: &quic.JLSConfig{
				UpstreamAddr: upstream.String(),
				RateLimit:    options.JLSUpstream.RateLimit,
				PacketDialer: func(ctx context.Context, network, _ string) (net.PacketConn, net.Addr, error) {
					conn, err := fallbackDialer.DialContext(ctx, network, upstream)
					if err != nil {
						return nil, nil, err
					}
					return bufio.NewUnbindPacketConn(conn), conn.RemoteAddr(), nil
				},
			},
		},
		tlsConfig: jlstls.Config{
			MinVersion:             jlstls.VersionTLS13,
			SessionTicketsDisabled: true,
			NextProtos:             withDefaultALPN(options.ALPN),
			Certificates: []jlstls.Certificate{{
				Certificate: cert.Certificate,
				PrivateKey:  cert.PrivateKey,
				Leaf:        cert.Leaf,
			}},
			JLSConfig: &jlstls.JLSConfig{Enable: true, ServerName: serverName},
		},
	}
	if h.udpTimeout == 0 {
		h.udpTimeout = C.UDPTimeout
	}
	config, err := h.prepareUsers(options.Users)
	if err != nil {
		return nil, err
	}
	h.users.Store(config)
	h.tlsConfig.GetConfigForClient = func(*jlstls.ClientHelloInfo) (*jlstls.Config, error) {
		return h.users.Load(), nil
	}
	return h, nil
}

func (h *Inbound) prepareUsers(users []option.ShadowQUICUser) (*jlstls.Config, error) {
	credentials := make([]jlstls.JLSUser, 0, len(users))
	names := make(map[string]struct{}, len(users))
	for index, user := range users {
		if user.Username == "" || user.Password == "" {
			return nil, E.New("ShadowQUIC user #", index+1, " requires username and password")
		}
		if _, loaded := names[user.Username]; loaded {
			return nil, E.New("duplicate ShadowQUIC username: ", user.Username)
		}
		names[user.Username] = struct{}{}
		credentials = append(credentials, jlstls.JLSUser{Username: user.Username, Password: user.Password})
	}
	config := h.tlsConfig.Clone()
	config.GetConfigForClient = nil
	config.JLSConfig = &jlstls.JLSConfig{Enable: true, ServerName: h.tlsConfig.JLSConfig.ServerName, Users: credentials}
	return config, nil
}

func (h *Inbound) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	if stage != adapter.StartStateStart {
		return nil
	}
	packetConn, err := h.listener.ListenUDP()
	if err != nil {
		return err
	}
	scope.Add(h.listener.Close)
	server, err := quic.Listen(packetConn, &h.tlsConfig, &h.quicConfig)
	if err != nil {
		return err
	}
	scope.Add(server.Close)
	go h.serve(server)
	return nil
}

func (h *Inbound) serve(server *quic.Listener) {
	for {
		conn, err := server.Accept(h.ctx)
		if err != nil {
			if !E.IsClosedOrCanceled(err) && !errors.Is(err, quic.ErrServerClosed) {
				h.logger.Error("accept ShadowQUIC connection: ", err)
			}
			return
		}
		go h.handleConnection(conn)
	}
}

func (h *Inbound) handleConnection(conn *quic.Conn) {
	defer conn.CloseWithError(0, "")
	state := conn.ConnectionState().TLS.JLS
	if state.Status != jlstls.JLSAuthenticated || state.User == "" {
		return
	}
	packets := newPacketRelay(conn)
	for {
		stream, err := conn.AcceptStream(h.ctx)
		if err != nil {
			return
		}
		go h.handleStream(conn, stream, state.User, packets)
	}
}

func (h *Inbound) handleStream(conn *quic.Conn, stream *quic.Stream, username string, packets *packetRelay) {
	streamConn := &serverStream{Stream: stream, local: conn.LocalAddr(), remote: conn.RemoteAddr()}
	_ = stream.SetReadDeadline(time.Now().Add(C.TCPTimeout))
	var command [1]byte
	if _, err := io.ReadFull(stream, command[:]); err != nil {
		_ = streamConn.Close()
		return
	}
	destination, err := addressSerializer.ReadAddrPort(stream)
	if err != nil {
		_ = streamConn.Close()
		return
	}
	_ = stream.SetReadDeadline(time.Time{})

	ctx := log.ContextWithNewID(h.ctx)
	metadata := adapter.InboundContext{
		Inbound:     h.Tag(),
		InboundType: h.Type(),
		Source:      M.SocksaddrFromNet(conn.RemoteAddr()).Unwrap(),
		User:        username,
	}
	//nolint:staticcheck
	metadata.InboundDetour = h.listener.ListenOptions().Detour
	//nolint:staticcheck
	metadata.OriginDestination = M.SocksaddrFromNet(streamConn.local).Unwrap()
	switch command[0] {
	case commandTCPConnect:
		if !destination.IsValid() || destination.Port == 0 {
			_ = streamConn.Close()
			return
		}
		metadata.Destination = destination
		h.logger.InfoContext(ctx, "[", username, "] inbound connection to ", destination)
		h.router.RouteConnectionEx(ctx, streamConn, metadata, nil)
	case commandUDPAssociationOverDatagram, commandUDPAssociationOverStream:
		packets.associate(stream, command[0] == commandUDPAssociationOverStream, func(packetConn N.PacketConn, target M.Socksaddr) {
			metadata.Destination = target
			h.logger.InfoContext(ctx, "[", username, "] inbound packet connection to ", target)
			packetCtx, packetConn := canceler.NewPacketConn(ctx, packetConn, h.udpTimeout)
			h.router.RoutePacketConnectionEx(packetCtx, packetConn, metadata, nil)
		})
	default:
		_ = streamConn.Close()
	}
}

type serverStream struct {
	*quic.Stream
	local  net.Addr
	remote net.Addr
}

func (s *serverStream) LocalAddr() net.Addr  { return s.local }
func (s *serverStream) RemoteAddr() net.Addr { return s.remote }
func (s *serverStream) CloseWrite() error    { return s.Stream.Close() }

func (s *serverStream) Close() error {
	s.CancelRead(0)
	_ = s.SetWriteDeadline(time.Now())
	return s.Stream.Close()
}
