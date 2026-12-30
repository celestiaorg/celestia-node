package shrex_getter

import (
	"context"
	"errors"
	"fmt"
	"time"

	logging "github.com/ipfs/go-log/v2"
	libpeer "github.com/libp2p/go-libp2p/core/peer"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"

	libshare "github.com/celestiaorg/go-square/v4/share"
	"github.com/celestiaorg/rsmt2d"

	"github.com/celestiaorg/celestia-node/header"
	"github.com/celestiaorg/celestia-node/libs/utils"
	"github.com/celestiaorg/celestia-node/share"
	"github.com/celestiaorg/celestia-node/share/availability"
	"github.com/celestiaorg/celestia-node/share/eds"
	"github.com/celestiaorg/celestia-node/share/shwap"
	"github.com/celestiaorg/celestia-node/share/shwap/p2p/shrex"
	"github.com/celestiaorg/celestia-node/share/shwap/p2p/shrex/peers"
)

var (
	tracer = otel.Tracer("shrex/getter")
	meter  = otel.Meter("shrex/getter")
	log    = logging.Logger("shrex/getter")
)

var _ shwap.Getter = (*Getter)(nil)

const (
	// defaultMinRequestTimeout value is set according to observed time taken by healthy peer to
	// serve getEDS request for block size 256
	defaultMinRequestTimeout = time.Minute // should be >= shrexeds server write timeout
	defaultMinAttemptsCount  = 3
	// Keep a default DAS round parallel without letting larger requests grow concurrency.
	maxConcurrentSampleRequests = 16
)

// Getter is a share.Getter that uses the shrex protocol to retrieve shares.
type Getter struct {
	client *shrex.Client

	fullPeerManager     *peers.Manager
	archivalPeerManager *peers.Manager

	// minRequestTimeout limits minimal timeout given to single peer by getter for serving the request.
	minRequestTimeout time.Duration
	// minAttemptsCount will be used to split request timeout into multiple attempts. It will allow to
	// attempt multiple peers in scope of one request before context timeout is reached
	minAttemptsCount int

	availabilityWindow time.Duration

	metrics *metrics
}

func NewGetter(
	client *shrex.Client,
	fullPeerManager *peers.Manager,
	archivalManager *peers.Manager,
	availWindow time.Duration,
) *Getter {
	s := &Getter{
		client:              client,
		fullPeerManager:     fullPeerManager,
		archivalPeerManager: archivalManager,
		minRequestTimeout:   defaultMinRequestTimeout,
		minAttemptsCount:    defaultMinAttemptsCount,
		availabilityWindow:  availWindow,
	}

	return s
}

func (sg *Getter) Start(ctx context.Context) error {
	err := sg.fullPeerManager.Start(ctx)
	if err != nil {
		return err
	}
	return sg.archivalPeerManager.Start(ctx)
}

func (sg *Getter) Stop(ctx context.Context) error {
	err := sg.fullPeerManager.Stop(ctx)
	if err != nil {
		return err
	}
	return sg.archivalPeerManager.Stop(ctx)
}

func (sg *Getter) GetSamples(
	ctx context.Context,
	header *header.ExtendedHeader,
	coords []shwap.SampleCoords,
) (_ []shwap.Sample, err error) {
	// short circuit if the data root is empty
	if header.DAH.Equals(share.EmptyEDSRoots()) {
		return emptySamples(coords)
	}

	ctx, span := tracer.Start(ctx, "shrex/get-samples")
	defer func() {
		utils.SetStatusAndEnd(span, err)
	}()

	requests := make([]shwap.SampleID, len(coords))
	for i, coord := range coords {
		sID, err := shwap.NewSampleID(header.Height(), coord, len(header.DAH.RowRoots))
		if err != nil {
			return nil, fmt.Errorf("failed to create a sampleID from the coordinates: %w", err)
		}
		requests[i] = sID
	}

	samples := make([]shwap.Sample, len(requests))
	errGroup, ctx := errgroup.WithContext(ctx)
	errGroup.SetLimit(maxConcurrentSampleRequests)

	for i, request := range requests {
		logger := log.With(
			"source", "shrex_getter",
			"request_type", request.Name(),
			"hash", header.DAH.String(),
			"rowIndex", request.RowIndex,
			"colIndex", request.ShareIndex,
		)
		errGroup.Go(func() error {
			req := func(ctx context.Context, peer libpeer.ID) (int64, time.Duration, error) {
				return sg.client.Get(ctx, &request, limitResponse(&samples[i], shwap.MaxSampleSize()), peer)
			}
			verify := func() error {
				if samples[i].IsEmpty() {
					return errors.New("nil response")
				}
				return samples[i].Verify(header.DAH, request.RowIndex, request.ShareIndex)
			}
			return sg.executeRequest(ctx, logger, header, request.Name(), req, verify)
		})
	}

	// Wait for all sample requests to complete. On partial failures, we return
	// whatever samples were successfully retrieved along with the error.
	// Callers should check both the returned samples slice and error - a non-nil
	// error with non-empty samples indicates partial success.
	err = errGroup.Wait()
	// The returned slice is positionally aligned with the requested coords:
	// samples[i] corresponds to coords[i], and a sample that was not retrieved is
	// left empty (IsEmpty) rather than removed. Compacting the slice here would
	// break callers that index results by request position (e.g. light
	// availability and GetShare).
	return samples, err
}

