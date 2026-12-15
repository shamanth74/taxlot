package engine

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/shamanth74/taxlot/internal/domain"
	"github.com/shopspring/decimal"
)

var (
	// ErrInvalidTrade indicates one or more input trades failed domain validation.
	ErrInvalidTrade = errors.New("invalid trade")
	// ErrDuplicateTrade indicates two input trades share the same TradeKey.
	ErrDuplicateTrade = errors.New("duplicate trade")
	// ErrAmbiguousOrder indicates same-day trades lack unambiguous chronological ordering
	// where the order can affect FIFO matching results.
	ErrAmbiguousOrder = errors.New("ambiguous same-day trade order")
	// ErrInsufficientHoldings indicates a SELL trade exceeds available FIFO holdings.
	ErrInsufficientHoldings = errors.New("insufficient holdings")
	// ErrQuantityOverflow indicates aggregate share quantities in a holding bucket exceed int64.
	ErrQuantityOverflow = errors.New("quantity overflow")
)

// Result contains the complete output of a pure FIFO matching run.
type Result struct {
	MatchedLots []domain.MatchedLot
	OpenLots    []domain.OpenLot
}

type matchedEntry struct {
	lot        domain.MatchedLot
	sellTime   time.Time
	consumeSeq int
}

// MatchFIFO runs deterministic FIFO lot matching per (Broker, Account, ISIN).
// It never mutates the caller's trades slice and returns no partial results on error.
//
// Attribution convention: when same-day trades have missing or equal ExecutedAt
// timestamps and their order cannot alter financial FIFO outcomes (e.g., partial
// fills at the same price, or same-price sells consuming uniform prior lots),
// BuyTradeKey/SellTradeKey attribution falls back deterministically to
// (Side, Exchange, OrderID, TradeID) and sets UnverifiedOrder=true on affected
// lots so downstream explanations never claim verified intra-day execution order.
//
// Worst-case complexity for N trades across B buckets (with bounded-precision
// prices): O(N log N) time (sorting buckets and matched output; matching and
// amortized uniform-lot checks run in O(N) total across all buckets) and O(N) space.
func MatchFIFO(trades []domain.Trade) (Result, error) {
	if len(trades) == 0 {
		return Result{}, nil
	}

	keys, buckets, err := validateAndGroup(trades)
	if err != nil {
		return Result{}, err
	}

	var matched []matchedEntry
	var openLots []domain.OpenLot

	for _, key := range keys {
		bucketMatched, bucketOpen, err := matchBucket(key, buckets[key])
		if err != nil {
			return Result{}, err
		}
		matched = append(matched, bucketMatched...)
		openLots = append(openLots, bucketOpen...)
	}

	slices.SortFunc(matched, compareMatchedEntries)

	res := Result{
		MatchedLots: make([]domain.MatchedLot, len(matched)),
		OpenLots:    openLots,
	}
	for i, entry := range matched {
		res.MatchedLots[i] = entry.lot
	}
	return res, nil
}

func validateAndGroup(trades []domain.Trade) ([]domain.HoldingKey, map[domain.HoldingKey][]domain.Trade, error) {
	var errs []error
	seen := make(map[domain.TradeKey]struct{}, len(trades))
	buckets := make(map[domain.HoldingKey][]domain.Trade)

	for i, tr := range trades {
		if err := tr.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("%w: trade[%d] (%+v): %w", ErrInvalidTrade, i, tr.Key(), err))
			continue
		}
		tk := tr.Key()
		if _, exists := seen[tk]; exists {
			errs = append(errs, fmt.Errorf("%w: %+v", ErrDuplicateTrade, tk))
			continue
		}
		seen[tk] = struct{}{}
		hk := tr.HoldingKey()
		buckets[hk] = append(buckets[hk], tr)
	}

	if len(errs) > 0 {
		return nil, nil, errors.Join(errs...)
	}

	keys := make([]domain.HoldingKey, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, compareHoldingKeys)
	return keys, buckets, nil
}

