//go:build with_easytier && with_gvisor

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-tun"
	"github.com/sagernet/sing-tun/gtcpip/header"
	"github.com/sagernet/sing/common/json/badoption"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/stretchr/testify/require"
)

var (
	easyTierServerAddresses = []netip.Prefix{netip.MustParsePrefix("10.144.77.1/24"), netip.MustParsePrefix("fd00:77::1/64")}
	easyTierClientAddresses = []netip.Prefix{netip.MustParsePrefix("10.144.77.2/24"), netip.MustParsePrefix("fd00:77::2/64")}
)

func TestEasyTierEndpoint(t *testing.T) {
	listener := fmt.Sprintf("tcp://127.0.0.1:%d", reserveOpenVPNTCPPort(t))
	// No public STUN servers, the test stays on loopback.
	noServers := badoption.Listable[string]{}
	endpointOptions := func(addresses []netip.Prefix) *option.EasyTierEndpointOptions {
		return &option.EasyTierEndpointOptions{
			NetworkName:    "sing-box-test",
			NetworkSecret:  "secret",
			Address:        addresses,
			STUNServers:    &noServers,
			STUNServersV6:  &noServers,
			TCPSTUNServers: &noServers,
		}
	}
	serverOptions := endpointOptions(easyTierServerAddresses)
	serverOptions.Hostname = "server"
	serverOptions.Listeners = []string{listener}
	clientOptions := endpointOptions(easyTierClientAddresses)
	clientOptions.Hostname = "client"
	clientOptions.Peers = []string{listener}
	instance := startInstance(t, option.Options{
		Endpoints: []option.Endpoint{
			{Type: C.TypeEasyTier, Tag: "server", Options: serverOptions},
			{Type: C.TypeEasyTier, Tag: "client", Options: clientOptions},
		},
		Outbounds: []option.Outbound{{Type: C.TypeDirect, Tag: "direct"}},
		Route:     &option.RouteOptions{Final: "direct"},
	})
	server, loaded := instance.Endpoint().Get("server")
	require.True(t, loaded)
	client, loaded := instance.Endpoint().Get("client")
	require.True(t, loaded)

	// Connections to the server's virtual addresses reach its loopback address.
	for i, loopback := range []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.IPv6Loopback()} {
		destination := easyTierServerAddresses[i].Addr()
		t.Run(destination.String(), func(t *testing.T) {
			testEasyTierTCP(t, client, loopback, destination)
			testEasyTierUDP(t, client, loopback, destination)
		})
	}
	t.Run("return path", func(t *testing.T) {
		testEasyTierReturnPath(t, client, server)
	})
}

func testEasyTierTCP(t *testing.T, client adapter.Endpoint, loopback netip.Addr, destination netip.Addr) {
	tcpListener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: loopback.AsSlice()})
	require.NoError(t, err)
	defer tcpListener.Close()
	address := M.SocksaddrFrom(destination, uint16(tcpListener.Addr().(*net.TCPAddr).Port))
	var conn net.Conn
	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		conn, err = client.DialContext(ctx, "tcp", address)
		return err == nil
	}, 90*time.Second, 200*time.Millisecond, "dial over EasyTier")
	defer conn.Close()
	require.NoError(t, tcpListener.SetDeadline(time.Now().Add(10*time.Second)))
	serverConn, err := tcpListener.Accept()
	require.NoError(t, err)
	defer serverConn.Close()
	payload := bytes.Repeat([]byte("easytier"), 32*1024)
	for _, pair := range [][2]net.Conn{{conn, serverConn}, {serverConn, conn}} {
		require.NoError(t, pair[1].SetDeadline(time.Now().Add(20*time.Second)))
		writeErr := make(chan error, 1)
		go func() {
			_, err := pair[0].Write(payload)
			writeErr <- err
		}()
		received := make([]byte, len(payload))
		_, err = io.ReadFull(pair[1], received)
		require.NoError(t, err)
		require.Equal(t, payload, received)
		require.NoError(t, <-writeErr)
	}
}

