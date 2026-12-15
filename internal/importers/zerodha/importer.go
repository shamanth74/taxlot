package zerodha

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/shamanth74/taxlot/internal/domain"
	"github.com/shopspring/decimal"
)

// BrokerName is the canonical Broker identifier assigned to Zerodha trades.
const BrokerName = "zerodha"

var (
	// ErrInvalidAccount indicates the caller-supplied account identifier is empty or whitespace.
	ErrInvalidAccount = errors.New("invalid account")
	// ErrInvalidHeader indicates the CSV header is missing required columns, blank, or duplicated.
	ErrInvalidHeader = errors.New("invalid csv header")
	// ErrMalformedCSV indicates the input is empty or structurally invalid CSV.
	ErrMalformedCSV = errors.New("malformed csv")
	// ErrInvalidRow indicates a tradebook row contains invalid or missing values.
	ErrInvalidRow = errors.New("invalid tradebook row")
	// ErrUnsupportedTrade indicates a valid equity row type unsupported in v0.1 (e.g., auction trade).
	ErrUnsupportedTrade = errors.New("unsupported tradebook transaction")
	// ErrDeliveryUnconfirmed indicates unclassified equity rows were encountered without ConfirmDeliveryOnly.
	ErrDeliveryUnconfirmed = errors.New("delivery-only confirmation required")
	// ErrDuplicateTrade indicates two rows in the same CSV share a domain.TradeKey.
	ErrDuplicateTrade = errors.New("duplicate trade")
)

var istZone = time.FixedZone("IST", 5*3600+30*60)

var requiredHeaders = []string{
	"symbol",
	"isin",
	"trade_date",
	"exchange",
	"segment",
	"trade_type",
	"quantity",
	"price",
	"trade_id",
	"order_id",
}

var excludedNonEquitySegments = map[string]string{
	"FO":  "non-equity segment FO (Futures and Options)",
	"CD":  "non-equity segment CD (Currency Derivatives)",
	"COM": "non-equity segment COM (Commodities)",
	"MF":  "non-equity segment MF (Mutual Funds)",
}

// ImportOptions configures a Zerodha Console CSV import.
type ImportOptions struct {
	// Account is the caller-supplied broker/demat account identifier.
	Account string
	// ConfirmDeliveryOnly is an explicit caller assertion that equity ("EQ") rows
	// in the CSV are equity delivery trades suitable for FIFO capital gains
	// calculation. Zerodha Console tradebook CSVs do not include a product column
	// (CNC vs. MIS), so this flag is a caller assertion rather than automatic
	// broker verification. Without it, unclassified equity rows are rejected.
	ConfirmDeliveryOnly bool
}

// Exclusion records a reliably identified non-equity row skipped during import.
type Exclusion struct {
	Row     int    // 1-based CSV source line number where the record starts
	Segment string // Uppercased segment code (e.g., FO, CD, COM, MF)
	Reason  string
}

// ImportResult summarizes a completed Zerodha CSV import.
type ImportResult struct {
	Trades        []domain.Trade
	TotalRows     int
	AcceptedCount int
	ExcludedCount int
	Exclusions    []Exclusion
}

type seenEntry struct {
	line  int
	trade domain.Trade
}

