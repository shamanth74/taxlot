package engine

import (
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/shamanth74/taxlot/internal/domain"
	"github.com/shopspring/decimal"
)

func mustDate(t *testing.T, s string) domain.Date {
	t.Helper()
	d, err := domain.ParseDate(s)
	if err != nil {
		t.Fatalf("ParseDate(%q): %v", s, err)
	}
	return d
}

func istTime(t *testing.T, dateStr string, hour, min, sec int) time.Time {
	t.Helper()
	d := mustDate(t, dateStr)
	ist := time.FixedZone("IST", 5*3600+30*60)
	return time.Date(d.Year(), d.Month(), d.Day(), hour, min, sec, 0, ist)
}

func makeTrade(
	t *testing.T,
	broker, account, isin, symbol string,
	ex domain.Exchange,
	side domain.Side,
	dateStr string,
	executedAt time.Time,
	qty int64,
	price string,
	tradeID, orderID string,
) domain.Trade {
	t.Helper()
	return domain.Trade{
		Broker:     broker,
		Account:    account,
		ISIN:       isin,
		Symbol:     symbol,
		Exchange:   ex,
		Side:       side,
		TradeDate:  mustDate(t, dateStr),
		ExecutedAt: executedAt,
		Quantity:   qty,
		Price:      decimal.RequireFromString(price),
		TradeID:    tradeID,
		OrderID:    orderID,
	}
}

// assertInvariants verifies exact share and monetary conservation plus FIFO bounds
// across every holding bucket for a successful MatchFIFO run.
func assertInvariants(t *testing.T, trades []domain.Trade, res Result) {
	t.Helper()

	type totals struct {
		buyQty    decimal.Decimal
		sellQty   decimal.Decimal
		buyValue  decimal.Decimal
		sellValue decimal.Decimal
	}
	byBucket := make(map[domain.HoldingKey]*totals)
	buyQtyByTrade := make(map[domain.TradeKey]int64)
	sellQtyByTrade := make(map[domain.TradeKey]int64)

	getTotals := func(k domain.HoldingKey) *totals {
		tot, ok := byBucket[k]
		if !ok {
			tot = &totals{}
			byBucket[k] = tot
		}
		return tot
	}

	for _, tr := range trades {
		tot := getTotals(tr.HoldingKey())
		qtyDec := decimal.NewFromInt(tr.Quantity)
		val := tr.Price.Mul(qtyDec)
		if tr.Side == domain.SideBuy {
			tot.buyQty = tot.buyQty.Add(qtyDec)
			tot.buyValue = tot.buyValue.Add(val)
			buyQtyByTrade[tr.Key()] = tr.Quantity
		} else {
			tot.sellQty = tot.sellQty.Add(qtyDec)
			tot.sellValue = tot.sellValue.Add(val)
			sellQtyByTrade[tr.Key()] = tr.Quantity
		}
	}

	matchedQtyByBucket := make(map[domain.HoldingKey]decimal.Decimal)
	openQtyByBucket := make(map[domain.HoldingKey]decimal.Decimal)
	costBasisByBucket := make(map[domain.HoldingKey]decimal.Decimal)
	proceedsByBucket := make(map[domain.HoldingKey]decimal.Decimal)
	openCostByBucket := make(map[domain.HoldingKey]decimal.Decimal)

	usedBuyQty := make(map[domain.TradeKey]decimal.Decimal)
	usedSellQty := make(map[domain.TradeKey]decimal.Decimal)

	for _, m := range res.MatchedLots {
		if m.Quantity <= 0 {
			t.Fatalf("MatchedLot quantity must be positive, got %d", m.Quantity)
		}
		if m.SellDate.Before(m.BuyDate) {
			t.Fatalf("MatchedLot SellDate %s before BuyDate %s", m.SellDate, m.BuyDate)
		}
		qtyDec := decimal.NewFromInt(m.Quantity)
		wantCost := m.BuyPrice.Mul(qtyDec)
		wantProceeds := m.SellPrice.Mul(qtyDec)
		wantGain := wantProceeds.Sub(wantCost)

		if !m.CostBasis.Equal(wantCost) {
			t.Fatalf("MatchedLot CostBasis = %s, want %s", m.CostBasis, wantCost)
		}
		if !m.Proceeds.Equal(wantProceeds) {
			t.Fatalf("MatchedLot Proceeds = %s, want %s", m.Proceeds, wantProceeds)
		}
		if !m.RealizedGain.Equal(wantGain) {
			t.Fatalf("MatchedLot RealizedGain = %s, want %s", m.RealizedGain, wantGain)
		}

		hk := m.HoldingKey()
		matchedQtyByBucket[hk] = matchedQtyByBucket[hk].Add(qtyDec)
		costBasisByBucket[hk] = costBasisByBucket[hk].Add(m.CostBasis)
		proceedsByBucket[hk] = proceedsByBucket[hk].Add(m.Proceeds)
		usedBuyQty[m.BuyTradeKey] = usedBuyQty[m.BuyTradeKey].Add(qtyDec)
		usedSellQty[m.SellTradeKey] = usedSellQty[m.SellTradeKey].Add(qtyDec)
	}

	for _, o := range res.OpenLots {
		if o.RemainingQty <= 0 || o.RemainingQty > o.OriginalQty {
			t.Fatalf("OpenLot invalid RemainingQty=%d OriginalQty=%d", o.RemainingQty, o.OriginalQty)
		}
		qtyDec := decimal.NewFromInt(o.RemainingQty)
		hk := o.HoldingKey()
		openQtyByBucket[hk] = openQtyByBucket[hk].Add(qtyDec)
		openCostByBucket[hk] = openCostByBucket[hk].Add(o.RemainingCost())
		usedBuyQty[o.BuyTradeKey] = usedBuyQty[o.BuyTradeKey].Add(qtyDec)
	}

	for hk, tot := range byBucket {
		mQty := matchedQtyByBucket[hk]
		oQty := openQtyByBucket[hk]
		if !tot.sellQty.Equal(mQty) {
			t.Fatalf("bucket %+v sellQty=%s != matchedQty=%s", hk, tot.sellQty, mQty)
		}
		if !tot.buyQty.Equal(mQty.Add(oQty)) {
			t.Fatalf("bucket %+v buyQty=%s != matched+open (%s+%s)", hk, tot.buyQty, mQty, oQty)
		}
		totalCost := costBasisByBucket[hk].Add(openCostByBucket[hk])
		if !tot.buyValue.Equal(totalCost) {
			t.Fatalf("bucket %+v buyValue=%s != matchedCost+openCost (%s)", hk, tot.buyValue, totalCost)
		}
		if !tot.sellValue.Equal(proceedsByBucket[hk]) {
			t.Fatalf("bucket %+v sellValue=%s != proceeds (%s)", hk, tot.sellValue, proceedsByBucket[hk])
		}
	}

	for tk, want := range buyQtyByTrade {
		if got := usedBuyQty[tk]; !got.Equal(decimal.NewFromInt(want)) {
			t.Fatalf("buy trade %+v accounted qty=%s, want %d", tk, got, want)
		}
	}
	for tk, want := range sellQtyByTrade {
		if got := usedSellQty[tk]; !got.Equal(decimal.NewFromInt(want)) {
			t.Fatalf("sell trade %+v accounted qty=%s, want %d", tk, got, want)
		}
	}
}

