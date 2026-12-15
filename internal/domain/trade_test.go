package domain

import (
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

func validTrade(t *testing.T) Trade {
	t.Helper()
	d, err := NewDate(2026, time.January, 15)
	if err != nil {
		t.Fatalf("NewDate: %v", err)
	}
	return Trade{
		Broker:    "zerodha",
		Account:   "AB1234",
		ISIN:      "INE002A01018",
		Symbol:    "RELIANCE",
		Exchange:  ExchangeNSE,
		Side:      SideBuy,
		TradeDate: d,
		Quantity:  10,
		Price:     decimal.RequireFromString("2500.50"),
		TradeID:   "TRD-1001",
		OrderID:   "ORD-2001",
	}
}

func TestTradeValidate(t *testing.T) {
	tests := []struct {
		name       string
		mutate     func(*Trade)
		wantFields []string
	}{
		{
			name:   "valid trade",
			mutate: func(tr *Trade) {},
		},
		{
			name:       "empty broker",
			mutate:     func(tr *Trade) { tr.Broker = "" },
			wantFields: []string{"Broker"},
		},
		{
			name:       "whitespace broker",
			mutate:     func(tr *Trade) { tr.Broker = "   " },
			wantFields: []string{"Broker"},
		},
		{
			name:       "empty account",
			mutate:     func(tr *Trade) { tr.Account = "" },
			wantFields: []string{"Account"},
		},
		{
			name:       "empty isin",
			mutate:     func(tr *Trade) { tr.ISIN = "" },
			wantFields: []string{"ISIN"},
		},
		{
			name:       "invalid isin length",
			mutate:     func(tr *Trade) { tr.ISIN = "INE002A0101" },
			wantFields: []string{"ISIN"},
		},
		{
			name:       "invalid isin lowercase",
			mutate:     func(tr *Trade) { tr.ISIN = "ine002a01018" },
			wantFields: []string{"ISIN"},
		},
		{
			name:       "invalid isin trailing non-digit",
			mutate:     func(tr *Trade) { tr.ISIN = "INE002A0101A" },
			wantFields: []string{"ISIN"},
		},
		{
			name:       "empty symbol",
			mutate:     func(tr *Trade) { tr.Symbol = "" },
			wantFields: []string{"Symbol"},
		},
		{
			name:       "unknown exchange",
			mutate:     func(tr *Trade) { tr.Exchange = Exchange("MCX") },
			wantFields: []string{"Exchange"},
		},
		{
			name:       "empty exchange",
			mutate:     func(tr *Trade) { tr.Exchange = "" },
			wantFields: []string{"Exchange"},
		},
		{
			name:       "unknown side",
			mutate:     func(tr *Trade) { tr.Side = Side("HOLD") },
			wantFields: []string{"Side"},
		},
		{
			name:       "empty side",
			mutate:     func(tr *Trade) { tr.Side = "" },
			wantFields: []string{"Side"},
		},
		{
			name:       "zero trade date",
			mutate:     func(tr *Trade) { tr.TradeDate = Date{} },
			wantFields: []string{"TradeDate"},
		},
		{
			name: "valid executed_at matching trade date",
			mutate: func(tr *Trade) {
				ist := time.FixedZone("IST", 5*3600+30*60)
				tr.ExecutedAt = time.Date(2026, time.January, 15, 10, 30, 0, 0, ist)
			},
		},
		{
			name: "mismatched executed_at date",
			mutate: func(tr *Trade) {
				tr.ExecutedAt = time.Date(2026, time.January, 16, 10, 30, 0, 0, time.UTC)
			},
			wantFields: []string{"ExecutedAt", "TradeDate"},
		},
		{
			name: "zero trade date with non-zero executed_at reports TradeDate",
			mutate: func(tr *Trade) {
				tr.TradeDate = Date{}
				tr.ExecutedAt = time.Date(2026, time.January, 15, 10, 30, 0, 0, time.UTC)
			},
			wantFields: []string{"TradeDate"},
		},
		{
			name:       "zero quantity",
			mutate:     func(tr *Trade) { tr.Quantity = 0 },
			wantFields: []string{"Quantity"},
		},
		{
			name:       "negative quantity",
			mutate:     func(tr *Trade) { tr.Quantity = -5 },
			wantFields: []string{"Quantity"},
		},
		{
			name:       "zero price",
			mutate:     func(tr *Trade) { tr.Price = decimal.Zero },
			wantFields: []string{"Price"},
		},
		{
			name:       "negative price",
			mutate:     func(tr *Trade) { tr.Price = decimal.NewFromInt(-100) },
			wantFields: []string{"Price"},
		},
		{
			name:       "empty trade id",
			mutate:     func(tr *Trade) { tr.TradeID = "" },
			wantFields: []string{"TradeID"},
		},
		{
			name:       "empty order id",
			mutate:     func(tr *Trade) { tr.OrderID = "" },
			wantFields: []string{"OrderID"},
		},
		{
			name: "multiple invalid fields reports all errors",
			mutate: func(tr *Trade) {
				tr.Broker = ""
				tr.Quantity = -1
				tr.Price = decimal.Zero
			},
			wantFields: []string{"Broker", "Quantity", "Price"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := validTrade(t)
			tc.mutate(&tr)
			err := tr.Validate()
			if len(tc.wantFields) == 0 {
				if err != nil {
					t.Fatalf("Validate() unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want error naming %v", tc.wantFields)
			}
			msg := err.Error()
			for _, field := range tc.wantFields {
				if !strings.Contains(msg, field) {
					t.Errorf("Validate() error %q does not name failing field %q", msg, field)
				}
			}
		})
	}
}

func TestTradeKey(t *testing.T) {
	base := validTrade(t)
	otherDate, err := NewDate(2026, time.January, 16)
	if err != nil {
		t.Fatalf("NewDate: %v", err)
	}

	t.Run("equal keys match as map key regardless of price scale or ExecutedAt", func(t *testing.T) {
		dup := base
		dup.Price = decimal.RequireFromString("2500.5")
		dup.ExecutedAt = time.Date(2026, time.January, 15, 14, 0, 0, 0, time.UTC)

		seen := map[TradeKey]bool{base.Key(): true}
		if !seen[dup.Key()] {
			t.Fatalf("expected dup.Key() %+v to match base.Key() %+v in map", dup.Key(), base.Key())
		}
	})

	distinctCases := []struct {
		name   string
		mutate func(*Trade)
	}{
		{name: "different broker", mutate: func(tr *Trade) { tr.Broker = "groww" }},
		{name: "different account", mutate: func(tr *Trade) { tr.Account = "CD5678" }},
		{name: "different exchange", mutate: func(tr *Trade) { tr.Exchange = ExchangeBSE }},
		{name: "different trade date", mutate: func(tr *Trade) { tr.TradeDate = otherDate }},
		{name: "different trade id", mutate: func(tr *Trade) { tr.TradeID = "TRD-9999" }},
	}

	for _, tc := range distinctCases {
		t.Run(tc.name, func(t *testing.T) {
			other := base
			tc.mutate(&other)
			if other.Key() == base.Key() {
				t.Fatalf("expected distinct TradeKey for %s, got equal %+v", tc.name, other.Key())
			}
		})
	}
}