// ImportCSV parses a Zerodha Console tradebook CSV from r into normalized,
// validated domain.Trade values. It is all-or-nothing: any error returns a zero
// ImportResult and no partial trades.
func ImportCSV(r io.Reader, opts ImportOptions) (ImportResult, error) {
	if r == nil {
		return ImportResult{}, fmt.Errorf("%w: input reader must not be nil", ErrMalformedCSV)
	}
	account := strings.TrimSpace(opts.Account)
	if account == "" {
		return ImportResult{}, fmt.Errorf("%w: account identifier must not be empty", ErrInvalidAccount)
	}

	cr := csv.NewReader(r)
	header, err := cr.Read()
	if errors.Is(err, io.EOF) {
		return ImportResult{}, fmt.Errorf("%w: empty CSV input", ErrMalformedCSV)
	}
	if err != nil {
		return ImportResult{}, formatCSVError(err)
	}

	cols, err := parseHeader(header)
	if err != nil {
		return ImportResult{}, err
	}

	var res ImportResult
	var errs []error
	seen := make(map[domain.TradeKey]seenEntry)
	unconfirmedRecorded := false

	for {
		record, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ImportResult{}, formatCSVError(err)
		}

		rowLine := fieldLine(cr, len(record), 0)
		res.TotalRows++

		segIdx := cols["segment"]
		segLine := fieldLine(cr, len(record), segIdx)
		seg := strings.ToUpper(strings.TrimSpace(record[segIdx]))
		if reason, excluded := excludedNonEquitySegments[seg]; excluded {
			res.Exclusions = append(res.Exclusions, Exclusion{
				Row:     rowLine,
				Segment: seg,
				Reason:  reason,
			})
			continue
		}
		if seg != "EQ" {
			if seg == "" {
				errs = append(errs, fmt.Errorf("%w: line %d, column %q: must not be empty", ErrInvalidRow, segLine, "segment"))
			} else {
				errs = append(errs, fmt.Errorf("%w: line %d, column %q: unrecognized segment %q", ErrInvalidRow, segLine, "segment", seg))
			}
			continue
		}

		if aucIdx, hasAuction := cols["auction"]; hasAuction {
			aucLine := fieldLine(cr, len(record), aucIdx)
			rawAuction := strings.TrimSpace(record[aucIdx])
			switch strings.ToLower(rawAuction) {
			case "", "false":
			case "true":
				errs = append(errs, fmt.Errorf(
					"%w: line %d, column %q: equity auction trades are unsupported in v0.1 and cannot be safely excluded without risking incomplete holdings",
					ErrUnsupportedTrade, aucLine, "auction",
				))
				continue
			default:
				errs = append(errs, fmt.Errorf(
					"%w: line %d, column %q: invalid boolean %q",
					ErrInvalidRow, aucLine, "auction", rawAuction,
				))
				continue
			}
		}

		if !opts.ConfirmDeliveryOnly {
			if !unconfirmedRecorded {
				errs = append(errs, fmt.Errorf(
					"%w: line %d: unclassified equity trade requires ImportOptions.ConfirmDeliveryOnly=true (caller assertion; Zerodha Console CSV omits CNC/MIS product type)",
					ErrDeliveryUnconfirmed, rowLine,
				))
				unconfirmedRecorded = true
			}
			continue
		}

		tr, rowErr := normalizeEquityRow(cr, record, cols, account, rowLine)
		if rowErr != nil {
			errs = append(errs, rowErr)
			continue
		}

		tk := tr.Key()
		if prev, exists := seen[tk]; exists {
			if tradesEqual(prev.trade, tr) {
				errs = append(errs, fmt.Errorf(
					"%w: line %d duplicates line %d for key %+v",
					ErrDuplicateTrade, rowLine, prev.line, tk,
				))
			} else {
				errs = append(errs, fmt.Errorf(
					"%w: line %d conflicts with line %d for key %+v",
					ErrDuplicateTrade, rowLine, prev.line, tk,
				))
			}
			continue
		}

		seen[tk] = seenEntry{line: rowLine, trade: tr}
		res.Trades = append(res.Trades, tr)
	}

	if len(errs) > 0 {
		return ImportResult{}, errors.Join(errs...)
	}

	res.AcceptedCount = len(res.Trades)
	res.ExcludedCount = len(res.Exclusions)
	return res, nil
}

func parseHeader(header []string) (map[string]int, error) {
	cols := make(map[string]int, len(header))
	for i, raw := range header {
		if i == 0 {
			raw = strings.TrimPrefix(raw, "\ufeff")
		}
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			return nil, fmt.Errorf("%w: empty header name at column %d", ErrInvalidHeader, i+1)
		}
		if prevIdx, exists := cols[name]; exists {
			return nil, fmt.Errorf("%w: duplicate column %q at positions %d and %d", ErrInvalidHeader, name, prevIdx+1, i+1)
		}
		cols[name] = i
	}

	var missing []string
	for _, req := range requiredHeaders {
		if _, ok := cols[req]; !ok {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: missing required column(s): %s", ErrInvalidHeader, strings.Join(missing, ", "))
	}

	return cols, nil
}