func assertResultsEqual(t *testing.T, got, want Result) {
	t.Helper()
	if len(got.MatchedLots) != len(want.MatchedLots) {
		t.Fatalf("MatchedLots len = %d, want %d", len(got.MatchedLots), len(want.MatchedLots))
	}
	for i := range want.MatchedLots {
		g, w := got.MatchedLots[i], want.MatchedLots[i]
		if g.HoldingKey() != w.HoldingKey() ||
			g.BuyTradeKey != w.BuyTradeKey ||
			g.SellTradeKey != w.SellTradeKey ||
			g.BuySymbol != w.BuySymbol ||
			g.SellSymbol != w.SellSymbol ||
			g.BuyDate != w.BuyDate ||
			g.SellDate != w.SellDate ||
			g.Quantity != w.Quantity ||
			g.UnverifiedOrder != w.UnverifiedOrder ||
			!g.BuyPrice.Equal(w.BuyPrice) ||
			!g.SellPrice.Equal(w.SellPrice) ||
			!g.CostBasis.Equal(w.CostBasis) ||
			!g.Proceeds.Equal(w.Proceeds) ||
			!g.RealizedGain.Equal(w.RealizedGain) {
			t.Fatalf("MatchedLots[%d] mismatch:\ngot:  %+v\nwant: %+v", i, g, w)
		}
	}

	if len(got.OpenLots) != len(want.OpenLots) {
		t.Fatalf("OpenLots len = %d, want %d", len(got.OpenLots), len(want.OpenLots))
	}
	for i := range want.OpenLots {
		g, w := got.OpenLots[i], want.OpenLots[i]
		if g.HoldingKey() != w.HoldingKey() ||
			g.BuyTradeKey != w.BuyTradeKey ||
			g.BuyDate != w.BuyDate ||
			g.OriginalQty != w.OriginalQty ||
			g.RemainingQty != w.RemainingQty ||
			g.UnverifiedOrder != w.UnverifiedOrder ||
			!g.BuyPrice.Equal(w.BuyPrice) {
			t.Fatalf("OpenLots[%d] mismatch:\ngot:  %+v\nwant: %+v", i, g, w)
		}
	}
}

