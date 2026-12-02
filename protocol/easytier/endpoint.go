package easytier

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/endpoint"
	"github.com/sagernet/sing-box/common/dialer"
	"github.com/sagernet/sing-box/common/iponly"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	ovpntransport "github.com/sagernet/sing-box/transport/openvpn"
	"github.com/sagernet/sing-tun"
	"github.com/sagernet/sing/common"
	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/bufio"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"

	corehost "github.com/easytier/easytier/easytier-go"
	"github.com/easytier/easytier/easytier-go/platform"
)

var (
	_ adapter.OutboundWithPreferredRoutes = (*Endpoint)(nil)
	_ adapter.FlowOutbound                = (*Endpoint)(nil)
	_ dialer.PacketDialerWithDestination  = (*Endpoint)(nil)
	_ tun.Port                            = (*Endpoint)(nil)
	_ tun.Handler                         = (*Endpoint)(nil)
)

func RegisterEndpoint(registry *endpoint.Registry) {
	endpoint.Register[option.EasyTierEndpointOptions](registry, C.TypeEasyTier, NewEndpoint)
}

// Endpoint joins an EasyTier network through the embedded WASM core. The core
// exchanges raw IP packets with a packet device, which is either the internal
// network stack or a system TUN interface.
type Endpoint struct {
	endpoint.Adapter
	ctx       context.Context
	router    adapter.Router
	logger    log.ContextLogger
	dnsRouter adapter.DNSRouter
	addresses []netip.Prefix
	config    string
	services  platform.Services
	// The OpenVPN transport device is a generic raw IP packet device.
	device   ovpntransport.Device
	instance atomic.Pointer[corehost.Instance]
	cancel   context.CancelFunc
	done     chan struct{}
}

func NewEndpoint(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, options option.EasyTierEndpointOptions) (adapter.Endpoint, error) {
	addresses, err := parseAddresses(options.Address)
	if err != nil {
		return nil, err
	}
	mtu := options.MTU
	if mtu == 0 {
		mtu = DefaultMTU
	}
	config, err := buildConfig(options, addresses, mtu)
	if err != nil {
		return nil, err
	}
	outboundDialer, err := dialer.NewWithOptions(dialer.Options{
		Context:   ctx,
		Options:   options.DialerOptions,
		NewDialer: true,
	})
	if err != nil {
		return nil, err
	}
	sockets := &socketFactory{dialer: outboundDialer}
	if options.Detour == "" {
		defaultDialer, err := dialer.NewDefault(ctx, options.DialerOptions)
		if err != nil {
			return nil, err
		}
		sockets.control, _ = defaultDialer.UDPListenerControl()
	}
	networkManager := service.FromContext[adapter.NetworkManager](ctx)
	// The core always resolves its default STUN servers, so a missing domain
	// resolver falls back to the DNS rules instead of failing.
	queryOptions := adapter.DNSQueryOptions{DisableReverseMapping: true}
	if options.DomainResolver != nil && options.DomainResolver.Server != "" || networkManager.DefaultOptions().DomainResolver != "" {
		queryOptions, err = dialer.NewDNSQueryOptions(ctx, options.DomainResolver, true)
		if err != nil {
			return nil, err
		}
	}
	dnsRouter := service.FromContext[adapter.DNSRouter](ctx)
	ep := &Endpoint{
		Adapter:   endpoint.NewAdapterWithDialerOptions(C.TypeEasyTier, tag, []string{N.NetworkTCP, N.NetworkUDP, N.NetworkICMP}, options.DialerOptions),
		ctx:       ctx,
		router:    router,
		logger:    logger,
		dnsRouter: dnsRouter,
		addresses: addresses,
		config:    config,
		services: platform.Services{
			Sockets:     sockets,
			DNS:         &dnsResolver{router: dnsRouter, options: queryOptions},
			Environment: sockets,
		},
	}
	udpTimeout := C.UDPTimeout
	if options.UDPTimeout != 0 {
		udpTimeout = time.Duration(options.UDPTimeout)
	}
	var name string
	if options.System {
		name = options.Name
		if name == "" {
			name = tun.CalculateInterfaceName("easytier")
		}
	}
	ep.device, err = ovpntransport.NewDevice(ovpntransport.DeviceOptions{
		Context:         ctx,
		Logger:          logger,
		System:          options.System,
		Handler:         ep,
		UDPTimeout:      udpTimeout,
		ICMPTimeout:     C.ICMPTimeout,
		UDPMapping:      tun.NATMapping(options.UDPMapping),
		UDPFiltering:    tun.NATFiltering(options.UDPFiltering),
		UDPNATMax:       options.UDPNATMax,
		InterfaceFinder: networkManager.InterfaceFinder(),
		Name:            name,
		MTU:             mtu,
		Configuration: ovpntransport.Configuration{
			MTU:     mtu,
			Address: addresses,
		},
	})
	if err != nil {
		return nil, err
	}
	ep.device.SetPacketWriter(ep.writePacketBuffers)
	return ep, nil
}