func normalizeEquityRow(
	cr *csv.Reader,
	record []string,
	cols map[string]int,
	account string,
	rowLine int,
) (domain.Trade, error) {
	var errs []error

	dateIdx := cols["trade_date"]
	dateLine := fieldLine(cr, len(record), dateIdx)
	tradeDate, err := domain.ParseDate(strings.TrimSpace(record[dateIdx]))
	if err != nil {
		errs = append(errs, fmt.Errorf("%w: line %d, column %q: %v", ErrInvalidRow, dateLine, "trade_date", err))
	}

	var executedAt time.Time
	if execIdx, hasExec := cols["order_execution_time"]; hasExec {
		execLine := fieldLine(cr, len(record), execIdx)
		rawExec := strings.TrimSpace(record[execIdx])
		if rawExec != "" {
			parsedExec, execErr := parseExecutedAtIST(rawExec)
			if execErr != nil {
				errs = append(errs, fmt.Errorf("%w: line %d, column %q: %v", ErrInvalidRow, execLine, "order_execution_time", execErr))
			} else {
				executedAt = parsedExec
			}
		}
	}

	sideIdx := cols["trade_type"]
	sideLine := fieldLine(cr, len(record), sideIdx)
	side, sideErr := parseSide(strings.TrimSpace(record[sideIdx]))
	if sideErr != nil {
		errs = append(errs, fmt.Errorf("%w: line %d, column %q: %v", ErrInvalidRow, sideLine, "trade_type", sideErr))
	}

	qtyIdx := cols["quantity"]
	qtyLine := fieldLine(cr, len(record), qtyIdx)
	qty, qtyErr := parsePositiveInt64Quantity(strings.TrimSpace(record[qtyIdx]))
	if qtyErr != nil {
		errs = append(errs, fmt.Errorf("%w: line %d, column %q: %v", ErrInvalidRow, qtyLine, "quantity", qtyErr))
	}

	priceIdx := cols["price"]
	priceLine := fieldLine(cr, len(record), priceIdx)
	rawPrice := strings.TrimSpace(record[priceIdx])
	price, priceErr := decimal.NewFromString(rawPrice)
	if priceErr != nil {
		errs = append(errs, fmt.Errorf("%w: line %d, column %q: invalid decimal %q", ErrInvalidRow, priceLine, "price", rawPrice))
	}

	if len(errs) > 0 {
		return domain.Trade{}, errors.Join(errs...)
	}

	tr := domain.Trade{
		Broker:     BrokerName,
		Account:    account,
		ISIN:       strings.ToUpper(strings.TrimSpace(record[cols["isin"]])),
		Symbol:     strings.TrimSpace(record[cols["symbol"]]),
		Exchange:   domain.Exchange(strings.ToUpper(strings.TrimSpace(record[cols["exchange"]]))),
		Side:       side,
		TradeDate:  tradeDate,
		ExecutedAt: executedAt,
		Quantity:   qty,
		Price:      price,
		TradeID:    strings.TrimSpace(record[cols["trade_id"]]),
		OrderID:    strings.TrimSpace(record[cols["order_id"]]),
	}

	if err := tr.Validate(); err != nil {
		return domain.Trade{}, fmt.Errorf("%w: line %d: %w", ErrInvalidRow, rowLine, err)
	}
	return tr, nil
}

func parseSide(raw string) (domain.Side, error) {
	switch strings.ToUpper(raw) {
	case "BUY":
		return domain.SideBuy, nil
	case "SELL":
		return domain.SideSell, nil
	default:
		return "", fmt.Errorf("unsupported trade_type %q (expected buy or sell)", raw)
	}
}

func parsePositiveInt64Quantity(raw string) (int64, error) {
	if raw == "" {
		return 0, errors.New("must not be empty")
	}
	d, err := decimal.NewFromString(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid numeric quantity %q", raw)
	}
	if !d.IsInteger() {
		return 0, fmt.Errorf("quantity %q must be a whole number", raw)
	}
	if !d.IsPositive() {
		return 0, fmt.Errorf("quantity %q must be positive", raw)
	}
	bi := d.BigInt()
	if !bi.IsInt64() {
		return 0, fmt.Errorf("quantity %q exceeds int64", raw)
	}
	return bi.Int64(), nil
}

// parseExecutedAtIST parses an execution timestamp and normalizes it to IST (+05:30).
// Timestamps with an explicit RFC3339 offset or Z are converted to IST before
// Trade.Validate checks calendar-date consistency against TradeDate.
func parseExecutedAtIST(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.In(istZone), nil
	}
	for _, layout := range []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02 15:04:05.999999999",
	} {
		if t, err := time.ParseInLocation(layout, raw, istZone); err == nil {
			return t.In(istZone), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid timestamp %q", raw)
}

func tradesEqual(a, b domain.Trade) bool {
	return a.Broker == b.Broker &&
		a.Account == b.Account &&
		a.ISIN == b.ISIN &&
		a.Symbol == b.Symbol &&
		a.Exchange == b.Exchange &&
		a.Side == b.Side &&
		a.TradeDate == b.TradeDate &&
		a.ExecutedAt.Equal(b.ExecutedAt) &&
		a.Quantity == b.Quantity &&
		a.Price.Equal(b.Price) &&
		a.TradeID == b.TradeID &&
		a.OrderID == b.OrderID
}

func fieldLine(cr *csv.Reader, recordLen, colIdx int) int {
	if colIdx < 0 || colIdx >= recordLen {
		return 0
	}
	line, _ := cr.FieldPos(colIdx)
	return line
}

func formatCSVError(err error) error {
	var pe *csv.ParseError
	if errors.As(err, &pe) {
		return fmt.Errorf("%w: line %d (record starting at line %d): %w", ErrMalformedCSV, pe.Line, pe.StartLine, err)
	}
	return fmt.Errorf("%w: %w", ErrMalformedCSV, err)
}
