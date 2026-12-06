package automation

import (
	"bytes"
	"encoding/json"
	"math/big"
	"reflect"
	"strings"
)

func compactInput(input json.RawMessage) json.RawMessage {
	if len(input) == 0 {
		return nil
	}
	var buf bytes.Buffer
	_ = json.Compact(&buf, input)
	return buf.Bytes()
}

var snapshotSeparators = strings.NewReplacer(`\\`, `\\`, `\u2028`, "\u2028", `\u2029`, "\u2029")

func restoreSnapshotInput(input json.RawMessage) json.RawMessage {
	// Older snapshots can contain inputs inflated by the encoder's JS escaping.
	if len(input) > MaxInputSize && len(input) <= 2*MaxInputSize {
		input = json.RawMessage(snapshotSeparators.Replace(string(input)))
	}
	if len(input) > MaxInputSize {
		return input // Let snapshot validation reject it.
	}
	return compactInput(input)
}

func equalInput(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	decode := func(input json.RawMessage) any {
		dec := json.NewDecoder(bytes.NewReader(input))
		dec.UseNumber()
		return inputValue(dec)
	}
	return reflect.DeepEqual(decode(a), decode(b))
}

// Both inputs have already passed JSON validation. Duplicate members retain
// their order within each key because JSON does not define a winner.
func inputValue(dec *json.Decoder) any {
	token, _ := dec.Token()
	switch token := token.(type) {
	case json.Delim:
		if token == '{' {
			members := make(map[string][]any)
			for dec.More() {
				name, _ := dec.Token()
				key := name.(string)
				members[key] = append(members[key], inputValue(dec))
			}
			_, _ = dec.Token()
			return members
		}
		var values []any
		for dec.More() {
			values = append(values, inputValue(dec))
		}
		_, _ = dec.Token()
		return values
	case json.Number:
		return exactNumber(token.String())
	default:
		return token
	}
}

// Compare decimal coefficients and exponents without materializing powers of ten.
func exactNumber(value string) json.Number {
	magnitude, negative := strings.CutPrefix(value, "-")
	var exponent big.Int
	if i := strings.IndexAny(magnitude, "eE"); i >= 0 {
		exponent.SetString(magnitude[i+1:], 10)
		magnitude = magnitude[:i]
	}
	whole, frac, _ := strings.Cut(magnitude, ".")
	digits := strings.TrimLeft(whole+frac, "0")
	if digits == "" {
		return "0"
	}
	coefficient := strings.TrimRight(digits, "0")
	exponent.Add(&exponent, big.NewInt(int64(len(digits)-len(coefficient)-len(frac))))
	if negative {
		coefficient = "-" + coefficient
	}
	return json.Number(coefficient + "e" + exponent.String())
}
