package shwap_test

import (
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	libshare "github.com/celestiaorg/go-square/v4/share"
	"github.com/celestiaorg/rsmt2d"

	"github.com/celestiaorg/celestia-node/share"
	"github.com/celestiaorg/celestia-node/share/eds/edstest"
	"github.com/celestiaorg/celestia-node/share/shwap"
	"github.com/celestiaorg/celestia-node/share/shwap/pb"
)

// TestMaxWireSizesBoundHonestResponses checks that every honest response fits the
// wire size bounds, so a client that enforces them never rejects an honest server.
func TestMaxWireSizesBoundHonestResponses(t *testing.T) {
	for _, odsSize := range []int{1, 2, 4, 8, 16, 32} {
		// One namespace fills the square, so every row holds the largest
		// namespace data a row can hold.
		square, _ := edstest.RandEDSWithNamespace(t, libshare.RandomNamespace(), odsSize*odsSize, odsSize)
		for rowIdx := range 2 * odsSize {
			rowShares, err := libshare.FromBytes(square.Row(uint(rowIdx)))
			require.NoError(t, err)

			for _, side := range []shwap.RowSide{shwap.Left, shwap.Right} {
				row, err := shwap.RowFromEDS(square, rowIdx, side)
				require.NoError(t, err)
				require.LessOrEqual(t, wireSize(t, row.WriteTo), shwap.MaxRowSize(odsSize))
			}

			for colIdx := range 2 * odsSize {
				for _, axis := range []rsmt2d.Axis{rsmt2d.Row, rsmt2d.Col} {
					shares := rowShares
					idx := shwap.SampleCoords{Row: rowIdx, Col: colIdx}
					if axis == rsmt2d.Col {
						shares, err = libshare.FromBytes(square.Col(uint(colIdx)))
						require.NoError(t, err)
					}
					sample, err := shwap.SampleFromShares(shares, axis, idx)
					require.NoError(t, err)
					require.LessOrEqual(t, wireSize(t, sample.WriteTo), shwap.MaxSampleSize())
				}
			}

			if rowIdx >= odsSize {
				continue
			}
			rnd, err := shwap.RowNamespaceDataFromShares(rowShares, rowShares[0].Namespace(), rowIdx)
			require.NoError(t, err)
			require.Len(t, rnd.Shares, odsSize)
			require.LessOrEqual(t, wireSize(t, rnd.WriteTo), shwap.MaxRowNamespaceDataSize(odsSize))
		}
	}
}

func wireSize(t *testing.T, writeTo func(w io.Writer) (int64, error)) int {
	t.Helper()
	var buf bytes.Buffer
	_, err := writeTo(&buf)
	require.NoError(t, err)
	return buf.Len()
}

// TestFromProtoRejectsTooManyShares checks that a row decoded from a peer holds at
// most share.MaxSquareSize shares, the most an original data square row can hold.
func TestFromProtoRejectsTooManyShares(t *testing.T) {
	shares := make([]*pb.Share, share.MaxSquareSize+1)
	for i := range shares {
		shares[i] = &pb.Share{Data: make([]byte, libshare.ShareSize)}
	}

	_, err := shwap.RowFromProto(&pb.Row{SharesHalf: shares})
	require.Error(t, err)
	_, err = shwap.RowNamespaceDataFromProto(&pb.RowNamespaceData{Shares: shares})
	require.Error(t, err)

	// The largest valid row still decodes.
	_, err = shwap.RowFromProto(&pb.Row{SharesHalf: shares[:share.MaxSquareSize]})
	require.NoError(t, err)
	_, err = shwap.RowNamespaceDataFromProto(&pb.RowNamespaceData{Shares: shares[:share.MaxSquareSize]})
	require.NoError(t, err)
}

// TestMaxRowNamespaceDataSizeBoundsLargestRows checks the bounds at the largest
// square size and for an absence proof, which carries a leaf hash.
func TestMaxRowNamespaceDataSizeBoundsLargestRows(t *testing.T) {
	odsSize := share.MaxSquareSize
	square, _ := edstest.RandEDSWithNamespace(t, libshare.RandomNamespace(), odsSize*odsSize, odsSize)
	rowShares, err := libshare.FromBytes(square.Row(0))
	require.NoError(t, err)
	rnd, err := shwap.RowNamespaceDataFromShares(rowShares, rowShares[0].Namespace(), 0)
	require.NoError(t, err)
	require.Len(t, rnd.Shares, odsSize)
	require.LessOrEqual(t, wireSize(t, rnd.WriteTo), shwap.MaxRowNamespaceDataSize(odsSize))
	for _, side := range []shwap.RowSide{shwap.Left, shwap.Right} {
		row, err := shwap.RowFromEDS(square, 0, side)
		require.NoError(t, err)
		require.LessOrEqual(t, wireSize(t, row.WriteTo), shwap.MaxRowSize(odsSize))
	}

	// A namespace between two namespaces of the row gets an absence proof.
	const absentOdsSize = 16
	square = edstest.RandEDS(t, absentOdsSize)
	rowShares, err = libshare.FromBytes(square.Row(0))
	require.NoError(t, err)
	nsBytes := bytes.Clone(rowShares[0].Namespace().Bytes())
	nsBytes[len(nsBytes)-1]++
	absent, err := libshare.NewNamespaceFromBytes(nsBytes)
	require.NoError(t, err)
	require.True(t, absent.IsLessThan(rowShares[1].Namespace()), "namespace must fall between the first two shares")
	rnd, err = shwap.RowNamespaceDataFromShares(rowShares, absent, 0)
	require.NoError(t, err)
	require.True(t, rnd.Proof.IsOfAbsence())
	require.LessOrEqual(t, wireSize(t, rnd.WriteTo), shwap.MaxRowNamespaceDataSize(absentOdsSize))
}
