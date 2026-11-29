package domain

import (
	"testing"
	"time"
)

func TestParseDate(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "valid regular date", input: "2026-01-15", want: "2026-01-15"},
		{name: "valid leap day", input: "2024-02-29", want: "2024-02-29"},
		{name: "rejects impossible feb 30", input: "2026-02-30", wantErr: true},
		{name: "rejects non-leap feb 29", input: "2026-02-29", wantErr: true},
		{name: "rejects month 13", input: "2026-13-01", wantErr: true},
		{name: "rejects day zero", input: "2026-01-00", wantErr: true},
		{name: "rejects empty string", input: "", wantErr: true},
		{name: "rejects unpadded month and day", input: "2026-1-5", wantErr: true},
		{name: "rejects timestamp with timezone", input: "2026-01-15T00:00:00Z", wantErr: true},
		{name: "rejects surrounding whitespace", input: " 2026-01-15 ", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseDate(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseDate(%q) = %v, want error", tc.input, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseDate(%q) unexpected error: %v", tc.input, err)
			}
			if got.String() != tc.want {
				t.Fatalf("ParseDate(%q).String() = %q, want %q", tc.input, got.String(), tc.want)
			}
			if got.IsZero() {
				t.Fatalf("ParseDate(%q).IsZero() = true, want false", tc.input)
			}
		})
	}
}

func TestNewDate(t *testing.T) {
	tests := []struct {
		name    string
		year    int
		month   time.Month
		day     int
		wantErr bool
	}{
		{name: "valid date", year: 2026, month: time.March, day: 31},
		{name: "rejects impossible april 31", year: 2026, month: time.April, day: 31, wantErr: true},
		{name: "rejects year zero", year: 0, month: time.January, day: 1, wantErr: true},
		{name: "rejects year above 9999", year: 10000, month: time.January, day: 1, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewDate(tc.year, tc.month, tc.day)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("NewDate(%d, %v, %d) = %v, want error", tc.year, tc.month, tc.day, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewDate(%d, %v, %d) unexpected error: %v", tc.year, tc.month, tc.day, err)
			}
			if got.Year() != tc.year || got.Month() != tc.month || got.Day() != tc.day {
				t.Fatalf("NewDate components = (%d, %v, %d), want (%d, %v, %d)",
					got.Year(), got.Month(), got.Day(), tc.year, tc.month, tc.day)
			}
		})
	}
}

func TestDateComparisonsAndZero(t *testing.T) {
	var zero Date
	if !zero.IsZero() {
		t.Fatalf("zero Date.IsZero() = false, want true")
	}
	if zero.String() != "" {
		t.Fatalf("zero Date.String() = %q, want empty", zero.String())
	}

	d1, err := ParseDate("2025-12-31")
	if err != nil {
		t.Fatalf("setup ParseDate: %v", err)
	}
	d2, err := ParseDate("2026-01-01")
	if err != nil {
		t.Fatalf("setup ParseDate: %v", err)
	}
	d1Copy, err := ParseDate("2025-12-31")
	if err != nil {
		t.Fatalf("setup ParseDate: %v", err)
	}

	t.Run("before and after", func(t *testing.T) {
		if !d1.Before(d2) || d2.Before(d1) || d1.Before(d1Copy) {
			t.Fatalf("unexpected Before results for %v and %v", d1, d2)
		}
		if !d2.After(d1) || d1.After(d2) || d1.After(d1Copy) {
			t.Fatalf("unexpected After results for %v and %v", d1, d2)
		}
	})

	t.Run("compare", func(t *testing.T) {
		if d1.Compare(d2) != -1 || d2.Compare(d1) != 1 || d1.Compare(d1Copy) != 0 {
			t.Fatalf("unexpected Compare results: %d, %d, %d",
				d1.Compare(d2), d2.Compare(d1), d1.Compare(d1Copy))
		}
	})

	t.Run("comparable as map key", func(t *testing.T) {
		seen := map[Date]bool{d1: true}
		if !seen[d1Copy] {
			t.Fatalf("Date map lookup failed for equal Date")
		}
	})
}
