package easytier

import (
	"context"
	"net"
	"net/netip"
	"strings"

	"github.com/sagernet/sing-box/adapter"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing/common"
	"github.com/sagernet/sing/common/control"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"

	"github.com/easytier/easytier/easytier-go/platform"
	"github.com/easytier/easytier/easytier-go/platform/netstd"
	mDNS "github.com/miekg/dns"
)

var (
	_ platform.SocketFactory        = (*socketFactory)(nil)
	_ platform.ConnectorEnvironment = (*socketFactory)(nil)
	_ platform.DNSResolver          = (*dnsResolver)(nil)
)

// socketFactory creates the host sockets of the embedded core. Underlay
// sockets carrying the tunnel to other peers use the endpoint dial fields, so
// they never loop back into a sing-box TUN. Listener sockets accept peers on
// every interface and get no outbound controls.
type socketFactory struct {
	dialer N.Dialer
	// control holds the default dialer socket controls; nil with detour.
	control control.Func
}

func (f *socketFactory) ConnectTCP(ctx context.Context, options platform.TCPConnectOptions) (net.Conn, error) {
	switch options.Purpose {
	case platform.TCPConnectDirect, platform.TCPConnectHolePunch, platform.TCPConnectManual, platform.TCPConnectSTUNProbe:
	default:
		// Proxy, SOCKS5, port forward and FakeTCP features are not enabled by the endpoint.
		return nil, E.New("unsupported TCP connect purpose: ", uint8(options.Purpose))
	}
	if options.RemoteAddr == nil {
		return nil, E.New("missing TCP remote address")
	}
	err := checkSocketContext(options.Bind.Context, options.Bind.BindDevice)
	if err != nil {
		return nil, err
	}
	var conn net.Conn
	if tcpNeedsBind(options.Bind) {
		if f.control == nil {
			return nil, E.New("binding a local TCP address is not supported with detour")
		}
		netDialer := net.Dialer{
			LocalAddr: options.Bind.LocalAddr,
			Control:   control.Append(f.control, reuseControl(options.Bind.ReuseAddr == nil || *options.Bind.ReuseAddr, options.Bind.ReusePort)),
		}
		conn, err = netDialer.DialContext(ctx, tcpNetwork(options.Bind.OnlyV6), options.RemoteAddr.String())
	} else {
		conn, err = f.dialer.DialContext(ctx, N.NetworkTCP, M.SocksaddrFromNet(options.RemoteAddr).Unwrap())
	}
	if err != nil {
		return nil, err
	}
	if options.Purpose == platform.TCPConnectSTUNProbe {
		if tcpConn, isTCPConn := common.Cast[*net.TCPConn](conn); isTCPConn {
			_ = tcpConn.SetLinger(0)
		}
	}
	_, localIsTCP := conn.LocalAddr().(*net.TCPAddr)
	_, remoteIsTCP := conn.RemoteAddr().(*net.TCPAddr)
	if localIsTCP && remoteIsTCP {
		return conn, nil
	}
	// The host ABI only encodes IP socket addresses.
	return &streamConn{Conn: conn, remoteAddr: options.RemoteAddr}, nil
}

func (f *socketFactory) BindUDP(ctx context.Context, options platform.UDPBindOptions) (net.PacketConn, error) {
	err := checkSocketContext(options.Context, options.BindDevice)
	if err != nil {
		return nil, err
	}
	listenControl := reuseControl(options.ReuseAddr, options.ReusePort)
	switch options.Purpose {
	case platform.UDPBindPortBoundListener, platform.UDPBindPortForward, platform.UDPBindPortLease:
	case platform.UDPBindHolePunchControl, platform.UDPBindHolePunchCandidate, platform.UDPBindDirect, platform.UDPBindSTUNProbe:
		if f.control == nil {
			if udpNeedsBind(options) {
				return nil, E.New("binding a local UDP address is not supported with detour")
			}
			var packetConn net.PacketConn
			packetConn, err = f.dialer.ListenPacket(ctx, M.Socksaddr{Addr: unspecifiedAddress(options.Context.IPVersion, options.OnlyV6)})
			if err != nil {
				return nil, err
			}
			return &datagramConn{PacketConn: packetConn}, nil
		}
		listenControl = control.Append(f.control, listenControl)
	default:
		return nil, E.New("unsupported UDP bind purpose: ", uint8(options.Purpose))
	}
	var localAddress string
	if options.LocalAddr != nil {
		localAddress = options.LocalAddr.String()
	}
	listenConfig := net.ListenConfig{Control: listenControl}
	return listenConfig.ListenPacket(ctx, udpNetwork(options), localAddress)
}