func testEasyTierUDP(t *testing.T, client adapter.Endpoint, loopback netip.Addr, destination netip.Addr) {
	udpServer, err := net.ListenUDP("udp", &net.UDPAddr{IP: loopback.AsSlice()})
	require.NoError(t, err)
	defer udpServer.Close()
	require.NoError(t, udpServer.SetDeadline(time.Now().Add(10*time.Second)))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := client.DialContext(ctx, "udp", M.SocksaddrFrom(destination, uint16(udpServer.LocalAddr().(*net.UDPAddr).Port)))
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
	request := bytes.Repeat([]byte{0x65}, 1200)
	_, err = conn.Write(request)
	require.NoError(t, err)
	buffer := make([]byte, 65535)
	n, source, err := udpServer.ReadFromUDP(buffer)
	require.NoError(t, err)
	require.Equal(t, request, buffer[:n])
	_, err = udpServer.WriteToUDP(request, source)
	require.NoError(t, err)
	n, err = conn.Read(buffer)
	require.NoError(t, err)
	require.Equal(t, request, buffer[:n])
}

// testEasyTierReturnPath exchanges raw IP packets between two attached return
// paths, as L3 forwarding from a TUN inbound does.
func testEasyTierReturnPath(t *testing.T, client adapter.Endpoint, server adapter.Endpoint) {
	clientPort, serverPort := client.(tun.Port), server.(tun.Port)
	clientReturn := &easyTierPacketReturn{packets: make(chan []byte, 4)}
	serverReturn := &easyTierPacketReturn{packets: make(chan []byte, 4)}
	require.NoError(t, clientPort.AttachReturn(clientReturn))
	defer clientPort.DetachReturn(clientReturn)
	require.NoError(t, serverPort.AttachReturn(serverReturn))
	defer serverPort.DetachReturn(serverReturn)
	for i := range easyTierClientAddresses {
		clientAddress := netip.AddrPortFrom(easyTierClientAddresses[i].Addr(), 12000)
		serverAddress := netip.AddrPortFrom(easyTierServerAddresses[i].Addr(), 13000)
		request := newEasyTierUDPPacket(clientAddress, serverAddress, []byte("request"))
		require.NoError(t, clientPort.WritePackets([][]byte{request}))
		require.Equal(t, request, receiveEasyTierPacket(t, serverReturn))
		reply := newEasyTierUDPPacket(serverAddress, clientAddress, []byte("reply"))
		require.NoError(t, serverPort.WritePackets([][]byte{reply}))
		require.Equal(t, reply, receiveEasyTierPacket(t, clientReturn))
	}
}

func receiveEasyTierPacket(t *testing.T, returnPath *easyTierPacketReturn) []byte {
	select {
	case packet := <-returnPath.packets:
		return packet
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for returned packet")
		return nil
	}
}

// easyTierPacketReturn consumes the UDP test packets and passes everything
// else, such as late segments of the previous connections, to the device.
type easyTierPacketReturn struct {
	packets chan []byte
}

func (r *easyTierPacketReturn) ReturnHeadroom() int {
	return 0
}

func (r *easyTierPacketReturn) ReturnPackets(packets [][]byte) [][]byte {
	var unconsumed [][]byte
	for _, packet := range packets {
		var transport []byte
		switch header.IPVersion(packet) {
		case header.IPv4Version:
			if header.IPv4(packet).Protocol() == uint8(header.UDPProtocolNumber) {
				transport = header.IPv4(packet).Payload()
			}
		case header.IPv6Version:
			if header.IPv6(packet).TransportProtocol() == header.UDPProtocolNumber {
				transport = header.IPv6(packet).Payload()
			}
		}
		if len(transport) < header.UDPMinimumSize || header.UDP(transport).DestinationPort() < 12000 || header.UDP(transport).DestinationPort() > 13000 {
			unconsumed = append(unconsumed, packet)
			continue
		}
		select {
		case r.packets <- bytes.Clone(packet):
		default:
		}
	}
	return unconsumed
}

func newEasyTierUDPPacket(source netip.AddrPort, destination netip.AddrPort, payload []byte) []byte {
	if source.Addr().Is4() {
		return newOpenVPNDataPathUDPPacket(source, destination, payload)
	}
	packet := make([]byte, header.IPv6MinimumSize+header.UDPMinimumSize+len(payload))
	header.IPv6(packet).Encode(&header.IPv6Fields{
		PayloadLength:     uint16(header.UDPMinimumSize + len(payload)),
		TransportProtocol: header.UDPProtocolNumber,
		HopLimit:          64,
		SrcAddr:           source.Addr(),
		DstAddr:           destination.Addr(),
	})
	udpHeader := header.UDP(packet[header.IPv6MinimumSize:])
	udpHeader.Encode(&header.UDPFields{
		SrcPort: source.Port(),
		DstPort: destination.Port(),
		Length:  uint16(header.UDPMinimumSize + len(payload)),
	})
	copy(udpHeader.Payload(), payload)
	return packet
}