func matchBucket(key domain.HoldingKey, bucket []domain.Trade) ([]matchedEntry, []domain.OpenLot, error) {
	slices.SortFunc(bucket, compareTrades)

	var queue []domain.OpenLot
	head := 0
	var availQty int64
	var matched []matchedEntry

	for dayStart := 0; dayStart < len(bucket); {
		day := bucket[dayStart].TradeDate
		dayEnd := dayStart + 1
		hasZeroTime := bucket[dayStart].ExecutedAt.IsZero()
		for dayEnd < len(bucket) && bucket[dayEnd].TradeDate == day {
			if bucket[dayEnd].ExecutedAt.IsZero() {
				hasZeroTime = true
			}
			dayEnd++
		}

		dayTrades := bucket[dayStart:dayEnd]
		for batchStart := 0; batchStart < len(dayTrades); {
			batchEnd := len(dayTrades)
			if !hasZeroTime {
				batchEnd = batchStart + 1
				for batchEnd < len(dayTrades) && dayTrades[batchEnd].ExecutedAt.Equal(dayTrades[batchStart].ExecutedAt) {
					batchEnd++
				}
			}

			batch := dayTrades[batchStart:batchEnd]
			var err error
			head, availQty, matched, err = processBatch(key, batch, &queue, head, availQty, matched)
			if err != nil {
				return nil, nil, err
			}
			batchStart = batchEnd
		}

		dayStart = dayEnd
	}

	var openLots []domain.OpenLot
	if head < len(queue) {
		openLots = make([]domain.OpenLot, len(queue)-head)
		copy(openLots, queue[head:])
	}
	return matched, openLots, nil
}

func processBatch(
	key domain.HoldingKey,
	batch []domain.Trade,
	queue *[]domain.OpenLot,
	head int,
	availQty int64,
	matched []matchedEntry,
) (int, int64, []matchedEntry, error) {
	if len(batch) == 1 {
		tr := batch[0]
		if tr.Side == domain.SideBuy {
			nextAvail, err := addInt64(availQty, tr.Quantity)
			if err != nil {
				return 0, 0, nil, fmt.Errorf("%w: %+v on %s: %w", ErrQuantityOverflow, key, tr.TradeDate, err)
			}
			*queue = append(*queue, newOpenLot(tr, false))
			return head, nextAvail, matched, nil
		}
		if availQty < tr.Quantity {
			return 0, 0, nil, fmt.Errorf(
				"%w: %+v sell %s on %s requested %d, available %d",
				ErrInsufficientHoldings, key, tr.TradeID, tr.TradeDate, tr.Quantity, availQty,
			)
		}
		head, matched = consumeFIFO(tr, *queue, head, false, matched)
		return head, availQty - tr.Quantity, matched, nil
	}

	unverifiedBuy, unverifiedSell, err := checkBatchOrder(key, batch, (*queue)[head:], availQty)
	if err != nil {
		return 0, 0, nil, err
	}

	// Process sells before buys in a safe unordered batch: checkBatchOrder guarantees
	// availQty >= totalSellQty, so sells only consume prior lots and decrementing
	// availQty first prevents transient overflow if availQty + totalBuyQty > MaxInt64.
	for _, tr := range batch {
		if tr.Side != domain.SideSell {
			continue
		}
		head, matched = consumeFIFO(tr, *queue, head, unverifiedSell, matched)
		availQty -= tr.Quantity
	}
	for _, tr := range batch {
		if tr.Side != domain.SideBuy {
			continue
		}
		nextAvail, err := addInt64(availQty, tr.Quantity)
		if err != nil {
			return 0, 0, nil, fmt.Errorf("%w: %+v on %s: %w", ErrQuantityOverflow, key, tr.TradeDate, err)
		}
		*queue = append(*queue, newOpenLot(tr, unverifiedBuy))
		availQty = nextAvail
	}
	return head, availQty, matched, nil
}

