package compat

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
)

// ErrJSON is any reason a document does not fit its type. Callers never tell them apart.
var ErrJSON = errors.New("invalid JSON for this type")

// Enum is a string type that JSON bodies give by name or by position.
type Enum interface{ Names() []string }

// Decoder is a type that reads itself from the tokens of d.
type Decoder interface {
	DecodeFrom(d *jsontext.Decoder) error
}

// Unmarshal reads one JSON document into the struct v points to. encoding/json/v2 would turn
// missing and null members into zero values; here they are errors, by these rules:
//
//   - A member that is not a pointer has to be there, unless it is tagged `femme:"optional"`,
//     and then it keeps the value it had. It cannot be null either way.
//   - A pointer is nil when its member is missing or null. Tagged `femme:"required"`, the member
//     may be null but not missing.
//   - Unknown members are ignored, and may repeat. Known ones may not.
//   - Integers may be written as 5, "5", 5.0 or 5e0, strings also as an array of bytes.
func Unmarshal(data []byte, v any) error {
	d := NewDecoder(data)
	if err := Decode(d, v); err != nil {
		return err
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return ErrJSON
	}
	return nil
}

// NewDecoder reads the tokens of data under the rules of Unmarshal.
func NewDecoder(data []byte) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true))
}

// Decode reads the next value of d into what v points to.
func Decode(d *jsontext.Decoder, v any) error { return decode(d, reflect.ValueOf(v).Elem()) }

func decode(d *jsontext.Decoder, v reflect.Value) error {
	if custom, ok := v.Addr().Interface().(Decoder); ok {
		return custom.DecodeFrom(d)
	}
	if v.Kind() == reflect.Pointer {
		if d.PeekKind() == 'n' {
			v.SetZero()
			return d.SkipValue()
		}
		v.Set(reflect.New(v.Type().Elem()))
		return decode(d, v.Elem())
	}
	if v.Kind() == reflect.Struct {
		return decodeStruct(d, v)
	}
	if v.Kind() == reflect.Slice {
		return decodeSlice(d, v)
	}
	names, isEnum := v.Interface().(Enum)
	if v.Kind() == reflect.String && !isEnum && d.PeekKind() == '[' {
		return decodeBytes(d, v)
	}

	token, err := d.ReadToken()
	if err != nil {
		return err
	}
	kind := token.Kind()
	switch v.Kind() {
	case reflect.Bool:
		if kind != 't' && kind != 'f' {
			return ErrJSON
		}
		v.SetBool(kind == 't')
	case reflect.String:
		if isEnum {
			if kind != '"' && kind != '0' {
				return ErrJSON
			}
			return setEnum(v, names.Names(), token.String())
		}
		if kind != '"' {
			return ErrJSON
		}
		v.SetString(token.String())
	case reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, ok := jsonInt(token.String(), v.Type().Bits(), false)
		if !ok || kind != '"' && kind != '0' {
			return ErrJSON
		}
		v.SetInt(n.Int64())
	case reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, ok := jsonInt(token.String(), v.Type().Bits(), true)
		if !ok || kind != '"' && kind != '0' {
			return ErrJSON
		}
		v.SetUint(n.Uint64())
	default:
		panic("compat: cannot decode into " + v.Type().String())
	}
	return nil
}

func setEnum(v reflect.Value, names []string, text string) error {
	if !slices.Contains(names, text) {
		if strings.ContainsAny(text, ".eE") || text == "-0" {
			return ErrJSON
		}
		i, ok := ParseUint(text, 32)
		if !ok || i >= uint64(len(names)) {
			return ErrJSON
		}
		text = names[i]
	}
	v.SetString(text)
	return nil
}

func decodeStruct(d *jsontext.Decoder, v reflect.Value) error {
	if token, err := d.ReadToken(); err != nil || token.Kind() != '{' {
		return ErrJSON
	}
	t := v.Type()
	seen := make([]bool, t.NumField())
	for d.PeekKind() != '}' {
		name, err := d.ReadToken()
		if err != nil {
			return err
		}
		field := fieldNamed(t, name.String())
		if field < 0 {
			if err := d.SkipValue(); err != nil {
				return err
			}
			continue
		}
		if seen[field] {
			return ErrJSON
		}
		seen[field] = true
		if err := decode(d, v.Field(field)); err != nil {
			return err
		}
	}
	if _, err := d.ReadToken(); err != nil {
		return err
	}
	for i := range seen {
		rule := t.Field(i).Tag.Get("femme")
		optional := rule == "optional" || rule != "required" && t.Field(i).Type.Kind() == reflect.Pointer
		if !seen[i] && !optional {
			return ErrJSON
		}
	}
	return nil
}

func fieldNamed(t reflect.Type, name string) int {
	for i := range t.NumField() {
		if t.Field(i).Tag.Get("json") == name {
			return i
		}
	}
	return -1
}

func decodeSlice(d *jsontext.Decoder, v reflect.Value) error {
	if token, err := d.ReadToken(); err != nil || token.Kind() != '[' {
		return ErrJSON
	}
	out := reflect.MakeSlice(v.Type(), 0, 0)
	for d.PeekKind() != ']' {
		item := reflect.New(v.Type().Elem()).Elem()
		if err := decode(d, item); err != nil {
			return err
		}
		out = reflect.Append(out, item)
	}
	v.Set(out)
	_, err := d.ReadToken()
	return err
}

func decodeBytes(d *jsontext.Decoder, v reflect.Value) error {
	var text []uint8
	if err := decodeSlice(d, reflect.ValueOf(&text).Elem()); err != nil {
		return err
	}
	v.SetString(string(text))
	return nil
}
