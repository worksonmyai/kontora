package pluginwire

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
)

func (d Descriptor) ValidateFieldSchemas() error {
	if err := d.validateTicketFields(); err != nil {
		return err
	}
	if err := d.validateCollections(); err != nil {
		return err
	}
	if err := ValidateFieldSchema(d.Settings, d.APIVersion); err != nil {
		return err
	}
	for _, ch := range d.ChannelTypes {
		if err := ValidateFieldSchema(ch.Fields, d.APIVersion); err != nil {
			return fmt.Errorf("channel type %q: %w", ch.Type, err)
		}
	}
	for _, w := range d.WaitModes {
		if err := ValidateFieldSchema(w.Fields, d.APIVersion); err != nil {
			return fmt.Errorf("wait mode %q: %w", w.Mode, err)
		}
	}
	for _, a := range d.Actions {
		if err := ValidateFieldSchema(a.Fields, d.APIVersion); err != nil {
			return fmt.Errorf("action %q: %w", a.Name, err)
		}
	}
	if len(d.Tools) > 0 && d.APIVersion != 2 {
		return errors.New("tools require API 2")
	}
	for _, tool := range d.Tools {
		if err := tool.Validate(); err != nil {
			return fmt.Errorf("tool %q: %w", tool.ID, err)
		}
	}
	for _, c := range d.Commands {
		v := newFieldValidator()
		v.publicOnly = c.Job != "" // Job arguments survive the launching request.
		if err := v.schema(c.Fields, d.APIVersion, 1); err != nil {
			return fmt.Errorf("command %q fields: %w", c.ID, err)
		}
		if err := ValidateFieldSchema(c.Result, d.APIVersion); err != nil {
			return fmt.Errorf("command %q result: %w", c.ID, err)
		}
	}
	return nil
}

// PublicFields keeps the original descriptor intact for callback defaults.
func PublicFields(fields []Field) []Field {
	out := make([]Field, len(fields))
	for i, f := range fields {
		out[i] = f.public(false, false)
	}
	return out
}

func (f Field) public(sensitive, hasDefault bool) Field {
	sensitive = sensitive || f.Sensitive || f.Type == "credential"
	hasDefault = hasDefault || f.Default != nil
	f.Sensitive = sensitive
	f.Fields = slices.Clone(f.Fields)
	for i, child := range f.Fields {
		f.Fields[i] = child.public(sensitive, hasDefault)
		// The config and workflow views mask whole top-level settings.
		f.Sensitive = f.Sensitive || f.Fields[i].Sensitive
	}
	if f.Items != nil {
		f.Items = new(f.Items.public(sensitive, hasDefault))
		f.Sensitive = f.Sensitive || f.Items.Sensitive
	}
	if f.Sensitive {
		f.Default = nil
		if hasDefault && len(f.Enum) != 0 {
			// The enum also contains the default. Keep only the values needed for validation.
			for _, choice := range f.Enum {
				f.privateEnum = append(f.privateEnum, sha256.Sum256([]byte(choice)))
			}
			f.Enum = nil
		}
	}
	f.Enum = slices.Clone(f.Enum)
	return f
}
