package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// Side represents the direction of a trade.
type Side string

const (
	SideBuy  Side = "BUY"
	SideSell Side = "SELL"
)

// Valid reports whether s is a supported trade side.
func (s Side) Valid() bool {
	return s == SideBuy || s == SideSell
}

// Exchange represents the stock exchange where a trade was executed.
type Exchange string

const (
	ExchangeNSE Exchange = "NSE"
	ExchangeBSE Exchange = "BSE"
)

// Valid reports whether e is a supported exchange.
func (e Exchange) Valid() bool {
	return e == ExchangeNSE || e == ExchangeBSE
}

// TradeKey uniquely identifies an imported trade execution and is comparable as a map key.
type TradeKey struct {
	Broker    string
	Account   string
	Exchange  Exchange
	TradeDate Date
	TradeID   string
}

// Trade represents a normalized equity delivery trade from a broker tradebook.
type Trade struct {
	Broker    string
	Account   string
	ISIN      string
	Symbol    string
	Exchange  Exchange
	Side      Side
	TradeDate Date
	// ExecutedAt is the optional execution timestamp of the trade.
	// A zero value indicates that intra-day execution time is unavailable.
	// When non-zero, its calendar date in ExecutedAt's own location must match TradeDate,
	// and chronological comparisons use instant ordering.
	ExecutedAt time.Time
	Quantity   int64
	Price      decimal.Decimal
	TradeID    string
	OrderID    string
}

// Key returns the comparable deduplication key for t.
func (t Trade) Key() TradeKey {
	return TradeKey{
		Broker:    t.Broker,
		Account:   t.Account,
		Exchange:  t.Exchange,
		TradeDate: t.TradeDate,
		TradeID:   t.TradeID,
	}
}

// Validate checks all Trade invariants and returns any violations joined into one error.
func (t Trade) Validate() error {
	var errs []error

	requiredStrings := []struct {
		field string
		value string
	}{
		{"Broker", t.Broker},
		{"Account", t.Account},
		{"Symbol", t.Symbol},
		{"TradeID", t.TradeID},
		{"OrderID", t.OrderID},
	}
	for _, r := range requiredStrings {
		if strings.TrimSpace(r.value) == "" {
			errs = append(errs, fmt.Errorf("%s: must not be empty", r.field))
		}
	}

	if strings.TrimSpace(t.ISIN) == "" {
		errs = append(errs, errors.New("ISIN: must not be empty"))
	} else if !isValidISIN(t.ISIN) {
		errs = append(errs, fmt.Errorf("ISIN: invalid format %q", t.ISIN))
	}

	if !t.Exchange.Valid() {
		errs = append(errs, fmt.Errorf("Exchange: unsupported exchange %q", t.Exchange))
	}
	if !t.Side.Valid() {
		errs = append(errs, fmt.Errorf("Side: unsupported side %q", t.Side))
	}
	if t.TradeDate.IsZero() {
		errs = append(errs, errors.New("TradeDate: must not be zero"))
	} else if !t.ExecutedAt.IsZero() {
		ey, em, ed := t.ExecutedAt.Date()
		if ey != t.TradeDate.Year() || em != t.TradeDate.Month() || ed != t.TradeDate.Day() {
			errs = append(errs, fmt.Errorf(
				"ExecutedAt: calendar date %04d-%02d-%02d does not match TradeDate %s",
				ey, em, ed, t.TradeDate,
			))
		}
	}
	if t.Quantity <= 0 {
		errs = append(errs, fmt.Errorf("Quantity: must be positive, got %d", t.Quantity))
	}
	if !t.Price.IsPositive() {
		errs = append(errs, fmt.Errorf("Price: must be positive, got %s", t.Price))
	}

	return errors.Join(errs...)
}

// isValidISIN checks the 12-character ISO 6166 structure ([A-Z]{2}[A-Z0-9]{9}[0-9])
// without enforcing the Luhn check digit so synthetic test ISINs remain usable.
func isValidISIN(s string) bool {
	if len(s) != 12 {
		return false
	}
	for i := range 2 {
		if s[i] < 'A' || s[i] > 'Z' {
			return false
		}
	}
	for i := 2; i < 11; i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return s[11] >= '0' && s[11] <= '9'
}