func TestMatchFIFOCoreScenarios(t *testing.T) {
	const (
		broker  = "zerodha"
		account = "AB1234"
		isin    = "INE002A01018"
		sym     = "RELIANCE"
	)

	tests := []struct {
		name           string
		trades         []domain.Trade
		wantMatches    int
		wantOpen       int
		wantTotalGain  string
		wantOpenRemQty []int64
	}{
		{
			name:          "nil slice",
			trades:        nil,
			wantMatches:   0,
			wantOpen:      0,
			wantTotalGain: "0",
		},
		{
			name:          "empty slice",
			trades:        []domain.Trade{},
			wantMatches:   0,
			wantOpen:      0,
			wantTotalGain: "0",
		},
		{
			name: "buys only remain open",
			trades: []domain.Trade{
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "2400.00", "T1", "O1"),
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-02-15", time.Time{}, 25, "2500.00", "T2", "O2"),
			},
			wantMatches:    0,
			wantOpen:       2,
			wantTotalGain:  "0",
			wantOpenRemQty: []int64{10, 25},
		},
		{
			name: "exact 1 to 1 profit",
			trades: []domain.Trade{
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "2400.00", "T1", "O1"),
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-06-20", time.Time{}, 10, "2750.50", "T2", "O2"),
			},
			wantMatches:   1,
			wantOpen:      0,
			wantTotalGain: "3505.00",
		},
		{
			name: "exact 1 to 1 loss",
			trades: []domain.Trade{
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "2500.00", "T1", "O1"),
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-06-20", time.Time{}, 10, "2300.25", "T2", "O2"),
			},
			wantMatches:   1,
			wantOpen:      0,
			wantTotalGain: "-1997.50",
		},
		{
			name: "exact 1 to 1 breakeven",
			trades: []domain.Trade{
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "2500.00", "T1", "O1"),
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-06-20", time.Time{}, 10, "2500.00", "T2", "O2"),
			},
			wantMatches:   1,
			wantOpen:      0,
			wantTotalGain: "0",
		},
		{
			name: "partial single lot consumption",
			trades: []domain.Trade{
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 100, "2400.00", "T1", "O1"),
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-06-20", time.Time{}, 40, "2550.00", "T2", "O2"),
			},
			wantMatches:    1,
			wantOpen:       1,
			wantTotalGain:  "6000.00",
			wantOpenRemQty: []int64{60},
		},
		{
			name: "single sell spanning three purchase lots",
			trades: []domain.Trade{
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "100.00", "T1", "O1"),
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-02-10", time.Time{}, 20, "110.00", "T2", "O2"),
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-03-10", time.Time{}, 30, "120.00", "T3", "O3"),
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-06-10", time.Time{}, 45, "150.00", "T4", "O4"),
			},
			wantMatches:    3,
			wantOpen:       1,
			wantTotalGain:  "1750.00", // (50*10) + (40*20) + (30*15) = 500 + 800 + 450
			wantOpenRemQty: []int64{15},
		},
		{
			name: "multiple sells consuming single large lot",
			trades: []domain.Trade{
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 100, "100.00", "T1", "O1"),
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 30, "120.00", "T2", "O2"),
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-03-01", time.Time{}, 50, "140.00", "T3", "O3"),
			},
			wantMatches:    2,
			wantOpen:       1,
			wantTotalGain:  "2600.00", // 600 + 2000
			wantOpenRemQty: []int64{20},
		},
		{
			name: "interleaved buys and sells with sub-paise precision",
			trades: []domain.Trade{
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 100, "2400.1234", "T1", "O1"),
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-10", time.Time{}, 40, "2500.5678", "T2", "O2"),
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-03-10", time.Time{}, 50, "2600.5000", "T3", "O3"),
				makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-04-10", time.Time{}, 80, "2700.0000", "T4", "O4"),
			},
			wantMatches: 3,
			wantOpen:    1,
			// M1: 40 * (2500.5678 - 2400.1234) = 40 * 100.4444 = 4017.7760
			// M2: 60 * (2700.0000 - 2400.1234) = 60 * 299.8766 = 17992.5960
			// M3: 20 * (2700.0000 - 2600.5000) = 20 * 99.5000 = 1990.0000
			// Total = 24000.3720
			wantTotalGain:  "24000.3720",
			wantOpenRemQty: []int64{30},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := MatchFIFO(tc.trades)
			if err != nil {
				t.Fatalf("MatchFIFO() unexpected error: %v", err)
			}
			assertInvariants(t, tc.trades, res)

			if len(res.MatchedLots) != tc.wantMatches {
				t.Fatalf("len(MatchedLots) = %d, want %d", len(res.MatchedLots), tc.wantMatches)
			}
			if len(res.OpenLots) != tc.wantOpen {
				t.Fatalf("len(OpenLots) = %d, want %d", len(res.OpenLots), tc.wantOpen)
			}

			totalGain := decimal.Zero
			for _, m := range res.MatchedLots {
				totalGain = totalGain.Add(m.RealizedGain)
			}
			wantGain := decimal.RequireFromString(tc.wantTotalGain)
			if !totalGain.Equal(wantGain) {
				t.Fatalf("total gain = %s, want %s", totalGain, wantGain)
			}

			for i, wantRem := range tc.wantOpenRemQty {
				if res.OpenLots[i].RemainingQty != wantRem {
					t.Fatalf("OpenLots[%d].RemainingQty = %d, want %d", i, res.OpenLots[i].RemainingQty, wantRem)
				}
			}
		})
	}
}

