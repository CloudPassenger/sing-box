package shadowquic

import (
	"context"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common"
	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/bufio"
	"github.com/sagernet/sing/common/json/badoption"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"

	"github.com/stretchr/testify/require"
)

const (
	shadowQUICTestUser       = "alice"
	shadowQUICTestPassword   = "correct horse battery staple"
	shadowQUICTestServerName = "example.org"
)

// shadowQUICIntegrationRouter terminates the inbound side of the tunnel against local
// loopback echo servers and records the authenticated user reported by the
// inbound. Only the connection routing methods are exercised by ShadowQUIC.
type shadowQUICIntegrationRouter struct {
	adapter.Router
	users chan string
}

func newShadowQUICIntegrationRouter() *shadowQUICIntegrationRouter {
	return &shadowQUICIntegrationRouter{users: make(chan string, 16)}
}

func (r *shadowQUICIntegrationRouter) recordUser(user string) {
	select {
	case r.users <- user:
	default:
	}
}

func (r *shadowQUICIntegrationRouter) RouteConnectionEx(_ context.Context, conn net.Conn, metadata adapter.InboundContext, onClose N.CloseHandlerFunc) {
	r.recordUser(metadata.User)
	defer conn.Close()
	upstream, err := net.Dial(N.NetworkTCP, metadata.Destination.String())
	if err != nil {
		if onClose != nil {
			onClose(err)
		}
		return
	}
	defer upstream.Close()
	go func() {
		_, _ = io.Copy(upstream, conn)
		_ = upstream.Close()
	}()
	_, _ = io.Copy(conn, upstream)
}

func (r *shadowQUICIntegrationRouter) RoutePacketConnectionEx(_ context.Context, conn N.PacketConn, metadata adapter.InboundContext, onClose N.CloseHandlerFunc) {
	r.recordUser(metadata.User)
	defer conn.Close()
	upstream, err := net.ListenUDP(N.NetworkUDP, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		if onClose != nil {
			onClose(err)
		}
		return
	}
	defer upstream.Close()
	go func() {
		defer upstream.Close()
		for {
			buffer := buf.NewPacket()
			destination, readErr := conn.ReadPacket(buffer)
			if readErr != nil {
				buffer.Release()
				return
			}
			if !destination.IsValid() {
				destination = metadata.Destination
			}
			_, _ = upstream.WriteToUDP(buffer.Bytes(), destination.UDPAddr())
			buffer.Release()
		}
	}()
	payload := make([]byte, 65535)
	for {
		n, address, readErr := upstream.ReadFromUDP(payload)
		if readErr != nil {
			return
		}
		buffer := buf.NewSize(n)
		common.Must1(buffer.Write(payload[:n]))
		// WritePacketBuffer adds the front headroom the packet writer needs and
		// hands buffer ownership to conn.
		if _, writeErr := bufio.WritePacketBuffer(conn, buffer, M.SocksaddrFromNet(address)); writeErr != nil {
			return
		}
	}
}

type shadowQUICTestEnv struct {
	ctx        context.Context
	logger     log.ContextLogger
	router     *shadowQUICIntegrationRouter
	listenAddr M.Socksaddr
	tcpAddr    netip.AddrPort
	udpAddr    netip.AddrPort
}

func newShadowQUICTestEnv(t *testing.T) *shadowQUICTestEnv {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	logger := log.NewNOPFactory().Logger()
	router := newShadowQUICIntegrationRouter()
	tcpAddr := startShadowQUICTCPEcho(t)
	udpAddr := startShadowQUICUDPEcho(t)
	upstreamPort := startShadowQUICJLSUpstream(t)

	inboundInstance, err := NewInbound(ctx, router, logger, "shadowquic-in", option.ShadowQUICInboundOptions{
		ListenOptions: option.ListenOptions{
			Listen: new(badoption.Addr(netip.MustParseAddr("127.0.0.1"))),
		},
		Users: []option.ShadowQUICUser{{Username: shadowQUICTestUser, Password: shadowQUICTestPassword}},
		JLSUpstream: option.ShadowQUICUpstreamOptions{
			ServerOptions: option.ServerOptions{
				Server:     "127.0.0.1",
				ServerPort: upstreamPort,
			},
		},
		ServerName: shadowQUICTestServerName,
		ALPN:       badoption.Listable[string]{"h3"},
	})
	require.NoError(t, err)
	scope := adapter.NewScope(ctx, logger)
	require.NoError(t, inboundInstance.Start(adapter.StartStateStart, scope))
	t.Cleanup(func() {
		_ = scope.Close()
	})
	inbound := inboundInstance.(*Inbound)
	listenAddr := M.SocksaddrFromNet(inbound.listener.UDPConn().LocalAddr()).Unwrap()

	return &shadowQUICTestEnv{
		ctx:        ctx,
		logger:     logger,
		router:     router,
		listenAddr: listenAddr,
		tcpAddr:    tcpAddr,
		udpAddr:    udpAddr,
	}
}

