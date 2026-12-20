package shrex_getter //nolint:stylecheck // underscore in pkg name will be fixed with shrex refactoring

import (
	"errors"
	"fmt"
	"io"
)

var errResponseTooLarge = errors.New("response is larger than any valid response")

// limitedResponse reads a response of at most limit bytes. A peer can otherwise
// make the client buffer a response far larger than the square allows before the
// response is verified.
type limitedResponse struct {
	resp  io.ReaderFrom
	limit int64
}

func limitResponse(resp io.ReaderFrom, limit int) *limitedResponse {
	return &limitedResponse{resp: resp, limit: int64(limit)}
}

func (l *limitedResponse) ReadFrom(r io.Reader) (int64, error) {
	// Allow one byte past the limit to tell a response of exactly limit bytes
	// from a larger one.
	lr := &io.LimitedReader{R: r, N: l.limit + 1}
	n, err := l.resp.ReadFrom(lr)
	if lr.N == 0 {
		return n, fmt.Errorf("%w: more than %d bytes", errResponseTooLarge, l.limit)
	}
	return n, err
}