func (e *Endpoint) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	switch stage {
	case adapter.StartStateInitialize:
		scope.Add(e.device.Close)
	case adapter.StartStateStart:
		return e.device.Start()
	case adapter.StartStatePostStart:
		// Compiling the embedded core takes seconds, and peers may need the
		// DNS router, so the core starts in the background.
		ctx, cancel := context.WithCancel(e.ctx)
		e.cancel = cancel
		e.done = make(chan struct{})
		go e.run(ctx)
		scope.Add(e.close)
	}
	return nil
}

func (e *Endpoint) close() error {
	e.cancel()
	<-e.done
	return nil
}

func (e *Endpoint) run(ctx context.Context) {
	defer close(e.done)
	host, err := corehost.New(ctx, corehost.Options{
		Platform:  e.services,
		LogWriter: logWriter{e.logger},
	})
	if err != nil {
		if ctx.Err() == nil {
			e.logger.Error(E.Cause(err, "create EasyTier host"))
		}
		return
	}
	defer closeWithTimeout(host.Close)
	instance, err := host.CreateInstanceTOML(ctx, e.Tag(), "", e.config)
	if err != nil {
		e.logger.Error(E.Cause(err, "create EasyTier instance"))
		return
	}
	defer closeWithTimeout(instance.Close)
	err = instance.Start(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.logger.Error(E.Cause(err, "start EasyTier instance"))
		}
		return
	}
	e.instance.Store(instance)
	defer e.instance.Store(nil)
	e.logger.Info("joined network as ", strings.Join(common.Map(e.addresses, netip.Prefix.String), ", "))
	for {
		packet, err := instance.ReceivePacket(ctx)
		if err != nil {
			if ctx.Err() == nil {
				e.logger.Error(E.Cause(err, "EasyTier instance stopped"))
			}
			return
		}
		e.writeInbound(packet)
	}
}

func closeWithTimeout(closer func(ctx context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), C.StopTimeout)
	defer cancel()
	_ = closer(ctx)
}

// writeInbound delivers a packet from the core to the return path of a
// forwarded flow or to the device.
func (e *Endpoint) writeInbound(packet []byte) {
	// The return path prepends its header into the headroom.
	packetBuffer := buf.NewSize(ovpntransport.PacketHeadroom + len(packet))
	packetBuffer.Resize(ovpntransport.PacketHeadroom, 0)
	common.Must1(packetBuffer.Write(packet))
	err := e.device.WriteInboundBuffers([]*buf.Buffer{packetBuffer})
	packetBuffer.Release()
	if err != nil {
		e.logger.Debug(E.Cause(err, "write packet to device"))
	}
}

// writePacketBuffers sends packets leaving the device to the core.
func (e *Endpoint) writePacketBuffers(packetBuffers []*buf.Buffer) error {
	defer buf.ReleaseMulti(packetBuffers)
	instance := e.instance.Load()
	if instance == nil {
		return nil
	}
	for _, packetBuffer := range packetBuffers {
		err := instance.SendPacket(e.ctx, packetBuffer.Bytes())
		if err != nil {
			return err
		}
	}
	return nil
}

func (e *Endpoint) WritePackets(packets [][]byte) error {
	instance := e.instance.Load()
	if instance == nil {
		return E.New("EasyTier is not ready yet")
	}
	for _, packet := range packets {
		err := instance.SendPacket(e.ctx, packet)
		if err != nil {
			return err
		}
	}
	return nil
}

func (e *Endpoint) PortAddresses() (netip.Addr, netip.Addr) {
	return e.device.PortAddresses()
}

func (e *Endpoint) PortMTU() uint32 {
	return e.device.PortMTU()
}

func (e *Endpoint) AttachReturn(returnPath tun.Return) error {
	return e.device.AttachReturn(returnPath)
}

func (e *Endpoint) DetachReturn(returnPath tun.Return) error {
	return e.device.DetachReturn(returnPath)
}

func (e *Endpoint) PreMatchFlow(network string, destination netip.Addr) adapter.PreMatchAction {
	return adapter.PreMatchFlow
}

func (e *Endpoint) JudgeFlow(network uint8, source netip.AddrPort, destination netip.AddrPort, firstPacket []byte) tun.FlowVerdict {
	if e.isLocalAddress(destination.Addr()) {
		return tun.FlowVerdict{Action: tun.ActionAccept}
	}
	return adapter.JudgeFlow(e.router, e.Tag(), e.Type(), network, source, destination, firstPacket)
}

func (e *Endpoint) NewDNSPacket(payload []byte, source M.Socksaddr, destination M.Socksaddr, writer N.PacketWriter) {
	ctx := log.ContextWithNewID(e.ctx)
	var metadata adapter.InboundContext
	metadata.Inbound = e.Tag()
	metadata.InboundType = e.Type()
	metadata.Network = N.NetworkUDP
	metadata.Source = source
	metadata.Destination = destination
	metadata.Protocol = C.ProtocolDNS
	e.logger.InfoContext(ctx, "inbound DNS packet from ", source)
	e.router.HijackDNSPacket(ctx, payload, writer, metadata)
}

