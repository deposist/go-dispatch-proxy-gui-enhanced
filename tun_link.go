package main

import (
	"context"
	"io"
	"sync"

	"golang.zx2c4.com/wireguard/tun"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
)

const defaultOutQueueLen = 1 << 10

// tunEndpoint adapts a wireguard tun.Device to a stack.LinkEndpoint.
//
// The channel.Endpoint provides the outbound queue and the LinkEndpoint
// plumbing. Two goroutines pump packets: dispatchLoop reads raw IP packets
// from the TUN and injects them into the stack; outboundLoop drains packets
// written by the stack and sends them to the TUN device.
type tunEndpoint struct {
	*channel.Endpoint

	dev tun.Device
	mtu uint32

	once sync.Once
	wg   sync.WaitGroup

	rSizes []int
	rBuffs [][]byte
	wBuffs [][]byte
	rMu    sync.Mutex
	wMu    sync.Mutex
}

func newTunEndpoint(dev tun.Device, mtu uint32) *tunEndpoint {
	return &tunEndpoint{
		Endpoint: channel.New(defaultOutQueueLen, mtu, ""),
		dev:      dev,
		mtu:      mtu,
		rSizes:   make([]int, 1),
		rBuffs:   make([][]byte, 1),
		wBuffs:   make([][]byte, 1),
	}
}

func (e *tunEndpoint) Attach(dispatcher stack.NetworkDispatcher) {
	e.Endpoint.Attach(dispatcher)
	e.once.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		e.wg.Add(2)
		go func() {
			e.dispatchLoop(cancel)
			e.wg.Done()
		}()
		go func() {
			e.outboundLoop(ctx)
			e.wg.Done()
		}()
	})
}

func (e *tunEndpoint) Wait() {
	e.wg.Wait()
}

func (e *tunEndpoint) read(p []byte) (int, error) {
	e.rMu.Lock()
	defer e.rMu.Unlock()
	e.rBuffs[0] = p
	n, err := e.dev.Read(e.rBuffs, e.rSizes, 0)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, io.EOF
	}
	return e.rSizes[0], nil
}

func (e *tunEndpoint) write(p []byte) (int, error) {
	e.wMu.Lock()
	defer e.wMu.Unlock()
	e.wBuffs[0] = p
	return e.dev.Write(e.wBuffs, 0)
}

func (e *tunEndpoint) dispatchLoop(cancel context.CancelFunc) {
	defer cancel()
	mtu := int(e.mtu)
	for {
		data := make([]byte, mtu)
		n, err := e.read(data)
		if err != nil {
			return
		}
		if n == 0 || n > mtu {
			continue
		}
		if !e.IsAttached() {
			continue
		}

		pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{
			Payload: buffer.MakeWithData(data[:n]),
		})

		switch header.IPVersion(data[:n]) {
		case header.IPv4Version:
			e.InjectInbound(header.IPv4ProtocolNumber, pkt)
		case header.IPv6Version:
			e.InjectInbound(header.IPv6ProtocolNumber, pkt)
		}
		pkt.DecRef()
	}
}

func (e *tunEndpoint) outboundLoop(ctx context.Context) {
	for {
		pkt := e.ReadContext(ctx)
		if pkt == nil {
			return
		}
		e.writePacket(pkt)
	}
}

func (e *tunEndpoint) writePacket(pkt *stack.PacketBuffer) tcpip.Error {
	defer pkt.DecRef()

	buf := pkt.ToBuffer()
	defer buf.Release()

	if _, err := e.write(buf.Flatten()); err != nil {
		return &tcpip.ErrInvalidEndpointState{}
	}
	return nil
}
