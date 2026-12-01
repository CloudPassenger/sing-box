package shadowquic

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/common/pipe"

	quic "github.com/metacubex/jls-quic-go"
)

const (
	packetInputQueueSize = 128
	// Unknown datagrams may arrive before their control mapping: keep a few
	// around briefly instead of dropping them or waiting per packet.
	pendingDatagramLimit = 32
	pendingDatagramTTL   = time.Second
	// A uni stream whose id is not mapped yet waits this long for the control
	// stream to catch up.
	pendingStreamTTL = 2 * time.Second
	// Bound the number of concurrent uni stream readers per QUIC connection.
	packetStreamLimit = 64

	maxPacketPayloadSize = 0xffff
)

var (
	_ N.PacketConn    = (*packetAssociation)(nil)
	_ N.FrontHeadroom = (*packetAssociation)(nil)

	errRelayDuplicateRecvID = errors.New("shadowquic: duplicate UDP context id")
	errRelayIDExhausted     = errors.New("shadowquic: UDP context id exhausted")
	errRelayPacketTooLarge  = errors.New("shadowquic: UDP packet too large")
)

type relayRecvTarget struct {
	assoc *packetAssociation
	addr  M.Socksaddr
}

type relayPendingDatagram struct {
	id       uint16
	data     []byte
	received time.Time
}

type relayReceivedPacket struct {
	addr M.Socksaddr
	data []byte
}

// packetRelay owns the per-QUIC-connection UDP state shared by every
// association: receive id mapping, send id allocation and the receive loops.
type packetRelay struct {
	conn *quic.Conn

	mu          sync.Mutex
	recvIDs     map[uint16]relayRecvTarget
	pending     []relayPendingDatagram
	recvChanged chan struct{}
	sendIDs     map[uint16]struct{}
	nextSendID  uint16
	streams     int
}

func newPacketRelay(conn *quic.Conn) *packetRelay {
	r := &packetRelay{
		conn:    conn,
		recvIDs: make(map[uint16]relayRecvTarget),
		sendIDs: make(map[uint16]struct{}),
	}
	go r.loopDatagrams()
	go r.loopUniStreams()
	return r
}

// loopDatagrams only exits on connection end or when datagrams are not
// negotiated; it must not tear down streams or the TCP side.
func (r *packetRelay) loopDatagrams() {
	ctx := r.conn.Context()
	for {
		datagram, err := r.conn.ReceiveDatagram(ctx)
		if err != nil {
			return
		}
		if len(datagram) < 2 {
			continue
		}
		r.handleDatagram(datagram)
	}
}

