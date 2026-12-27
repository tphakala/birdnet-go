package inference

import (
	"encoding/binary"
	"io"
	"math"
	"net"
	"path/filepath"
	"testing"
	"time"
)

// Run without the native ORT library in Forgejo, including failure paths.
func TestWorkerProtocol(t *testing.T) {
	for _, tc := range []string{"ok", "cards", "slow-ok", "slow-timeout", "no-proof", "short", "timeout", "nan", "oversize"} {
		t.Run(tc, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "peer")
			listener, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			stop := make(chan struct{})
			defer close(stop)
			d := Drive{socket: path}
			go func() {
				c, e := listener.Accept()
				if e != nil {
					return
				}
				defer c.Close()
				c.SetDeadline(time.Now().Add(time.Second))
				var head [36]byte
				if _, e = io.ReadFull(c, head[:]); e != nil || string(head[:4]) != "JIG1" {
					return
				}
				if _, e = io.CopyN(io.Discard, c, 576000); e != nil {
					return
				}
				if tc == "slow-ok" || tc == "slow-timeout" {
					time.Sleep(260 * time.Millisecond)
				}
				if tc == "timeout" {
					<-stop
					return
				}
				if tc == "oversize" {
					binary.Write(c, binary.LittleEndian, uint32(4097))
					return
				}
				meta := []byte(`{"kernels":246,"ms":2.5,"embedding":true}`)
				if tc == "cards" {
					meta = []byte(`{"kernels":42,"ms":3,"cards":{"10de:1234":"Test GPU"},"embedding":true}`)
				}
				if tc == "no-proof" {
					meta = []byte(`{"ms":2.5}`)
				}
				binary.Write(c, binary.LittleEndian, uint32(len(meta)))
				c.Write(meta)
				if tc == "short" {
					return
				}
				values := make([]float32, 6522+1024)
				if tc == "nan" {
					values[0] = float32(math.NaN())
				}
				binary.Write(c, binary.LittleEndian, values)
			}()
			timeout := defaultTimeoutMS
			if tc == "slow-ok" {
				timeout = maxTimeoutMS
			}
			if tc == "slow-timeout" {
				timeout = minTimeoutMS
			}
			y, z, probe, err := d.request(make([]float32, 144000), timeout)
			if tc == "cards" && probe.Cards["10de:1234"] != "Test GPU" {
				t.Fatal("missing PCI model label")
			}
			if tc == "ok" || tc == "cards" || tc == "slow-ok" {
				if err != nil || len(y) != 6522 || len(z) != 1024 {
					t.Fatalf("invalid result %v", err)
				}
			} else if err == nil {
				t.Fatal("invalid result accepted")
			}
		})
	}
}
