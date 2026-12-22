package getters

import (
	"context"
	"errors"
	"fmt"
	"time"

	logging "github.com/ipfs/go-log/v2"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	libshare "github.com/celestiaorg/go-square/v4/share"
	"github.com/celestiaorg/rsmt2d"

	"github.com/celestiaorg/celestia-node/header"
	"github.com/celestiaorg/celestia-node/libs/utils"
	"github.com/celestiaorg/celestia-node/share/eds/byzantine"
	"github.com/celestiaorg/celestia-node/share/shwap"
)

var (
	tracer = otel.Tracer("share/getters")
	log    = logging.Logger("share/getters")
)

var _ shwap.Getter = (*CascadeGetter)(nil)

// CascadeGetter implements custom shwap.Getter that composes multiple Getter implementations in
// "cascading" order.
//
// See cascade func for details on cascading.
type CascadeGetter struct {
	getters []shwap.Getter
}

// NewCascadeGetter instantiates a new CascadeGetter from given shwap.Getters with given interval.
func NewCascadeGetter(getters []shwap.Getter) *CascadeGetter {
	return &CascadeGetter{
		getters: getters,
	}
}

// GetSamples gets samples from any of registered shwap.Getters in cascading order.
func (cg *CascadeGetter) GetSamples(ctx context.Context, hdr *header.ExtendedHeader,
	indices []shwap.SampleCoords,
) (_ []shwap.Sample, err error) {
	ctx, span := tracer.Start(ctx, "cascade/get-samples", trace.WithAttributes(
		attribute.Int64("height", int64(hdr.Height())),
		attribute.Int("amount", len(indices)),
	))
	defer utils.SetStatusAndEnd(span, err)

	get := func(ctx context.Context, get shwap.Getter) ([]shwap.Sample, error) {
		return get.GetSamples(ctx, hdr, indices)
	}

	return cascadeGetters(ctx, cg.getters, get)
}

// GetEDS gets a full EDS from any of registered shwap.Getters in cascading order.
func (cg *CascadeGetter) GetEDS(
	ctx context.Context, header *header.ExtendedHeader,
) (_ *rsmt2d.ExtendedDataSquare, err error) {
	ctx, span := tracer.Start(ctx, "cascade/get-eds", trace.WithAttributes(
		attribute.Int64("height", int64(header.Height())),
	))
	defer utils.SetStatusAndEnd(span, err)

	get := func(ctx context.Context, get shwap.Getter) (*rsmt2d.ExtendedDataSquare, error) {
		return get.GetEDS(ctx, header)
	}

	return cascadeGetters(ctx, cg.getters, get)
}

// GetRow gets row shares from any of registered shwap.Getters in cascading
// order.
func (cg *CascadeGetter) GetRow(
	ctx context.Context,
	header *header.ExtendedHeader,
	rowIdx int,
) (_ shwap.Row, err error) {
	ctx, span := tracer.Start(ctx, "cascade/get-row", trace.WithAttributes(
		attribute.Int64("height", int64(header.Height())),
		attribute.Int("rowIndex", rowIdx),
	))
	defer utils.SetStatusAndEnd(span, err)

	get := func(ctx context.Context, get shwap.Getter) (shwap.Row, error) {
		return get.GetRow(ctx, header, rowIdx)
	}
	return cascadeGetters(ctx, cg.getters, get)
}

// GetNamespaceData gets NamespacedShares from any of registered shwap.Getters in cascading
// order.
func (cg *CascadeGetter) GetNamespaceData(
	ctx context.Context,
	header *header.ExtendedHeader,
	namespace libshare.Namespace,
) (_ shwap.NamespaceData, err error) {
	ctx, span := tracer.Start(ctx, "cascade/get-shares-by-namespace", trace.WithAttributes(
		attribute.Int64("height", int64(header.Height())),
		attribute.String("namespace", namespace.String()),
	))
	defer utils.SetStatusAndEnd(span, err)

	get := func(ctx context.Context, get shwap.Getter) (shwap.NamespaceData, error) {
		return get.GetNamespaceData(ctx, header, namespace)
	}

	return cascadeGetters(ctx, cg.getters, get)
}

