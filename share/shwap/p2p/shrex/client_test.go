package shrex

import (
	"context"
	"encoding/binary"
	"sync/atomic"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	mocknet "github.com/libp2p/go-libp2p/p2p/net/mock"
	"github.com/stretchr/testify/require"

	libshare "github.com/celestiaorg/go-square/v4/share"

	"github.com/celestiaorg/celestia-node/share/shwap"
	shrexpb "github.com/celestiaorg/celestia-node/share/shwap/p2p/shrex/pb"
)

// TestClient_StreamOpenTimeout tests that a peer stalling on stream open fails
// fast, freeing the request budget for other peers instead of hanging until the
// caller's context expires.
func TestClient_StreamOpenTimeout(t *testing.T) {
	streamOpenTimeout = 100 * time.Millisecond
	t.Cleanup(func() { streamOpenTimeout = 5 * time.Second })

	net, err := mocknet.FullMeshLinked(2)
	require.NoError(t, err)
	hosts := net.Hosts()

	// Latency well above streamOpenTimeout stalls the stream open.
	for _, link := range net.LinksBetweenPeers(hosts[0].ID(), hosts[1].ID()) {
		link.SetOptions(mocknet.LinkOptions{Latency: time.Minute})
	}

	client, err := NewClient(DefaultClientParameters(), hosts[0])
	require.NoError(t, err)

	id, err := shwap.NewNamespaceDataID(1, libshare.RandomNamespace())
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	start := time.Now()
	_, _, err = client.Get(ctx, &id, &shwap.NamespaceData{}, hosts[1].ID())
	require.ErrorContains(t, err, "open stream")
	require.Less(t, time.Since(start), 2*time.Second)
}

// TestClient_RejectsOversizedStatus checks that the client rejects a status
// frame larger than any valid status before it reads the frame body. A peer
// can otherwise make every request buffer up to serde.MaxMessageSize bytes.
func TestClient_RejectsOversizedStatus(t *testing.T) {
	const declared = 256 << 10

	net, err := mocknet.FullMeshConnected(2)
	require.NoError(t, err)
	hosts := net.Hosts()

	id, err := shwap.NewNamespaceDataID(1, libshare.RandomNamespace())
	require.NoError(t, err)

	var read atomic.Int64
	done := make(chan struct{})
	hosts[1].SetStreamHandler(ProtocolID(DefaultClientParameters().NetworkID(), id.Name()),
		func(stream network.Stream) {
			defer close(done)
			defer stream.Close()
			_ = stream.CloseRead()
			// A valid OK status padded with an unknown field up to the declared size.
			status := []byte{0x08, byte(shrexpb.Status_OK)}
			padding := declared - len(status)
			status = append(status, 0x7a)
			status = binary.AppendUvarint(status, uint64(padding-1-len(binary.AppendUvarint(nil, uint64(padding)))))
			frame := binary.AppendUvarint(nil, uint64(declared))
			n, err := stream.Write(append(frame, status...))
			read.Add(int64(n))
			if err != nil {
				return
			}
			chunk := make([]byte, 1024)
			for read.Load() < declared {
				n, err := stream.Write(chunk)
				read.Add(int64(n))
				if err != nil {
					return
				}
			}
		})

	client, err := NewClient(DefaultClientParameters(), hosts[0])
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)

	_, _, err = client.Get(ctx, &id, &shwap.NamespaceData{}, hosts[1].ID())
	require.Error(t, err)
	<-done
	require.Less(t, read.Load(), int64(32<<10), "the client read %d bytes of the status", read.Load())
}
