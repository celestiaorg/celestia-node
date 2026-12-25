package headertest

import (
	"testing"

	pubsub_pb "github.com/libp2p/go-libp2p-pubsub/pb"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/blake2b"

	core "github.com/cometbft/cometbft/types"

	"github.com/celestiaorg/celestia-node/header"
	header_pb "github.com/celestiaorg/celestia-node/header/pb"
	"github.com/celestiaorg/celestia-node/share/eds/edstest"
)

// TestMsgID checks that only a valid header gets an ID that comes from its
// block ID. Any other message gets the hash of its data.
func TestMsgID(t *testing.T) {
	valid := RandExtendedHeader(t)
	blockID := valid.Commit.BlockID.String()

	marshal := func(eh *header.ExtendedHeader) []byte {
		bin, err := eh.MarshalBinary()
		require.NoError(t, err)
		return bin
	}
	withCommit := func(edit func(commit *core.Commit)) []byte {
		commit := valid.Commit.Clone()
		edit(commit)
		eh := *valid
		eh.Commit = commit
		return marshal(&eh)
	}

	onlyCommit, err := (&header_pb.ExtendedHeader{
		Commit: (&core.Commit{BlockID: valid.Commit.BlockID}).ToProto(),
	}).Marshal()
	require.NoError(t, err)

	otherDAH := *valid
	otherDAH.DAH = RandExtendedHeaderWithRoot(t, edstest.RandomAxisRoots(t, 4)).DAH

	tests := []struct {
		name  string
		data  []byte
		valid bool
	}{
		{name: "valid header", data: marshal(valid), valid: true},
		{name: "no data"},
		{name: "malformed", data: []byte{0xff}},
		{name: "only a commit", data: onlyCommit},
		{name: "other DAH", data: marshal(&otherDAH)},
		{name: "no signatures", data: withCommit(func(c *core.Commit) { c.Signatures = nil })},
		{name: "wrong signature", data: withCommit(func(c *core.Commit) {
			for i := range c.Signatures {
				c.Signatures[i].Signature = make([]byte, 64)
			}
		})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hash := blake2b.Sum256(tt.data)
			want := string(hash[:])
			if tt.valid {
				want = blockID
			}
			// the ID does not depend on the messages seen before
			for range 2 {
				require.Equal(t, want, header.MsgID(&pubsub_pb.Message{Data: tt.data}))
			}
		})
	}
}
