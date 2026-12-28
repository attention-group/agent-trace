package main

import (
	"errors"
	"testing"
	"time"
)

func TestTimeRangeStartsIncludedEndsExcluded(t *testing.T) {
	r, err := NewTimeRange(1_700_000_000_000, 1_700_000_060_000)
	if err != nil {
		t.Fatalf("NewTimeRange: %v", err)
	}
	if r.Span() != 60_000 {
		t.Fatalf("Span = %d, want 60000", r.Span())
	}
	cases := []struct {
		at   int64
		want bool
	}{
		{r.From - 1, false},
		{r.From, true},
		{r.From + 1, true},
		{r.To - 1, true},
		{r.To, false},
		{r.To + 1, false},
	}
	for _, c := range cases {
		if got := r.Contains(c.at); got != c.want {
			t.Errorf("Contains(%d) = %v, want %v", c.at, got, c.want)
		}
	}
}

func TestTimeRangeRejectsInvalidBounds(t *testing.T) {
	cases := []struct {
		name     string
		from, to int64
		want     error
	}{
		{"reversed", 2_000, 1_000, ErrRangeReversed},
		{"empty", 1_000, 1_000, ErrRangeReversed},
		{"negative start", -1, 1_000, ErrRangeNegative},
		{"negative end", 1_000, -1, ErrRangeNegative},
		{"zero width", 0, 0, ErrRangeReversed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := NewTimeRange(c.from, c.to)
			if !errors.Is(err, c.want) {
				t.Fatalf("NewTimeRange(%d, %d) err = %v, want %v", c.from, c.to, err, c.want)
			}
		})
	}
}

func TestLocalDayRangeUsesUnixMillisecondsInNamedZone(t *testing.T) {
	r, err := LocalDayRange("2026-01-15", "Asia/Shanghai")
	if err != nil {
		t.Fatalf("LocalDayRange: %v", err)
	}
	// 2026-01-15 00:00 +08:00 == 2026-01-14 16:00 UTC.
	wantFrom := time.Date(2026, 1, 14, 16, 0, 0, 0, time.UTC).UnixMilli()
	wantTo := time.Date(2026, 1, 15, 16, 0, 0, 0, time.UTC).UnixMilli()
	if r.From != wantFrom || r.To != wantTo {
		t.Fatalf("range = [%d, %d), want [%d, %d)", r.From, r.To, wantFrom, wantTo)
	}
	if !r.Contains(wantFrom) || r.Contains(wantTo) || r.Contains(wantTo-1) != true {
		t.Fatalf("boundary inclusion wrong: %+v", r)
	}
}

func TestLocalDateRangeRejectsBadInputs(t *testing.T) {
	cases := []struct {
		name                 string
		start, end, location string
		want                 error
	}{
		{"reversed dates", "2026-01-16", "2026-01-15", "Asia/Shanghai", ErrRangeReversed},
		{"impossible day", "2026-02-30", "2026-02-30", "Asia/Shanghai", ErrInvalidLocalDate},
		{"loose format", "2026-1-5", "2026-01-05", "Asia/Shanghai", ErrInvalidLocalDate},
		{"empty date", "", "2026-01-05", "Asia/Shanghai", ErrInvalidLocalDate},
		{"empty zone", "2026-01-15", "2026-01-15", "", ErrInvalidLocation},
		{"local zone", "2026-01-15", "2026-01-15", "Local", ErrInvalidLocation},
		{"unknown zone", "2026-01-15", "2026-01-15", "Mars/Olympus", ErrInvalidLocation},
		{"padded zone", "2026-01-15", "2026-01-15", " Asia/Shanghai ", ErrInvalidLocation},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := LocalDateRange(c.start, c.end, c.location)
			if !errors.Is(err, c.want) {
				t.Fatalf("LocalDateRange(%q, %q, %q) err = %v, want %v", c.start, c.end, c.location, err, c.want)
			}
		})
	}
}
