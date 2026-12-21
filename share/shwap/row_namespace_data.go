package shwap

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/bits"

	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v11/pkg/wrapper"
	"github.com/celestiaorg/go-libp2p-messenger/serde"
	libshare "github.com/celestiaorg/go-square/v4/share"
	"github.com/celestiaorg/nmt"
	nmt_pb "github.com/celestiaorg/nmt/pb"

	"github.com/celestiaorg/celestia-node/share"
	"github.com/celestiaorg/celestia-node/share/shwap/pb"
)

// ErrNamespaceOutsideRange is returned by RowNamespaceDataFromShares when the target namespace is
// outside of the namespace range for the given row. In this case, the implementation cannot return
// the non-inclusion proof and will return ErrNamespaceOutsideRange.
var ErrNamespaceOutsideRange = errors.New("target namespace is outside of namespace range for the given root")

// RowNamespaceData holds shares and their corresponding proof for a single row within a namespace.
type RowNamespaceData struct {
	Shares []libshare.Share `json:"shares"` // Shares within the namespace.
	Proof  *nmt.Proof       `json:"proof"`  // Proof of the shares' inclusion in the namespace.
}

// RowNamespaceDataFromShares extracts and constructs a RowNamespaceData from shares within the
// specified namespace.
func RowNamespaceDataFromShares(
	shares []libshare.Share,
	namespace libshare.Namespace,
	rowIndex int,
) (RowNamespaceData, error) {
	tree := wrapper.NewErasuredNamespacedMerkleTree(uint64(len(shares)/2), uint(rowIndex))
	nmtTree := nmt.New(
		appconsts.NewBaseHashFunc(),
		nmt.NamespaceIDSize(libshare.NamespaceSize),
		nmt.IgnoreMaxNamespace(true),
	)
	tree.SetTree(nmtTree)

	for _, shr := range shares {
		if err := tree.Push(shr.ToBytes()); err != nil {
			return RowNamespaceData{}, fmt.Errorf("failed to build tree for row %d: %w", rowIndex, err)
		}
	}

	root, err := tree.Root()
	if err != nil {
		return RowNamespaceData{}, fmt.Errorf("failed to get root for row %d: %w", rowIndex, err)
	}
	outside, err := share.IsOutsideRange(namespace, root, root)
	if err != nil {
		return RowNamespaceData{}, err
	}
	if outside {
		return RowNamespaceData{}, ErrNamespaceOutsideRange
	}

	var from, count int
	for i := range len(shares) / 2 {
		if namespace.Equals(shares[i].Namespace()) {
			if count == 0 {
				from = i
			}
			count++
			continue
		}
		if count > 0 {
			break
		}
	}

	// if count is 0, then the namespace is not present in the shares. Return non-inclusion proof.
	if count == 0 {
		proof, err := nmtTree.ProveNamespace(namespace.Bytes())
		if err != nil {
			return RowNamespaceData{}, fmt.Errorf("failed to generate non-inclusion proof for row %d: %w", rowIndex, err)
		}

		return RowNamespaceData{
			Proof: &proof,
		}, nil
	}

	namespacedShares := make([]libshare.Share, count)
	copy(namespacedShares, shares[from:from+count])

	proof, err := tree.ProveRange(from, from+count)
	if err != nil {
		return RowNamespaceData{}, fmt.Errorf("failed to generate proof for row %d: %w", rowIndex, err)
	}

	return RowNamespaceData{
		Shares: namespacedShares,
		Proof:  &proof,
	}, nil
}

// maxProofNodes bounds nmt.Proof.Nodes() to what a row tree of 2*MaxSquareSize leaves can
// produce. A peer can otherwise pad a proof with cheap empty nodes (2 bytes on the wire, a
// 24-byte slice header once decoded) to inflate the receiver's memory.
var maxProofNodes = 2 * bits.Len(uint(2*share.MaxSquareSize))

// nmtNodeSize is the size of every node in an nmt.Proof: the minimum and
// maximum namespace followed by a sha256 digest.
const nmtNodeSize = 2*libshare.NamespaceSize + sha256.Size

// checkProof rejects a proof that no row tree can produce: one with more
// nodes than maxProofNodes, or with a node or leaf hash that is not
// nmtNodeSize bytes long. A peer can otherwise fill a proof with oversized
// nodes, which are buffered before the proof is verified.
func checkProof(proof *nmt_pb.Proof) error {
	nodes := proof.GetNodes()
	if n := len(nodes); n > maxProofNodes {
		return fmt.Errorf("proof has too many nodes: %d", n)
	}
	for i, node := range nodes {
		if len(node) != nmtNodeSize {
			return fmt.Errorf("proof node %d has size %d, want %d", i, len(node), nmtNodeSize)
		}
	}
	// Only absence proofs carry a leaf hash.
	leafHash := proof.GetLeafHash()
	if len(leafHash) != 0 && len(leafHash) != nmtNodeSize {
		return fmt.Errorf("proof leaf hash has size %d, want %d", len(leafHash), nmtNodeSize)
	}
	return nil
}

