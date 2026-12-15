package domain

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

func TestHoldingKey(t *testing.T) {
	tr := validTrade(t)
	want := HoldingKey{
		Broker:  tr.Broker,
		Account: tr.Account,
		ISIN:    tr.ISIN,
	}
	if tr.HoldingKey() != want {
		t.Fatalf("Trade.HoldingKey() = %+v, want %+v", tr.HoldingKey(), want)
	}

	lot := OpenLot{Broker: tr.Broker, Account: tr.Account, ISIN: tr.ISIN}
	if lot.HoldingKey() != want {
		t.Fatalf("OpenLot.HoldingKey() = %+v, want %+v", lot.HoldingKey(), want)
	}

	match := MatchedLot{Broker: tr.Broker, Account: tr.Account, ISIN: tr.ISIN}
	if match.HoldingKey() != want {
		t.Fatalf("MatchedLot.HoldingKey() = %+v, want %+v", match.HoldingKey(), want)
	}

	otherBroker := want
	otherBroker.Broker = "groww"
	otherAccount := want
	otherAccount.Account = "CD5678"
	otherISIN := want
	otherISIN.ISIN = "INE467B01029"

	seen := map[HoldingKey]bool{want: true}
	for _, k := range []HoldingKey{otherBroker, otherAccount, otherISIN} {
		if seen[k] {
			t.Fatalf("expected %+v to be distinct from %+v", k, want)
		}
	}
}

func TestOpenLotRemainingCost(t *testing.T) {
	tests := []struct {
		name         string
		buyPrice     string
		remainingQty int64
		wantCost     string
	}{
		{
			name:         "integer quantity and sub-paise price",
			buyPrice:     "2600.5025",
			remainingQty: 30,
			wantCost:     "78015.075",
		},
		{
			name:         "zero remaining quantity",
			buyPrice:     "1500.75",
			remainingQty: 0,
			wantCost:     "0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lot := OpenLot{
				BuyPrice:     decimal.RequireFromString(tc.buyPrice),
				RemainingQty: tc.remainingQty,
			}
			want := decimal.RequireFromString(tc.wantCost)
			if got := lot.RemainingCost(); !got.Equal(want) {
				t.Fatalf("RemainingCost() = %s, want %s", got, want)
			}
		})
	}
}

func TestMatchedLotHoldingDays(t *testing.T) {
	tests := []struct {
		name     string
		buyDate  string
		sellDate string
		wantDays int
	}{
		{
			name:     "same day",
			buyDate:  "2026-01-15",
			sellDate: "2026-01-15",
			wantDays: 0,
		},
		{
			name:     "across leap day",
			buyDate:  "2024-02-28",
			sellDate: "2024-03-01",
			wantDays: 2,
		},
		{
			name:     "across non-leap year boundary",
			buyDate:  "2025-02-28",
			sellDate: "2025-03-01",
			wantDays: 1,
		},
		{
			name:     "one regular year",
			buyDate:  "2025-01-10",
			sellDate: "2026-01-10",
			wantDays: 365,
		},
		{
			name:     "one leap year span",
			buyDate:  "2024-01-10",
			sellDate: "2025-01-10",
			wantDays: 366,
		},
		{
			name:     "beyond 292-year time.Duration limit",
			buyDate:  "1700-01-01",
			sellDate: "2026-01-01",
			wantDays: 119069,
		},
		{
			name:     "full supported Date range without overflow",
			buyDate:  "0001-01-01",
			sellDate: "9999-12-31",
			wantDays: 3652058,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			buy, err := ParseDate(tc.buyDate)
			if err != nil {
				t.Fatalf("ParseDate(%q): %v", tc.buyDate, err)
			}
			sell, err := ParseDate(tc.sellDate)
			if err != nil {
				t.Fatalf("ParseDate(%q): %v", tc.sellDate, err)
			}
			m := MatchedLot{BuyDate: buy, SellDate: sell}
			if got := m.HoldingDays(); got != tc.wantDays {
				t.Fatalf("HoldingDays(%s -> %s) = %d, want %d", tc.buyDate, tc.sellDate, got, tc.wantDays)
			}
		})
	}

	t.Run("matches time.Date for normal range", func(t *testing.T) {
		buy, _ := NewDate(2020, time.March, 15)
		sell, _ := NewDate(2026, time.December, 15)
		m := MatchedLot{BuyDate: buy, SellDate: sell}
		t1 := time.Date(2020, time.March, 15, 0, 0, 0, 0, time.UTC)
		t2 := time.Date(2026, time.December, 15, 0, 0, 0, 0, time.UTC)
		want := int(t2.Sub(t1) / (24 * time.Hour))
		if got := m.HoldingDays(); got != want {
			t.Fatalf("HoldingDays() = %d, want %d", got, want)
		}
	})
}
