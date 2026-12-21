package pluginwire

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxFieldDepth = 16
	// Lua represents all numbers as float64.
	maxFieldInteger = 1<<53 - 1
)

var credentialName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidateFieldSchema checks declarations even when no caller supplies a value.
func ValidateFieldSchema(fields []Field, apiVersion int) error {
	v := newFieldValidator()
	return v.schema(fields, apiVersion, 1)
}

// ValidateFields returns a new object with defaults applied. A required field
// must be explicit, even if the descriptor also gives it a default.
func ValidateFields(fields []Field, raw json.RawMessage) (json.RawMessage, error) {
	v := newFieldValidator()
	if err := v.schema(fields, 2, 1); err != nil {
		return nil, err
	}
	return v.validateFields(fields, raw, "with")
}

func (v *fieldValidator) validateFields(fields []Field, raw json.RawMessage, path string) (json.RawMessage, error) {
	values := make(map[string]any)
	if len(raw) != 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if !raw.IsValid() || dec.Decode(&values) != nil || values == nil {
			return nil, fmt.Errorf("%s must be a mapping with string keys", path)
		}
	}
	if err := v.object(fields, values, path, false); err != nil {
		return nil, err
	}
	return json.Marshal(values)
}

type fieldValidator struct {
	patterns   map[string]*regexp.Regexp
	defaults   map[*Field][]byte
	remaining  int
	publicOnly bool
}

func newFieldValidator() *fieldValidator {
	// A list can repeat a large nested default for every item.
	return &fieldValidator{patterns: make(map[string]*regexp.Regexp), defaults: make(map[*Field][]byte), remaining: 8 << 20}
}

func (v *fieldValidator) schema(fields []Field, version, depth int) error {
	names := make(map[string]bool, len(fields))
	for i := range fields {
		f := &fields[i]
		if f.Name == "" {
			return errors.New("setting name is required")
		}
		if names[f.Name] {
			return fmt.Errorf("duplicate setting %q", f.Name)
		}
		names[f.Name] = true
		if err := v.field(f, version, depth); err != nil {
			return fmt.Errorf("setting %q: %w", f.Name, err)
		}
	}
	return nil
}

func (v *fieldValidator) field(f *Field, version, depth int) error {
	if depth > MaxFieldDepth {
		return fmt.Errorf("field nesting exceeds %d levels", MaxFieldDepth)
	}
	if v.publicOnly && (f.Sensitive || f.Type == "credential") {
		return errors.New("contracts cannot contain sensitive fields or credentials")
	}
	if err := f.checkConstraints(version); err != nil {
		return err
	}
	if err := v.checkType(f, version, depth); err != nil {
		return err
	}
	if f.Default == nil {
		return nil
	}
	raw, err := json.Marshal(f.Default)
	if err != nil {
		return errors.New("default must be a JSON value")
	}
	v.defaults[f] = raw
	value, err := v.defaultValue(f)
	if err != nil {
		return err
	}
	return v.value(f, value, "default", true)
}

func (f *Field) checkConstraints(version int) error {
	integer := f.Min != nil || f.Max != nil
	text := f.MinLength != nil || f.MaxLength != nil || f.Pattern != ""
	list := f.MinItems != nil || f.MaxItems != nil
	if version != 2 && (integer || text || list || f.Type == "object" || f.Type == "list" || f.Type == "credential") {
		return errors.New("nested fields, credentials and constraints require api_version = 2")
	}
	switch {
	case f.Type != "object" && f.Fields != nil:
		return errors.New("fields requires an object")
	case f.Type != "list" && f.Items != nil:
		return errors.New("items requires a list")
	case integer && f.Type != "int":
		return errors.New("min and max require an int")
	case text && f.Type != "string":
		return errors.New("min_length, max_length and pattern require a string")
	case list && f.Type != "list" && f.Type != "string_list":
		return errors.New("min_items and max_items require a list")
	case f.Enum != nil && (f.Type != "string" || len(f.Enum) == 0):
		return errors.New("enum requires a string field and at least one choice")
	}
	return nil
}

func (v *fieldValidator) checkType(f *Field, version, depth int) error {
	switch f.Type {
	case "object":
		if len(f.Fields) == 0 {
			return errors.New("object requires fields")
		}
		if err := v.schema(f.Fields, version, depth+1); err != nil {
			return err
		}
	case "list":
		if f.Items == nil {
			return errors.New("list requires items")
		}
		if f.Items.Name != "" || f.Items.Required || f.Items.Default != nil {
			return errors.New("list items cannot declare name, required or default")
		}
		if err := v.field(f.Items, version, depth+1); err != nil {
			return fmt.Errorf("items: %w", err)
		}
	case "string":
		if f.Pattern != "" {
			re, err := regexp.Compile(f.Pattern)
			if err != nil {
				return errors.New("pattern must be a valid regular expression")
			}
			v.patterns[f.Pattern] = re
		}
	case "int", "duration", "bool", "string_list", "credential":
	default:
		return fmt.Errorf("unsupported field type %q", f.Type)
	}
	if !validBounds(f.Min, f.Max, -maxFieldInteger) || !validBounds(f.MinLength, f.MaxLength, 0) || !validBounds(f.MinItems, f.MaxItems, 0) {
		return errors.New("invalid field bounds: lengths must be nonnegative and minimum must not exceed maximum")
	}
	return nil
}