func (f *socketFactory) ListenTCP(ctx context.Context, options platform.TCPListenOptions) (net.Listener, error) {
	err := checkSocketContext(options.Bind.Context, options.Bind.BindDevice)
	if err != nil {
		return nil, err
	}
	listenControl := reuseControl(options.Bind.ReuseAddr == nil || *options.Bind.ReuseAddr, options.Bind.ReusePort)
	switch options.Purpose {
	case platform.TCPListenDirect, platform.TCPListenManual, platform.TCPListenPortLease:
	case platform.TCPListenHolePunch:
		if f.control == nil {
			return nil, E.New("TCP hole punching is not supported with detour")
		}
		listenControl = control.Append(f.control, listenControl)
	default:
		return nil, E.New("unsupported TCP listen purpose: ", uint8(options.Purpose))
	}
	var localAddress string
	if options.Bind.LocalAddr != nil {
		localAddress = options.Bind.LocalAddr.String()
	}
	listenConfig := net.ListenConfig{Control: listenControl}
	return listenConfig.Listen(ctx, tcpNetwork(options.Bind.OnlyV6), localAddress)
}

// LocalAddrForRemote reports the local address an underlay socket uses for a
// peer, which must not be the address of a sing-box TUN.
func (f *socketFactory) LocalAddrForRemote(ctx context.Context, remote *net.UDPAddr, socketContext platform.SocketContext) (net.Addr, error) {
	if f.control == nil {
		return netstd.ConnectorEnvironment{}.LocalAddrForRemote(ctx, remote, socketContext)
	}
	err := checkSocketContext(socketContext, nil)
	if err != nil {
		return nil, err
	}
	network := N.NetworkUDP + "6"
	if remote.IP.To4() != nil {
		network = N.NetworkUDP + "4"
	}
	conn, err := (&net.Dialer{Control: f.control}).DialContext(ctx, network, remote.String())
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	return conn.LocalAddr(), nil
}

func checkSocketContext(socketContext platform.SocketContext, bindDevice *string) error {
	if socketContext.SocketMark != nil || socketContext.NetNS != nil || bindDevice != nil {
		return E.New("socket mark, network namespace and bind device are configured by the dial fields")
	}
	return nil
}

func tcpNeedsBind(options platform.TCPBindOptions) bool {
	return options.ReusePort || options.LocalAddr != nil && (options.LocalAddr.Port != 0 || len(options.LocalAddr.IP) != 0 && !options.LocalAddr.IP.IsUnspecified())
}

func udpNeedsBind(options platform.UDPBindOptions) bool {
	return options.ReuseAddr || options.ReusePort || options.LocalAddr != nil && (options.LocalAddr.Port != 0 || len(options.LocalAddr.IP) != 0 && !options.LocalAddr.IP.IsUnspecified())
}

func reuseControl(reuseAddr bool, reusePort bool) control.Func {
	if reusePort {
		return control.ReuseAddr()
	} else if reuseAddr {
		return control.ReuseAddrOnly()
	}
	return nil
}

func tcpNetwork(onlyV6 bool) string {
	if onlyV6 {
		return N.NetworkTCP + "6"
	}
	return N.NetworkTCP
}

func udpNetwork(options platform.UDPBindOptions) string {
	if options.LocalAddr != nil && options.LocalAddr.IP.To4() != nil {
		return N.NetworkUDP + "4"
	} else if options.OnlyV6 {
		return N.NetworkUDP + "6"
	} else if options.LocalAddr == nil || len(options.LocalAddr.IP) == 0 {
		if options.Context.IPVersion == platform.IPVersionV4 {
			return N.NetworkUDP + "4"
		}
	}
	return N.NetworkUDP
}

func unspecifiedAddress(version platform.IPVersion, onlyV6 bool) netip.Addr {
	if version == platform.IPVersionV6 || onlyV6 {
		return netip.IPv6Unspecified()
	}
	return netip.IPv4Unspecified()
}