func TestMatchFIFOIsolationAndCrossExchange(t *testing.T) {
	const (
		relISIN = "INE002A01018"
		tcsISIN = "INE467B01029"
	)

	t.Run("cross-exchange buy NSE sell BSE matches on same account and ISIN", func(t *testing.T) {
		trades := []domain.Trade{
			makeTrade(t, "zerodha", "AB1234", relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "2400.00", "T1", "O1"),
			makeTrade(t, "zerodha", "AB1234", relISIN, "RELIANCE", domain.ExchangeBSE, domain.SideSell, "2025-02-10", time.Time{}, 10, "2500.00", "T2", "O2"),
		}
		res, err := MatchFIFO(trades)
		if err != nil {
			t.Fatalf("MatchFIFO() unexpected error: %v", err)
		}
		assertInvariants(t, trades, res)
		if len(res.MatchedLots) != 1 || len(res.OpenLots) != 0 {
			t.Fatalf("got %d matched, %d open; want 1 matched, 0 open", len(res.MatchedLots), len(res.OpenLots))
		}
		if res.MatchedLots[0].BuyExchange != domain.ExchangeNSE || res.MatchedLots[0].SellExchange != domain.ExchangeBSE {
			t.Fatalf("unexpected exchanges: %+v", res.MatchedLots[0])
		}
	})

	t.Run("symbol rename matches via ISIN and preserves BuySymbol and SellSymbol", func(t *testing.T) {
		trades := []domain.Trade{
			makeTrade(t, "zerodha", "AB1234", relISIN, "OLDNAME", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "100.00", "T1", "O1"),
			makeTrade(t, "zerodha", "AB1234", relISIN, "NEWNAME", domain.ExchangeNSE, domain.SideSell, "2025-02-10", time.Time{}, 10, "130.00", "T2", "O2"),
		}
		res, err := MatchFIFO(trades)
		if err != nil {
			t.Fatalf("MatchFIFO() unexpected error: %v", err)
		}
		assertInvariants(t, trades, res)
		m := res.MatchedLots[0]
		if m.BuySymbol != "OLDNAME" || m.SellSymbol != "NEWNAME" {
			t.Fatalf("got BuySymbol=%q SellSymbol=%q, want OLDNAME/NEWNAME", m.BuySymbol, m.SellSymbol)
		}
	})

	t.Run("isolates across accounts brokers and ISINs", func(t *testing.T) {
		cases := []struct {
			name   string
			trades []domain.Trade
		}{
			{
				name: "different accounts same broker and ISIN",
				trades: []domain.Trade{
					makeTrade(t, "zerodha", "AB1234", relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "100", "T1", "O1"),
					makeTrade(t, "zerodha", "CD5678", relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideSell, "2025-02-10", time.Time{}, 10, "120", "T2", "O2"),
				},
			},
			{
				name: "different brokers same account string and ISIN",
				trades: []domain.Trade{
					makeTrade(t, "zerodha", "123456", relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "100", "T1", "O1"),
					makeTrade(t, "groww", "123456", relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideSell, "2025-02-10", time.Time{}, 10, "120", "T2", "O2"),
				},
			},
			{
				name: "different ISINs same broker and account",
				trades: []domain.Trade{
					makeTrade(t, "zerodha", "AB1234", relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "100", "T1", "O1"),
					makeTrade(t, "zerodha", "AB1234", tcsISIN, "TCS", domain.ExchangeNSE, domain.SideSell, "2025-02-10", time.Time{}, 10, "120", "T2", "O2"),
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res, err := MatchFIFO(tc.trades)
				if !errors.Is(err, ErrInsufficientHoldings) {
					t.Fatalf("MatchFIFO() err = %v, want ErrInsufficientHoldings", err)
				}
				if len(res.MatchedLots) != 0 || len(res.OpenLots) != 0 {
					t.Fatalf("expected empty Result on error, got %+v", res)
				}
			})
		}
	})
}

