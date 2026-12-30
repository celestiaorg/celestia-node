package header

import (
	core "github.com/cometbft/cometbft/types"
	lru "github.com/hashicorp/golang-lru/v2"
	pb "github.com/libp2p/go-libp2p-pubsub/pb"
	"golang.org/x/crypto/blake2b"

	"github.com/celestiaorg/celestia-app/v11/pkg/da"

	header_pb "github.com/celestiaorg/celestia-node/header/pb"
)

// MarshalExtendedHeader serializes given ExtendedHeader to bytes using protobuf.
// Paired with UnmarshalExtendedHeader.
func MarshalExtendedHeader(in *ExtendedHeader) (_ []byte, err error) {
	out := &header_pb.ExtendedHeader{
		Header: in.ToProto(),
		Commit: in.Commit.ToProto(),
	}

	out.ValidatorSet, err = in.ValidatorSet.ToProto()
	if err != nil {
		return nil, err
	}

	out.Dah, err = in.DAH.ToProto()
	if err != nil {
		return nil, err
	}

	return out.Marshal()
}

// UnmarshalExtendedHeader deserializes given data into a new ExtendedHeader using protobuf.
// Paired with MarshalExtendedHeader.
func UnmarshalExtendedHeader(data []byte) (*ExtendedHeader, error) {
	if err := checkRepeatedFields(data); err != nil {
		return nil, err
	}

	in := &header_pb.ExtendedHeader{}
	err := in.Unmarshal(data)
	if err != nil {
		return nil, err
	}

	out := &ExtendedHeader{}
	out.RawHeader, err = core.HeaderFromProto(in.Header)
	if err != nil {
		return nil, err
	}

	out.Commit, err = core.CommitFromProto(in.Commit)
	if err != nil {
		return nil, err
	}

	out.ValidatorSet, err = core.ValidatorSetFromProto(in.ValidatorSet)
	if err != nil {
		return nil, err
	}

	out.DAH, err = da.DataAvailabilityHeaderFromProto(in.Dah)
	if err != nil {
		return nil, err
	}

	return out, nil
}

// msgIDCacheSize bounds the number of messages whose ID [MsgID] remembers. It
// holds the variants of a header that Bridge Nodes gossip at a few heights.
const msgIDCacheSize = 512

// msgIDs maps the hash of a message's data to its ID, so that only the first
// copy of a message is validated.
var msgIDs, _ = lru.New[[blake2b.Size256]byte, string](msgIDCacheSize)

// MsgID computes an id for a pubsub message. Only a valid header gets an id
// that comes from its block ID. Any other message gets the hash of its data.
func MsgID(pmsg *pb.Message) string {
	hash := blake2b.Sum256(pmsg.GetData())
	if id, ok := msgIDs.Get(hash); ok {
		return id
	}

	id := string(hash[:])
	// There is nothing we can do about an error, and it will be anyway caught during validation.
	// We also *have* to return some ID for the msg, so give the hash of even faulty msg
	eh, err := UnmarshalExtendedHeader(pmsg.GetData())
	if err == nil && eh.Validate() == nil {
		id = blockMsgID(eh)
	}
	msgIDs.Add(hash, id)
	return id
}

// blockMsgID is the id of the message that gossips the given valid header.
func blockMsgID(eh *ExtendedHeader) string {
	// IMPORTANT NOTE:
	// Due to the nature of the Tendermint consensus, validators don't necessarily collect commit
	// signatures from the entire validator set, but only the minimum required amount of them (>2/3 of
	// voting power). In addition, signatures are collected asynchronously. Therefore, each validator
	// may have a different set of signatures that pass the minimum required voting power threshold,
	// causing nondeterminism in the header message gossiped over the network. Subsequently, this
	// causes message duplicates as each Bridge Node, connected to a personal validator, sends the
	// validator's own view of commits of effectively the same header.
	//
	// To solve the nondeterminism problem above, we don't compute msg id on message body and take
	// the actual header hash as an id.
	return eh.Commit.BlockID.String()
}
