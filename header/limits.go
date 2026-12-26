package header

import (
	"errors"
	"fmt"

	core "github.com/cometbft/cometbft/types"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
)

// ErrTooManyElements is returned for an encoded header that has more elements
// in a repeated field than any valid header.
var ErrTooManyElements = errors.New("header has too many elements in a repeated field")

// maxAxisRoots is the number of row roots, and of column roots, in the header
// of the largest extended square.
const maxAxisRoots = 2 * appconsts.SquareSizeUpperBound

// repeatedFieldLimits has the maximum number of elements in each repeated field
// of a valid header. The keys are the number of the message in ExtendedHeader and
// the number of the repeated field in that message.
var repeatedFieldLimits = map[protowire.Number]map[protowire.Number]int{
	// commit: one signature for each validator
	2: {4: core.MaxVotesCount},
	// validator_set: validators
	3: {1: core.MaxVotesCount},
	// dah: row_roots and column_roots
	4: {1: maxAxisRoots, 2: maxAxisRoots},
}

// checkRepeatedFields checks the number of elements in the repeated fields of an
// encoded ExtendedHeader without decoding them. An element can be much larger in
// memory than on the wire, so the check must run before the header is decoded.
func checkRepeatedFields(data []byte) error {
	type fieldID struct{ parent, field protowire.Number }
	// The decoder merges all occurrences of a message, so the counts are per header.
	counts := make(map[fieldID]int)
	return rangeFields(data, func(parent protowire.Number, message []byte) error {
		limits, ok := repeatedFieldLimits[parent]
		if !ok {
			return nil
		}
		return rangeFields(message, func(field protowire.Number, _ []byte) error {
			limit, ok := limits[field]
			if !ok {
				return nil
			}
			id := fieldID{parent: parent, field: field}
			counts[id]++
			if counts[id] > limit {
				return fmt.Errorf("%w: field %d.%d, max %d", ErrTooManyElements, parent, field, limit)
			}
			return nil
		})
	})
}

// rangeFields calls fn for each length-delimited field of an encoded message.
func rangeFields(data []byte, fn func(num protowire.Number, value []byte) error) error {
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return protowire.ParseError(n)
		}
		data = data[n:]

		n = protowire.ConsumeFieldValue(num, typ, data)
		if n < 0 {
			return protowire.ParseError(n)
		}
		if typ == protowire.BytesType {
			value, _ := protowire.ConsumeBytes(data)
			if err := fn(num, value); err != nil {
				return err
			}
		}
		data = data[n:]
	}
	return nil
}