// streamConn and datagramConn report IP socket addresses for connections
// opened through a detour outbound.
type streamConn struct {
	net.Conn
	remoteAddr *net.TCPAddr
}

func (c *streamConn) LocalAddr() net.Addr {
	return tcpAddrFrom(c.Conn.LocalAddr())
}

func (c *streamConn) RemoteAddr() net.Addr {
	return c.remoteAddr
}

func (c *streamConn) Upstream() any {
	return c.Conn
}

type datagramConn struct {
	net.PacketConn
}

func (c *datagramConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, addr, err := c.PacketConn.ReadFrom(p)
	if err != nil {
		return n, nil, err
	}
	return n, M.SocksaddrFromNet(addr).Unwrap().UDPAddr(), nil
}

func (c *datagramConn) LocalAddr() net.Addr {
	address := M.SocksaddrFromNet(c.PacketConn.LocalAddr()).Unwrap()
	if !address.Addr.IsValid() {
		address.Addr = netip.IPv4Unspecified()
	}
	return address.UDPAddr()
}

func (c *datagramConn) Upstream() any {
	return c.PacketConn
}

func tcpAddrFrom(addr net.Addr) *net.TCPAddr {
	address := M.SocksaddrFromNet(addr).Unwrap()
	if !address.Addr.IsValid() {
		address.Addr = netip.IPv4Unspecified()
	}
	return address.TCPAddr()
}

// dnsResolver resolves peer, STUN and discovery names through the sing-box
// DNS router.
type dnsResolver struct {
	router  adapter.DNSRouter
	options adapter.DNSQueryOptions
}

func (r *dnsResolver) LookupIP(ctx context.Context, query platform.DNSQuery) ([]netip.Addr, error) {
	if address, err := netip.ParseAddr(query.Host); err == nil {
		return []netip.Addr{address.Unmap()}, nil
	}
	options := r.options
	switch query.IPVersion {
	case 4:
		options.Strategy = C.DomainStrategyIPv4Only
	case 6:
		options.Strategy = C.DomainStrategyIPv6Only
	}
	return r.router.Lookup(ctx, query.Host, options)
}

func (r *dnsResolver) LookupTXT(ctx context.Context, query platform.DNSQuery) (string, error) {
	answers, err := r.exchange(ctx, query.Host, mDNS.TypeTXT)
	if err != nil {
		return "", err
	}
	for _, answer := range answers {
		if record, isTXT := answer.(*mDNS.TXT); isTXT {
			return strings.Join(record.Txt, ""), nil
		}
	}
	return "", E.New("DNS TXT query for ", query.Host, " returned no records")
}

func (r *dnsResolver) LookupSRV(ctx context.Context, query platform.DNSQuery) ([]*net.SRV, error) {
	answers, err := r.exchange(ctx, query.Host, mDNS.TypeSRV)
	if err != nil {
		return nil, err
	}
	var records []*net.SRV
	for _, answer := range answers {
		if record, isSRV := answer.(*mDNS.SRV); isSRV {
			records = append(records, &net.SRV{
				Target:   record.Target,
				Port:     record.Port,
				Priority: record.Priority,
				Weight:   record.Weight,
			})
		}
	}
	if len(records) == 0 {
		return nil, E.New("DNS SRV query for ", query.Host, " returned no records")
	}
	return records, nil
}

func (r *dnsResolver) exchange(ctx context.Context, host string, queryType uint16) ([]mDNS.RR, error) {
	message := new(mDNS.Msg)
	message.SetQuestion(mDNS.Fqdn(host), queryType)
	response, err := r.router.Exchange(ctx, message, r.options)
	if err != nil {
		return nil, err
	}
	if response.Rcode != mDNS.RcodeSuccess {
		return nil, E.New("DNS ", mDNS.TypeToString[queryType], " query for ", host, ": ", mDNS.RcodeToString[response.Rcode])
	}
	return response.Answer, nil
}

// logWriter forwards the core log, which arrives as complete lines.
type logWriter struct {
	logger log.ContextLogger
}

func (w logWriter) Write(content []byte) (int, error) {
	for line := range strings.SplitSeq(strings.TrimRight(string(content), "\r\n"), "\n") {
		if line != "" {
			w.logger.Debug(line)
		}
	}
	return len(content), nil
}
