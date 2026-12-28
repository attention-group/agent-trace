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

func TestLocalDayRangeAcrossDSTAndMonthBoundaries(t *testing.T) {
	cases := []struct {
		name      string
		date      string
		location  string
		hours     int64
		startHour int
	}{
		{"Shanghai month end", "2026-01-31", "Asia/Shanghai", 24, 0},
		{"New York spring forward", "2026-03-08", "America/New_York", 23, 0},
		{"New York fall back", "2026-11-01", "America/New_York", 25, 0},
		{"Santiago day before skipped midnight", "2026-09-05", "America/Santiago", 24, 0},
		{"Santiago skipped midnight", "2026-09-06", "America/Santiago", 23, 1},
		{"St Johns repeated midnight", "2009-11-01", "America/St_Johns", 25, 0},
	}
	const hourMs = int64(time.Hour / time.Millisecond)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := LocalDayRange(c.date, c.location)
			if err != nil {
				t.Fatalf("LocalDayRange(%q, %q): %v", c.date, c.location, err)
			}
			if got := r.Span() / hourMs; got != c.hours {
				t.Fatalf("span = %d hours, want %d (range %+v)", got, c.hours, r)
			}
			loc, err := time.LoadLocation(c.location)
			if err != nil {
				t.Fatalf("LoadLocation: %v", err)
			}
			start := time.UnixMilli(r.From).In(loc)
			if start.Hour() != c.startHour || start.Minute() != 0 || start.Second() != 0 {
				t.Fatalf("start = %s, want %02d:00 local", start.Format(time.RFC3339), c.startHour)
			}
			if start.Format("2006-01-02") != c.date {
				t.Fatalf("start local date = %s, want %s", start.Format("2006-01-02"), c.date)
			}
			if !r.Contains(r.From) || !r.Contains(r.To-1) || r.Contains(r.To) {
				t.Fatalf("boundary inclusion wrong: %+v", r)
			}
		})
	}
}

func TestLocalDayRangesAreAdjacentAcrossTransitions(t *testing.T) {
	pairs := []struct {
		location string
		days     [2]string
		wantMs   int64
	}{
		{"America/Santiago", [2]string{"2026-09-05", "2026-09-06"}, 47 * 3_600_000},
		{"America/New_York", [2]string{"2026-03-07", "2026-03-08"}, 47 * 3_600_000},
		{"America/New_York", [2]string{"2026-10-31", "2026-11-01"}, 49 * 3_600_000},
		{"America/St_Johns", [2]string{"2009-10-31", "2009-11-01"}, 49 * 3_600_000},
		{"Asia/Shanghai", [2]string{"2026-01-31", "2026-02-01"}, 48 * 3_600_000},
	}
	for _, p := range pairs {
		t.Run(p.location+" "+p.days[0], func(t *testing.T) {
			first, err := LocalDayRange(p.days[0], p.location)
			if err != nil {
				t.Fatalf("first day: %v", err)
			}
			second, err := LocalDayRange(p.days[1], p.location)
			if err != nil {
				t.Fatalf("second day: %v", err)
			}
			if first.To != second.From {
				t.Fatalf("windows are not adjacent: first.To=%d second.From=%d", first.To, second.From)
			}
			// The shared boundary belongs to exactly one window.
			if first.Contains(second.From) || !second.Contains(first.To) {
				t.Fatalf("shared boundary counted wrong: first=%+v second=%+v", first, second)
			}
			joined, err := LocalDateRange(p.days[0], p.days[1], p.location)
			if err != nil {
				t.Fatalf("LocalDateRange: %v", err)
			}
			if joined.From != first.From || joined.To != second.To || joined.Span() != p.wantMs {
				t.Fatalf("joined = %+v span %d, want [%d, %d) span %d", joined, joined.Span(), first.From, second.To, p.wantMs)
			}
		})
	}
}