func (sg *Getter) GetRow(ctx context.Context, header *header.ExtendedHeader, rowIndex int) (shwap.Row, error) {
	request, err := shwap.NewRowID(header.Height(), rowIndex, len(header.DAH.RowRoots))
	if err != nil {
		return shwap.Row{}, err
	}

	// short circuit if the data root is empty
	if header.DAH.Equals(share.EmptyEDSRoots()) {
		row, err := shwap.RowFromEDS(share.EmptyEDS(), rowIndex, shwap.Left)
		if err != nil {
			return shwap.Row{}, fmt.Errorf("getting row from empty EDS: %w", err)
		}
		return row, nil
	}

	ctx, span := tracer.Start(ctx, "shrex/get-row")
	defer func() {
		utils.SetStatusAndEnd(span, err)
	}()

	response := shwap.Row{}

	logger := log.With(
		"source", "shrex_getter",
		"request_type", request.Name(),
		"hash", header.DAH.String(),
		"rowIndex", rowIndex,
	)

	req := func(ctx context.Context, peer libpeer.ID) (int64, time.Duration, error) {
		limit := shwap.MaxRowSize(len(header.DAH.RowRoots) / 2)
		return sg.client.Get(ctx, &request, limitResponse(&response, limit), peer)
	}

	verify := func() error {
		if response.IsEmpty() {
			return errors.New("nil response")
		}
		return response.Verify(header.DAH, rowIndex)
	}

	err = sg.executeRequest(ctx, logger, header, request.Name(), req, verify)
	if err != nil {
		return shwap.Row{}, err
	}

	return response, nil
}

func (sg *Getter) GetEDS(ctx context.Context, header *header.ExtendedHeader) (*rsmt2d.ExtendedDataSquare, error) {
	// short circuit if the data root is empty
	if header.DAH.Equals(share.EmptyEDSRoots()) {
		return share.EmptyEDS(), nil
	}

	var err error
	ctx, span := tracer.Start(ctx, "shrex/get-eds")
	defer func() {
		utils.SetStatusAndEnd(span, err)
	}()

	request, err := shwap.NewEdsID(header.Height())
	if err != nil {
		return nil, err
	}

	response := &edsResponse{odsSize: len(header.DAH.RowRoots) / 2}

	logger := log.With(
		"source", "shrex_getter",
		"request_type", request.Name(),
		"hash", header.DAH.String(),
	)

	req := func(ctx context.Context, peer libpeer.ID) (int64, time.Duration, error) {
		response.shares = nil
		return sg.client.Get(ctx, &request, response, peer)
	}

	build := func() error {
		if response.shares == nil {
			return errors.New("nil response")
		}
		return response.verify(ctx, header.DAH)
	}

	err = sg.executeRequest(ctx, logger, header, request.Name(), req, build)
	if err != nil {
		return nil, err
	}
	if response.eds == nil {
		return nil, errors.New("shrex/eds: verified response missing reconstructed square")
	}
	return response.eds.ExtendedDataSquare, nil
}

