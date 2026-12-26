package transport

import (
	"bytes"
	"encoding/json"
)

// encoding/json reads a request body at a few hundred megabytes a second,
// and a long conversation is a megabyte or more, sent again on every turn.
// The functions below don't decode anything: they find where a value ends,
// which is all that is needed to step over the parts of a body that nobody
// is going to read. What is read is still decoded by encoding/json, value
// by value, so these functions never decide what a value means.
//
// They accept more than JSON does (a bracket closed by a brace, a bare
// word): telling valid from invalid is left to whoever decodes a value.

// skipSpace returns the index of the first byte at or after i that is not
// JSON white space, or len(b).
func skipSpace(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

// skipString returns the index after the string that opens at b[i], or -1
// if it never closes.
func skipString(b []byte, i int) int {
	i++
	for {
		j := bytes.IndexByte(b[i:], '"')
		if j < 0 {
			return -1
		}
		// A quote ends the string unless an odd number of backslashes
		// stands right before it.
		slashes := 0
		for k := i + j - 1; k >= i && b[k] == '\\'; k-- {
			slashes++
		}
		i += j + 1
		if slashes%2 == 0 {
			return i
		}
	}
}

// skipValue returns the index after the value that starts at b[i], or -1
// if there is none or it does not end. b[i] must not be white space.
func skipValue(b []byte, i int) int {
	if i >= len(b) {
		return -1
	}
	switch b[i] {
	case '"':
		return skipString(b, i)
	case '{', '[':
		depth := 0
		for i < len(b) {
			switch b[i] {
			case '"':
				if i = skipString(b, i); i < 0 {
					return -1
				}
				continue
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return i + 1
				}
			}
			i++
		}
		return -1
	}
	// A number, true, false or null: up to whatever can follow a value.
	j := i
	for j < len(b) {
		switch b[j] {
		case ',', '}', ']', ' ', '\t', '\r', '\n', '"', ':', '{', '[':
			if j == i {
				return -1
			}
			return j
		}
		j++
	}
	return j
}

// walkObject goes through the keys of the JSON object that body is. For
// each it calls visit with the key and the index its value starts at;
// visit returns the index after that value, or -1 to give up. It reports
// whether the object was gone through to its end with nothing but white
// space after it.
func walkObject(body []byte, visit func(key string, at int) (end int)) bool {
	i := skipSpace(body, 0)
	if i >= len(body) || body[i] != '{' {
		return false
	}
	i = skipSpace(body, i+1)
	if i < len(body) && body[i] == '}' {
		return skipSpace(body, i+1) == len(body)
	}
	for {
		if i >= len(body) || body[i] != '"' {
			return false
		}
		end := skipString(body, i)
		if end < 0 {
			return false
		}
		key, ok := keyText(body[i:end])
		if !ok {
			return false
		}
		i = skipSpace(body, end)
		if i >= len(body) || body[i] != ':' {
			return false
		}
		if end = visit(key, skipSpace(body, i+1)); end < 0 {
			return false
		}
		i = skipSpace(body, end)
		if i >= len(body) {
			return false
		}
		switch body[i] {
		case ',':
			i = skipSpace(body, i+1)
		case '}':
			return skipSpace(body, i+1) == len(body)
		default:
			return false
		}
	}
}

// keyText decodes an object key, quotes included in raw. A key written
// with escapes ("str\u0065am") is the key it spells, as it is to every
// JSON library.
func keyText(raw []byte) (string, bool) {
	if bytes.IndexByte(raw, '\\') < 0 {
		return string(raw[1 : len(raw)-1]), true
	}
	return asStr(raw)
}

// TopLevel returns the value of a key of the JSON object that body is, as
// it is written there. A key that is there twice counts with its last
// value, as it does in Python and JavaScript. ok is false when the body is
// not an object or has no such key.
//
// The body is stepped through, not decoded, so this costs little even for
// a body of megabytes; the values of other keys are not checked for being
// JSON.
func TopLevel(body []byte, name string) (value json.RawMessage, ok bool) {
	whole := walkObject(body, func(key string, at int) int {
		end := skipValue(body, at)
		if end >= 0 && key == name {
			value, ok = body[at:end], true
		}
		return end
	})
	if !whole {
		return nil, false
	}
	return value, ok
}
