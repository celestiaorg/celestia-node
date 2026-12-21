package shwap

import (
	"encoding/binary"

	libshare "github.com/celestiaorg/go-square/v4/share"
	nmt_pb "github.com/celestiaorg/nmt/pb"

	"github.com/celestiaorg/celestia-node/share/shwap/pb"
)

// The functions below bound the wire size of one length-delimited shrex response for a
// square of the given original data square (ODS) size. A client uses them to stop reading
// a response that no honest server can send, before it buffers and verifies the response.
// Each bound is the size of the largest message that the decoder accepts.

// MaxSampleSize returns the largest wire size of a Sample.
func MaxSampleSize() int {
	return frameSize(&pb.Sample{
		Share:     maxShareProto(),
		Proof:     maxProofProto(),
		ProofType: pb.AxisType_COL,
	})
}

// MaxRowSize returns the largest wire size of a half Row of a square with the given ODS size.
func MaxRowSize(odsSize int) int {
	return frameSize(&pb.Row{
		SharesHalf: maxSharesProto(odsSize),
		HalfSide:   pb.Row_RIGHT,
	})
}

// MaxRowNamespaceDataSize returns the largest wire size of one RowNamespaceData of a square
// with the given ODS size. NamespaceData and RangeNamespaceData send one per row.
func MaxRowNamespaceDataSize(odsSize int) int {
	return frameSize(&pb.RowNamespaceData{
		Shares: maxSharesProto(odsSize),
		Proof:  maxProofProto(),
	})
}

type sizer interface {
	Size() int
}

// frameSize returns the size of msg with the length prefix that serde writes.
func frameSize(msg sizer) int {
	size := msg.Size()
	return len(binary.AppendUvarint(nil, uint64(size))) + size
}

func maxShareProto() *pb.Share {
	return &pb.Share{Data: make([]byte, libshare.ShareSize)}
}

// maxSharesProto returns n shares. They share one backing share, as only their size matters.
func maxSharesProto(n int) []*pb.Share {
	shr := maxShareProto()
	shares := make([]*pb.Share, n)
	for i := range shares {
		shares[i] = shr
	}
	return shares
}

// maxProofProto returns the largest proof that checkProof accepts. Negative start and end
// take the longest varint encoding.
func maxProofProto() *nmt_pb.Proof {
	node := make([]byte, nmtNodeSize)
	nodes := make([][]byte, maxProofNodes)
	for i := range nodes {
		nodes[i] = node
	}
	return &nmt_pb.Proof{
		Start:                 -1,
		End:                   -1,
		Nodes:                 nodes,
		LeafHash:              node,
		IsMaxNamespaceIgnored: true,
	}
}
