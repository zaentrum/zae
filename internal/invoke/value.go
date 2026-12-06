package invoke

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// An answer is read as a person reads it: an object's members in the order
// they came, a number as it was written. Go's own decoding keeps neither — a
// map has no order, a float no trailing zero — and a table whose columns
// change places from run to run is no table.
//
// A value is nil, a bool, a json.Number, a string, a []any or an *object.

// object is a JSON object with its keys in the order they came.
type object struct {
	keys []string
	vals map[string]any
}

// parseJSON reads one JSON value.
func parseJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := readValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more than one JSON value")
	}
	return v, nil
}

func readValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := &object{vals: map[string]any{}}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, _ := k.(string)
			v, err := readValue(dec)
			if err != nil {
				return nil, err
			}
			if _, twice := obj.vals[key]; !twice {
				obj.keys = append(obj.keys, key)
			}
			obj.vals[key] = v
		}
		_, err := dec.Token()
		return obj, err
	case '[':
		list := []any{}
		for dec.More() {
			v, err := readValue(dec)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err := dec.Token()
		return list, err
	}
	return nil, errors.New("unexpected " + delim.String())
}

// at is the value at a path of v: its members' names, with dots between
// them. The empty path is v itself; a path that leads nowhere is nil, as a
// null is.
func at(v any, path string) any {
	path = strings.TrimSpace(path)
	if path == "" {
		return v
	}
	for _, name := range strings.Split(path, ".") {
		obj, ok := v.(*object)
		if !ok {
			return nil
		}
		v = obj.vals[name]
	}
	return v
}

// word is a value as a `values` map and a `when` name it: null, true, false,
// a number as it is written, a text as it is.
func word(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		if x {
			return "true"
		}
		return "false"
	case json.Number:
		return x.String()
	case string:
		return x
	}
	return string(encode(v))
}

// rawWord is word for a value still in JSON, as a descriptor writes one in
// `is` and `not`.
func rawWord(raw json.RawMessage) string {
	v, err := parseJSON(raw)
	if err != nil {
		return string(raw)
	}
	return word(v)
}

// holdsValue reports whether a path holds something: a value that is not
// null, empty, 0 or false.
func holdsValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case *object:
		return len(x.keys) > 0
	}
	return true
}

// encode writes a value as JSON, its members in their order. A
// json.RawMessage among the values is written as it is: an input's value,
// already JSON of its type.
func encode(v any) []byte {
	var b bytes.Buffer
	writeValue(&b, v)
	return b.Bytes()
}

func writeValue(b *bytes.Buffer, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case json.Number:
		b.WriteString(x.String())
	case json.RawMessage:
		b.Write(x)
	case string:
		writeString(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writeValue(b, e)
		}
		b.WriteByte(']')
	case *object:
		b.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeString(b, k)
			b.WriteByte(':')
			writeValue(b, x.vals[k])
		}
		b.WriteByte('}')
	}
}

// writeString writes a text as a JSON string, without the escapes for HTML
// that Go's encoder adds: a body is sent to a service, not put into a page.
func writeString(b *bytes.Buffer, s string) {
	enc := json.NewEncoder(b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	b.Truncate(b.Len() - 1) // the encoder's line break
}
