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
// location to a half-open Unix millisecond window. It includes the first
// instant of startDate and excludes the first instant of the day after
// endDate. Midnight is derived from the local calendar instead of adding a
// fixed 24 hours, so days across month, year or daylight-saving boundaries
// keep their real length (23 or 25 hours where the offset changes).
func LocalDateRange(startDate, endDate, location string) (TimeRange, error) {
	loc, err := loadLocation(location)
	if err != nil {
		return TimeRange{}, err
	}
	start, err := localMidnight(startDate, loc)
	if err != nil {
		return TimeRange{}, err
	}
	end, err := localMidnight(endDate, loc)
	if err != nil {
		return TimeRange{}, err
	}
	if end.Before(start) {
		return TimeRange{}, fmt.Errorf("%w: end date %s is before start date %s", ErrRangeReversed, endDate, startDate)
	}
	next := time.Date(end.Year(), end.Month(), end.Day()+1, 0, 0, 0, 0, loc)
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

// localMidnight parses a strict calendar date and returns local 00:00.
func localMidnight(date string, loc *time.Location) (time.Time, error) {
	if len(date) != len("2006-01-02") {
		return time.Time{}, fmt.Errorf("%w: %q", ErrInvalidLocalDate, date)
	}
	t, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %q", ErrInvalidLocalDate, date)
	}
	return t, nil
}
