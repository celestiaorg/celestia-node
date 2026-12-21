package shrex

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/celestiaorg/celestia-node/libs/utils"
	shrexpb "github.com/celestiaorg/celestia-node/share/shwap/p2p/shrex/pb"
)

// maxStatusSize bounds the status frame of a response. A status holds one enum
// field, so a few bytes suffice; the rest leaves room for new fields.
const maxStatusSize = 1024

// streamOpenTimeout bounds dialing a peer to a healthy timeout.
var streamOpenTimeout = 5 * time.Second

// Client implements client side of shrex protocol to obtain data from remote
// peers.
type Client struct {
	params *ClientParams

	host    host.Host
	metrics *Metrics
}

// NewClient creates a new shrEx client
func NewClient(params *ClientParams, host host.Host) (*Client, error) {
	if err := params.Validate(); err != nil {
		return nil, fmt.Errorf("shrex/client: parameters are not valid: %w", err)
	}
	return &Client{
		host:   host,
		params: params,
	}, nil
}

func (c *Client) WithMetrics() error {
	metrics, err := InitClientMetrics()
	if err != nil {
		return fmt.Errorf("shrex/client: init Metrics: %w", err)
	}
	c.metrics = metrics
	return nil
}

// Get requests data from the given peer and returns the received byte count and payload-read duration.
func (c *Client) Get(
	ctx context.Context,
	req request,
	resp response,
	peer peer.ID,
) (int64, time.Duration, error) {
	logger := log.With(
		"source", "client",
		"name", req.Name(),
		"height", req.Height(),
		"peer", peer.String(),
	)
	requestTime := time.Now()
	n, payloadDuration, status, err := c.doRequest(ctx, logger, req, resp, peer)
	// Surface ctx.Err() without masking typed wire errors like ErrNotFound.
	if err != nil && ctx.Err() != nil {
		err = errors.Join(err, ctx.Err())
	}
	if err != nil {
		logger.Debugw("requesting data from peer failed", "error", err)
	}
	c.metrics.observeRequest(ctx, req.Name(), status, time.Since(requestTime))
	logger.Debugw("requested data",
		"status", status, "duration",
		time.Since(requestTime), "total bytes received", n,
	)
	return n, payloadDuration, err
}

// doRequest performs a request to the given peer
// and expecting a response along with a payload that will be written into `container`.
func (c *Client) doRequest(
	ctx context.Context,
	logger *zap.SugaredLogger,
	req request,
	resp response,
	peer peer.ID,
) (int64, time.Duration, status, error) {
	streamOpenCtx, cancel := context.WithTimeout(ctx, streamOpenTimeout)
	defer cancel()

	var err error
	ctx, span := tracer.Start(ctx, "shrex/client/request")
	defer func() {
		utils.SetStatusAndEnd(span, err)
	}()

	stream, err := c.host.NewStream(streamOpenCtx, peer, ProtocolID(c.params.NetworkID(), req.Name()))
	if err != nil {
		if isResourceExhausted(err) {
			return 0, 0, statusResourceExhaustedErr, ErrResourceExhausted
		}
		return 0, 0, statusOpenStreamErr, fmt.Errorf("open stream: %w", err)
	}
	defer func() {
		utils.CloseAndLog(log, "shrex/client stream", stream)
	}()

	// Reset on ctx cancel so in-flight Read/Write returns immediately instead
	// of hanging until the stream deadline.
	stopWatch := context.AfterFunc(ctx, func() {
		stream.Reset() //nolint:errcheck
	})
	defer stopWatch()

	c.setStreamDeadlines(ctx, logger, stream)

	_, err = req.WriteTo(stream)
	if err != nil {
		return 0, 0, statusSendReqErr, fmt.Errorf("writing request: %w", err)
	}
	span.AddEvent("wrote request to stream")

	err = stream.CloseWrite()
	if err != nil {
		logger.Warnw("closing write side of the stream", "err", err)
	}

	var statusResp shrexpb.Response
	statusLength, err := readStatus(stream, &statusResp)
	if err != nil {
		if isInternalServerError(err) {
			return int64(statusLength), 0, statusInternalErr, ErrInternalServer
		}
		if isResourceExhausted(err) {
			return int64(statusLength), 0, statusResourceExhaustedErr, ErrResourceExhausted
		}
		return int64(statusLength),
			0,
			statusReadStatusErr,
			fmt.Errorf("unexpected error during reading the status from stream: %w", err)
	}
	span.AddEvent("read status from stream")

	switch statusResp.Status {
	case shrexpb.Status_OK:
	case shrexpb.Status_NOT_FOUND:
		err = ErrNotFound
		return int64(statusLength), 0, statusNotFound, err
	case shrexpb.Status_INTERNAL:
		err = ErrInternalServer
		return int64(statusLength), 0, statusInternalErr, err
	default:
		err = ErrInvalidRequest
		return int64(statusLength), 0, statusReadRespErr, err
	}

	payloadStart := time.Now()
	bytesRead, err := resp.ReadFrom(stream)
	payloadDuration := time.Since(payloadStart)
	st := statusSuccess
	if isInternalServerError(err) {
		return int64(statusLength) + bytesRead, payloadDuration, statusInternalErr, ErrInternalServer
	}
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrInvalidResponse, err)
		st = statusReadRespErr
	}

	span.AddEvent("read response from stream",
		trace.WithAttributes(attribute.Int64("size", bytesRead)))
	return int64(statusLength) + bytesRead, payloadDuration, st, err
}

func (c *Client) setStreamDeadlines(ctx context.Context, logger *zap.SugaredLogger, stream network.Stream) {
	// set read/write deadline to use context deadline if it exists
	deadline, ok := ctx.Deadline()
	if ok {
		err := stream.SetDeadline(deadline)
		if err == nil {
			return
		}
		logger.Debugw("set stream deadline", "err", err)
	}

	// if deadline not set, client read deadline defaults to server write deadline
	if c.params.WriteTimeout != 0 {
		err := stream.SetReadDeadline(time.Now().Add(c.params.WriteTimeout))
		if err != nil {
			logger.Debugw("set read deadline", "err", err)
		}
	}

	// if deadline not set, client write deadline defaults to server read deadline
	if c.params.ReadTimeout != 0 {
		err := stream.SetWriteDeadline(time.Now().Add(c.params.ReadTimeout))
		if err != nil {
			logger.Debugw("set write deadline", "err", err)
		}
	}
}

// readStatus reads the length-delimited status of a response. Unlike serde.Read,
// it checks the declared length against maxStatusSize before it allocates.
func readStatus(stream io.Reader, resp *shrexpb.Response) (int, error) {
	br := &countingByteReader{r: stream}
	size, err := binary.ReadUvarint(br)
	if err != nil {
		return br.n, err
	}
	if size > maxStatusSize {
		return br.n, fmt.Errorf("status of %d bytes exceeds %d bytes", size, maxStatusSize)
	}
	buf := make([]byte, size)
	n, err := io.ReadFull(stream, buf)
	if err != nil {
		return br.n + n, err
	}
	return br.n + n, resp.Unmarshal(buf)
}

// countingByteReader reads one byte at a time, so it never reads past the
// length prefix, and counts the bytes read.
type countingByteReader struct {
	r   io.Reader
	n   int
	buf [1]byte
}

func (c *countingByteReader) ReadByte() (byte, error) {
	if _, err := io.ReadFull(c.r, c.buf[:]); err != nil {
		return 0, err
	}
	c.n++
	return c.buf[0], nil
}
