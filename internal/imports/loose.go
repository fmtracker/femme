package imports

import (
	"encoding/json/jsontext"
	"math"
	"strconv"

	"github.com/fmtracker/femme/internal/compat"
)

// Loose is a field whose type varies between writers: Value is nil when it is not a T. What it
// holds instead is skipped, not built, or a small file could fill the memory. Numbers may be written
// as 1700000000.0. T is int64, string or a struct. Fields of this type are tagged `femme:"optional"`.
type Loose[T any] struct{ Value *T }

// DecodeFrom reads the next value of d.
func (l *Loose[T]) DecodeFrom(d *jsontext.Decoder) error {
	*l = Loose[T]{}
	value := new(T)
	expected := jsontext.KindBeginObject
	switch any(value).(type) {
	case *int64:
		expected = jsontext.KindNumber
	case *string:
		expected = jsontext.KindString
	}
	if d.PeekKind() != expected {
		return d.SkipValue()
	}
	if whole, ok := any(value).(*int64); ok {
		token, err := d.ReadToken()
		if err != nil {
			return err
		}
		number, _ := strconv.ParseFloat(token.String(), 64) // infinite when too large
		if math.Abs(number) < 1e15 {                        // exact, and it fits
			*whole = int64(number)
			l.Value = value
		}
		return nil
	}
	if err := compat.Decode(d, value); err != nil {
		return err
	}
	l.Value = value
	return nil
}