func (e *shadowQUICTestEnv) newOutbound(t *testing.T, password string, udpOverStream bool) adapter.Outbound {
	t.Helper()
	outboundInstance, err := NewOutbound(e.ctx, nil, e.logger, "shadowquic-out", option.ShadowQUICOutboundOptions{
		ServerOptions: option.ServerOptions{
			Server:     "127.0.0.1",
			ServerPort: e.listenAddr.Port,
		},
		Username:      shadowQUICTestUser,
		Password:      password,
		ServerName:    shadowQUICTestServerName,
		ALPN:          badoption.Listable[string]{"h3"},
		UDPOverStream: udpOverStream,
	})
	require.NoError(t, err)
	scope := adapter.NewScope(e.ctx, e.logger)
	require.NoError(t, outboundInstance.(*Outbound).Start(adapter.StartStateInitialize, scope))
	t.Cleanup(func() {
		_ = scope.Close()
	})
	return outboundInstance
}

func TestShadowQUICTransportIntegration(t *testing.T) {
	t.Run("tcp", func(t *testing.T) {
		env := newShadowQUICTestEnv(t)
		outbound := env.newOutbound(t, shadowQUICTestPassword, false)
		ctx, cancel := context.WithTimeout(env.ctx, 15*time.Second)
		defer cancel()
		conn, err := outbound.DialContext(ctx, N.NetworkTCP, M.SocksaddrFromNetIP(env.tcpAddr))
		require.NoError(t, err)
		defer conn.Close()
		require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
		payload := []byte("shadowquic-tcp")
		_, err = conn.Write(payload)
		require.NoError(t, err)
		response := make([]byte, len(payload))
		_, err = io.ReadFull(conn, response)
		require.NoError(t, err)
		require.Equal(t, payload, response)
		requireShadowQUICRoutedUser(t, env.router)
	})
	t.Run("udp-native", func(t *testing.T) {
		env := newShadowQUICTestEnv(t)
		outbound := env.newOutbound(t, shadowQUICTestPassword, false)
		testShadowQUICUDP(t, env, outbound)
	})
	t.Run("udp-stream", func(t *testing.T) {
		env := newShadowQUICTestEnv(t)
		outbound := env.newOutbound(t, shadowQUICTestPassword, true)
		testShadowQUICUDP(t, env, outbound)
	})
	t.Run("invalid-credentials", func(t *testing.T) {
		env := newShadowQUICTestEnv(t)
		outbound := env.newOutbound(t, "wrong password", false)
		ctx, cancel := context.WithTimeout(env.ctx, 15*time.Second)
		defer cancel()
		conn, err := outbound.DialContext(ctx, N.NetworkTCP, M.SocksaddrFromNetIP(env.tcpAddr))
		if err == nil {
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			_, err = conn.Write([]byte("shadowquic-invalid"))
			if err == nil {
				_, err = conn.Read(make([]byte, 16))
			}
		}
		require.Error(t, err)
		select {
		case user := <-env.router.users:
			t.Fatalf("connection with invalid credentials was routed as user %q", user)
		default:
		}
	})
}

func testShadowQUICUDP(t *testing.T, env *shadowQUICTestEnv, outbound adapter.Outbound) {
	t.Helper()
	ctx, cancel := context.WithTimeout(env.ctx, 15*time.Second)
	defer cancel()
	conn, err := outbound.DialContext(ctx, N.NetworkUDP, M.SocksaddrFromNetIP(env.udpAddr))
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
	payload := []byte("shadowquic-udp")
	_, err = conn.Write(payload)
	require.NoError(t, err)
	response := make([]byte, 64)
	n, err := conn.Read(response)
	require.NoError(t, err)
	require.Equal(t, payload, response[:n])
	requireShadowQUICRoutedUser(t, env.router)
}

func requireShadowQUICRoutedUser(t *testing.T, router *shadowQUICIntegrationRouter) {
	t.Helper()
	select {
	case user := <-router.users:
		require.Equal(t, shadowQUICTestUser, user)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the inbound to route the connection")
	}
}

func startShadowQUICTCPEcho(t *testing.T) netip.AddrPort {
	t.Helper()
	listener, err := net.Listen(N.NetworkTCP, "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = listener.Close()
	})
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return netip.MustParseAddrPort(listener.Addr().String())
}

func startShadowQUICUDPEcho(t *testing.T) netip.AddrPort {
	t.Helper()
	conn, err := net.ListenUDP(N.NetworkUDP, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = conn.Close()
	})
	go func() {
		payload := make([]byte, 65535)
		for {
			n, address, readErr := conn.ReadFromUDP(payload)
			if readErr != nil {
				return
			}
			_, _ = conn.WriteToUDP(payload[:n], address)
		}
	}()
	return netip.MustParseAddrPort(conn.LocalAddr().String())
}

// startShadowQUICJLSUpstream stands in for the camouflage QUIC endpoint the server
// forwards unauthenticated handshakes to.
func startShadowQUICJLSUpstream(t *testing.T) uint16 {
	t.Helper()
	conn, err := net.ListenUDP(N.NetworkUDP, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = conn.Close()
	})
	go func() {
		payload := make([]byte, 65535)
		for {
			if _, _, readErr := conn.ReadFromUDP(payload); readErr != nil {
				return
			}
		}
	}()
	return uint16(conn.LocalAddr().(*net.UDPAddr).Port)
}
