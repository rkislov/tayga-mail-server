// Package center schedules and checks single-server Tayga mail backups.
// Paths and minimum retention are owned by the operator, never by the client.
package center

import (
	"errors"
	"time"
	_ "time/tzdata" // minimal Linux images may not install a zone database
)

type Schedule struct {
	Enabled   bool   `json:"enabled"`
	Target    string `json:"target"`
	Frequency string `json:"frequency"`
	Weekday   int    `json:"weekday"`
	Time      string `json:"time"`
	Timezone  string `json:"timezone"`
	Rotate    bool   `json:"rotate"`
	KeepLast  int    `json:"keep_last"`
	KeepDays  int    `json:"keep_days"`
}

type Retention struct {
	KeepLast int `json:"keep_last"`
	KeepDays int `json:"keep_days"`
}

var (
	ErrInvalid     = errors.New("invalid backup request")
	ErrBusy        = errors.New("backup job running")
	ErrUnavailable = errors.New("backup service unavailable")
)

// next returns one wall-clock slot per date, including on fall-back days.
// If a spring-forward transition skips the specified minute, use the next
// matching date. The persisted UTC instant is advanced before starting work.
func (s Schedule) next(now time.Time, min Retention) (*time.Time, error) {
	if (s.Frequency != "daily" && s.Frequency != "weekly") || s.Weekday < 0 || s.Weekday > 6 ||
		s.KeepLast < min.KeepLast || s.KeepDays < min.KeepDays || s.KeepLast > 10000 || s.KeepDays > 36500 ||
		s.Timezone == "" || s.Timezone == "Local" || len(s.Timezone) > 100 || len(s.Time) != 5 {
		return nil, ErrInvalid
	}
	t, err := time.Parse("15:04", s.Time)
	if err != nil {
		return nil, ErrInvalid
	}
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil {
		return nil, ErrInvalid
	}
	if !s.Enabled {
		return nil, nil
	}
	y, m, d := now.In(loc).Date()
	for offset := 0; offset <= 15; offset++ {
		at := time.Date(y, m, d+offset, t.Hour(), t.Minute(), 0, 0, loc)
		if at.Hour() != t.Hour() || at.Minute() != t.Minute() || !at.After(now) ||
			(s.Frequency == "weekly" && int(at.Weekday()) != s.Weekday) {
			continue
		}
		utc := at.UTC()
		return &utc, nil
	}
	return nil, ErrInvalid
}
