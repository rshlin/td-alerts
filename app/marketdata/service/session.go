package service

import (
	"strings"
	"sync"
	"time"
	// The exchange time zones must resolve in a container without a zoneinfo database.
	_ "time/tzdata"
)

// sessionClose is the local time a daily bar is final on exchanges whose close is known: the end of the
// regular session plus a margin for the closing print. Other exchanges count as closed at local midnight.
var sessionClose = map[string]struct{ hour, minute int }{
	"America/New_York": {16, 15},
}

// session says when the daily bars of an instrument close. Dates are calendar dates held as UTC
// midnight, the way daily bars carry them.
type session struct {
	loc          *time.Location
	hour, minute int  // local close time on the bar's date; 24:00 is the next midnight
	weekdays     bool // bars only from Monday to Friday
}

var locations sync.Map // time zone name → *time.Location

// sessionOf returns the session of a symbol. Crypto and forex (a symbol with a slash) trade every day
// and close at 00:00 UTC; exchange instruments trade on weekdays and close in their exchange time zone.
func sessionOf(symbol, exchangeTZ string) session {
	if strings.Contains(symbol, "/") {
		return session{loc: time.UTC, hour: 24}
	}
	s := session{loc: location(exchangeTZ), hour: 24, weekdays: true}
	if hm, ok := sessionClose[exchangeTZ]; ok {
		s.hour, s.minute = hm.hour, hm.minute
	}
	return s
}

func location(name string) *time.Location {
	if name == "" {
		return time.UTC
	}
	if loc, ok := locations.Load(name); ok {
		return loc.(*time.Location)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		loc = time.UTC
	}
	locations.Store(name, loc)
	return loc
}

// closeOf is the moment the bar of date closes.
func (s session) closeOf(date time.Time) time.Time {
	y, m, d := date.Date()
	return time.Date(y, m, d, s.hour, s.minute, 0, 0, s.loc)
}

// closed reports whether the bar of date has closed at now.
func (s session) closed(date, now time.Time) bool { return !s.closeOf(date).After(now) }

func (s session) trades(date time.Time) bool {
	if !s.weekdays {
		return true
	}
	wd := date.Weekday()
	return wd != time.Saturday && wd != time.Sunday
}

// expected is the date of the latest bar that should have closed by now. Exchange holidays are not
// known, so on a holiday the expected bar never comes.
func (s session) expected(now time.Time) time.Time {
	y, m, d := now.In(s.loc).Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	for !s.trades(day) || !s.closed(day, now) {
		day = day.AddDate(0, 0, -1)
	}
	return day
}

// nextClose is the close of the first trading day after date.
func (s session) nextClose(date time.Time) time.Time {
	day := date.AddDate(0, 0, 1)
	for !s.trades(day) {
		day = day.AddDate(0, 0, 1)
	}
	return s.closeOf(day)
}