// NewConnectionEx routes connections from peers; connections to this node are
// delivered to the loopback address.
func (e *Endpoint) NewConnectionEx(ctx context.Context, conn net.Conn, source M.Socksaddr, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	var metadata adapter.InboundContext
	metadata.Inbound = e.Tag()
	metadata.InboundType = e.Type()
	metadata.Source = source
	if e.isLocalAddress(destination.Addr) {
		metadata.OriginDestination = destination
		destination.Addr = loopbackAddressFor(destination.Addr)
	}
	metadata.Destination = destination
	e.logger.InfoContext(ctx, "inbound connection from ", source)
	e.logger.InfoContext(ctx, "inbound connection to ", metadata.Destination)
	e.router.RouteConnectionEx(ctx, conn, metadata, onClose)
}

func (e *Endpoint) NewPacketConnectionEx(ctx context.Context, conn N.PacketConn, source M.Socksaddr, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	var metadata adapter.InboundContext
	metadata.Inbound = e.Tag()
	metadata.InboundType = e.Type()
	metadata.Source = source
	if e.isLocalAddress(destination.Addr) {
		metadata.OriginDestination = destination
		destination.Addr = loopbackAddressFor(destination.Addr)
		conn = bufio.NewNATPacketConn(bufio.NewNetPacketConn(conn), metadata.OriginDestination, destination)
	}
	metadata.Destination = destination
	e.logger.InfoContext(ctx, "inbound packet connection from ", source)
	e.logger.InfoContext(ctx, "inbound packet connection to ", metadata.Destination)
	e.router.RoutePacketConnectionEx(ctx, conn, metadata, onClose)
}

func (e *Endpoint) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	switch network {
	case N.NetworkTCP:
		e.logger.InfoContext(ctx, "outbound connection to ", destination)
	case N.NetworkUDP:
		e.logger.InfoContext(ctx, "outbound packet connection to ", destination)
	}
	if e.instance.Load() == nil {
		return nil, E.New("EasyTier is not ready yet")
	}
	if destination.IsDomain() {
		destinationAddresses, err := e.dnsRouter.Lookup(ctx, destination.Fqdn, adapter.DNSQueryOptions{})
		if err != nil {
			return nil, err
		}
		return N.DialSerial(ctx, e.device, network, destination, destinationAddresses)
	}
	if !destination.Addr.IsValid() {
		return nil, E.New("invalid destination: ", destination)
	}
	return e.device.DialContext(ctx, network, destination)
}

func (e *Endpoint) ListenPacketWithDestination(ctx context.Context, destination M.Socksaddr) (net.PacketConn, netip.Addr, error) {
	e.logger.InfoContext(ctx, "outbound packet connection to ", destination)
	if e.instance.Load() == nil {
		return nil, netip.Addr{}, E.New("EasyTier is not ready yet")
	}
	if destination.IsDomain() {
		destinationAddresses, err := e.dnsRouter.Lookup(ctx, destination.Fqdn, adapter.DNSQueryOptions{})
		if err != nil {
			return nil, netip.Addr{}, err
		}
		packetConn, destinationAddress, err := N.ListenSerial(ctx, e.device, destination, destinationAddresses)
		if err != nil {
			return nil, netip.Addr{}, err
		}
		return iponly.NewPacketConn(e.logger, packetConn), destinationAddress, nil
	}
	packetConn, err := e.device.ListenPacket(ctx, destination)
	if err != nil {
		return nil, netip.Addr{}, err
	}
	if destination.IsIP() {
		return iponly.NewPacketConn(e.logger, packetConn), destination.Addr, nil
	}
	return iponly.NewPacketConn(e.logger, packetConn), netip.Addr{}, nil
}

func (e *Endpoint) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	packetConn, destinationAddress, err := e.ListenPacketWithDestination(ctx, destination)
	if err != nil {
		return nil, err
	}
	if destinationAddress.IsValid() && destination != M.SocksaddrFrom(destinationAddress, destination.Port) {
		return bufio.NewNATPacketConn(bufio.NewPacketConn(packetConn), M.SocksaddrFrom(destinationAddress, destination.Port), destination), nil
	}
	return packetConn, nil
}

func (e *Endpoint) PreferredDomain(metadata *adapter.InboundContext, domain string) bool {
	return false
}

// PreferredAddress matches the virtual networks of this node.
func (e *Endpoint) PreferredAddress(metadata *adapter.InboundContext, address netip.Addr) bool {
	if e.instance.Load() == nil || e.isLocalAddress(address) {
		return false
	}
	for _, prefix := range e.addresses {
		if prefix.Masked().Contains(address) {
			return true
		}
	}
	return false
}

func (e *Endpoint) isLocalAddress(address netip.Addr) bool {
	for _, prefix := range e.addresses {
		if prefix.Addr() == address {
			return true
		}
	}
	return false
}

func loopbackAddressFor(address netip.Addr) netip.Addr {
	if address.Is4() {
		return netip.AddrFrom4([4]uint8{127, 0, 0, 1})
	}
	return netip.IPv6Loopback()
}
