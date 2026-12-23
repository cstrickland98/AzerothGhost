package client

import (
	"bytes"
	"encoding/binary"
	"net"
	"slices"
	"testing"
	"testing/synctest"
)

type orderedPacketConn struct {
	net.Conn
	writes bytes.Buffer
}

func (c *orderedPacketConn) Write(p []byte) (int, error) {
	return c.writes.Write(p)
}

func TestPacketWriteOrder(t *testing.T) {
	for _, mode := range []string{"regular", "unencrypted"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &orderedPacketConn{}
				w := &WorldClient{conn: c}
				send := w.sendPacket
				if mode == "unencrypted" {
					send = w.sendPacketUnencrypted
				}
				const first, second = uint16(0x391), uint16(0x108)
				var attempts, recorded []uint16
				release := make(chan struct{})
				w.OnPacketSend = func(op uint16, data []byte) {
					// Existing hooks may take sendMu. Keep them reentrant.
					if w.IsStopped() {
						t.Error("unexpected disconnect")
					}
					attempts = append(attempts, op)
					if op == first {
						<-release
					}
				}
				w.OnPacketWrite = func(op uint16, data []byte) {
					if w.sendMu.TryLock() {
						w.sendMu.Unlock()
						t.Error("recorder ran outside the socket lock")
					}
					if len(data) != 1 || data[0] != byte(op) {
						t.Error("recorder payload mismatch")
					}
					recorded = append(recorded, op)
				}
				done := make(chan error, 1)
				go func() { done <- send(first, []byte{0x91}) }()
				synctest.Wait()
				if err := send(second, []byte{0x08}); err != nil {
					t.Error(err)
				}
				close(release)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				var wire []uint16
				for c.writes.Len() > 0 {
					frame := c.writes.Next(7)
					if len(frame) != 7 || binary.BigEndian.Uint16(frame) != 5 || frame[6] != frame[2] {
						t.Fatalf("invalid packet %x", frame)
					}
					wire = append(wire, binary.LittleEndian.Uint16(frame[2:]))
				}
				if !slices.Equal(attempts, []uint16{first, second}) ||
					!slices.Equal(wire, []uint16{second, first}) || !slices.Equal(recorded, wire) {
					t.Fatalf("attempts %x, recorded %x, socket %x", attempts, recorded, wire)
				}
			})
		})
	}
}
