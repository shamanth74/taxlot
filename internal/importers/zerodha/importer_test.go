package zerodha_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shamanth74/taxlot/internal/domain"
	"github.com/shamanth74/taxlot/internal/engine"
	"github.com/shamanth74/taxlot/internal/importers/zerodha"
	"github.com/shopspring/decimal"
)

func deliveryOpts(account string) zerodha.ImportOptions {
	return zerodha.ImportOptions{
		Account:             account,
		ConfirmDeliveryOnly: true,
	}
}

func assertEmptyResult(t *testing.T, res zerodha.ImportResult) {
	t.Helper()
	if len(res.Trades) != 0 || res.TotalRows != 0 || res.AcceptedCount != 0 || res.ExcludedCount != 0 || len(res.Exclusions) != 0 {
		t.Fatalf("expected empty ImportResult on error, got %+v", res)
	}
}

func TestImportCSVValidAndLayoutVariations(t *testing.T) {
	t.Run("standard 13-column tradebook with partial fills and exact decimals", func(t *testing.T) {
		csvData := strings.Join([]string{
			"symbol,isin,trade_date,exchange,segment,series,trade_type,auction,quantity,price,trade_id,order_id,order_execution_time",
			"RELIANCE,INE002A01018,2025-01-10,NSE,EQ,EQ,buy,false,10.0,2400.123456,T1,ORD-1,2025-01-10T09:30:15",
			"RELIANCE,INE002A01018,2025-01-10,NSE,EQ,EQ,buy,false,5.000000,2401.50,T2,ORD-1,2025-01-10 09:30:16",
			"RELIANCE,INE002A01018,2025-02-15,BSE,EQ,A,sell,false,8,2550.75,T3,ORD-2,2025-02-15T14:10:00+05:30",
		}, "\n")

		res, err := zerodha.ImportCSV(strings.NewReader(csvData), deliveryOpts(" AB1234 "))
		if err != nil {
			t.Fatalf("ImportCSV() unexpected error: %v", err)
		}
		if res.TotalRows != 3 || res.AcceptedCount != 3 || res.ExcludedCount != 0 || len(res.Exclusions) != 0 {
			t.Fatalf("unexpected summary: %+v", res)
		}

		tr0 := res.Trades[0]
		if tr0.Broker != zerodha.BrokerName || tr0.Account != "AB1234" {
			t.Fatalf("unexpected broker/account: %+v", tr0)
		}
		if tr0.ISIN != "INE002A01018" || tr0.Symbol != "RELIANCE" || tr0.Exchange != domain.ExchangeNSE || tr0.Side != domain.SideBuy {
			t.Fatalf("unexpected trade metadata: %+v", tr0)
		}
		if tr0.Quantity != 10 || !tr0.Price.Equal(decimal.RequireFromString("2400.123456")) {
			t.Fatalf("unexpected qty/price: qty=%d price=%s", tr0.Quantity, tr0.Price)
		}
		if tr0.OrderID != "ORD-1" || res.Trades[1].OrderID != "ORD-1" || res.Trades[1].TradeID != "T2" {
			t.Fatalf("expected multiple executions sharing ORD-1, got %+v and %+v", tr0, res.Trades[1])
		}
		ist := time.FixedZone("IST", 5*3600+30*60)
		wantExec0 := time.Date(2025, 1, 10, 9, 30, 15, 0, ist)
		if !tr0.ExecutedAt.Equal(wantExec0) {
			t.Fatalf("ExecutedAt = %v, want %v", tr0.ExecutedAt, wantExec0)
		}
	})

	t.Run("reordered columns, extra columns, UTF-8 BOM, and whitespace trimming", func(t *testing.T) {
		csvData := "\ufeff" + strings.Join([]string{
			"order_id,expiry_date,trade_id,price,quantity,trade_type,segment,exchange,trade_date,isin,symbol,notes",
			" ORD-9 , , TRD-9 , 3500.25 , 4 , BUY , eq , nse , 2025-03-01 , ine467b01029 , TCS , ignore me ",
		}, "\n")

		res, err := zerodha.ImportCSV(strings.NewReader(csvData), deliveryOpts("AB1234"))
		if err != nil {
			t.Fatalf("ImportCSV() unexpected error: %v", err)
		}
		if res.AcceptedCount != 1 || res.Trades[0].ISIN != "INE467B01029" || !res.Trades[0].ExecutedAt.IsZero() {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("header-only file is a valid empty import even without delivery confirmation", func(t *testing.T) {
		csvData := "symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id\n"
		res, err := zerodha.ImportCSV(strings.NewReader(csvData), zerodha.ImportOptions{Account: "AB1234"})
		if err != nil {
			t.Fatalf("ImportCSV() unexpected error: %v", err)
		}
		if res.TotalRows != 0 || res.AcceptedCount != 0 || res.ExcludedCount != 0 || len(res.Trades) != 0 {
			t.Fatalf("unexpected summary: %+v", res)
		}
	})

	t.Run("missing order_execution_time column or blank timestamp cell yields zero ExecutedAt", func(t *testing.T) {
		csvData := strings.Join([]string{
			"symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id,order_execution_time",
			"TCS,INE467B01029,2025-01-10,NSE,EQ,buy,5,3500.00,T1,O1,",
		}, "\n")
		res, err := zerodha.ImportCSV(strings.NewReader(csvData), deliveryOpts("AB1234"))
		if err != nil {
			t.Fatalf("ImportCSV() unexpected error: %v", err)
		}
		if !res.Trades[0].ExecutedAt.IsZero() {
			t.Fatalf("expected zero ExecutedAt, got %v", res.Trades[0].ExecutedAt)
		}
	})
}

func TestImportCSVHeaderAndStructureErrors(t *testing.T) {
	t.Run("nil reader", func(t *testing.T) {
		res, err := zerodha.ImportCSV(nil, deliveryOpts("AB1234"))
		if !errors.Is(err, zerodha.ErrMalformedCSV) {
			t.Fatalf("err = %v, want ErrMalformedCSV", err)
		}
		assertEmptyResult(t, res)
	})

	t.Run("missing or whitespace account", func(t *testing.T) {
		for _, acct := range []string{"", "   "} {
			res, err := zerodha.ImportCSV(strings.NewReader("symbol\n"), deliveryOpts(acct))
			if !errors.Is(err, zerodha.ErrInvalidAccount) {
				t.Fatalf("account %q: err = %v, want ErrInvalidAccount", acct, err)
			}
			assertEmptyResult(t, res)
		}
	})

	tests := []struct {
		name    string
		csvData string
		wantErr error
		wantSub string
	}{
		{
			name:    "empty file",
			csvData: "",
			wantErr: zerodha.ErrMalformedCSV,
		},
		{
			name:    "missing required header isin",
			csvData: "symbol,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id\n",
			wantErr: zerodha.ErrInvalidHeader,
			wantSub: "isin",
		},
		{
			name:    "duplicate headers with whitespace and case differences",
			csvData: "symbol, isin ,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id,ISIN\n",
			wantErr: zerodha.ErrInvalidHeader,
			wantSub: "isin",
		},
		{
			name:    "empty header name",
			csvData: "symbol,,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id\n",
			wantErr: zerodha.ErrInvalidHeader,
		},
		{
			name: "ragged csv row",
			csvData: strings.Join([]string{
				"symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id",
				"RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,10",
			}, "\n"),
			wantErr: zerodha.ErrMalformedCSV,
			wantSub: "line 2",
		},
		{
			name: "unclosed quote malformed csv",
			csvData: strings.Join([]string{
				"symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id",
				"\"RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,10,100,T1,O1",
			}, "\n"),
			wantErr: zerodha.ErrMalformedCSV,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := zerodha.ImportCSV(strings.NewReader(tc.csvData), deliveryOpts("AB1234"))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
			assertEmptyResult(t, res)
		})
	}
}

func TestImportCSVRowValidationErrors(t *testing.T) {
	header := "symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id,order_execution_time"

	tests := []struct {
		name    string
		row     string
		wantCol string
	}{
		{
			name:    "zero quantity",
			row:     "RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,0,2400.00,T1,O1,",
			wantCol: "quantity",
		},
		{
			name:    "negative quantity",
			row:     "RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,-5,2400.00,T1,O1,",
			wantCol: "quantity",
		},
		{
			name:    "fractional quantity",
			row:     "RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,10.5,2400.00,T1,O1,",
			wantCol: "quantity",
		},
		{
			name:    "non-numeric quantity",
			row:     "RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,ten,2400.00,T1,O1,",
			wantCol: "quantity",
		},
		{
			name:    "int64 overflow quantity",
			row:     "RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,9223372036854775808,2400.00,T1,O1,",
			wantCol: "quantity",
		},
		{
			name:    "non-numeric price",
			row:     "RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,10,abc,T1,O1,",
			wantCol: "price",
		},
		{
			name:    "zero price",
			row:     "RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,10,0,T1,O1,",
			wantCol: "Price",
		},
		{
			name:    "negative price",
			row:     "RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,10,-10.50,T1,O1,",
			wantCol: "Price",
		},
		{
			name:    "invalid trade_date",
			row:     "RELIANCE,INE002A01018,2025-02-30,NSE,EQ,buy,10,2400.00,T1,O1,",
			wantCol: "trade_date",
		},
		{
			name:    "non-ISO trade_date",
			row:     "RELIANCE,INE002A01018,10-01-2025,NSE,EQ,buy,10,2400.00,T1,O1,",
			wantCol: "trade_date",
		},
		{
			name:    "missing ISIN never falls back to symbol",
			row:     "RELIANCE,,2025-01-10,NSE,EQ,buy,10,2400.00,T1,O1,",
			wantCol: "ISIN",
		},
		{
			name:    "invalid ISIN",
			row:     "RELIANCE,BADISIN,2025-01-10,NSE,EQ,buy,10,2400.00,T1,O1,",
			wantCol: "ISIN",
		},
		{
			name:    "invalid trade_type",
			row:     "RELIANCE,INE002A01018,2025-01-10,NSE,EQ,hold,10,2400.00,T1,O1,",
			wantCol: "trade_type",
		},
		{
			name:    "unsupported exchange",
			row:     "RELIANCE,INE002A01018,2025-01-10,MCX,EQ,buy,10,2400.00,T1,O1,",
			wantCol: "Exchange",
		},
		{
			name:    "invalid execution timestamp",
			row:     "RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,10,2400.00,T1,O1,not-a-time",
			wantCol: "order_execution_time",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			csvData := header + "\n" + tc.row
			res, err := zerodha.ImportCSV(strings.NewReader(csvData), deliveryOpts("AB1234"))
			if !errors.Is(err, zerodha.ErrInvalidRow) {
				t.Fatalf("err = %v, want ErrInvalidRow", err)
			}
			if !strings.Contains(err.Error(), "line 2") || !strings.Contains(err.Error(), tc.wantCol) {
				t.Fatalf("error %q should mention line 2 and %q", err.Error(), tc.wantCol)
			}
			assertEmptyResult(t, res)
		})
	}
}

func TestImportCSVPolicyAndRegressionCases(t *testing.T) {
	t.Run("rejects unclassified equity rows without ConfirmDeliveryOnly", func(t *testing.T) {
		csvData := strings.Join([]string{
			"symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id",
			"RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,10,2400.00,T1,O1",
		}, "\n")
		res, err := zerodha.ImportCSV(strings.NewReader(csvData), zerodha.ImportOptions{Account: "AB1234"})
		if !errors.Is(err, zerodha.ErrDeliveryUnconfirmed) {
			t.Fatalf("err = %v, want ErrDeliveryUnconfirmed", err)
		}
		if !strings.Contains(err.Error(), "line 2") {
			t.Fatalf("expected line 2 in error: %v", err)
		}
		assertEmptyResult(t, res)
	})

	t.Run("excludes known non-equity segments with explicit reasons", func(t *testing.T) {
		csvData := strings.Join([]string{
			"symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id",
			"NIFTY25JAN24000CE,,2025-01-10,NSE,FO,buy,50,120.00,T1,O1",
			"USDINR25JANFUT,,2025-01-10,CDS,CD,buy,1,85.50,T2,O2",
			"GOLDM25FEBFUT,,2025-01-10,MCX,COM,buy,1,78000.00,T3,O3",
			"LIQUIDBEES,INF732E01037,2025-01-10,NSE,MF,buy,10,1000.00,T4,O4",
			"RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,10,2400.00,T5,O5",
		}, "\n")

		res, err := zerodha.ImportCSV(strings.NewReader(csvData), deliveryOpts("AB1234"))
		if err != nil {
			t.Fatalf("ImportCSV() unexpected error: %v", err)
		}
		if res.TotalRows != 5 || res.AcceptedCount != 1 || res.ExcludedCount != 4 || len(res.Exclusions) != 4 {
			t.Fatalf("unexpected summary: %+v", res)
		}
		wantSegs := []string{"FO", "CD", "COM", "MF"}
		wantRows := []int{2, 3, 4, 5}
		for i, ex := range res.Exclusions {
			if ex.Segment != wantSegs[i] || ex.Row != wantRows[i] || ex.Reason == "" {
				t.Fatalf("Exclusions[%d] = %+v, want segment=%s row=%d", i, ex, wantSegs[i], wantRows[i])
			}
		}
	})

	t.Run("non-equity-only file succeeds without ConfirmDeliveryOnly", func(t *testing.T) {
		csvData := strings.Join([]string{
			"symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id",
			"NIFTY25JAN24000CE,,2025-01-10,NSE,FO,buy,50,120.00,T1,O1",
		}, "\n")
		res, err := zerodha.ImportCSV(strings.NewReader(csvData), zerodha.ImportOptions{Account: "AB1234"})
		if err != nil {
			t.Fatalf("ImportCSV() unexpected error: %v", err)
		}
		if res.AcceptedCount != 0 || res.ExcludedCount != 1 {
			t.Fatalf("unexpected summary: %+v", res)
		}
	})

	t.Run("rejects blank and unrecognized segments", func(t *testing.T) {
		for _, seg := range []string{"", "CRYPTO", "NFO"} {
			csvData := strings.Join([]string{
				"symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id",
				"RELIANCE,INE002A01018,2025-01-10,NSE," + seg + ",buy,10,2400.00,T1,O1",
			}, "\n")
			res, err := zerodha.ImportCSV(strings.NewReader(csvData), deliveryOpts("AB1234"))
			if !errors.Is(err, zerodha.ErrInvalidRow) || !strings.Contains(err.Error(), `"segment"`) {
				t.Fatalf("segment %q: err = %v, want ErrInvalidRow on segment", seg, err)
			}
			assertEmptyResult(t, res)
		}
	})

	t.Run("rejects equity auction trades rather than silently excluding", func(t *testing.T) {
		csvData := strings.Join([]string{
			"symbol,isin,trade_date,exchange,segment,trade_type,auction,quantity,price,trade_id,order_id",
			"RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,false,10,2400.00,T1,O1",
			"RELIANCE,INE002A01018,2025-01-12,NSE,EQ,sell,True,10,2450.00,T2,O2",
		}, "\n")
		res, err := zerodha.ImportCSV(strings.NewReader(csvData), deliveryOpts("AB1234"))
		if !errors.Is(err, zerodha.ErrUnsupportedTrade) {
			t.Fatalf("err = %v, want ErrUnsupportedTrade", err)
		}
		if !strings.Contains(err.Error(), "line 3") || !strings.Contains(err.Error(), "auction") {
			t.Fatalf("unexpected error text: %v", err)
		}
		assertEmptyResult(t, res)
	})

	t.Run("rejects invalid boolean in auction column", func(t *testing.T) {
		csvData := strings.Join([]string{
			"symbol,isin,trade_date,exchange,segment,trade_type,auction,quantity,price,trade_id,order_id",
			"RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,maybe,10,2400.00,T1,O1",
		}, "\n")
		res, err := zerodha.ImportCSV(strings.NewReader(csvData), deliveryOpts("AB1234"))
		if !errors.Is(err, zerodha.ErrInvalidRow) || !strings.Contains(err.Error(), `"auction"`) {
			t.Fatalf("err = %v, want ErrInvalidRow on auction", err)
		}
		assertEmptyResult(t, res)
	})

	t.Run("timezone normalization to IST and calendar-date boundaries", func(t *testing.T) {
		// 2025-01-14T19:00:00Z is 2025-01-15 00:30:00 +05:30 IST -> valid for trade_date 2025-01-15.
		validBoundary := strings.Join([]string{
			"symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id,order_execution_time",
			"RELIANCE,INE002A01018,2025-01-15,NSE,EQ,buy,10,2400.00,T1,O1,2025-01-14T19:00:00Z",
		}, "\n")
		res, err := zerodha.ImportCSV(strings.NewReader(validBoundary), deliveryOpts("AB1234"))
		if err != nil {
			t.Fatalf("valid IST boundary unexpected error: %v", err)
		}
		_, offset := res.Trades[0].ExecutedAt.Zone()
		if offset != 5*3600+30*60 || res.Trades[0].ExecutedAt.Day() != 15 {
			t.Fatalf("ExecutedAt not normalized to IST 2025-01-15: %v", res.Trades[0].ExecutedAt)
		}

		// 2025-01-15T20:00:00Z is 2025-01-16 01:30:00 +05:30 IST -> crosses midnight into 2025-01-16!
		for _, ts := range []string{"2025-01-15T20:00:00Z", "2025-01-15T19:00:00-05:00"} {
			badBoundary := strings.Join([]string{
				"symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id,order_execution_time",
				"RELIANCE,INE002A01018,2025-01-15,NSE,EQ,buy,10,2400.00,T1,O1," + ts,
			}, "\n")
			res, err := zerodha.ImportCSV(strings.NewReader(badBoundary), deliveryOpts("AB1234"))
			if !errors.Is(err, zerodha.ErrInvalidRow) || !strings.Contains(err.Error(), "ExecutedAt") {
				t.Fatalf("timestamp %q: err = %v, want ErrInvalidRow mentioning ExecutedAt", ts, err)
			}
			assertEmptyResult(t, res)
		}
	})

	t.Run("rejects both identical and conflicting duplicate TradeKeys", func(t *testing.T) {
		identical := strings.Join([]string{
			"symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id",
			"RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,10,2400.00,T1,O1",
			"RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,10,2400.0,T1,O1",
		}, "\n")
		res, err := zerodha.ImportCSV(strings.NewReader(identical), deliveryOpts("AB1234"))
		if !errors.Is(err, zerodha.ErrDuplicateTrade) || !strings.Contains(err.Error(), "duplicates line 2") {
			t.Fatalf("identical dup err = %v, want ErrDuplicateTrade mentioning line 2", err)
		}
		assertEmptyResult(t, res)

		conflicting := strings.Join([]string{
			"symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id",
			"RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,10,2400.00,T1,O1",
			"RELIANCE,INE002A01018,2025-01-10,NSE,EQ,buy,10,2405.00,T1,O1",
		}, "\n")
		res, err = zerodha.ImportCSV(strings.NewReader(conflicting), deliveryOpts("AB1234"))
		if !errors.Is(err, zerodha.ErrDuplicateTrade) || !strings.Contains(err.Error(), "conflicts with line 2") {
			t.Fatalf("conflicting dup err = %v, want ErrDuplicateTrade mentioning conflict", err)
		}
		assertEmptyResult(t, res)
	})

	t.Run("reports accurate physical source line numbers across blank lines and multiline quoted fields", func(t *testing.T) {
		// Line 1: header
		// Line 2: blank line (skipped by encoding/csv)
		// Line 3-4: multiline quoted symbol on valid row
		// Line 5: blank line
		// Line 6: excluded FO row
		// Line 7-8: multiline quoted symbol (line 7) with bad price on line 8!
		csvData := strings.Join([]string{
			"symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id",
			"",
			"\"RELIANCE",
			"IND\",INE002A01018,2025-01-10,NSE,EQ,buy,10,2400.00,T1,O1",
			"",
			"NIFTY25JAN24000CE,,2025-01-10,NSE,FO,buy,50,120.00,T2,O2",
			"\"TCS",
			"LTD\",INE467B01029,2025-01-11,NSE,EQ,buy,5,bad-price,T3,O3",
		}, "\n")

		res, err := zerodha.ImportCSV(strings.NewReader(csvData), deliveryOpts("AB1234"))
		if !errors.Is(err, zerodha.ErrInvalidRow) {
			t.Fatalf("err = %v, want ErrInvalidRow", err)
		}
		if !strings.Contains(err.Error(), "line 8") || !strings.Contains(err.Error(), `"price"`) {
			t.Fatalf("expected physical line 8 and column price in error, got: %v", err)
		}
		assertEmptyResult(t, res)

		// Verify physical line numbers in Exclusions when no error occurs.
		validWithMultiline := strings.Join([]string{
			"symbol,isin,trade_date,exchange,segment,trade_type,quantity,price,trade_id,order_id",
			"",
			"\"RELIANCE",
			"IND\",INE002A01018,2025-01-10,NSE,EQ,buy,10,2400.00,T1,O1",
			"",
			"NIFTY25JAN24000CE,,2025-01-10,NSE,FO,buy,50,120.00,T2,O2",
		}, "\n")
		okRes, err := zerodha.ImportCSV(strings.NewReader(validWithMultiline), deliveryOpts("AB1234"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(okRes.Exclusions) != 1 || okRes.Exclusions[0].Row != 6 {
			t.Fatalf("Exclusions = %+v, want Row=6", okRes.Exclusions)
		}
	})
}

func TestImportCSVIntegrationWithMatchFIFO(t *testing.T) {
	// Deliberately reordered columns, out-of-chronological-order rows, UTC vs IST timestamps
	// on the same date, partial fills sharing ORD-1, cross-exchange NSE buy / BSE sell,
	// decimal-formatted integer quantities ("10.0"), and an excluded FO row.
	csvData := strings.Join([]string{
		"order_id,trade_id,trade_type,quantity,price,trade_date,order_execution_time,exchange,segment,isin,symbol,auction",
		"ORD-3,T4,sell,12.0,2750.25,2025-06-20,2025-06-20T14:30:00,BSE,EQ,INE002A01018,RELIANCE,false",
		"ORD-FO,T99,buy,50,100.00,2025-01-15,,NSE,FO,,NIFTY25JAN24000CE,false",
		"ORD-2,T3,buy,5.000000,2600.50,2025-02-15,2025-02-15 11:00:00,NSE,EQ,INE002A01018,RELIANCE,false",
		"ORD-1,T2,buy,6,2450.00,2025-01-10,2025-01-10T06:30:00Z,NSE,EQ,INE002A01018,RELIANCE,false",
		"ORD-1,T1,buy,4.0,2400.00,2025-01-10,2025-01-10T09:30:00,NSE,EQ,INE002A01018,RELIANCE,false",
	}, "\n")

	impRes, err := zerodha.ImportCSV(strings.NewReader(csvData), deliveryOpts("AB1234"))
	if err != nil {
		t.Fatalf("ImportCSV() unexpected error: %v", err)
	}
	if impRes.TotalRows != 5 || impRes.AcceptedCount != 4 || impRes.ExcludedCount != 1 {
		t.Fatalf("unexpected import summary: %+v", impRes)
	}

	fifoRes, err := engine.MatchFIFO(impRes.Trades)
	if err != nil {
		t.Fatalf("MatchFIFO() unexpected error: %v", err)
	}

	// Sell 12 @ 2750.25 consumes:
	// 1) T1: 4 @ 2400.00 (09:30 IST) -> gain = 4 * 350.25 = 1401.00
	// 2) T2: 6 @ 2450.00 (12:00 IST = 06:30Z) -> gain = 6 * 300.25 = 1801.50
	// 3) T3: 2 @ 2600.50 -> gain = 2 * 149.75 = 299.50
	// Remaining open: 3 from T3 @ 2600.50.
	if len(fifoRes.MatchedLots) != 3 || len(fifoRes.OpenLots) != 1 {
		t.Fatalf("got %d matched, %d open; want 3 matched, 1 open", len(fifoRes.MatchedLots), len(fifoRes.OpenLots))
	}

	totalGain := decimal.Zero
	for _, m := range fifoRes.MatchedLots {
		totalGain = totalGain.Add(m.RealizedGain)
	}
	wantGain := decimal.RequireFromString("3502.00")
	if !totalGain.Equal(wantGain) {
		t.Fatalf("total realized gain = %s, want %s", totalGain, wantGain)
	}

	if fifoRes.MatchedLots[0].BuyTradeKey.TradeID != "T1" || fifoRes.MatchedLots[1].BuyTradeKey.TradeID != "T2" || fifoRes.MatchedLots[2].BuyTradeKey.TradeID != "T3" {
		t.Fatalf("unexpected FIFO order: %+v", fifoRes.MatchedLots)
	}
	if fifoRes.OpenLots[0].RemainingQty != 3 || fifoRes.OpenLots[0].OriginalQty != 5 {
		t.Fatalf("unexpected remaining open lot: %+v", fifoRes.OpenLots[0])
	}
}