func (r *packetRelay) handleDatagram(datagram []byte) {
	id := binary.BigEndian.Uint16(datagram)
	data := datagram[2:]
	r.mu.Lock()
	target, ok := r.recvIDs[id]
	if !ok {
		now := time.Now()
		r.prunePendingLocked(now)
		if len(r.pending) < pendingDatagramLimit {
			r.pending = append(r.pending, relayPendingDatagram{id: id, data: data, received: now})
		}
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	if !target.assoc.overStream {
		target.assoc.deliver(target.addr, data)
	}
}

func (r *packetRelay) loopUniStreams() {
	ctx := r.conn.Context()
	for {
		stream, err := r.conn.AcceptUniStream(ctx)
		if err != nil {
			return
		}
		r.mu.Lock()
		if r.streams >= packetStreamLimit {
			r.mu.Unlock()
			stream.CancelRead(0)
			continue
		}
		r.streams++
		r.mu.Unlock()
		go r.handleUniStream(stream)
	}
}

func (r *packetRelay) handleUniStream(stream *quic.ReceiveStream) {
	defer func() {
		stream.CancelRead(0)
		r.mu.Lock()
		r.streams--
		r.mu.Unlock()
	}()
	var header [2]byte
	_ = stream.SetReadDeadline(time.Now().Add(pendingStreamTTL))
	if _, err := io.ReadFull(stream, header[:]); err != nil {
		return
	}
	_ = stream.SetReadDeadline(time.Time{})
	target, ok := r.waitRecv(binary.BigEndian.Uint16(header[:]))
	if !ok || !target.assoc.overStream {
		return
	}
	stop := context.AfterFunc(target.assoc.ctx, func() { stream.CancelRead(0) })
	defer stop()
	for {
		if target.assoc.ctx.Err() != nil {
			return
		}
		if _, err := io.ReadFull(stream, header[:]); err != nil {
			return
		}
		size := int(binary.BigEndian.Uint16(header[:]))
		data := make([]byte, size)
		if size > 0 {
			if _, err := io.ReadFull(stream, data); err != nil {
				return
			}
		}
		target.assoc.deliver(target.addr, data)
	}
}

func (r *packetRelay) waitRecv(id uint16) (relayRecvTarget, bool) {
	timer := time.NewTimer(pendingStreamTTL)
	defer timer.Stop()
	for {
		r.mu.Lock()
		target, ok := r.recvIDs[id]
		if ok {
			r.mu.Unlock()
			return target, true
		}
		changed := r.recvChanged
		if changed == nil {
			changed = make(chan struct{})
			r.recvChanged = changed
		}
		r.mu.Unlock()
		select {
		case <-changed:
		case <-timer.C:
			return relayRecvTarget{}, false
		case <-r.conn.Context().Done():
			return relayRecvTarget{}, false
		}
	}
}

func (r *packetRelay) prunePendingLocked(now time.Time) {
	kept := r.pending[:0]
	for _, packet := range r.pending {
		if now.Sub(packet.received) <= pendingDatagramTTL {
			kept = append(kept, packet)
		}
	}
	clear(r.pending[len(kept):])
	r.pending = kept
}

func (r *packetRelay) registerRecv(assoc *packetAssociation, id uint16, addr M.Socksaddr) error {
	now := time.Now()
	r.mu.Lock()
	if assoc.ctx.Err() != nil {
		r.mu.Unlock()
		return net.ErrClosed
	}
	if target, exists := r.recvIDs[id]; exists && target.assoc.ctx.Err() == nil {
		r.mu.Unlock()
		if target.assoc == assoc && target.addr == addr {
			return nil
		}
		return errRelayDuplicateRecvID
	}
	r.recvIDs[id] = relayRecvTarget{assoc: assoc, addr: addr}
	assoc.recvIDs = append(assoc.recvIDs, id)

	var ready [pendingDatagramLimit][]byte
	var readyCount int
	kept := r.pending[:0]
	for _, packet := range r.pending {
		if now.Sub(packet.received) > pendingDatagramTTL {
			continue
		}
		if packet.id == id {
			if assoc.overStream {
				continue
			}
			ready[readyCount] = packet.data
			readyCount++
			continue
		}
		kept = append(kept, packet)
	}
	clear(r.pending[len(kept):])
	r.pending = kept
	if r.recvChanged != nil {
		close(r.recvChanged)
		r.recvChanged = nil
	}
	r.mu.Unlock()

	for _, data := range ready[:readyCount] {
		assoc.deliver(addr, data)
	}
	return nil
}

func (r *packetRelay) allocateSendID() (uint16, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sendIDs) >= 1<<16 {
		return 0, errRelayIDExhausted
	}
	for {
		r.nextSendID++
		if _, used := r.sendIDs[r.nextSendID]; !used {
			r.sendIDs[r.nextSendID] = struct{}{}
			return r.nextSendID, nil
		}
	}
}

func (r *packetRelay) releaseSendIDs(ids map[M.Socksaddr]uint16) {
	if len(ids) == 0 {
		return
	}
	r.mu.Lock()
	for _, id := range ids {
		delete(r.sendIDs, id)
	}
	r.mu.Unlock()
}

func (r *packetRelay) removeRecv(assoc *packetAssociation) {
	r.mu.Lock()
	for _, id := range assoc.recvIDs {
		if r.recvIDs[id].assoc == assoc {
			delete(r.recvIDs, id)
		}
	}
	r.mu.Unlock()
}