func TestMatchFIFOSameDayOrderingAndAmbiguity(t *testing.T) {
	const (
		broker  = "zerodha"
		account = "AB1234"
		isin    = "INE002A01018"
		sym     = "RELIANCE"
	)

	t.Run("same-day buys at different prices WITH distinct ExecutedAt uses true instant order over TradeID", func(t *testing.T) {
		// TradeID "10" happens BEFORE TradeID "9" in real time;
		// lexicographical TradeID sorting would wrongly pick "10" < "9" -> reverse here to test!
		// Even mix UTC and IST instants on the same day.
		utcMorning := time.Date(2025, 1, 10, 4, 0, 0, 0, time.UTC) // 09:30 IST
		istNoon := istTime(t, "2025-01-10", 12, 0, 0)

		trades := []domain.Trade{
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", istNoon, 10, "200.00", "9", "O2"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", utcMorning, 10, "100.00", "10", "O1"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 10, "150.00", "20", "O3"),
		}
		res, err := MatchFIFO(trades)
		if err != nil {
			t.Fatalf("MatchFIFO() unexpected error: %v", err)
		}
		assertInvariants(t, trades, res)
		if !res.MatchedLots[0].BuyPrice.Equal(decimal.RequireFromString("100.00")) {
			t.Fatalf("consumed BuyPrice=%s, want 100.00 (earlier ExecutedAt)", res.MatchedLots[0].BuyPrice)
		}
	})

	t.Run("same-day buy then sell WITH timestamps succeeds with zero prior holdings", func(t *testing.T) {
		trades := []domain.Trade{
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-01-10", istTime(t, "2025-01-10", 14, 0, 0), 10, "110.00", "T1", "O1"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", istTime(t, "2025-01-10", 10, 0, 0), 10, "100.00", "T2", "O2"),
		}
		res, err := MatchFIFO(trades)
		if err != nil {
			t.Fatalf("MatchFIFO() unexpected error: %v", err)
		}
		assertInvariants(t, trades, res)
		if len(res.MatchedLots) != 1 || res.MatchedLots[0].HoldingDays() != 0 {
			t.Fatalf("unexpected matches: %+v", res.MatchedLots)
		}
	})

	t.Run("same-day sell before buy WITH timestamps fails with ErrInsufficientHoldings", func(t *testing.T) {
		trades := []domain.Trade{
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-01-10", istTime(t, "2025-01-10", 10, 0, 0), 10, "110.00", "T1", "O1"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", istTime(t, "2025-01-10", 14, 0, 0), 10, "100.00", "T2", "O2"),
		}
		res, err := MatchFIFO(trades)
		if !errors.Is(err, ErrInsufficientHoldings) {
			t.Fatalf("MatchFIFO() err = %v, want ErrInsufficientHoldings", err)
		}
		if len(res.MatchedLots) != 0 || len(res.OpenLots) != 0 {
			t.Fatalf("expected empty Result on error, got %+v", res)
		}
	})

	t.Run("same-day partial fills at same price with equal or missing timestamps succeed", func(t *testing.T) {
		sameSec := istTime(t, "2025-01-10", 10, 15, 30)
		cases := []struct {
			name   string
			trades []domain.Trade
		}{
			{
				name: "equal timestamps same buy price",
				trades: []domain.Trade{
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", sameSec, 4, "100.00", "T1", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", sameSec, 6, "100.00", "T2", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 7, "120.00", "T3", "O2"),
				},
			},
			{
				name: "missing timestamps same buy price",
				trades: []domain.Trade{
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 4, "100.00", "T1", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 6, "100.00", "T2", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 7, "120.00", "T3", "O2"),
				},
			},
			{
				name: "missing timestamps same-price sells consuming uniform prior lot",
				trades: []domain.Trade{
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-05", time.Time{}, 20, "100.00", "T0", "O0"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 5, "120.00", "T1", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 7, "120.00", "T2", "O1"),
				},
			},
			{
				name: "missing timestamps buy and sell with sufficient prior holdings",
				trades: []domain.Trade{
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-05", time.Time{}, 20, "100.00", "T0", "O0"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-02-01", time.Time{}, 10, "115.00", "T1", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 10, "130.00", "T2", "O2"),
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res, err := MatchFIFO(tc.trades)
				if err != nil {
					t.Fatalf("MatchFIFO() unexpected error: %v", err)
				}
				assertInvariants(t, tc.trades, res)
			})
		}
	})

	t.Run("rejects ambiguous same-day ordering and mixed timestamp availability", func(t *testing.T) {
		t10 := istTime(t, "2025-01-10", 10, 0, 0)
		t14 := istTime(t, "2025-01-10", 14, 0, 0)

		cases := []struct {
			name   string
			trades []domain.Trade
		}{
			{
				name: "same-day buy and sell without timestamps and zero prior holdings",
				trades: []domain.Trade{
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "100.00", "T1", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-01-10", time.Time{}, 10, "110.00", "T2", "O2"),
				},
			},
			{
				name: "same-day buy and sell without timestamps exceeding prior holdings",
				trades: []domain.Trade{
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-05", time.Time{}, 5, "90.00", "T0", "O0"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "100.00", "T1", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-01-10", time.Time{}, 10, "110.00", "T2", "O2"),
				},
			},
			{
				name: "same-day buys at different prices without timestamps",
				trades: []domain.Trade{
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "100.00", "9", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "120.00", "10", "O2"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 10, "150.00", "11", "O3"),
				},
			},
			{
				name: "same-day buys at different prices with equal timestamps",
				trades: []domain.Trade{
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", t10, 10, "100.00", "T1", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", t10, 10, "120.00", "T2", "O2"),
				},
			},
			{
				name: "mixed timestamps: one buy timestamped and one buy missing timestamp at different prices",
				trades: []domain.Trade{
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", t10, 10, "100.00", "T1", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "120.00", "T2", "O2"),
				},
			},
			{
				name: "mixed timestamps: buy timestamped and sell missing timestamp with zero prior holdings",
				trades: []domain.Trade{
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", t10, 10, "100.00", "T1", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-01-10", time.Time{}, 10, "110.00", "T2", "O2"),
				},
			},
			{
				name: "mixed timestamps: buy at 10:00, sell at 14:00, extra buy missing timestamp",
				trades: []domain.Trade{
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", t10, 5, "100.00", "T1", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 5, "100.00", "T2", "O2"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-01-10", t14, 10, "110.00", "T3", "O3"),
				},
			},
			{
				name: "same-day sells at different prices without timestamps",
				trades: []domain.Trade{
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-05", time.Time{}, 20, "100.00", "T0", "O0"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 10, "120.00", "T1", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 10, "130.00", "T2", "O2"),
				},
			},
			{
				name: "same-day sells at same price spanning non-uniform prior lots without timestamps",
				trades: []domain.Trade{
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-05", time.Time{}, 10, "100.00", "T0", "O0"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-06", time.Time{}, 10, "110.00", "T1", "O1"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 10, "150.00", "T2", "O2"),
					makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 10, "150.00", "T3", "O3"),
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res, err := MatchFIFO(tc.trades)
				if !errors.Is(err, ErrAmbiguousOrder) {
					t.Fatalf("MatchFIFO() err = %v, want ErrAmbiguousOrder", err)
				}
				if len(res.MatchedLots) != 0 || len(res.OpenLots) != 0 {
					t.Fatalf("expected empty Result on error, got %+v", res)
				}
			})
		}
	})
}