func TestLocalDayRangeRepeatedMidnightStartsAtFirstMidnight(t *testing.T) {
	// America/St_Johns fell back at 00:01 on 2009-11-01: local midnight came
	// twice, first at 02:30Z (-02:30) and again at 03:30Z (-03:30). The day
	// must start at the earlier midnight, the same instant new Date(y, m, d)
	// picks in the browser, and so last 25 hours.
	const hourMs = int64(time.Hour / time.Millisecond)
	loc, err := time.LoadLocation("America/St_Johns")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	r, err := LocalDayRange("2009-11-01", "America/St_Johns")
	if err != nil {
		t.Fatalf("LocalDayRange: %v", err)
	}
	first := time.Date(2009, 11, 1, 2, 30, 0, 0, time.UTC)
	repeated := time.Date(2009, 11, 1, 3, 30, 0, 0, time.UTC)
	nextDay := time.Date(2009, 11, 2, 3, 30, 0, 0, time.UTC)
	if r.From != first.UnixMilli() || r.To != nextDay.UnixMilli() {
		t.Fatalf("range = [%s, %s), want [%s, %s)", time.UnixMilli(r.From).UTC(), time.UnixMilli(r.To).UTC(), first, nextDay)
	}
	if r.Span() != 25*hourMs {
		t.Fatalf("span = %d hours, want 25", r.Span()/hourMs)
	}
	// The first 00:00 is included and the day ends at the next calendar
	// midnight; the repeated 00:00 and the end instant follow the half-open rule.
	if !r.Contains(first.UnixMilli()) || !r.Contains(repeated.UnixMilli()) {
		t.Fatalf("repeated midnights must both fall inside: %+v", r)
	}
	if !r.Contains(r.To-1) || r.Contains(r.To) {
		t.Fatalf("end boundary wrong: %+v", r)
	}
	start := time.UnixMilli(r.From).In(loc)
	if got := start.Format(time.RFC3339); got != "2009-11-01T00:00:00-02:30" {
		t.Fatalf("start = %s, want 2009-11-01T00:00:00-02:30", got)
	}
	prev, err := LocalDayRange("2009-10-31", "America/St_Johns")
	if err != nil {
		t.Fatalf("previous day: %v", err)
	}
	next, err := LocalDayRange("2009-11-02", "America/St_Johns")
	if err != nil {
		t.Fatalf("next day: %v", err)
	}
	if prev.To != r.From || r.To != next.From {
		t.Fatalf("windows are not adjacent: prev.To=%d this.From=%d this.To=%d next.From=%d", prev.To, r.From, r.To, next.From)
	}
	joined, err := LocalDateRange("2009-10-31", "2009-11-01", "America/St_Johns")
	if err != nil {
		t.Fatalf("LocalDateRange: %v", err)
	}
	if joined.From != prev.From || joined.To != r.To || joined.Span() != 49*hourMs {
		t.Fatalf("joined = %+v span %d hours, want 49", joined, joined.Span()/hourMs)
	}
}

func TestLocalDateRangeRejectsSkippedDay(t *testing.T) {
	// Samoa skipped 2011-12-30 entirely when it crossed the date line.
	if _, err := LocalDayRange("2011-12-30", "Pacific/Apia"); !errors.Is(err, ErrLocalDateMissing) {
		t.Fatalf("skipped day err = %v, want ErrLocalDateMissing", err)
	}
	if _, err := LocalDateRange("2011-12-29", "2011-12-30", "Pacific/Apia"); !errors.Is(err, ErrLocalDateMissing) {
		t.Fatalf("range ending on skipped day err = %v, want ErrLocalDateMissing", err)
	}
	// The day before the skip still ends at the first instant after it.
	day, err := LocalDayRange("2011-12-29", "Pacific/Apia")
	if err != nil {
		t.Fatalf("LocalDayRange: %v", err)
	}
	next, err := LocalDayRange("2011-12-31", "Pacific/Apia")
	if err != nil {
		t.Fatalf("LocalDayRange: %v", err)
	}
	if day.Span() != 24*3_600_000 || day.To != next.From {
		t.Fatalf("2011-12-29 = %+v span %d, want 24h ending at %d", day, day.Span(), next.From)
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
