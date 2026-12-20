package shrex_getter //nolint:stylecheck // underscore in pkg name will be fixed with shrex refactoring

import (
	"context"
	"encoding/binary"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/stretchr/testify/require"

	"github.com/celestiaorg/go-libp2p-messenger/serde"

	"github.com/celestiaorg/celestia-node/share/shwap"
	"github.com/celestiaorg/celestia-node/share/shwap/p2p/shrex"
	shrexpb "github.com/celestiaorg/celestia-node/share/shwap/p2p/shrex/pb"
)

// oversizedFrameSize is the size of the frame an oversized peer declares. It is
// below serde.MaxMessageSize, so only a limit that knows the square can reject it.
const oversizedFrameSize = 256 << 10

// oversizedPeer answers every request with an OK status and one frame of
// oversizedFrameSize bytes, written in small chunks. It records the most bytes
// the client took from one stream.
type oversizedPeer struct {
	mu      sync.Mutex
	maxRead int
}

func (p *oversizedPeer) handle(stream network.Stream) {
	defer stream.Close()
	// Drain the request; its type does not matter here.
	_ = stream.CloseRead()
	if _, err := serde.Write(stream, &shrexpb.Response{Status: shrexpb.Status_OK}); err != nil {
		return
	}

	written := 0
	defer func() {
		p.mu.Lock()
		p.maxRead = max(p.maxRead, written)
		p.mu.Unlock()
	}()
	prefix := binary.AppendUvarint(nil, oversizedFrameSize)
	n, err := stream.Write(prefix)
	written += n
	if err != nil {
		return
	}
	chunk := make([]byte, 1024)
	for written < oversizedFrameSize {
		n, err := stream.Write(chunk)
		written += n
		if err != nil {
			return
		}
	}
}

func (p *oversizedPeer) read() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.maxRead
}

// TestGetter_StopsReadingOversizedResponses checks that the getter stops reading
// a response once it is larger than any honest response for the square, instead
// of buffering it whole before verification.
func TestGetter_StopsReadingOversizedResponses(t *testing.T) {
	// The test square is 4x4, so no honest response comes near this many bytes.
	const maxRead = 32 << 10

	testCases := []struct {
		name  string
		get   func(ctx context.Context, test *peerScoringTest) error
		proto func(t *testing.T, test *peerScoringTest) string
	}{
		{
			name: "namespace data",
			proto: func(t *testing.T, test *peerScoringTest) string {
				id, err := shwap.NewNamespaceDataID(test.header.Height(), test.namespace)
				require.NoError(t, err)
				return id.Name()
			},
			get: func(ctx context.Context, test *peerScoringTest) error {
				_, err := test.getter.GetNamespaceData(ctx, test.header, test.namespace)
				return err
			},
		},
		{
			name: "range namespace data",
			proto: func(t *testing.T, test *peerScoringTest) string {
				edsID, err := shwap.NewEdsID(test.header.Height())
				require.NoError(t, err)
				id, err := shwap.NewRangeNamespaceDataID(edsID, 0, 6, len(test.header.DAH.RowRoots)/2)
				require.NoError(t, err)
				return id.Name()
			},
			get: func(ctx context.Context, test *peerScoringTest) error {
				_, err := test.getter.GetRangeNamespaceData(ctx, test.header, 0, 6)
				return err
			},
		},
		{
			name: "row",
			proto: func(t *testing.T, test *peerScoringTest) string {
				id, err := shwap.NewRowID(test.header.Height(), 0, len(test.header.DAH.RowRoots))
				require.NoError(t, err)
				return id.Name()
			},
			get: func(ctx context.Context, test *peerScoringTest) error {
				_, err := test.getter.GetRow(ctx, test.header, 0)
				return err
			},
		},
		{
			name: "sample",
			proto: func(t *testing.T, test *peerScoringTest) string {
				id, err := shwap.NewSampleID(test.header.Height(), shwap.SampleCoords{}, len(test.header.DAH.RowRoots))
				require.NoError(t, err)
				return id.Name()
			},
			get: func(ctx context.Context, test *peerScoringTest) error {
				samples, err := test.getter.GetSamples(ctx, test.header, []shwap.SampleCoords{{}})
				if err == nil && samples[0].IsEmpty() {
					t.Fatal("empty sample without an error")
				}
				return err
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			test := newPeerScoringTest(t)
			peer := &oversizedPeer{}
			id := shrex.ProtocolID(shrex.DefaultClientParameters().NetworkID(), tc.proto(t, test))
			test.fastHost.SetStreamHandler(id, peer.handle)
			test.slowHost.SetStreamHandler(id, peer.handle)

			ctx, cancel := context.WithTimeout(test.ctx, time.Second)
			defer cancel()
			require.Error(t, tc.get(ctx, test))
			require.Positive(t, peer.read(), "the client must have requested from the peer")
			require.Less(t, peer.read(), maxRead,
				"the client read %d bytes of a response no honest peer sends", peer.read())
		})
	}
}