func TestMatchFIFOErrorHandlingAndImmutability(t *testing.T) {
	const (
		broker  = "zerodha"
		account = "AB1234"
		relISIN = "INE002A01018"
		tcsISIN = "INE467B01029"
	)

	t.Run("invalid trade returns ErrInvalidTrade", func(t *testing.T) {
		bad := makeTrade(t, broker, account, relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 0, "100.00", "T1", "O1")
		res, err := MatchFIFO([]domain.Trade{bad})
		if !errors.Is(err, ErrInvalidTrade) {
			t.Fatalf("err = %v, want ErrInvalidTrade", err)
		}
		if len(res.MatchedLots) != 0 || len(res.OpenLots) != 0 {
			t.Fatalf("expected empty Result, got %+v", res)
		}
	})

	t.Run("duplicate trade key returns ErrDuplicateTrade even if price differs", func(t *testing.T) {
		t1 := makeTrade(t, broker, account, relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "100.00", "T1", "O1")
		t2 := makeTrade(t, broker, account, relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "105.00", "T1", "O2")
		res, err := MatchFIFO([]domain.Trade{t1, t2})
		if !errors.Is(err, ErrDuplicateTrade) {
			t.Fatalf("err = %v, want ErrDuplicateTrade", err)
		}
		if len(res.MatchedLots) != 0 || len(res.OpenLots) != 0 {
			t.Fatalf("expected empty Result, got %+v", res)
		}
	})

	t.Run("insufficient holdings returns ErrInsufficientHoldings and no partial results from other buckets", func(t *testing.T) {
		trades := []domain.Trade{
			// Valid bucket
			makeTrade(t, broker, account, relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "100.00", "T1", "O1"),
			makeTrade(t, broker, account, relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideSell, "2025-02-10", time.Time{}, 10, "120.00", "T2", "O2"),
			// Failing bucket (10 bought, 11 sold)
			makeTrade(t, broker, account, tcsISIN, "TCS", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 10, "3000.00", "T3", "O3"),
			makeTrade(t, broker, account, tcsISIN, "TCS", domain.ExchangeNSE, domain.SideSell, "2025-02-10", time.Time{}, 11, "3100.00", "T4", "O4"),
		}
		res, err := MatchFIFO(trades)
		if !errors.Is(err, ErrInsufficientHoldings) {
			t.Fatalf("err = %v, want ErrInsufficientHoldings", err)
		}
		if len(res.MatchedLots) != 0 || len(res.OpenLots) != 0 {
			t.Fatalf("expected empty Result on error, got %+v", res)
		}
	})

	t.Run("caller input slice is never mutated", func(t *testing.T) {
		// Deliberately unsorted order (later sell before earlier buy).
		input := []domain.Trade{
			makeTrade(t, broker, account, relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideSell, "2025-03-01", time.Time{}, 5, "130.00", "T3", "O3"),
			makeTrade(t, broker, account, relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-02-01", time.Time{}, 10, "110.00", "T2", "O2"),
			makeTrade(t, broker, account, relISIN, "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-01", time.Time{}, 10, "100.00", "T1", "O1"),
		}
		snapshot := slices.Clone(input)

		res, err := MatchFIFO(input)
		if err != nil {
			t.Fatalf("MatchFIFO() unexpected error: %v", err)
		}
		assertInvariants(t, input, res)

		for i := range input {
			if input[i].Key() != snapshot[i].Key() ||
				input[i].Quantity != snapshot[i].Quantity ||
				!input[i].Price.Equal(snapshot[i].Price) {
				t.Fatalf("input[%d] mutated: got %+v, want %+v", i, input[i], snapshot[i])
			}
		}
	})
}

func TestMatchFIFOPermutationInvariance(t *testing.T) {
	base := []domain.Trade{
		makeTrade(t, "zerodha", "AB1234", "INE002A01018", "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", istTime(t, "2025-01-10", 9, 30, 0), 10, "100.00", "T1", "O1"),
		makeTrade(t, "zerodha", "AB1234", "INE002A01018", "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", istTime(t, "2025-01-10", 11, 0, 0), 15, "105.00", "T2", "O2"),
		makeTrade(t, "zerodha", "AB1234", "INE002A01018", "RELIANCE", domain.ExchangeBSE, domain.SideSell, "2025-02-01", istTime(t, "2025-02-01", 10, 0, 0), 12, "120.00", "T3", "O3"),
		makeTrade(t, "zerodha", "AB1234", "INE467B01029", "TCS", domain.ExchangeNSE, domain.SideBuy, "2025-01-15", time.Time{}, 5, "3500.00", "T4", "O4"),
		makeTrade(t, "zerodha", "AB1234", "INE467B01029", "TCS", domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 3, "3700.00", "T5", "O5"),
	}

	want, err := MatchFIFO(base)
	if err != nil {
		t.Fatalf("MatchFIFO(base): %v", err)
	}
	assertInvariants(t, base, want)

	reversed := slices.Clone(base)
	slices.Reverse(reversed)
	gotRev, err := MatchFIFO(reversed)
	if err != nil {
		t.Fatalf("MatchFIFO(reversed): %v", err)
	}
	assertResultsEqual(t, gotRev, want)

	rotated := []domain.Trade{base[2], base[4], base[0], base[3], base[1]}
	gotRot, err := MatchFIFO(rotated)
	if err != nil {
		t.Fatalf("MatchFIFO(rotated): %v", err)
	}
	assertResultsEqual(t, gotRot, want)
}

func TestCompareTradesTransitivity(t *testing.T) {
	// Exercise mixed missing, equal, and distinct ExecutedAt timestamps across
	// sides, exchanges, OrderIDs, and TradeIDs to verify strict weak ordering.
	pool := []domain.Trade{
		makeTrade(t, "zerodha", "AB1234", "INE002A01018", "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 1, "100", "T1", "O1"),
		makeTrade(t, "zerodha", "AB1234", "INE002A01018", "RELIANCE", domain.ExchangeNSE, domain.SideSell, "2025-01-10", time.Time{}, 1, "100", "T2", "O1"),
		makeTrade(t, "zerodha", "AB1234", "INE002A01018", "RELIANCE", domain.ExchangeBSE, domain.SideBuy, "2025-01-10", istTime(t, "2025-01-10", 9, 30, 0), 1, "100", "T3", "O2"),
		makeTrade(t, "zerodha", "AB1234", "INE002A01018", "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", istTime(t, "2025-01-10", 9, 30, 0), 1, "100", "T4", "O1"),
		makeTrade(t, "zerodha", "AB1234", "INE002A01018", "RELIANCE", domain.ExchangeNSE, domain.SideSell, "2025-01-10", time.Date(2025, 1, 10, 4, 30, 0, 0, time.UTC), 1, "100", "T5", "O3"),
		makeTrade(t, "zerodha", "AB1234", "INE002A01018", "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-11", time.Time{}, 1, "100", "T6", "O1"),
	}

	sign := func(v int) int {
		if v < 0 {
			return -1
		}
		if v > 0 {
			return 1
		}
		return 0
	}

	for i, a := range pool {
		if compareTrades(a, a) != 0 {
			t.Fatalf("compareTrades(pool[%d], pool[%d]) != 0", i, i)
		}
		for j, b := range pool {
			ab := sign(compareTrades(a, b))
			ba := sign(compareTrades(b, a))
			if ab != -ba {
				t.Fatalf("antisymmetry failed for (%d, %d): %d vs %d", i, j, ab, ba)
			}
			for k, c := range pool {
				bc := sign(compareTrades(b, c))
				ac := sign(compareTrades(a, c))
				if ab <= 0 && bc <= 0 && ac > 0 {
					t.Fatalf("transitivity failed for (%d, %d, %d)", i, j, k)
				}
				if ab < 0 && bc <= 0 && ac >= 0 {
					t.Fatalf("strict transitivity failed for (%d, %d, %d)", i, j, k)
				}
			}
		}
	}
}

func TestMatchFIFOQuantityOverflow(t *testing.T) {
	const (
		broker  = "zerodha"
		account = "AB1234"
		isin    = "INE002A01018"
		sym     = "RELIANCE"
	)

	halfPlus := int64(math.MaxInt64/2) + 10

	t.Run("rejects cumulative availQty overflow across dates", func(t *testing.T) {
		trades := []domain.Trade{
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, math.MaxInt64, "10.00", "T1", "O1"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-11", time.Time{}, 1, "10.00", "T2", "O2"),
		}
		res, err := MatchFIFO(trades)
		if !errors.Is(err, ErrQuantityOverflow) {
			t.Fatalf("err = %v, want ErrQuantityOverflow", err)
		}
		if len(res.MatchedLots) != 0 || len(res.OpenLots) != 0 {
			t.Fatalf("expected empty Result on error, got %+v", res)
		}
	})

	t.Run("rejects totalBuyQty overflow in same-day batch", func(t *testing.T) {
		trades := []domain.Trade{
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, math.MaxInt64, "10.00", "T1", "O1"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 1, "10.00", "T2", "O2"),
		}
		res, err := MatchFIFO(trades)
		if !errors.Is(err, ErrQuantityOverflow) {
			t.Fatalf("err = %v, want ErrQuantityOverflow", err)
		}
		if len(res.MatchedLots) != 0 || len(res.OpenLots) != 0 {
			t.Fatalf("expected empty Result on error, got %+v", res)
		}
	})

	t.Run("rejects totalSellQty overflow in same-day batch", func(t *testing.T) {
		trades := []domain.Trade{
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-05", time.Time{}, math.MaxInt64, "10.00", "T0", "O0"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-01-10", time.Time{}, math.MaxInt64, "12.00", "T1", "O1"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-01-10", time.Time{}, 1, "12.00", "T2", "O2"),
		}
		res, err := MatchFIFO(trades)
		if !errors.Is(err, ErrQuantityOverflow) {
			t.Fatalf("err = %v, want ErrQuantityOverflow", err)
		}
		if len(res.MatchedLots) != 0 || len(res.OpenLots) != 0 {
			t.Fatalf("expected empty Result on error, got %+v", res)
		}
	})

	t.Run("availQty plus totalBuyQty overflow does not falsely trigger ErrInsufficientHoldings", func(t *testing.T) {
		trades := []domain.Trade{
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-05", time.Time{}, halfPlus, "10.00", "T0", "O0"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, halfPlus, "10.00", "T1", "O1"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-01-10", time.Time{}, math.MaxInt64, "12.00", "T2", "O2"),
		}
		res, err := MatchFIFO(trades)
		if !errors.Is(err, ErrAmbiguousOrder) {
			t.Fatalf("err = %v, want ErrAmbiguousOrder", err)
		}
		if len(res.MatchedLots) != 0 || len(res.OpenLots) != 0 {
			t.Fatalf("expected empty Result on error, got %+v", res)
		}
	})

	t.Run("valid MaxInt64 round-trip and sell-before-buy batch succeed without overflow", func(t *testing.T) {
		trades := []domain.Trade{
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-05", time.Time{}, math.MaxInt64, "10.00", "T1", "O1"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-01-06", time.Time{}, math.MaxInt64, "12.00", "T2", "O2"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-07", time.Time{}, halfPlus, "11.00", "T3", "O3"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-08", time.Time{}, halfPlus, "11.50", "T4", "O4"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-01-08", time.Time{}, halfPlus, "13.00", "T5", "O5"),
		}
		res, err := MatchFIFO(trades)
		if err != nil {
			t.Fatalf("MatchFIFO() unexpected error: %v", err)
		}
		assertInvariants(t, trades, res)
		if len(res.MatchedLots) != 2 || len(res.OpenLots) != 1 || res.OpenLots[0].RemainingQty != halfPlus {
			t.Fatalf("unexpected result: %+v", res)
		}
	})
}