// associate consumes the control stream of one UDP association. The request
// preamble is already consumed by the caller, so entries start immediately.
// route is started once, after the first valid target, and runs concurrently
// so this loop keeps registering the ids of later destinations.
func (r *packetRelay) associate(stream *quic.Stream, overStream bool, route func(N.PacketConn, M.Socksaddr)) {
	assoc := &packetAssociation{
		relay:         r,
		control:       stream,
		overStream:    overStream,
		input:         make(chan relayReceivedPacket, packetInputQueueSize),
		readDeadline:  pipe.MakeDeadline(),
		writeDeadline: pipe.MakeDeadline(),
		sendIDs:       make(map[M.Socksaddr]uint16),
	}
	if overStream {
		assoc.sendStreams = make(map[M.Socksaddr]*quic.SendStream)
	}
	assoc.ctx, assoc.cancel = context.WithCancel(r.conn.Context())
	defer assoc.Close()

	var header [2]byte
	routed := false
	for {
		if !routed {
			_ = stream.SetReadDeadline(time.Now().Add(C.TCPTimeout))
		}
		addr, err := addressSerializer.ReadAddrPort(stream)
		if err != nil {
			return
		}
		if !addr.IsValid() || addr.Port == 0 {
			return
		}
		if _, err = io.ReadFull(stream, header[:]); err != nil {
			return
		}
		if err = r.registerRecv(assoc, binary.BigEndian.Uint16(header[:]), addr); err != nil {
			return
		}
		if !routed {
			_ = stream.SetReadDeadline(time.Time{})
			routed = true
			go route(assoc, addr)
		}
	}
}

type packetAssociation struct {
	relay      *packetRelay
	ctx        context.Context
	cancel     context.CancelFunc
	control    *quic.Stream
	overStream bool

	input         chan relayReceivedPacket
	closeOnce     sync.Once
	readDeadline  pipe.Deadline
	writeDeadline pipe.Deadline

	recvIDs []uint16 // Guarded by relay.mu.

	writes      sync.Mutex
	access      sync.Mutex
	sendIDs     map[M.Socksaddr]uint16
	sendStreams map[M.Socksaddr]*quic.SendStream
	writeBy     time.Time
}

func (a *packetAssociation) deliver(addr M.Socksaddr, data []byte) {
	if a.ctx.Err() != nil {
		return
	}
	select {
	case a.input <- relayReceivedPacket{addr: addr, data: data}:
	case <-a.ctx.Done():
	default:
	}
}

func (a *packetAssociation) ReadPacket(buffer *buf.Buffer) (M.Socksaddr, error) {
	select {
	case packet := <-a.input:
		if len(packet.data) > buffer.FreeLen() {
			return M.Socksaddr{}, io.ErrShortBuffer
		}
		_, err := buffer.Write(packet.data)
		return packet.addr, err
	case <-a.ctx.Done():
		return M.Socksaddr{}, io.ErrClosedPipe
	case <-a.readDeadline.Wait():
		return M.Socksaddr{}, os.ErrDeadlineExceeded
	}
}

func (a *packetAssociation) FrontHeadroom() int {
	if a.overStream {
		return 4
	}
	return 2
}

func (a *packetAssociation) WritePacket(buffer *buf.Buffer, destination M.Socksaddr) error {
	defer buffer.Release()
	if buffer.Len() > maxPacketPayloadSize {
		return errRelayPacketTooLarge
	}
	a.writes.Lock()
	defer a.writes.Unlock()
	select {
	case <-a.ctx.Done():
		return net.ErrClosed
	case <-a.writeDeadline.Wait():
		return os.ErrDeadlineExceeded
	default:
	}

	id, created, err := a.localSendID(destination)
	if err != nil {
		return err
	}
	if created {
		if err = a.writeControl(id, destination); err != nil {
			_ = a.Close()
			return err
		}
	}
	if a.overStream {
		return a.writeStreamFrame(id, destination, buffer)
	}
	return a.writeDatagram(id, buffer)
}

func (a *packetAssociation) localSendID(destination M.Socksaddr) (uint16, bool, error) {
	a.access.Lock()
	defer a.access.Unlock()
	if a.ctx.Err() != nil {
		return 0, false, net.ErrClosed
	}
	if id, exists := a.sendIDs[destination]; exists {
		return id, false, nil
	}
	id, err := a.relay.allocateSendID()
	if err != nil {
		return 0, false, err
	}
	a.sendIDs[destination] = id
	return id, true, nil
}

