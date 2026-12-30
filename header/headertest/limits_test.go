package headertest

import (
	"runtime"
	"slices"
	"testing"

	core "github.com/cometbft/cometbft/types"
	pubsub_pb "github.com/libp2p/go-libp2p-pubsub/pb"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v11/pkg/da"

	"github.com/celestiaorg/celestia-node/header"
	"github.com/celestiaorg/celestia-node/share"
)

const (
	commitField       protowire.Number = 2
	validatorSetField protowire.Number = 3
	dahField          protowire.Number = 4
)

// repeatedField encodes a header where field parent holds n empty elements of
// the repeated field elem.
func repeatedField(parent, elem protowire.Number, n int) []byte {
	var nested []byte
	for range n {
		nested = protowire.AppendTag(nested, elem, protowire.BytesType)
		nested = protowire.AppendBytes(nested, nil)
	}
	data := protowire.AppendTag(nil, parent, protowire.BytesType)
	return protowire.AppendBytes(data, nested)
}

// TestUnmarshalExtendedHeaderLimits checks that each repeated field of a header
// is limited, also when its elements are split over several parent fields.
func TestUnmarshalExtendedHeaderLimits(t *testing.T) {
	const maxRoots = 2 * appconsts.SquareSizeUpperBound
	tests := []struct {
		name         string
		parent, elem protowire.Number
		limit        int
	}{
		{name: "commit signatures", parent: commitField, elem: 4, limit: core.MaxVotesCount},
		{name: "validators", parent: validatorSetField, elem: 1, limit: core.MaxVotesCount},
		{name: "row roots", parent: dahField, elem: 1, limit: maxRoots},
		{name: "column roots", parent: dahField, elem: 2, limit: maxRoots},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// the headers are incomplete, so they all fail, but not all because of the limit
			_, err := header.UnmarshalExtendedHeader(repeatedField(tt.parent, tt.elem, tt.limit))
			require.Error(t, err)
			require.NotErrorIs(t, err, header.ErrTooManyElements)

			_, err = header.UnmarshalExtendedHeader(repeatedField(tt.parent, tt.elem, tt.limit+1))
			require.ErrorIs(t, err, header.ErrTooManyElements)

			split := append(
				repeatedField(tt.parent, tt.elem, tt.limit),
				repeatedField(tt.parent, tt.elem, 1)...,
			)
			_, err = header.UnmarshalExtendedHeader(split)
			require.ErrorIs(t, err, header.ErrTooManyElements)
		})
	}
}

// TestDecodeAllocationsAreBounded checks that decoding a message allocates
// memory in proportion to the size of the message.
func TestDecodeAllocationsAreBounded(t *testing.T) {
	data := repeatedField(commitField, 4, 500_000)

	allocated := func(decode func()) uint64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		decode()
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}

	limit := uint64(2 * len(data))
	require.Less(t, allocated(func() {
		_, err := header.UnmarshalExtendedHeader(data)
		require.Error(t, err)
	}), limit)
	require.Less(t, allocated(func() {
		header.MsgID(&pubsub_pb.Message{Data: data})
	}), limit)
}

// TestUnmarshalLargestHeader checks that a valid header with the largest square and
// the largest validator set passes the limits.
func TestUnmarshalLargestHeader(t *testing.T) {
	root := share.EmptyEDSRoots().RowRoots[0]
	roots := slices.Repeat([][]byte{root}, 2*appconsts.SquareSizeUpperBound)
	dah := &da.DataAvailabilityHeader{RowRoots: roots, ColumnRoots: roots}

	suite := NewTestSuite(t, WithValidators(core.MaxVotesCount))
	eh := *suite.Head()
	eh.DAH = dah
	eh.DataHash = dah.Hash()
	eh.Commit = suite.Commit(&eh.RawHeader)
	require.NoError(t, eh.Validate())
	require.Len(t, eh.Commit.Signatures, core.MaxVotesCount)

	data, err := eh.MarshalBinary()
	require.NoError(t, err)
	out, err := header.UnmarshalExtendedHeader(data)
	require.NoError(t, err)
	require.NoError(t, out.Validate())
	require.Equal(t, eh.Commit.BlockID.String(), header.MsgID(&pubsub_pb.Message{Data: data}))
}
