package domain

import "github.com/shopspring/decimal"

// HoldingKey uniquely identifies an isolated FIFO holding bucket.
// For v0.1, Account is assumed to be a broker-scoped identifier, so Broker
// is included alongside Account and ISIN to prevent cross-broker collisions.
type HoldingKey struct {
	Broker  string
	Account string
	ISIN    string
}

// HoldingKey returns the FIFO isolation key for t.
func (t Trade) HoldingKey() HoldingKey {
	return HoldingKey{
		Broker:  t.Broker,
		Account: t.Account,
		ISIN:    t.ISIN,
	}
}

// OpenLot represents the unconsumed remainder of a BUY trade in a FIFO queue.
type OpenLot struct {
	Broker       string
	Account      string
	ISIN         string
	Symbol       string
	Exchange     Exchange
	BuyTradeKey  TradeKey
	BuyOrderID   string
	BuyDate      Date
	BuyPrice     decimal.Decimal
	OriginalQty  int64
	RemainingQty int64
	// UnverifiedOrder is true when this lot's FIFO queue position or BuyTradeKey
	// attribution came from an unordered same-price batch (missing or equal
	// ExecutedAt) rather than a verified chronological order.
	UnverifiedOrder bool
}

// HoldingKey returns the FIFO isolation key for l.
func (l OpenLot) HoldingKey() HoldingKey {
	return HoldingKey{
		Broker:  l.Broker,
		Account: l.Account,
		ISIN:    l.ISIN,
	}
}

// RemainingCost returns the exact acquisition cost of the unconsumed shares in l.
func (l OpenLot) RemainingCost() decimal.Decimal {
	return l.BuyPrice.Mul(decimal.NewFromInt(l.RemainingQty))
}

// MatchedLot represents one FIFO pairing between part or all of an OpenLot and a SELL trade.
type MatchedLot struct {
	Broker       string
	Account      string
	ISIN         string
	BuySymbol    string
	SellSymbol   string
	BuyExchange  Exchange
	SellExchange Exchange
	BuyTradeKey  TradeKey
	SellTradeKey TradeKey
	BuyOrderID   string
	SellOrderID  string
	BuyDate      Date
	SellDate     Date
	Quantity     int64
	BuyPrice     decimal.Decimal
	SellPrice    decimal.Decimal
	CostBasis    decimal.Decimal
	Proceeds     decimal.Decimal
	RealizedGain decimal.Decimal
	// UnverifiedOrder is true when BuyTradeKey or SellTradeKey attribution
	// involved an unordered same-price batch (missing or equal ExecutedAt).
	// Financial figures are exact, but explanations must not claim verified
	// intra-day execution order for this pairing.
	UnverifiedOrder bool
}

// HoldingKey returns the FIFO isolation key for m.
func (m MatchedLot) HoldingKey() HoldingKey {
	return HoldingKey{
		Broker:  m.Broker,
		Account: m.Account,
		ISIN:    m.ISIN,
	}
}

// HoldingDays returns the number of calendar days between BuyDate and SellDate.
// It uses integer proleptic Gregorian day counts instead of time.Duration so the
// calculation never overflows across the full supported Date range (years 1..9999).
func (m MatchedLot) HoldingDays() int {
	return int(daysFromCivil(m.SellDate) - daysFromCivil(m.BuyDate))
}

// daysFromCivil converts a valid proleptic Gregorian Date into days relative to 1970-01-01.
func daysFromCivil(d Date) int64 {
	y := int64(d.Year())
	m := int64(d.Month())
	day := int64(d.Day())
	if m <= 2 {
		y--
	}
	era := y / 400
	yoe := y - era*400
	mAdj := m + 9
	if m > 2 {
		mAdj = m - 3
	}
	doy := (153*mAdj+2)/5 + day - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe - 719468
}
