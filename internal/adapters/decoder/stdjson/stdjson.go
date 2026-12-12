// Package stdjson decodes the feed with encoding/json. It is slow and obvious: the
// reference for the other decoders.
package stdjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"

	"td-alerts/internal/adapters/decoder"
	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

type stdDecoder struct{ opts decoder.Options }

// New returns a decoder that is safe for concurrent use.
func New(opts decoder.Options) ports.Decoder { return stdDecoder{opts} }

// object is a map and not a struct because encoding/json matches struct fields
// case-insensitively.
type object map[string]json.RawMessage

func (d stdDecoder) Decode(dst *domain.Batch, msg []byte) error {
	var objects []object
	var err error
	if bytes.HasPrefix(bytes.TrimLeft(msg, " \t\r\n"), []byte("[")) {
		err = json.Unmarshal(msg, &objects)
	} else {
		objects = make([]object, 1)
		err = json.Unmarshal(msg, &objects[0])
	}
	if syntax, ok := errors.AsType[*json.SyntaxError](err); ok {
		return fmt.Errorf("invalid JSON at byte %d", syntax.Offset)
	}
	if err != nil {
		return errors.New("not an object or an array of objects")
	}
	ticks, long := len(dst.Ticks), len(dst.Long)
	for _, o := range objects {
		if err := d.appendTick(dst, o); err != nil {
			dst.Ticks, dst.Long = dst.Ticks[:ticks], dst.Long[:long]
			return err
		}
	}
	return nil
}

func (d stdDecoder) appendTick(dst *domain.Batch, o object) error {
	if o.has("event") {
		event, err := o.text("event")
		if err != nil || event != "price" {
			return err
		}
	}

	name, err := o.text("symbol")
	if err != nil {
		return err
	}
	if name == "" {
		return errors.New("symbol: empty")
	}
	if d.opts.KeyExchange && o.has("exchange") {
		exchange, err := o.text("exchange")
		if err != nil {
			return err
		}
		if exchange != "" {
			name += ":" + exchange
		}
	}
	if len(name) > math.MaxUint16 {
		return errors.New("symbol: too long")
	}

	var t domain.Tick
	if t.TS, err = o.nanos("timestamp"); err != nil {
		return err
	}
	if t.Price, err = o.float("price"); err != nil {
		return err
	}
	for _, f := range []struct {
		key  string
		dst  *float64
		flag uint8
	}{
		{"bid", &t.Bid, domain.FlagBid},
		{"ask", &t.Ask, domain.FlagAsk},
		{"day_volume", &t.DayVolume, domain.FlagVolume},
	} {
		if !o.has(f.key) {
			continue
		}
		if *f.dst, err = o.float(f.key); err != nil {
			return err
		}
		t.Flags |= f.flag
	}
	if o.has("n") {
		if t.N, err = strconv.ParseUint(string(o["n"]), 10, 64); err != nil {
			return errors.New("n: not an unsigned 64-bit integer")
		}
	}

	dst.SetSymbol(&t, []byte(name))
	dst.Ticks = append(dst.Ticks, t)
	return nil
}

func (o object) has(key string) bool {
	raw, ok := o[key]
	return ok && string(raw) != "null"
}

// unmarshal does not pass on the errors of encoding/json, which quote the value.
func (o object) unmarshal(key string, v any, want string) error {
	if !o.has(key) {
		return fmt.Errorf("%s: missing", key)
	}
	if json.Unmarshal(o[key], v) != nil {
		return fmt.Errorf("%s: not a %s", key, want)
	}
	return nil
}

func (o object) text(key string) (s string, err error) {
	err = o.unmarshal(key, &s, "string")
	return s, err
}

func (o object) float(key string) (float64, error) {
	var n json.Number // also accepts a string that holds a JSON number
	if err := o.unmarshal(key, &n, "number"); err != nil {
		return 0, err
	}
	f, err := n.Float64()
	if err != nil {
		return 0, fmt.Errorf("%s: out of range", key)
	}
	return f, nil
}

func (o object) nanos(key string) (int64, error) {
	if text, err := o.text(key); err == nil {
		if ns, ok := decoder.ParseTime(text); ok {
			return ns, nil
		}
	}
	approx, err := o.float(key)
	if err != nil {
		return 0, err
	}
	// big.Rat refuses exponents beyond a million, which are harmless here.
	if math.Abs(approx) < 1e-10 {
		return 0, nil
	}
	var n json.Number
	if err := o.unmarshal(key, &n, "number"); err != nil {
		return 0, err
	}
	v, ok := new(big.Rat).SetString(n.String())
	if !ok {
		return 0, fmt.Errorf("%s: not a number", key)
	}
	unit := int64(1e9)
	for _, limit := range []int64{decoder.MaxSeconds, decoder.MaxMillis, decoder.MaxMicros} {
		if v.Cmp(big.NewRat(limit, 1)) > 0 {
			unit /= 1000
		}
	}
	v.Mul(v, big.NewRat(unit, 1))

	half := big.NewRat(int64(v.Sign()), 2)
	v.Add(v, half)
	ns := new(big.Int).Quo(v.Num(), v.Denom()) // truncates toward zero
	if !ns.IsInt64() {
		return 0, fmt.Errorf("%s: out of range", key)
	}
	return ns.Int64(), nil
}
