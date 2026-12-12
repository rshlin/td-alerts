// Package decoder defines what every JSON decoder of the Twelve Data feed must do.
//
// A message is one object or an array of objects; each becomes at most one tick:
//   - an object whose event is present and is not "price" gives no tick, and its
//     other fields are not interpreted;
//   - symbol, price and timestamp are required; exchange, bid, ask, day_volume and
//     n are optional, and null means absent. Any other key is ignored;
//   - price, bid, ask, day_volume and timestamp may be JSON strings holding a JSON
//     number; n is a plain unsigned 64-bit integer;
//   - a timestamp is in seconds, above 1e11 in milliseconds, above 1e14 in microseconds
//     and above 1e17 in nanoseconds. Fractions are rounded to the nearest nanosecond,
//     halves away from zero. It may also be a string that ParseTime accepts;
//   - keys are case-sensitive, and the last of several equal keys wins.
//
// Anything else is an error: invalid JSON anywhere in the message, a value of the
// wrong type, a number out of range, a symbol that is empty or too long for
// domain.Batch. The exchange of a price is interpreted only with KeyExchange; without
// it any JSON value will do. A message that fails adds nothing to the batch, even if
// it is an array with valid elements. Decoders leave Tick.Recv to the caller.
package decoder

// Options configures a decoder.
type Options struct {
	// KeyExchange names ticks "SYMBOL:EXCHANGE", so that one ticker listed on two
	// exchanges is two symbols. Without an exchange the name is the plain symbol.
	KeyExchange bool
}
