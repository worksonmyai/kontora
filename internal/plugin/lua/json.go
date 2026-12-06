package lua

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	glua "github.com/yuin/gopher-lua"
)

const jsonDepth = 128

// Lua numbers are float64; integers outside this range are not interoperable.
const maxLuaInteger = 1<<53 - 1

var errJSONDepth = errors.New("JSON nesting exceeds 128 levels")

// Keep the number token until we've checked what conversion to float64 would do.
var decodeLuaNumbers = jsonv2.WithUnmarshalers(jsonv2.UnmarshalFunc(func(raw []byte, dst *float64) error {
	s := string(raw)
	n, err := strconv.ParseFloat(s, 64)
	if n == math.Trunc(n) {
		if math.Abs(n) > maxLuaInteger {
			return fmt.Errorf("JSON integers must be in [%d, %d] for Lua; got %s", -maxLuaInteger, maxLuaInteger, s)
		}
		if !isJSONInteger(s) {
			return fmt.Errorf("JSON number %s would round to an integer in Lua", s)
		}
	}
	if err != nil {
		return err
	}
	*dst = n
	return nil
}))

// The token is already valid JSON. A nonzero number is integral if the
// exponent moves the decimal point to the right of its last nonzero digit.
func isJSONInteger(token string) bool {
	var exponent int64
	if i := strings.IndexAny(token, "eE"); i >= 0 {
		// ParseInt saturates out-of-range exponents, which suffices for comparing lengths.
		exponent, _ = strconv.ParseInt(token[i+1:], 10, 64)
		token = token[:i]
	}
	whole, frac, _ := strings.Cut(strings.TrimPrefix(token, "-"), ".")
	if digits := len(strings.TrimRight(frac, "0")); digits > 0 {
		return exponent >= int64(digits)
	}
	trimmed := strings.TrimRight(whole, "0")
	return trimmed == "" || exponent >= int64(len(trimmed)-len(whole))
}

type jsonValues struct {
	L     *glua.LState
	null  *glua.LUserData
	array *glua.LTable
}

func newJSONValues(state *glua.LState) jsonValues {
	array := state.NewTable()
	array.RawSetString("__metatable", glua.LString("JSON array"))
	return jsonValues{L: state, null: state.NewUserData(), array: array}
}

func (j jsonValues) markArray(t *glua.LTable) *glua.LTable {
	j.L.SetMetatable(t, j.array)
	return t
}

func unmarshalLuaJSON(data []byte) (any, error) {
	var value any
	err := jsonv2.Unmarshal(data, &value, decodeLuaNumbers)
	return value, err
}

func (j jsonValues) decode(ctx context.Context, data []byte) (glua.LValue, error) {
	value, err := unmarshalLuaJSON(data)
	if err != nil {
		return nil, err
	}
	return j.fromGo(ctx, value, jsonDepth)
}

func (j jsonValues) fromGo(ctx context.Context, value any, depth int) (glua.LValue, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if depth == 0 {
		return nil, errJSONDepth
	}
	switch x := value.(type) {
	case nil:
		return j.null, nil
	case bool:
		return glua.LBool(x), nil
	case string:
		return glua.LString(x), nil
	case float64:
		return glua.LNumber(x), nil
	case []any:
		t := j.markArray(j.L.CreateTable(len(x), 0))
		for i, item := range x {
			val, err := j.fromGo(ctx, item, depth-1)
			if err != nil {
				return nil, err
			}
			t.RawSetInt(i+1, val)
		}
		return t, nil
	case map[string]any:
		t := j.L.CreateTable(0, len(x))
		for key, item := range x {
			val, err := j.fromGo(ctx, item, depth-1)
			if err != nil {
				return nil, err
			}
			t.RawSetString(key, val)
		}
		return t, nil
	default:
		return nil, fmt.Errorf("cannot decode %T as JSON", value)
	}
}

func (j jsonValues) encode(ctx context.Context, value glua.LValue) ([]byte, error) {
	v, err := j.toGo(ctx, value, make(map[*glua.LTable]bool), jsonDepth)
	if err != nil {
		return nil, err
	}
	return jsonv2.Marshal(v, json.DefaultOptionsV1(), jsontext.AllowInvalidUTF8(false))
}

func (j jsonValues) toGo(ctx context.Context, value glua.LValue, seen map[*glua.LTable]bool, depth int) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if depth == 0 {
		return nil, errJSONDepth
	}
	if value == glua.LNil || value == j.null {
		return nil, nil
	}
	switch x := value.(type) {
	case glua.LBool:
		return bool(x), nil
	case glua.LString:
		return string(x), nil
	case glua.LNumber:
		return float64(x), nil
	case *glua.LTable:
		if seen[x] {
			return nil, errors.New("cannot encode a cyclic table as JSON")
		}
		seen[x] = true
		defer delete(seen, x)
		return j.tableToGo(ctx, x, seen, depth-1)
	default:
		return nil, fmt.Errorf("cannot encode Lua %s as JSON", value.Type())
	}
}

func (j jsonValues) tableToGo(ctx context.Context, t *glua.LTable, seen map[*glua.LTable]bool, depth int) (any, error) {
	n := t.Len()
	if n == 0 && t.Metatable != j.array {
		object := make(map[string]any)
		var err error
		t.ForEach(func(key, value glua.LValue) {
			if err != nil {
				return
			}
			name, ok := key.(glua.LString)
			if !ok {
				err = fmt.Errorf("JSON object keys must be strings; got %s", key.Type())
				return
			}
			object[string(name)], err = j.toGo(ctx, value, seen, depth)
		})
		return object, err
	}
	if err := checkArray(t, n); err != nil {
		return nil, err
	}
	array := make([]any, n)
	for i := range array {
		var err error
		array[i], err = j.toGo(ctx, t.RawGetInt(i+1), seen, depth)
		if err != nil {
			return nil, err
		}
	}
	return array, nil
}

func (j jsonValues) checkObject(value glua.LValue) error {
	t, ok := value.(*glua.LTable)
	if !ok || t.Metatable == j.array || t.Len() != 0 {
		return errors.New("result must be a Lua table with string keys, not an array")
	}
	var err error
	t.ForEach(func(key, value glua.LValue) {
		if err != nil {
			return
		}
		if key.Type() != glua.LTString {
			err = fmt.Errorf("result keys must be strings; got %s", key.Type())
		} else if value == j.null {
			err = fmt.Errorf("result field %q must not be null", key.String())
		}
	})
	return err
}

func checkArray(t *glua.LTable, n int) error {
	count := 0
	valid := true
	t.ForEach(func(key, _ glua.LValue) {
		count++
		idx, ok := key.(glua.LNumber)
		if !ok || idx < 1 || idx > glua.LNumber(n) || float64(idx) != math.Trunc(float64(idx)) {
			valid = false
		}
	})
	if !valid || count != n {
		return errors.New("array keys must be consecutive integers starting at 1")
	}
	return nil
}