func validBounds(lo, hi *int, floor int) bool {
	return (lo == nil || *lo >= floor && *lo <= maxFieldInteger) &&
		(hi == nil || *hi >= floor && *hi <= maxFieldInteger) && (lo == nil || hi == nil || *lo <= *hi)
}

func (v *fieldValidator) defaultValue(f *Field) (any, error) {
	raw := v.defaults[f]
	v.remaining -= len(raw)
	if v.remaining < 0 {
		return nil, errors.New("expanded field defaults exceed 8 MiB")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	err := dec.Decode(&value)
	return value, err
}

func (v *fieldValidator) object(fields []Field, values map[string]any, path string, sensitive bool) error {
	byName := make(map[string]*Field, len(fields))
	for i := range fields {
		f := &fields[i]
		byName[f.Name] = f
		if _, ok := values[f.Name]; ok {
			continue
		}
		if f.Required {
			return fmt.Errorf("%s.%s is required", path, f.Name)
		}
		if f.Default != nil {
			value, err := v.defaultValue(f)
			if err != nil {
				return err
			}
			values[f.Name] = value
		}
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		f := byName[name]
		if f == nil {
			// A plugin can put private data in an undeclared key as well as a value.
			if v.publicOnly {
				return fmt.Errorf("unknown %s field", path)
			}
			if sensitive {
				return fmt.Errorf("%s contains an unknown field", path)
			}
			return fmt.Errorf("unknown %s field %q", path, name)
		}
		if err := v.value(f, values[name], path+"."+name, sensitive); err != nil {
			return err
		}
	}
	return nil
}

func (v *fieldValidator) value(f *Field, value any, path string, sensitive bool) error {
	sensitive = sensitive || f.Sensitive
	switch x := value.(type) {
	case map[string]any:
		if f.Type == "object" {
			return v.object(f.Fields, x, path, sensitive)
		}
	case []any:
		if f.Type != "list" && f.Type != "string_list" {
			break
		}
		if err := checkBounds(path, "item count", len(x), f.MinItems, f.MaxItems); err != nil {
			return err
		}
		for i, item := range x {
			if f.Type == "string_list" {
				if _, ok := item.(string); !ok {
					return fmt.Errorf("%s must have type string_list", path)
				}
			} else if err := v.value(f.Items, item, fmt.Sprintf("%s[%d]", path, i+1), sensitive); err != nil {
				return err
			}
		}
		return nil
	case bool:
		if f.Type == "bool" {
			return nil
		}
	case json.Number:
		if f.Type == "int" {
			n, err := x.Int64()
			if errors.Is(err, strconv.ErrSyntax) {
				break
			}
			if err != nil || n < -maxFieldInteger || n > maxFieldInteger {
				return fmt.Errorf("%s must be an integer in [%d, %d]", path, -maxFieldInteger, maxFieldInteger)
			}
			return checkBounds(path, "value", int(n), f.Min, f.Max)
		}
	case string:
		switch f.Type {
		case "credential":
			if !credentialName.MatchString(x) {
				return fmt.Errorf("%s must be a credential name", path)
			}
			return nil
		case "duration":
			if _, err := time.ParseDuration(x); err == nil {
				return nil
			}
		case "string":
			return v.text(f, x, path, sensitive)
		}
	}
	return fmt.Errorf("%s must have type %s", path, f.Type)
}

func (v *fieldValidator) text(f *Field, x, path string, sensitive bool) error {
	if len(f.privateEnum) != 0 && !slices.Contains(f.privateEnum, sha256.Sum256([]byte(x))) {
		return fmt.Errorf("%s must match a value in the descriptor enum", path)
	}
	if len(f.Enum) > 0 && !slices.Contains(f.Enum, x) {
		if sensitive {
			return fmt.Errorf("%s must match a value in the descriptor enum", path)
		}
		quoted := make([]string, len(f.Enum))
		for i, item := range f.Enum {
			quoted[i] = strconv.Quote(item)
		}
		return fmt.Errorf("%s must be one of %s", path, strings.Join(quoted, ", "))
	}
	if re := v.patterns[f.Pattern]; re != nil && !re.MatchString(x) {
		return fmt.Errorf("%s must match the declared pattern", path)
	}
	return checkBounds(path, "length", utf8.RuneCountInString(x), f.MinLength, f.MaxLength)
}

func checkBounds(path, what string, n int, lo, hi *int) error {
	if lo != nil && n < *lo {
		return fmt.Errorf("%s %s must be at least %d", path, what, *lo)
	}
	if hi != nil && n > *hi {
		return fmt.Errorf("%s %s must be at most %d", path, what, *hi)
	}
	return nil
}