func (cg *CascadeGetter) GetRangeNamespaceData(
	ctx context.Context,
	header *header.ExtendedHeader,
	from, to int,
) (_ shwap.RangeNamespaceData, err error) {
	ctx, span := tracer.Start(
		ctx,
		"cascade/get-shares-range",
		trace.WithAttributes(
			attribute.Int64("height", int64(header.Height())),
			attribute.Int("from", from),
			attribute.Int("to", to),
		))
	defer utils.SetStatusAndEnd(span, err)

	if from < 0 || to < 0 {
		return shwap.RangeNamespaceData{},
			fmt.Errorf("negative indexes are not allowed: %d-%d", from, to)
	}
	if from >= to {
		return shwap.RangeNamespaceData{},
			fmt.Errorf("start must not be bigger or eqaul to end: %d-%d", from, to)
	}

	get := func(ctx context.Context, get shwap.Getter) (shwap.RangeNamespaceData, error) {
		return get.GetRangeNamespaceData(ctx, header, from, to)
	}

	return cascadeGetters(ctx, cg.getters, get)
}

// cascade implements a cascading retry algorithm for getting a value from multiple sources.
// Cascading implies trying the sources one-by-one in the given order with the
// given interval until either:
//   - One of the sources returns the value
//   - All of the sources errors
//   - Context is canceled
//
// NOTE: New source attempts after interval do suspend running sources in progress.
func cascadeGetters[V any](
	ctx context.Context,
	getters []shwap.Getter,
	get func(context.Context, shwap.Getter) (V, error),
) (V, error) {
	var zero V

	if len(getters) == 0 {
		return zero, errors.New("no getters provided")
	}

	ctx, span := tracer.Start(ctx, "cascade", trace.WithAttributes(
		attribute.Int("total-getters", len(getters)),
	))

	minTimeout := time.Duration(0)
	_, ok := ctx.Deadline()
	if !ok {
		// in this case minTimeout will be applied for all getters,so each of them
		// will have 1 minute timeout.
		minTimeout = time.Minute
	}

	// will compile errors from getters in the case they all fail
	var gettersErr error
	for i, getter := range getters {
		log.Debugf("cascade: launching getter #%d", i)
		span.AddEvent("getter launched", trace.WithAttributes(attribute.Int("getter_idx", i)))

		// we split the timeout between left getters
		// once async cascadegetter is implemented, we can remove this
		getCtx, cancel := utils.CtxWithSplitTimeout(ctx, len(getters)-i, minTimeout)
		val, err := get(getCtx, getter)
		cancel()
		if err == nil {
			utils.SetStatusAndEnd(span, nil)
			return val, nil
		}
		if errors.Is(err, shwap.ErrOperationNotSupported) {
			continue
		}
		gettersErr = errors.Join(gettersErr, err)

		log.Debugw("cascade: getter failed", "getter_idx", i, "error", err)
		span.RecordError(err, trace.WithAttributes(attribute.Int("getter_idx", i)))

		if errors.Is(err, shwap.ErrInvalidID) {
			// short circuit if the request is invalid: every getter rejects it the same
			// way, and a network getter would wait on peers until the deadline.
			utils.SetStatusAndEnd(span, err)
			return zero, err
		}

		var byzantineErr *byzantine.ErrByzantine
		if errors.As(err, &byzantineErr) {
			// short circuit if byzantine data was detected: the square is provably
			// incorrectly encoded, so there is no point trying the remaining getters.
			utils.SetStatusAndEnd(span, byzantineErr)
			return zero, byzantineErr
		}

		if ctx.Err() != nil {
			utils.SetStatusAndEnd(span, ctx.Err())
			return zero, ctx.Err()
		}
	}

	err := fmt.Errorf("all getters failed: %w", gettersErr)
	utils.SetStatusAndEnd(span, err)
	return zero, err
}