func (a *packetAssociation) writeControl(id uint16, destination M.Socksaddr) error {
	request := buf.NewSize(addressSerializer.AddrPortLen(destination) + 2)
	defer request.Release()
	err := addressSerializer.WriteAddrPort(request, destination)
	if err != nil {
		return err
	}
	err = binary.Write(request, binary.BigEndian, id)
	if err != nil {
		return err
	}
	_, err = a.control.Write(request.Bytes())
	return err
}

func (a *packetAssociation) writeDatagram(id uint16, buffer *buf.Buffer) error {
	if buffer.Start() >= 2 {
		binary.BigEndian.PutUint16(buffer.ExtendHeader(2), id)
		return a.relay.conn.SendDatagram(buffer.Bytes())
	}
	packet := buf.NewSize(buffer.Len() + 2)
	defer packet.Release()
	binary.BigEndian.PutUint16(packet.Extend(2), id)
	_, _ = packet.Write(buffer.Bytes())
	return a.relay.conn.SendDatagram(packet.Bytes())
}

func (a *packetAssociation) writeStreamFrame(id uint16, destination M.Socksaddr, buffer *buf.Buffer) error {
	a.access.Lock()
	if a.ctx.Err() != nil {
		a.access.Unlock()
		return net.ErrClosed
	}
	stream, exists := a.sendStreams[destination]
	if !exists {
		var err error
		stream, err = a.relay.conn.OpenUniStream()
		if err != nil {
			a.access.Unlock()
			return err
		}
		_ = stream.SetWriteDeadline(a.writeBy)
		a.sendStreams[destination] = stream
	}
	a.access.Unlock()

	headerLen := 2
	if !exists {
		headerLen = 4
	}
	size := uint16(buffer.Len())
	var err error
	if buffer.Start() >= headerLen {
		putPacketHeader(buffer.ExtendHeader(headerLen), id, size)
		_, err = stream.Write(buffer.Bytes())
	} else {
		var header [4]byte
		putPacketHeader(header[:headerLen], id, size)
		if _, err = stream.Write(header[:headerLen]); err == nil {
			_, err = stream.Write(buffer.Bytes())
		}
	}
	if err != nil {
		a.dropStream(destination, stream)
		stream.CancelWrite(0)
	}
	return err
}

func putPacketHeader(header []byte, id uint16, size uint16) {
	if len(header) == 4 {
		binary.BigEndian.PutUint16(header, id)
	}
	binary.BigEndian.PutUint16(header[len(header)-2:], size)
}

func (a *packetAssociation) dropStream(destination M.Socksaddr, stream *quic.SendStream) {
	a.access.Lock()
	if a.sendStreams[destination] == stream {
		delete(a.sendStreams, destination)
	}
	a.access.Unlock()
}

func (a *packetAssociation) Close() error {
	a.closeOnce.Do(func() {
		a.cancel()
		a.control.CancelRead(0)
		a.control.CancelWrite(0)

		a.access.Lock()
		streams, ids := a.sendStreams, a.sendIDs
		a.sendStreams = nil
		a.sendIDs = nil
		a.access.Unlock()

		for _, stream := range streams {
			stream.CancelWrite(0)
		}
		a.relay.releaseSendIDs(ids)
		a.relay.removeRecv(a)
	})
	return nil
}

func (a *packetAssociation) LocalAddr() net.Addr {
	return a.relay.conn.LocalAddr()
}

func (a *packetAssociation) SetDeadline(t time.Time) error {
	_ = a.SetReadDeadline(t)
	return a.SetWriteDeadline(t)
}

func (a *packetAssociation) SetReadDeadline(t time.Time) error {
	a.readDeadline.Set(t)
	return nil
}

func (a *packetAssociation) SetWriteDeadline(t time.Time) error {
	a.writeDeadline.Set(t)
	a.access.Lock()
	a.writeBy = t
	_ = a.control.SetWriteDeadline(t)
	for _, stream := range a.sendStreams {
		_ = stream.SetWriteDeadline(t)
	}
	a.access.Unlock()
	return nil
}