func TestMatchFIFOUnverifiedOrderAttribution(t *testing.T) {
	const (
		broker  = "zerodha"
		account = "AB1234"
		isin    = "INE002A01018"
		sym     = "RELIANCE"
	)

	t.Run("same-price unordered buys propagate UnverifiedOrder to OpenLot and MatchedLot", func(t *testing.T) {
		trades := []domain.Trade{
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 4, "100.00", "T1", "O1"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-10", time.Time{}, 6, "100.00", "T2", "O1"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 7, "120.00", "T3", "O2"),
		}
		res, err := MatchFIFO(trades)
		if err != nil {
			t.Fatalf("MatchFIFO() unexpected error: %v", err)
		}
		assertInvariants(t, trades, res)
		if len(res.MatchedLots) != 2 || len(res.OpenLots) != 1 {
			t.Fatalf("unexpected counts: matched=%d open=%d", len(res.MatchedLots), len(res.OpenLots))
		}
		for i, m := range res.MatchedLots {
			if !m.UnverifiedOrder {
				t.Fatalf("MatchedLots[%d].UnverifiedOrder = false, want true", i)
			}
		}
		if !res.OpenLots[0].UnverifiedOrder {
			t.Fatalf("OpenLots[0].UnverifiedOrder = false, want true")
		}
	})

	t.Run("same-price unordered sells mark MatchedLots UnverifiedOrder without tainting prior OpenLot", func(t *testing.T) {
		trades := []domain.Trade{
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-05", time.Time{}, 20, "100.00", "T0", "O0"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 5, "120.00", "T1", "O1"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 7, "120.00", "T2", "O1"),
		}
		res, err := MatchFIFO(trades)
		if err != nil {
			t.Fatalf("MatchFIFO() unexpected error: %v", err)
		}
		assertInvariants(t, trades, res)
		for i, m := range res.MatchedLots {
			if !m.UnverifiedOrder {
				t.Fatalf("MatchedLots[%d].UnverifiedOrder = false, want true", i)
			}
		}
		if res.OpenLots[0].UnverifiedOrder {
			t.Fatalf("OpenLots[0].UnverifiedOrder = true, want false for verified prior buy")
		}
	})

	t.Run("distinct timestamps and non-interacting same-day buy+sell keep UnverifiedOrder false", func(t *testing.T) {
		trades := []domain.Trade{
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-01-05", istTime(t, "2025-01-05", 9, 30, 0), 20, "100.00", "T0", "O0"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideBuy, "2025-02-01", time.Time{}, 10, "115.00", "T1", "O1"),
			makeTrade(t, broker, account, isin, sym, domain.ExchangeNSE, domain.SideSell, "2025-02-01", time.Time{}, 10, "130.00", "T2", "O2"),
		}
		res, err := MatchFIFO(trades)
		if err != nil {
			t.Fatalf("MatchFIFO() unexpected error: %v", err)
		}
		assertInvariants(t, trades, res)
		if res.MatchedLots[0].UnverifiedOrder {
			t.Fatalf("MatchedLots[0].UnverifiedOrder = true, want false")
		}
		if res.OpenLots[0].UnverifiedOrder || res.OpenLots[1].UnverifiedOrder {
			t.Fatalf("OpenLots unexpectedly marked UnverifiedOrder: %+v", res.OpenLots)
		}
	})
}

