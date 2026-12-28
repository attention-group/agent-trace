package main

import (
	"errors"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"
)

// TimeRange is a half-open window [From, To) in Unix milliseconds. Learning
// queries and comparisons share the same window type so both reject empty,
// reversed and negative ranges in one place. The start instant is included and
// the end instant is excluded.
type TimeRange struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

var (
	// ErrRangeNegative reports a negative Unix millisecond bound.
	ErrRangeNegative = errors.New("time range bounds must not be negative")
	// ErrRangeReversed reports an empty or reversed window: end <= start.
	ErrRangeReversed = errors.New("time range end must be after start")
	// ErrInvalidLocalDate reports a date that is not a real YYYY-MM-DD day.
	ErrInvalidLocalDate = errors.New("invalid local date")
	// ErrLocalDateMissing reports a real calendar date that has no instant in
	// the requested zone, such as a day skipped when a zone crosses the date
	// line.
	ErrLocalDateMissing = errors.New("local date does not exist in time zone")
	// ErrInvalidLocation reports a missing, local or unknown time zone name.
	ErrInvalidLocation = errors.New("invalid time zone")
)

// NewTimeRange validates raw Unix millisecond bounds and returns the window.
func NewTimeRange(from, to int64) (TimeRange, error) {
	r := TimeRange{From: from, To: to}
	return r, r.Validate()
}

// Validate rejects negative bounds and windows whose end is not after start.
// An empty window is invalid rather than a silent zero-length query.
func (r TimeRange) Validate() error {
	if r.From < 0 || r.To < 0 {
		return fmt.Errorf("%w: from %d, to %d", ErrRangeNegative, r.From, r.To)
	}
	if r.To <= r.From {
		return fmt.Errorf("%w: from %d, to %d", ErrRangeReversed, r.From, r.To)
	}
	return nil
}

// Contains reports whether at falls in [From, To): the start instant counts,
// the end instant does not.
func (r TimeRange) Contains(at int64) bool {
	return at >= r.From && at < r.To
}

// Span returns the window length in milliseconds.
func (r TimeRange) Span() int64 { return r.To - r.From }

// LocalDateRange maps inclusive local calendar dates (YYYY-MM-DD) in an IANA
// location to a half-open Unix millisecond window. It starts at the first
// instant of startDate in the location and ends at the first instant of the
// calendar day after endDate. Midnight is derived from the local calendar
// instead of adding a fixed 24 hours, so days across month, year or
// daylight-saving boundaries keep their real length (23 or 25 hours where the
// offset changes). When a transition skips local midnight the day starts at
// its first valid instant (for example 01:00); when a fall-back repeats local
// midnight the day starts at the earlier midnight, the same instant browsers
// pick for new Date(y, m, d); a date with no instant at all in the location is
// an error.
func LocalDateRange(startDate, endDate, location string) (TimeRange, error) {
	loc, err := loadLocation(location)
	if err != nil {
		return TimeRange{}, err
	}
	startDay, err := parseLocalDate(startDate)
	if err != nil {
		return TimeRange{}, err
	}
	endDay, err := parseLocalDate(endDate)
	if err != nil {
		return TimeRange{}, err
	}
	if endDay.Before(startDay) {
		return TimeRange{}, fmt.Errorf("%w: end date %s is before start date %s", ErrRangeReversed, endDate, startDate)
	}
	start, err := dayStart(startDay, loc)
	if err != nil {
		return TimeRange{}, fmt.Errorf("%s: %w", startDate, err)
	}
	if _, err := dayStart(endDay, loc); err != nil {
		return TimeRange{}, fmt.Errorf("%s: %w", endDate, err)
	}
	// The next calendar day is computed on the date itself, never from a
	// parsed timestamp: normalizing a skipped midnight would land on the
	// previous day and collapse the window.
	next, err := dayStart(endDay.AddDate(0, 0, 1), loc)
	if err != nil {
		// The day after endDate may be skipped as a whole (date-line
		// crossings); the window still ends at the first instant after it.
		next = firstInstantOnOrAfter(endDay.AddDate(0, 0, 1), loc)
	}
	r := TimeRange{From: start.UnixMilli(), To: next.UnixMilli()}
	return r, r.Validate()
}

// LocalDayRange resolves one local calendar date to [00:00, next 00:00).
func LocalDayRange(date, location string) (TimeRange, error) {
	return LocalDateRange(date, date, location)
}

// loadLocation only accepts named IANA zones. An empty name, "Local" or any
// unknown name is an error so callers never depend on the server's local zone.
func loadLocation(name string) (*time.Location, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed != name || trimmed == "Local" {
		return nil, fmt.Errorf("%w: %q", ErrInvalidLocation, name)
	}
	loc, err := time.LoadLocation(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: %q", ErrInvalidLocation, name)
	}
	return loc, nil
}

// parseLocalDate parses a strict YYYY-MM-DD date into a UTC calendar anchor
// (00:00 UTC of that date). The anchor carries only year, month and day; all
// zone arithmetic happens against the target location afterwards.
func parseLocalDate(date string) (time.Time, error) {
	if len(date) != len("2006-01-02") {
		return time.Time{}, fmt.Errorf("%w: %q", ErrInvalidLocalDate, date)
	}
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %q", ErrInvalidLocalDate, date)
	}
	return t, nil
}

// dayStart returns the first instant whose local date in loc is day. It fails
// when the whole date is skipped in that zone.
func dayStart(day time.Time, loc *time.Location) (time.Time, error) {
	at := firstInstantOnOrAfter(day, loc)
	if !localDate(at, loc).Equal(day) {
		return time.Time{}, fmt.Errorf("%w: %s", ErrLocalDateMissing, day.Format("2006-01-02"))
	}
	return at, nil
}

// firstInstantOnOrAfter returns the earliest instant whose local calendar date
// in loc is day or later. It walks the UTC timeline one zone period at a
// time using ZoneBounds: inside a period the offset is fixed, so the local
// wall clock reaches midnight of day at day-offset, clamped to the start of
// the period. The first period that reaches midnight gives the answer. This
// stays correct when a fall-back repeats local midnight (local dates are then
// not monotonic in UTC, which breaks a binary search): the earlier midnight
// still comes first in UTC order. It also stays correct when a period starts
// after midnight has already passed, such as a skipped midnight (23 hour day)
// or a skipped date. Offsets in the IANA database range from UTC-12 to
// UTC+14, so 16 hours on either side of the anchor always brackets the answer.
func firstInstantOnOrAfter(day time.Time, loc *time.Location) time.Time {
	lo := day.Add(-16 * time.Hour)
	hi := day.Add(16 * time.Hour)
	for cur := lo; cur.Before(hi); {
		_, offset := cur.In(loc).Zone()
		_, end := cur.In(loc).ZoneBounds()
		segEnd := hi
		if !end.IsZero() && end.Before(segEnd) {
			segEnd = end
		}
		// In [cur, segEnd) the wall clock reads t+offset, so the earliest
		// instant of day in this period is day-offset, at least cur.
		at := day.Add(-time.Duration(offset) * time.Second)
		if at.Before(cur) {
			at = cur
		}
		if at.Before(segEnd) {
			return at.In(loc)
		}
		cur = segEnd
	}
	return hi.In(loc)
}

// localDate reduces an instant to the UTC midnight of its calendar date in loc.
func localDate(at time.Time, loc *time.Location) time.Time {
	y, m, d := at.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
