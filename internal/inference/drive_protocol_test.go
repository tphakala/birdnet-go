package inference

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Run without the native ORT library in Forgejo, including failure paths.
func TestWorkerProtocol(t *testing.T) {
	for _, tc := range []string{"ok", "cards", "slow-ok", "slow-timeout", "no-proof", "short", "timeout", "nan", "oversize"} {
		t.Run(tc, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "peer")
			listener, err := net.Listen("unix", path)
			require.NoError(t, err)
			defer func() { _ = listener.Close() }()
			stop := make(chan struct{})
			defer close(stop)
			d := Drive{socket: path}
			go serveFakeWorker(listener, tc, stop)
			timeout := maxTimeoutMS
			if tc == "slow-timeout" || tc == "timeout" {
				timeout = minTimeoutMS
			}
			y, z, probe, err := d.request(make([]float32, 144000), timeout)
			if tc == "cards" {
				require.Equal(t, "Test GPU", probe.Cards["10de:1234"])
			}
			if tc == "ok" || tc == "cards" || tc == "slow-ok" {
				require.NoError(t, err)
				require.Len(t, y, 6522)
				require.Len(t, z, 1024)
			} else {
				require.Error(t, err)
			}
			if tc == "oversize" {
				require.ErrorContains(t, err, "invalid GPU header")
			}
		})
	}
}

// serveFakeWorker answers one request with the reply or fault named by tc.
func serveFakeWorker(listener net.Listener, tc string, stop <-chan struct{}) {
	c, e := listener.Accept()
	if e != nil {
		return
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(time.Second))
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
	meta := []byte(`{"kernels":246,"ms":2.5,"embedding":true}`)
	if tc == "cards" {
		meta = []byte(`{"kernels":42,"ms":3,"cards":{"10de:1234":"Test GPU"},"embedding":true}`)
	}
	if tc == "no-proof" {
		meta = []byte(`{"ms":2.5}`)
	}
	if tc == "oversize" { // valid in every way except its length
		meta = append(meta, bytes.Repeat([]byte(" "), driveHeaderLimit+1-len(meta))...)
	}
	_ = binary.Write(c, binary.LittleEndian, uint32(len(meta)))
	_, _ = c.Write(meta)
	if tc == "short" {
		return
	}
	values := make([]float32, 6522+1024)
	if tc == "nan" {
		values[0] = float32(math.NaN())
	}
	_ = binary.Write(c, binary.LittleEndian, values)
}
