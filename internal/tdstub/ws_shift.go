package tdstub

import "time"

// wsMinRunway is how far the end of the shifted recording must lie ahead of "now".
const wsMinRunway = 12 * time.Hour

// wsShift returns the whole number of hours to add to recorded timestamps so that the
// end of the recording (end) lies at least wsMinRunway after now. It is the WebSocket
// half's own copy of the REST half's shift rule (the lead reconciles the two at merge).
func wsShift(now, end time.Time) time.Duration {
	need := now.Add(wsMinRunway).Sub(end)
	hours := need / time.Hour
	if need > 0 && need%time.Hour != 0 {
		hours++
	}
	return hours * time.Hour
}
