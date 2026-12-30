package share

import (
	"context"
	"testing"

	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/stretchr/testify/require"

	"github.com/celestiaorg/celestia-app/v11/pkg/da"
	libshare "github.com/celestiaorg/go-square/v4/share"
	"github.com/celestiaorg/nmt"
	"github.com/celestiaorg/rsmt2d"

	"github.com/celestiaorg/celestia-node/share/eds"
	"github.com/celestiaorg/celestia-node/share/eds/edstest"
	"github.com/celestiaorg/celestia-node/share/shwap"
)

const testODSSize = 4

// newTestRangeResult builds a GetRangeResult for [start, end) of a square
// filled with one namespace and returns it with the square's data root.
func newTestRangeResult(t *testing.T, start, end int) (*GetRangeResult, []byte) {
	t.Helper()
	res, root, _ := newTestRangeResultWithSquare(t, start, end)
	return res, root
}

func TestGetRangeResultVerify(t *testing.T) {
	testCases := []struct {
		name    string
		mutate  func(*GetRangeResult)
		wantErr bool
	}{
		{
			name:    "valid",
			mutate:  func(*GetRangeResult) {},
			wantErr: false,
		},
		{
			name:    "nil proof",
			mutate:  func(r *GetRangeResult) { r.Proof = nil },
			wantErr: true,
		},
		{
			name:    "fewer proof shares than shares",
			mutate:  func(r *GetRangeResult) { r.Proof.Data = r.Proof.Data[:1] },
			wantErr: true,
		},
		{
			name:    "more proof shares than shares",
			mutate:  func(r *GetRangeResult) { r.Shares = r.Shares[:1] },
			wantErr: true,
		},
		{
			name: "empty share with matching empty proof data",
			mutate: func(r *GetRangeResult) {
				r.Shares[0] = libshare.Share{}
				r.Proof.Data[0] = nil
			},
			wantErr: true,
		},
		{
			name: "share namespace differs from proof namespace",
			mutate: func(r *GetRangeResult) {
				r.Proof.NamespaceID = libshare.RandomNamespace().ID()
			},
			wantErr: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// A range spanning three rows, starting and ending mid-row.
			res, root := newTestRangeResult(t, 2, 11)
			tc.mutate(res)
			err := res.Verify(root)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestGetRangeResultVerifyRange(t *testing.T) {
	res, root := newTestRangeResult(t, 2, 11)
	require.NoError(t, res.VerifyRange(root, 2, 11))
	require.Error(t, res.VerifyRange(root, 3, 12), "proof for [2, 11) must not verify as [3, 12)")
	require.Error(t, res.VerifyRange(root, 2, 10), "proof for [2, 11) must not verify as [2, 10)")

	// A single-row range ending at the row boundary.
	res, root = newTestRangeResult(t, 4, 8)
	require.NoError(t, res.VerifyRange(root, 4, 8))
	require.Error(t, res.VerifyRange(root, 0, 4))

	require.Error(t, res.VerifyRange(root, 8, 4), "an inverted range must not verify")
	require.Error(t, res.VerifyRange(root, -4, 0), "a negative range must not verify")
}

// newTestRangeResultWithSquare is newTestRangeResult that also returns the
// square, so a test can build forged proofs from its real rows.
func newTestRangeResultWithSquare(
	t *testing.T, start, end int,
) (*GetRangeResult, []byte, *rsmt2d.ExtendedDataSquare) {
	t.Helper()
	square, _ := edstest.RandEDSWithNamespace(
		t, libshare.RandomNamespace(), testODSSize*testODSSize, testODSSize,
	)
	dah, err := da.NewDataAvailabilityHeader(square)
	require.NoError(t, err)
	rngData, err := (&eds.Rsmt2D{ExtendedDataSquare: square}).RangeNamespaceData(context.Background(), start, end)
	require.NoError(t, err)
	res, err := newGetRangeResult(start, end, &rngData, &dah)
	require.NoError(t, err)
	return res, dah.Hash(), square
}

// rowRangeProof returns a valid NMT proof for shares [from, to) of an
// original data square row.
func rowRangeProof(t *testing.T, square *rsmt2d.ExtendedDataSquare, row, from, to int) *tmproto.NMTProof {
	t.Helper()
	rowShares, err := libshare.FromBytes(square.Row(uint(row)))
	require.NoError(t, err)
	proof, err := shwap.GenerateSharesProofs(row, from, to, testODSSize, rowShares)
	require.NoError(t, err)
	return toCoreNMTProof([]*nmt.Proof{proof})[0]
}

// dropShares removes the shares at [from, to) from both the result and its proof.
func dropShares(r *GetRangeResult, from, to int) {
	r.Shares = append(r.Shares[:from:from], r.Shares[to:]...)
	r.Proof.Data = append(r.Proof.Data[:from:from], r.Proof.Data[to:]...)
}

// dropRow removes row i from the row proof and its shares at [from, to).
func dropRow(r *GetRangeResult, i, from, to int) {
	dropShares(r, from, to)
	r.Proof.ShareProofs = append(r.Proof.ShareProofs[:i:i], r.Proof.ShareProofs[i+1:]...)
	rp := &r.Proof.RowProof
	rp.RowRoots = append(rp.RowRoots[:i:i], rp.RowRoots[i+1:]...)
	rp.Proofs = append(rp.Proofs[:i:i], rp.Proofs[i+1:]...)
	rp.EndRow--
}

// TestGetRangeResultVerifyRangeRejectsForgedLayouts checks that a server cannot
// make VerifyRange accept real shares at forged coordinates, or a range with
// shares left out. Every forgery here uses only valid row and NMT proofs from
// the real square, so only the layout checks can catch it.
func TestGetRangeResultVerifyRangeRejectsForgedLayouts(t *testing.T) {
	testCases := []struct {
		name string
		// start and end are the real range the server proves.
		start, end int
		// forge changes the result and returns the range the client asked for.
		forge func(*GetRangeResult, *rsmt2d.ExtendedDataSquare) (start, end int)
	}{
		{
			// The data root commits to 4 * odsSize roots. Any total in
			// (2 * odsSize, 4 * odsSize] has the same first split, so the row
			// proofs still verify, but total / 4 gives a smaller width.
			// Shares [5, 7) then verify as [4, 6).
			name: "row proof total shrunk to forge the square width", start: 5, end: 7,
			forge: func(r *GetRangeResult, _ *rsmt2d.ExtendedDataSquare) (int, int) {
				for _, prf := range r.Proof.RowProof.Proofs {
					prf.Total = 3 * testODSSize
				}
				return 4, 6
			},
		},
		{
			name: "row proof totals differ", start: 2, end: 11,
			forge: func(r *GetRangeResult, _ *rsmt2d.ExtendedDataSquare) (int, int) {
				r.Proof.RowProof.Proofs[1].Total = 3 * testODSSize
				return 2, 11
			},
		},
		{
			// Shares [2, 11) span rows 0-2. The server proves only the first
			// two shares of row 1 and leaves out shares 6 and 7.
			name: "interior row ends before the row end", start: 2, end: 11,
			forge: func(r *GetRangeResult, sq *rsmt2d.ExtendedDataSquare) (int, int) {
				r.Proof.ShareProofs[1] = rowRangeProof(t, sq, 1, 0, 2)
				dropShares(r, 4, 6)
				return 2, 11
			},
		},
		{
			name: "interior row starts after the row start", start: 2, end: 11,
			forge: func(r *GetRangeResult, sq *rsmt2d.ExtendedDataSquare) (int, int) {
				r.Proof.ShareProofs[1] = rowRangeProof(t, sq, 1, 1, 4)
				dropShares(r, 2, 3)
				return 2, 11
			},
		},
		{
			// The server drops row 1 and relabels rows 0 and 2 as rows 0 and 1.
			name: "interior row skipped", start: 2, end: 11,
			forge: func(r *GetRangeResult, _ *rsmt2d.ExtendedDataSquare) (int, int) {
				dropRow(r, 1, 2, 6)
				return 2, 7
			},
		},
		{
			// The server proves rows 1 and 2 but claims they are rows 0 and 1.
			name: "rows shifted", start: 4, end: 11,
			forge: func(r *GetRangeResult, _ *rsmt2d.ExtendedDataSquare) (int, int) {
				r.Proof.RowProof.StartRow--
				r.Proof.RowProof.EndRow--
				return 0, 7
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			res, root, square := newTestRangeResultWithSquare(t, tc.start, tc.end)
			require.NoError(t, res.VerifyRange(root, tc.start, tc.end))
			start, end := tc.forge(res, square)
			require.Error(t, res.VerifyRange(root, start, end))
		})
	}
}
