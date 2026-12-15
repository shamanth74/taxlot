package engine

import (
	"cmp"
	"errors"
	"fmt"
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
)

// Result contains the complete output of a pure FIFO matching run.
type Result struct {
	MatchedLots []domain.MatchedLot
	OpenLots    []domain.OpenLot
}

type matchedEntry struct {
	lot      domain.MatchedLot
	sellTime time.Time
}

// MatchFIFO runs deterministic FIFO lot matching per (Broker, Account, ISIN).
// It never mutates the caller's trades slice and returns no partial results on error.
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
		for dayEnd < len(bucket) && bucket[dayEnd].TradeDate == day {
			dayEnd++
		}

		dayTrades := bucket[dayStart:dayEnd]
		batches := splitDayIntoBatches(dayTrades)

		for _, batch := range batches {
			if err := checkBatchOrder(key, batch, queue[head:], availQty); err != nil {
				return nil, nil, err
			}

			for _, tr := range batch {
				switch tr.Side {
				case domain.SideBuy:
					queue = append(queue, newOpenLot(tr))
					availQty += tr.Quantity
				case domain.SideSell:
					if availQty < tr.Quantity {
						return nil, nil, fmt.Errorf(
							"%w: %+v sell %s on %s requested %d, available %d",
							ErrInsufficientHoldings, key, tr.TradeID, tr.TradeDate, tr.Quantity, availQty,
						)
					}
					var sellMatches []matchedEntry
					sellMatches, head = consumeFIFO(tr, queue, head)
					availQty -= tr.Quantity
					matched = append(matched, sellMatches...)
				}
			}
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

// splitDayIntoBatches groups trades on a single TradeDate into batches whose
// internal execution order is unknown or tied. If any trade on the date lacks
// ExecutedAt, the entire day forms one unordered batch.
func splitDayIntoBatches(dayTrades []domain.Trade) [][]domain.Trade {
	for _, tr := range dayTrades {
		if tr.ExecutedAt.IsZero() {
			return [][]domain.Trade{dayTrades}
		}
	}

	var batches [][]domain.Trade
	for start := 0; start < len(dayTrades); {
		end := start + 1
		for end < len(dayTrades) && dayTrades[end].ExecutedAt.Equal(dayTrades[start].ExecutedAt) {
			end++
		}
		batches = append(batches, dayTrades[start:end])
		start = end
	}
	return batches
}

func checkBatchOrder(key domain.HoldingKey, batch []domain.Trade, open []domain.OpenLot, availQty int64) error {
	if len(batch) < 2 {
		return nil
	}

	var buys, sells []domain.Trade
	var totalBuyQty, totalSellQty int64
	for _, tr := range batch {
		if tr.Side == domain.SideBuy {
			buys = append(buys, tr)
			totalBuyQty += tr.Quantity
		} else {
			sells = append(sells, tr)
			totalSellQty += tr.Quantity
		}
	}

	if availQty+totalBuyQty < totalSellQty {
		return fmt.Errorf(
			"%w: %+v on %s requested %d shares across %d sells, available %d",
			ErrInsufficientHoldings, key, batch[0].TradeDate, totalSellQty, len(sells), availQty+totalBuyQty,
		)
	}

	if len(buys) > 0 && len(sells) > 0 && availQty < totalSellQty {
		return fmt.Errorf(
			"%w: %+v on %s has %d buys and %d sells without distinct execution times, and prior holdings (%d) are less than sell quantity (%d)",
			ErrAmbiguousOrder, key, batch[0].TradeDate, len(buys), len(sells), availQty, totalSellQty,
		)
	}

	if len(buys) >= 2 && !allSamePrice(buys) {
		return fmt.Errorf(
			"%w: %+v on %s has %d buys at different prices without distinct execution times",
			ErrAmbiguousOrder, key, batch[0].TradeDate, len(buys),
		)
	}

	if len(sells) >= 2 && (!allSamePrice(sells) || !consumedLotsUniform(open, totalSellQty)) {
		return fmt.Errorf(
			"%w: %+v on %s has %d sells whose matched lots depend on intra-day order",
			ErrAmbiguousOrder, key, batch[0].TradeDate, len(sells),
		)
	}

	return nil
}

func allSamePrice(trades []domain.Trade) bool {
	if len(trades) < 2 {
		return true
	}
	ref := trades[0].Price
	for _, tr := range trades[1:] {
		if !tr.Price.Equal(ref) {
			return false
		}
	}
	return true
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

func newOpenLot(tr domain.Trade) domain.OpenLot {
	return domain.OpenLot{
		Broker:       tr.Broker,
		Account:      tr.Account,
		ISIN:         tr.ISIN,
		Symbol:       tr.Symbol,
		Exchange:     tr.Exchange,
		BuyTradeKey:  tr.Key(),
		BuyOrderID:   tr.OrderID,
		BuyDate:      tr.TradeDate,
		BuyPrice:     tr.Price,
		OriginalQty:  tr.Quantity,
		RemainingQty: tr.Quantity,
	}
}

func consumeFIFO(sell domain.Trade, queue []domain.OpenLot, head int) ([]matchedEntry, int) {
	rem := sell.Quantity
	var matches []matchedEntry

	for rem > 0 {
		lot := &queue[head]
		qty := min(rem, lot.RemainingQty)

		qtyDec := decimal.NewFromInt(qty)
		costBasis := lot.BuyPrice.Mul(qtyDec)
		proceeds := sell.Price.Mul(qtyDec)
		gain := proceeds.Sub(costBasis)

		matches = append(matches, matchedEntry{
			lot: domain.MatchedLot{
				Broker:       sell.Broker,
				Account:      sell.Account,
				ISIN:         sell.ISIN,
				BuySymbol:    lot.Symbol,
				SellSymbol:   sell.Symbol,
				BuyExchange:  lot.Exchange,
				SellExchange: sell.Exchange,
				BuyTradeKey:  lot.BuyTradeKey,
				SellTradeKey: sell.Key(),
				BuyOrderID:   lot.BuyOrderID,
				SellOrderID:  sell.OrderID,
				BuyDate:      lot.BuyDate,
				SellDate:     sell.TradeDate,
				Quantity:     qty,
				BuyPrice:     lot.BuyPrice,
				SellPrice:    sell.Price,
				CostBasis:    costBasis,
				Proceeds:     proceeds,
				RealizedGain: gain,
			},
			sellTime: sell.ExecutedAt,
		})

		lot.RemainingQty -= qty
		rem -= qty
		if lot.RemainingQty == 0 {
			head++
		}
	}

	return matches, head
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
		ma.BuyDate.Compare(mb.BuyDate),
		cmp.Compare(ma.BuyExchange, mb.BuyExchange),
		cmp.Compare(ma.BuyOrderID, mb.BuyOrderID),
		cmp.Compare(ma.BuyTradeKey.TradeID, mb.BuyTradeKey.TradeID),
	)
}
