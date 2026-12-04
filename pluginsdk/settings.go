package pluginsdk

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type setting struct {
	index int
	field pluginwire.Field
}

func settingsFields(t reflect.Type) ([]setting, error) {
	if t.Kind() != reflect.Struct {
		return nil, errors.New("settings must be a flat struct")
	}
	fields := make([]setting, 0, t.NumField())
	names := make(map[string]bool)
	for i := range t.NumField() {
		f := t.Field(i)
		tag, ok := f.Tag.Lookup("kontora")
		if !ok || tag == "-" {
			continue
		}
		field, err := settingField(f, tag)
		if err != nil {
			return nil, fmt.Errorf("settings field %s: %w", f.Name, err)
		}
		if names[field.Name] {
			return nil, fmt.Errorf("duplicate setting %q", field.Name)
		}
		names[field.Name] = true
		fields = append(fields, setting{i, field})
	}
	return fields, nil
}

func settingField(f reflect.StructField, tag string) (pluginwire.Field, error) {
	name, options, _ := strings.Cut(tag, ",")
	if name == "" {
		return pluginwire.Field{}, errors.New("kontora tag must start with a setting name")
	}
	typ := settingType(f.Type)
	if !f.IsExported() || f.Anonymous || typ == "" {
		return pluginwire.Field{}, errors.New("expected a named, exported field of a supported settings type")
	}
	field := pluginwire.Field{Name: name, Type: typ, Doc: f.Tag.Get("doc")}
	var seen = make(map[string]bool)
	for opt := range strings.SplitSeq(options, ",") {
		key, value, hasValue := strings.Cut(opt, "=")
		if opt == "" && options == "" {
			break
		}
		if seen[key] {
			return pluginwire.Field{}, fmt.Errorf("duplicate option %q", key)
		}
		seen[key] = true
		switch {
		case key == "required" || key == "sensitive":
			if hasValue {
				return pluginwire.Field{}, fmt.Errorf("option %q is a flag; omit =<value>", key)
			}
			if key == "required" {
				field.Required = true
			} else {
				field.Sensitive = true
			}
		case key == "default":
			if !hasValue {
				return pluginwire.Field{}, fmt.Errorf("option %q requires =<value>", key)
			}
			def, err := settingDefault(typ, value)
			if err != nil {
				return pluginwire.Field{}, fmt.Errorf("invalid %s default", typ)
			}
			field.Default = def
		case key == "enum" && typ == "string":
			if !hasValue {
				return pluginwire.Field{}, fmt.Errorf("option %q requires =<value>", key)
			}
			field.Enum = strings.Split(value, "|")
		default:
			return pluginwire.Field{}, fmt.Errorf("invalid option %q for %s", key, typ)
		}
	}
	if value, ok := field.Default.(string); ok && len(field.Enum) != 0 && !slices.Contains(field.Enum, value) {
		return pluginwire.Field{}, errors.New("default is not in the enum")
	}
	return field, nil
}

func settingType(t reflect.Type) string {
	if t == reflect.TypeFor[time.Duration]() {
		return "duration"
	}
	switch kind := t.Kind(); {
	case kind == reflect.String:
		return "string"
	case kind == reflect.Bool:
		return "bool"
	case kind == reflect.Int:
		return "int"
	case kind == reflect.Slice && t.Elem() == reflect.TypeFor[string]():
		return "string_list"
	default:
		return ""
	}
}

func settingDefault(typ, value string) (any, error) {
	switch typ {
	case "bool":
		return strconv.ParseBool(value)
	case "int":
		return strconv.Atoi(value)
	case "duration":
		_, err := time.ParseDuration(value)
		return value, err
	case "string_list":
		if value == "" {
			return []string{}, nil
		}
		return strings.Split(value, "|"), nil
	default:
		return value, nil
	}
}

func describeSettings(decl any) ([]pluginwire.Field, error) {
	out := []pluginwire.Field{}
	if decl == nil {
		return out, nil
	}
	t := reflect.TypeOf(decl)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	fields, err := settingsFields(t)
	if err != nil {
		return nil, err
	}
	for _, field := range fields {
		out = append(out, field.field)
	}
	return out, nil
}

func decodeSettings(raw json.RawMessage, dst any) error {
	v := reflect.ValueOf(dst)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return errors.New("settings destination must be a non-nil pointer to a flat struct")
	}
	fields, err := settingsFields(v.Elem().Type())
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return errors.New("settings must be a JSON object")
	}
	values := reflect.New(v.Elem().Type()).Elem()
	values.Set(v.Elem())
	for _, f := range fields {
		data, ok := obj[f.field.Name]
		if !ok {
			continue
		}
		if err := decodeSetting(data, f.field.Type, values.Field(f.index)); err != nil {
			return fmt.Errorf("setting %q: %w", f.field.Name, err)
		}
		delete(obj, f.field.Name)
	}
	for name := range obj {
		return fmt.Errorf("unknown setting %q", name)
	}
	v.Elem().Set(values)
	return nil
}

func decodeSetting(raw json.RawMessage, typ string, dst reflect.Value) error {
	var value any
	expected := typ
	switch typ {
	case "string":
		value = new(string)
	case "duration":
		value = new(string)
		expected = `a JSON string containing a Go duration, such as "30s" or "2m"`
	case "bool":
		value = new(bool)
	case "int":
		value = new(int)
	case "string_list":
		value = new([]*string)
		expected = "a JSON array of strings"
	}
	if bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, value) != nil {
		return fmt.Errorf("expected %s", expected)
	}
	if typ == "duration" {
		d, err := time.ParseDuration(*value.(*string))
		if err != nil {
			return fmt.Errorf("expected %s", expected)
		}
		dst.SetInt(int64(d))
		return nil
	}
	if typ == "string_list" {
		items := *value.(*[]*string)
		list := make([]string, len(items))
		for i, item := range items {
			if item == nil {
				return fmt.Errorf("expected %s", expected)
			}
			list[i] = *item
		}
		value = &list
	}
	dst.Set(reflect.ValueOf(value).Elem().Convert(dst.Type()))
	return nil
}