// RowNamespaceDataFromProto constructs RowNamespaceData out of its protobuf representation.
func RowNamespaceDataFromProto(row *pb.RowNamespaceData) (RowNamespaceData, error) {
	if row == nil {
		return RowNamespaceData{}, errors.New("pb row is nil")
	}
	if n := len(row.GetShares()); n > share.MaxSquareSize {
		return RowNamespaceData{}, fmt.Errorf("row has %d shares, more than %d", n, share.MaxSquareSize)
	}
	shares, err := SharesFromProto(row.GetShares())
	if err != nil {
		return RowNamespaceData{}, err
	}
	if row.GetProof() == nil {
		return RowNamespaceData{Shares: shares}, nil
	}
	if err := checkProof(row.GetProof()); err != nil {
		return RowNamespaceData{}, err
	}

	var proof nmt.Proof
	if row.GetProof().GetLeafHash() != nil {
		proof = nmt.NewAbsenceProof(
			int(row.GetProof().GetStart()),
			int(row.GetProof().GetEnd()),
			row.GetProof().GetNodes(),
			row.GetProof().GetLeafHash(),
			row.GetProof().GetIsMaxNamespaceIgnored(),
		)
	} else {
		proof = nmt.NewInclusionProof(
			int(row.GetProof().GetStart()),
			int(row.GetProof().GetEnd()),
			row.GetProof().GetNodes(),
			row.GetProof().GetIsMaxNamespaceIgnored(),
		)
	}

	return RowNamespaceData{
		Shares: shares,
		Proof:  &proof,
	}, nil
}

// ToProto converts RowNamespaceData to its protobuf representation for serialization.
func (rnd RowNamespaceData) ToProto() *pb.RowNamespaceData {
	var proof *nmt_pb.Proof
	if rnd.Proof != nil {
		proof = &nmt_pb.Proof{
			Start:                 int64(rnd.Proof.Start()),
			End:                   int64(rnd.Proof.End()),
			Nodes:                 rnd.Proof.Nodes(),
			LeafHash:              rnd.Proof.LeafHash(),
			IsMaxNamespaceIgnored: rnd.Proof.IsMaxNamespaceIDIgnored(),
		}
	}
	return &pb.RowNamespaceData{
		Shares: SharesToProto(rnd.Shares),
		Proof:  proof,
	}
}

// IsEmpty reports whether the RowNamespaceData is empty, i.e. doesn't contain a proof.
func (rnd RowNamespaceData) IsEmpty() bool {
	return rnd.Proof == nil
}

// Verify checks validity of the RowNamespaceData against the AxisRoots, Namespace and Row index.
func (rnd RowNamespaceData) Verify(roots *share.AxisRoots, namespace libshare.Namespace, rowIdx int) error {
	if rnd.Proof == nil || rnd.Proof.IsEmptyProof() {
		return fmt.Errorf("nil proof")
	}
	if len(rnd.Shares) == 0 && !rnd.Proof.IsOfAbsence() {
		return fmt.Errorf("empty shares with non-absence proof for row %d", rowIdx)
	}

	if len(rnd.Shares) > 0 && rnd.Proof.IsOfAbsence() {
		return fmt.Errorf("non-empty shares with absence proof for row %d", rowIdx)
	}

	rowRoot := roots.RowRoots[rowIdx]
	outside, err := share.IsOutsideRange(namespace, rowRoot, rowRoot)
	if err != nil {
		return err
	}
	if outside {
		return fmt.Errorf("namespace out of range for row %d", rowIdx)
	}

	if !rnd.verifyInclusion(rowRoot, namespace) {
		return fmt.Errorf("%w for row: %d", ErrFailedVerification, rowIdx)
	}
	return nil
}

// verifyInclusion checks the inclusion of the row's shares in the provided root using NMT.
func (rnd RowNamespaceData) verifyInclusion(rowRoot []byte, namespace libshare.Namespace) bool {
	leaves := make([][]byte, 0, len(rnd.Shares))
	for _, sh := range rnd.Shares {
		namespaceBytes := sh.Namespace().Bytes()
		leave := make([]byte, len(sh.ToBytes())+len(namespaceBytes))
		copy(leave, namespaceBytes)
		copy(leave[len(namespaceBytes):], sh.ToBytes())
		leaves = append(leaves, leave)
	}

	return rnd.Proof.VerifyNamespace(
		share.NewSHA256Hasher(),
		namespace.Bytes(),
		leaves,
		rowRoot,
	)
}

// ReadFrom reads length-delimited protobuf representation of RowNamespaceData
// implementing io.ReaderFrom.
func (rnd *RowNamespaceData) ReadFrom(reader io.Reader) (int64, error) {
	var pbrnd pb.RowNamespaceData
	n, err := serde.Read(reader, &pbrnd)
	if err != nil {
		return int64(n), fmt.Errorf("reading RowNamespaceData: %w", err)
	}

	*rnd, err = RowNamespaceDataFromProto(&pbrnd)
	return int64(n), err
}

// WriteTo writes length-delimited protobuf representation of RowNamespaceData.
// implementing io.WriterTo.
func (rnd RowNamespaceData) WriteTo(writer io.Writer) (int64, error) {
	pbrnd := rnd.ToProto()
	n, err := serde.Write(writer, pbrnd)
	if err != nil {
		return int64(n), fmt.Errorf("writing RowNamespaceData: %w", err)
	}

	return int64(n), nil
}