// checkBatchOrder verifies in a single pass over batch (plus amortized O(1) per
// popped lot in consumedLotsUniform) whether an unordered same-day batch can be
// matched without affecting financial FIFO results.
func checkBatchOrder(
	key domain.HoldingKey,
	batch []domain.Trade,
	open []domain.OpenLot,
	availQty int64,
) (unverifiedBuy bool, unverifiedSell bool, err error) {
	var buyCount, sellCount int
	var totalBuyQty, totalSellQty int64
	var firstBuyPrice, firstSellPrice decimal.Decimal
	buysUniformPrice := true
	sellsUniformPrice := true

	for _, tr := range batch {
		if tr.Side == domain.SideBuy {
			if buyCount == 0 {
				firstBuyPrice = tr.Price
			} else if !tr.Price.Equal(firstBuyPrice) {
				buysUniformPrice = false
			}
			buyCount++
			totalBuyQty, err = addInt64(totalBuyQty, tr.Quantity)
			if err != nil {
				return false, false, fmt.Errorf("%w: %+v on %s buy batch: %w", ErrQuantityOverflow, key, tr.TradeDate, err)
			}
			continue
		}

		if sellCount == 0 {
			firstSellPrice = tr.Price
		} else if !tr.Price.Equal(firstSellPrice) {
			sellsUniformPrice = false
		}
		sellCount++
		totalSellQty, err = addInt64(totalSellQty, tr.Quantity)
		if err != nil {
			return false, false, fmt.Errorf("%w: %+v on %s sell batch: %w", ErrQuantityOverflow, key, tr.TradeDate, err)
		}
	}

	// Compare availQty + totalBuyQty < totalSellQty without overflowing int64.
	if availQty < totalSellQty && totalBuyQty < totalSellQty-availQty {
		return false, false, fmt.Errorf(
			"%w: %+v on %s requested %d shares across %d sells, available %d",
			ErrInsufficientHoldings, key, batch[0].TradeDate, totalSellQty, sellCount, availQty+totalBuyQty,
		)
	}

	if buyCount > 0 && sellCount > 0 && availQty < totalSellQty {
		return false, false, fmt.Errorf(
			"%w: %+v on %s has %d buys and %d sells without distinct execution times, and prior holdings (%d) are less than sell quantity (%d)",
			ErrAmbiguousOrder, key, batch[0].TradeDate, buyCount, sellCount, availQty, totalSellQty,
		)
	}

	if buyCount >= 2 && !buysUniformPrice {
		return false, false, fmt.Errorf(
			"%w: %+v on %s has %d buys at different prices without distinct execution times",
			ErrAmbiguousOrder, key, batch[0].TradeDate, buyCount,
		)
	}

	if sellCount >= 2 && (!sellsUniformPrice || !consumedLotsUniform(open, totalSellQty)) {
		return false, false, fmt.Errorf(
			"%w: %+v on %s has %d sells whose matched lots depend on intra-day order",
			ErrAmbiguousOrder, key, batch[0].TradeDate, sellCount,
		)
	}

	return buyCount >= 2, sellCount >= 2, nil
}

func addInt64(a, b int64) (int64, error) {
	if a > math.MaxInt64-b {
		return 0, fmt.Errorf("%d + %d exceeds int64", a, b)
	}
	return a + b, nil
}

func consumedLotsUniform(open []domain.OpenLot, qty int64) bool {
	if qty == 0 || len(open) == 0 {
		return true
	}
	refDate := open[0].BuyDate
	refPrice := open[0].BuyPrice
	rem := qty
	for _, lot := range open {
		if rem <= 0 {
			break
		}
		if lot.BuyDate != refDate || !lot.BuyPrice.Equal(refPrice) {
			return false
		}
		rem -= min(rem, lot.RemainingQty)
	}
	return rem == 0
}

func newOpenLot(tr domain.Trade, unverifiedOrder bool) domain.OpenLot {
	return domain.OpenLot{
		Broker:          tr.Broker,
		Account:         tr.Account,
		ISIN:            tr.ISIN,
		Symbol:          tr.Symbol,
		Exchange:        tr.Exchange,
		BuyTradeKey:     tr.Key(),
		BuyOrderID:      tr.OrderID,
		BuyDate:         tr.TradeDate,
		BuyPrice:        tr.Price,
		OriginalQty:     tr.Quantity,
		RemainingQty:    tr.Quantity,
		UnverifiedOrder: unverifiedOrder,
	}
}