func TestMatchFIFOConsumptionOrderPreservedWithinSell(t *testing.T) {
	// Two same-day purchases whose BuyOrderID and BuyTradeID sort REVERSE to
	// their ExecutedAt timestamps: "O2"/"10" executes at 09:30, "O1"/"9" at 12:00.
	// MatchedLots for a single sell spanning both must remain in true FIFO order
	// (09:30 lot first, 12:00 lot second), not re-sorted by BuyOrderID/BuyTradeID.
	trades := []domain.Trade{
		makeTrade(t, "zerodha", "AB1234", "INE002A01018", "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", istTime(t, "2025-01-10", 12, 0, 0), 10, "200.00", "9", "O1"),
		makeTrade(t, "zerodha", "AB1234", "INE002A01018", "RELIANCE", domain.ExchangeNSE, domain.SideBuy, "2025-01-10", istTime(t, "2025-01-10", 9, 30, 0), 10, "100.00", "10", "O2"),
		makeTrade(t, "zerodha", "AB1234", "INE002A01018", "RELIANCE", domain.ExchangeNSE, domain.SideSell, "2025-02-01", istTime(t, "2025-02-01", 14, 0, 0), 15, "250.00", "1", "O3"),
		makeTrade(t, "zerodha", "AB1234", "INE002A01018", "RELIANCE", domain.ExchangeNSE, domain.SideSell, "2025-02-01", istTime(t, "2025-02-01", 15, 0, 0), 5, "260.00", "2", "O4"),
	}

	res, err := MatchFIFO(trades)
	if err != nil {
		t.Fatalf("MatchFIFO() unexpected error: %v", err)
	}
	assertInvariants(t, trades, res)

	if len(res.MatchedLots) != 3 {
		t.Fatalf("len(MatchedLots) = %d, want 3", len(res.MatchedLots))
	}
	if res.MatchedLots[0].BuyTradeKey.TradeID != "10" || !res.MatchedLots[0].BuyPrice.Equal(decimal.RequireFromString("100.00")) || res.MatchedLots[0].Quantity != 10 {
		t.Fatalf("MatchedLots[0] = %+v, want earlier buy TradeID=10 qty=10 @ 100.00", res.MatchedLots[0])
	}
	if res.MatchedLots[1].BuyTradeKey.TradeID != "9" || !res.MatchedLots[1].BuyPrice.Equal(decimal.RequireFromString("200.00")) || res.MatchedLots[1].Quantity != 5 {
		t.Fatalf("MatchedLots[1] = %+v, want later buy TradeID=9 qty=5 @ 200.00", res.MatchedLots[1])
	}
	if res.MatchedLots[2].SellTradeKey.TradeID != "2" || res.MatchedLots[2].BuyTradeKey.TradeID != "9" || res.MatchedLots[2].Quantity != 5 {
		t.Fatalf("MatchedLots[2] = %+v, want second sell TradeID=2 consuming TradeID=9 qty=5", res.MatchedLots[2])
	}
}