func (sg *Getter) GetNamespaceData(
	ctx context.Context,
	header *header.ExtendedHeader,
	namespace libshare.Namespace,
) (shwap.NamespaceData, error) {
	err := namespace.ValidateForData()
	if err != nil {
		return nil, err
	}

	ctx, span := tracer.Start(ctx, "shrex/get-shares-by-namespace", trace.WithAttributes(
		attribute.String("namespace", namespace.String()),
	))
	defer func() {
		utils.SetStatusAndEnd(span, err)
	}()

	// verify that the namespace could exist inside the roots before starting network requests
	dah := header.DAH
	rowIdxs, err := share.RowsWithNamespace(dah, namespace)
	if err != nil {
		return nil, err
	}
	if len(rowIdxs) == 0 {
		return shwap.NamespaceData{}, nil
	}

	request, err := shwap.NewNamespaceDataID(header.Height(), namespace)
	if err != nil {
		return nil, err
	}
	response := shwap.NamespaceData{}

	logger := log.With(
		"source", "shrex_getter",
		"request_type", request.Name(),
		"hash", dah.String(),
		"namespace", namespace.String(),
	)

	req := func(ctx context.Context, peer libpeer.ID) (int64, time.Duration, error) {
		// The server sends one RowNamespaceData for each row that may hold the namespace.
		limit := len(rowIdxs) * shwap.MaxRowNamespaceDataSize(len(dah.RowRoots)/2)
		return sg.client.Get(ctx, &request, limitResponse(&response, limit), peer)
	}

	verify := func() error {
		if response.IsEmpty() {
			return errors.New("nil response")
		}
		return response.Verify(dah, namespace)
	}

	err = sg.executeRequest(ctx, logger, header, request.Name(), req, verify)
	if err != nil {
		return nil, err
	}

	return response, nil
}

func (sg *Getter) GetRangeNamespaceData(
	ctx context.Context,
	header *header.ExtendedHeader,
	from, to int,
) (shwap.RangeNamespaceData, error) {
	var err error
	ctx, span := tracer.Start(ctx, "shrex/get-range-namespace-data", trace.WithAttributes(
		attribute.Int64("height", int64(header.Height())),
		attribute.Int("from", from),
		attribute.Int("to", to),
	))
	defer func() {
		utils.SetStatusAndEnd(span, err)
	}()

	// short circuit if the data root is empty
	if header.DAH.Equals(share.EmptyEDSRoots()) {
		return shwap.RangeNamespaceData{}, nil
	}

	edsID, err := shwap.NewEdsID(header.Height())
	if err != nil {
		return shwap.RangeNamespaceData{}, err
	}

	request, err := shwap.NewRangeNamespaceDataID(edsID, from, to, len(header.DAH.RowRoots)/2)
	if err != nil {
		return shwap.RangeNamespaceData{}, err
	}

	response := shwap.RangeNamespaceData{}

	logger := log.With(
		"source", "shrex_getter",
		"request_type", request.Name(),
		"hash", header.DAH.String(),
		"from", from,
		"to", to,
	)

	// The server sends one RowNamespaceData for each row the range spans.
	odsSize := len(header.DAH.RowRoots) / 2
	limit := ((to-1)/odsSize - from/odsSize + 1) * shwap.MaxRowNamespaceDataSize(odsSize)
	req := func(ctx context.Context, peer libpeer.ID) (int64, time.Duration, error) {
		return sg.client.Get(ctx, &request, limitResponse(&response, limit), peer)
	}

	verify := func() error {
		if response.IsEmpty() {
			return errors.New("nil response")
		}

		fromCoords, err := shwap.SampleCoordsFrom1DIndex(from, len(header.DAH.RowRoots)/2)
		if err != nil {
			return err
		}
		// `to-1` to make an inclusive coordinate of the range
		toCoords, err := shwap.SampleCoordsFrom1DIndex(to-1, len(header.DAH.RowRoots)/2)
		if err != nil {
			return err
		}

		return response.VerifyInclusion(
			fromCoords,
			toCoords,
			len(header.DAH.RowRoots)/2,
			header.DAH.RowRoots[fromCoords.Row:toCoords.Row+1])
	}

	err = sg.executeRequest(ctx, logger, header, request.Name(), req, verify)
	if err != nil {
		return shwap.RangeNamespaceData{}, err
	}

	return response, nil
}

func (sg *Getter) getPeer(
	ctx context.Context,
	header *header.ExtendedHeader,
) (libpeer.ID, peers.DoneFunc, error) {
	if !availability.IsWithinWindow(header.Time(), sg.availabilityWindow) {
		p, df, err := sg.archivalPeerManager.Peer(ctx, header.DAH.Hash(), header.Height())
		return p, df, err
	}
	return sg.fullPeerManager.Peer(ctx, header.DAH.Hash(), header.Height())
}