func consumeFIFO(
	sell domain.Trade,
	queue []domain.OpenLot,
	head int,
	unverifiedSell bool,
	matched []matchedEntry,
) (int, []matchedEntry) {
	rem := sell.Quantity
	seq := 0

	for rem > 0 {
		lot := &queue[head]
		qty := min(rem, lot.RemainingQty)

		qtyDec := decimal.NewFromInt(qty)
		costBasis := lot.BuyPrice.Mul(qtyDec)
		proceeds := sell.Price.Mul(qtyDec)
		gain := proceeds.Sub(costBasis)

		matched = append(matched, matchedEntry{
			lot: domain.MatchedLot{
				Broker:          sell.Broker,
				Account:         sell.Account,
				ISIN:            sell.ISIN,
				BuySymbol:       lot.Symbol,
				SellSymbol:      sell.Symbol,
				BuyExchange:     lot.Exchange,
				SellExchange:    sell.Exchange,
				BuyTradeKey:     lot.BuyTradeKey,
				SellTradeKey:    sell.Key(),
				BuyOrderID:      lot.BuyOrderID,
				SellOrderID:     sell.OrderID,
				BuyDate:         lot.BuyDate,
				SellDate:        sell.TradeDate,
				Quantity:        qty,
				BuyPrice:        lot.BuyPrice,
				SellPrice:       sell.Price,
				CostBasis:       costBasis,
				Proceeds:        proceeds,
				RealizedGain:    gain,
				UnverifiedOrder: lot.UnverifiedOrder || unverifiedSell,
			},
			sellTime:   sell.ExecutedAt,
			consumeSeq: seq,
		})

		seq++
		lot.RemainingQty -= qty
		rem -= qty
		if lot.RemainingQty == 0 {
			head++
		}
	}

	return head, matched
}

func compareHoldingKeys(a, b domain.HoldingKey) int {
	return cmp.Or(
		cmp.Compare(a.Broker, b.Broker),
		cmp.Compare(a.Account, b.Account),
		cmp.Compare(a.ISIN, b.ISIN),
	)
}

// compareTrades defines a consistent, transitive, deterministic total order over
// trades within a HoldingKey bucket, including when ExecutedAt is zero or equal.
// For unordered same-price batches, the trailing (Side, Exchange, OrderID, TradeID)
// keys provide deterministic tie-breaking only and not verified execution order.
func compareTrades(a, b domain.Trade) int {
	return cmp.Or(
		a.TradeDate.Compare(b.TradeDate),
		compareOptionalTime(a.ExecutedAt, b.ExecutedAt),
		cmp.Compare(a.Side, b.Side),
		cmp.Compare(a.Exchange, b.Exchange),
		cmp.Compare(a.OrderID, b.OrderID),
		cmp.Compare(a.TradeID, b.TradeID),
	)
}

func compareOptionalTime(a, b time.Time) int {
	aZero, bZero := a.IsZero(), b.IsZero()
	if aZero != bZero {
		if aZero {
			return 1
		}
		return -1
	}
	if aZero {
		return 0
	}
	return a.Compare(b)
}

func compareMatchedEntries(a, b matchedEntry) int {
	ma, mb := a.lot, b.lot
	return cmp.Or(
		ma.SellDate.Compare(mb.SellDate),
		compareOptionalTime(a.sellTime, b.sellTime),
		cmp.Compare(ma.Broker, mb.Broker),
		cmp.Compare(ma.Account, mb.Account),
		cmp.Compare(ma.ISIN, mb.ISIN),
		cmp.Compare(ma.SellExchange, mb.SellExchange),
		cmp.Compare(ma.SellOrderID, mb.SellOrderID),
		cmp.Compare(ma.SellTradeKey.TradeID, mb.SellTradeKey.TradeID),
		cmp.Compare(a.consumeSeq, b.consumeSeq),
	)
}
