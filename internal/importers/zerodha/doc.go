// Package zerodha implements an I/O-free, deterministic importer for
// Zerodha Console equity tradebook CSV exports.
//
// The importer parses raw CSV records into validated domain.Trade values
// without importing engine, SQLite, or CLI packages. Because Zerodha Console
// tradebook CSVs do not include a product column (CNC vs. MIS), callers must
// explicitly assert delivery-only input via ImportOptions.ConfirmDeliveryOnly.
package zerodha