// requestFn defines a function type that wraps the actual request logic as a closure.
// The closure captures additional request parameters and then executes
// the request with the provided context and peer ID, returning the received byte count and
// payload-read duration.
type requestFn func(context.Context, libpeer.ID) (int64, time.Duration, error)

// handleFn defines a function type that wraps response handling logic as a closure.
// The closure captures the response data and validation parameters performing the verification.
type handleFn func() error

// executeRequest performs a request operation with automatic peer management
// and retry logic. It orchestrates the complete request lifecycle including peer selection,
// request execution, response handling, and peer scoring management.
//
// The method continuously attempts to find suitable peers and execute requests until
// successful or context cancellation.
func (sg *Getter) executeRequest(
	ctx context.Context,
	logger *zap.SugaredLogger,
	extHeader *header.ExtendedHeader,
	reqType string,
	req requestFn,
	handle handleFn,
) error {
	var (
		attempt int
		err     error
	)

	for {
		if ctx.Err() != nil {
			sg.metrics.recordAttempts(ctx, reqType, attempt, false)
			return errors.Join(err, ctx.Err())
		}
		attempt++
		start := time.Now()

		peer, setStatus, getErr := sg.getPeer(ctx, extHeader)
		if getErr != nil {
			logger.Debugw("couldn't find peer",
				"err", getErr,
				"finished (s)", time.Since(start))
			sg.metrics.recordAttempts(ctx, reqType, attempt, false)
			return errors.Join(err, getErr)
		}

		reqStart := time.Now()
		reqCtx, cancel := utils.CtxWithSplitTimeout(ctx, sg.minAttemptsCount-attempt+1, sg.minRequestTimeout)

		bytesRead, payloadDuration, getErr := req(reqCtx, peer)
		cancel()
		switch {
		case getErr == nil:
			verifyErr := handle()
			if verifyErr != nil {
				getErr = verifyErr
				setStatus(peers.ResultBlacklistPeer)
				break
			}
			// report throughput of verified data only, so a peer can't earn a good score by
			// serving invalid responses fast
			setStatus(peers.ResultNoop, peers.TransferStats{Bytes: bytesRead, Duration: payloadDuration})
			sg.metrics.recordAttempts(ctx, reqType, attempt, true)
			return nil
		case ctx.Err() != nil:
			// The caller stopped the request; this says nothing about the peer's health.
			setStatus(peers.ResultNoop)
		case errors.Is(getErr, context.DeadlineExceeded),
			errors.Is(getErr, context.Canceled):
			setStatus(peers.ResultCooldownPeer)
		case errors.Is(getErr, shrex.ErrNotFound):
			getErr = shwap.ErrNotFound
			setStatus(peers.ResultCooldownPeerNoPenalty)
		case errors.Is(getErr, shrex.ErrResourceExhausted):
			// peer is temporarily overloaded, not misbehaving; put it on cooldown so
			// the peer manager won't hand it out again until it has had time to recover,
			// then immediately try the next available peer.
			setStatus(peers.ResultCooldownPeer)
		case errors.Is(getErr, shrex.ErrInvalidResponse):
			setStatus(peers.ResultBlacklistPeer)
		default:
			setStatus(peers.ResultCooldownPeer)
		}

		if !shrex.ErrorContains(err, getErr) {
			err = errors.Join(err, getErr)
		}
		logger.Debugw("request failed",
			"peer", peer.String(),
			"attempt", attempt,
			"err", getErr,
			"finished (s)", time.Since(reqStart),
		)
	}
}

// emptySamples returns samples from the pregenerated empty EDS for the given coordinates.
func emptySamples(coords []shwap.SampleCoords) ([]shwap.Sample, error) {
	const emptyEDSSize = 2 // empty EDS is 2x2 (1x1 ODS extended)
	for _, coord := range coords {
		if coord.Row >= emptyEDSSize || coord.Col >= emptyEDSSize {
			return nil, fmt.Errorf("row=%d col=%d >= %d: %w", coord.Row, coord.Col, emptyEDSSize, shwap.ErrOutOfBounds)
		}
	}

	samples := make([]shwap.Sample, len(coords))
	for i, coord := range coords {
		smpl, err := eds.EmptyAccessor.Sample(context.Background(), coord)
		if err != nil {
			return nil, fmt.Errorf("getting sample from empty EDS: %w", err)
		}
		samples[i] = smpl
	}
	return samples, nil
}
