package pluginwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	MaxResultDataBytes = 32 << 10
	MaxBindingsBytes   = 64 << 10
)

type Contract struct {
	Version int     `json:"version"`
	Fields  []Field `json:"fields"`
}

func (c Contract) Validate() error {
	return c.validate(newFieldValidator())
}

func (c Contract) validate(v *fieldValidator) error {
	if c.Version < 1 || c.Version > maxFieldInteger {
		return errors.New("contract version must be a positive integer in Lua's exact range")
	}
	if len(c.Fields) == 0 {
		return errors.New("contract requires fields")
	}
	v.publicOnly = true
	return v.schema(c.Fields, 2, 1)
}

// Documentation and declaration order do not change the set of accepted objects.
func (c Contract) Equal(other Contract) bool {
	return c.Version == other.Version && sameFields(c.Fields, other.Fields)
}

func sameFields(a, b []Field) bool {
	x, err := json.Marshal(contractFields(a))
	if err != nil {
		return false
	}
	y, err := json.Marshal(contractFields(b))
	return err == nil && bytes.Equal(x, y)
}

func contractFields(fields []Field) []Field {
	out := slices.Clone(fields)
	for i := range out {
		out[i] = contractField(out[i])
	}
	slices.SortFunc(out, func(a, b Field) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func contractField(f Field) Field {
	f.Doc = ""
	f.Enum = slices.Clone(f.Enum)
	slices.Sort(f.Enum)
	f.Fields = contractFields(f.Fields)
	if f.Items != nil {
		f.Items = new(contractField(*f.Items))
	}
	return f
}

func (c Contract) ValidateData(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, errors.New("data must be a JSON object")
	}
	if len(raw) > MaxResultDataBytes {
		return nil, errors.New("data exceeds 32 KiB")
	}
	v := newFieldValidator()
	if err := c.validate(v); err != nil {
		return nil, err
	}
	data, err := v.validateFields(c.Fields, raw, "data")
	if err != nil {
		return nil, err
	}
	if len(data) > MaxResultDataBytes {
		return nil, errors.New("data exceeds 32 KiB after applying defaults")
	}
	return data, nil
}

func validateContracts(ports []string, produces, accepts map[string]Contract) error {
	for _, port := range slices.Sorted(maps.Keys(produces)) {
		if !ValidLocalID(port) || port == "released" || port == "timeout" || !slices.Contains(ports, port) {
			return fmt.Errorf("produces: invalid or undeclared port %q", port)
		}
		if err := produces[port].Validate(); err != nil {
			return fmt.Errorf("produces[%q]: %w", port, err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(accepts)) {
		if !ValidLocalID(name) {
			return fmt.Errorf("accepts: invalid binding name %q", name)
		}
		if err := accepts[name].Validate(); err != nil {
			return fmt.Errorf("accepts[%q]: %w", name, err)
		}
	}
	return nil
}

// An absent result must stay absent even when all fields have defaults.
func ValidateResultData(produces map[string]Contract, port string, data json.RawMessage) (json.RawMessage, error) {
	if data == nil {
		return nil, nil
	}
	contract, ok := produces[port]
	if !ok || !ValidLocalID(port) || port == "timeout" || port == "released" {
		return nil, errors.New("data requires a completed result on a port declared in produces")
	}
	return contract.ValidateData(data)
}

// CheckBindingSize runs before the worker transport can compact the original JSON.
func CheckBindingSize(bindings map[string]json.RawMessage) error {
	size := 0
	for name, raw := range bindings {
		if len(raw) > MaxResultDataBytes {
			return fmt.Errorf("binding %q: data exceeds 32 KiB", name)
		}
		size += len(raw)
		if size > MaxBindingsBytes {
			return errors.New("bindings exceed 64 KiB")
		}
	}
	return nil
}

func ValidateBindings(accepts map[string]Contract, bindings map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if len(bindings) == 0 && len(accepts) == 0 {
		return nil, nil
	}
	if err := CheckBindingSize(bindings); err != nil {
		return nil, err
	}
	for name := range bindings {
		if _, ok := accepts[name]; !ok {
			return nil, fmt.Errorf("undeclared binding %q", name)
		}
	}
	out := make(map[string]json.RawMessage, len(accepts))
	var outputSize int
	for _, name := range slices.Sorted(maps.Keys(accepts)) {
		if !ValidLocalID(name) {
			return nil, fmt.Errorf("invalid binding name %q", name)
		}
		raw, ok := bindings[name]
		if !ok {
			return nil, fmt.Errorf("missing binding %q", name)
		}
		data, err := accepts[name].ValidateData(raw)
		if err != nil {
			return nil, fmt.Errorf("binding %q: %w", name, err)
		}
		outputSize += len(data)
		if outputSize > MaxBindingsBytes {
			return nil, errors.New("bindings exceed 64 KiB")
		}
		out[name] = data
	}
	return out, nil
}
