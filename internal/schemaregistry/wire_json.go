package schemaregistry

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"unicode/utf8"
)

// ErrInvalidJSONText reports JSON text that the protocol's wire rules reject
// before or while it is parsed: invalid UTF-8, an unpaired escaped UTF-16
// surrogate, or a number outside the interoperable range (common-types.md,
// rpc/transport.md and the raw-json-wire-interoperability vector).
var ErrInvalidJSONText = errors.New("invalid JSON text")

// maxSafeInteger is the largest integer every IEEE 754 binary64 reader
// represents exactly (2^53 - 1).
const maxSafeInteger = 1<<53 - 1

// Code units returned by stringUnit for positions that are not a \uXXXX
// escape.
const (
	unitClosingQuote = -1
	unitOther        = -2
)

// checkWireText rejects invalid UTF-8 and unpaired escaped surrogates. It runs
// before encoding/json, which would otherwise replace both with U+FFFD.
func checkWireText(data []byte) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("%w: invalid UTF-8", ErrInvalidJSONText)
	}
	inString, highPending := false, false
	for i := 0; i < len(data); {
		if !inString {
			inString = data[i] == '"'
			i++
			continue
		}
		unit, width := stringUnit(data[i:])
		if err := pairSurrogate(&highPending, unit); err != nil {
			return err
		}
		inString = unit != unitClosingQuote
		i += width
	}
	return nil
}

// stringUnit reads one unit of string content starting at data[0]: the
// closing quote, a \uXXXX escape (returned as its code unit), any other
// escape, or one raw byte. It returns the unit and the bytes it covers.
func stringUnit(data []byte) (int, int) {
	switch {
	case data[0] == '"':
		return unitClosingQuote, 1
	case data[0] != '\\':
		return unitOther, 1
	case len(data) < 2:
		return unitOther, 1
	case data[1] != 'u' || len(data) < 6:
		return unitOther, 2
	}
	unit, err := strconv.ParseUint(string(data[2:6]), 16, 16)
	if err != nil {
		// Not a valid \u escape; encoding/json rejects it while parsing.
		return unitOther, 2
	}
	return int(unit), 6
}

// pairSurrogate tracks whether an escaped high surrogate still needs its low
// surrogate and rejects any escape sequence that leaves one unpaired.
func pairSurrogate(highPending *bool, unit int) error {
	high := unit >= 0xD800 && unit <= 0xDBFF
	low := unit >= 0xDC00 && unit <= 0xDFFF
	switch {
	case *highPending && low:
		*highPending = false
	case *highPending:
		return fmt.Errorf("%w: unpaired high surrogate escape", ErrInvalidJSONText)
	case high:
		*highPending = true
	case low:
		return fmt.Errorf("%w: unpaired low surrogate escape", ErrInvalidJSONText)
	}
	return nil
}

// scalarValue returns a non-delimiter token, rejecting a number that the
// wire rules forbid.
func scalarValue(token json.Token) (any, error) {
	number, ok := token.(json.Number)
	if !ok {
		return token, nil
	}
	if err := checkWireNumber(number); err != nil {
		return nil, err
	}
	return number, nil
}

// checkWireNumber rejects a number that overflows binary64 and an integral
// number whose magnitude exceeds maxSafeInteger, however it is written
// (9007199254740992, 9007199254740992.0 and 9.007199254740992e15 are all
// rejected). A non-integral number is accepted at any representable
// magnitude.
func checkWireNumber(number json.Number) error {
	value, err := number.Float64()
	if err != nil {
		return fmt.Errorf("%w: number %s is outside the binary64 range", ErrInvalidJSONText, number)
	}
	// Any integer above maxSafeInteger rounds to at least 2^53, so a smaller
	// magnitude cannot hide an unsafe integer and needs no exact check.
	if math.Abs(value) <= maxSafeInteger {
		return nil
	}
	exact, ok := new(big.Rat).SetString(number.String())
	if ok && !exact.IsInt() {
		return nil
	}
	return fmt.Errorf("%w: integer %s exceeds the interoperable safe-integer range", ErrInvalidJSONText, number)
}
