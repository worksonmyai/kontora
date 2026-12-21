package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"

	"github.com/worksonmyai/kontora/internal/cli"
	"github.com/worksonmyai/kontora/internal/cli/remote"
	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/web"
)

func fieldClient(rc *remote.Client, configPath, ticketsDir string) *remote.Client {
	if rc != nil {
		return rc
	}
	cfg, err := cli.SelectedDaemonConnection(configPath, ticketsDir)
	if err != nil {
		log.Fatal(err)
	}
	return mustLocalClient(cfg)
}

// Keep the raw text until the selected daemon supplies its applied schema.
// A repeated key means membership for ls, but is ambiguous in a write.
type fieldValues map[string][]string

func addFieldValues(fs *flag.FlagSet, filter bool) fieldValues {
	values := fieldValues{}
	fs.Func("field", "typed field as INSTANCE/NAME=VALUE (repeatable; requires daemon)", func(raw string) error {
		key, value, ok := strings.Cut(raw, "=")
		if !ok || key == "" {
			return fmt.Errorf("expected INSTANCE/NAME=VALUE")
		}
		if !filter && len(values[key]) > 0 {
			return fmt.Errorf("duplicate field %q", key)
		}
		values[key] = append(values[key], value)
		return nil
	})
	return values
}

func parseFieldValue(c pluginwire.TicketFieldCatalog, key, raw string) (any, error) {
	schema, ok := c[key]
	if !ok {
		return nil, fmt.Errorf("unknown ticket field %q", key)
	}
	var value any = raw
	switch schema.Type {
	case "int":
		value = json.Number(raw)
	case "bool":
		if raw != "true" && raw != "false" {
			return nil, fmt.Errorf("%s: expected true or false", key)
		}
		value = raw == "true"
	}
	value, err := pluginwire.ValidateTicketFieldValue(schema.Field, value)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return value, nil
}

func (values fieldValues) patch(rc *remote.Client, unset []string) (web.TicketFieldPatch, error) {
	var patch web.TicketFieldPatch
	catalog, revision, err := rc.TicketFields(context.Background())
	if err != nil {
		return patch, err
	}
	patch.SchemaRevision = revision
	patch.Set = make(map[string]any, len(values))
	for _, key := range slices.Sorted(maps.Keys(values)) {
		value, err := parseFieldValue(catalog, key, values[key][0])
		if err != nil {
			return patch, err
		}
		patch.Set[key] = value
	}
	for _, key := range unset {
		if _, ok := catalog[key]; !ok {
			return patch, fmt.Errorf("unknown ticket field %q", key)
		}
		if len(values[key]) != 0 || slices.Contains(patch.Unset, key) {
			return patch, fmt.Errorf("duplicate field %q", key)
		}
		patch.Unset = append(patch.Unset, key)
	}
	return patch, nil
}

func updateTicketFields(rc *remote.Client, id string, values fieldValues, unset []string, fieldRevision, schemaRevision string) error {
	patch, err := values.patch(rc, unset)
	if err != nil {
		return err
	}
	ctx := context.Background()
	if fieldRevision == "" {
		state, err := rc.GetTicketFields(ctx, id)
		if err != nil {
			return err
		}
		if state.Conflict {
			return fmt.Errorf("conflicting plugin_fields storage; repair the ticket before editing fields")
		}
		fieldRevision, schemaRevision = state.FieldRevision, state.SchemaRevision
	}
	if patch.SchemaRevision != schemaRevision {
		return fmt.Errorf("ticket field schema changed; reload before editing")
	}
	patch.FieldRevision = fieldRevision
	_, err = rc.PatchTicketFields(ctx, id, patch)
	return err
}

type listFieldFlags struct {
	values fieldValues
	query  pluginwire.TicketFieldQuery
}

func (f *listFieldFlags) add(fs *flag.FlagSet) {
	f.values = addFieldValues(fs, true)
	fs.Func("show-field", "display INSTANCE/NAME (repeatable)", func(key string) error {
		f.query.Fields = append(f.query.Fields, key)
		return nil
	})
	for _, name := range []string{"has-field", "missing-field"} {
		fs.Func(name, "filter by presence of INSTANCE/NAME (repeatable)", func(key string) error {
			f.query.FieldFilters = append(f.query.FieldFilters, pluginwire.TicketFieldFilter{Key: key, Present: new(name == "has-field")})
			return nil
		})
	}
	fs.Func("sort-field", "order by INSTANCE/NAME[:asc|:desc]", func(value string) error {
		key, direction, explicit := strings.Cut(value, ":")
		if f.query.FieldSort != nil || key == "" || (explicit && direction != "asc" && direction != "desc") {
			return fmt.Errorf("expected one INSTANCE/NAME[:asc|:desc]")
		}
		f.query.FieldSort = &pluginwire.TicketFieldSort{Key: key, Desc: direction == "desc"}
		return nil
	})
}

func (f listFieldFlags) resolve(rc *remote.Client) (pluginwire.TicketFieldQuery, error) {
	q := f.query
	catalog, revision, err := rc.TicketFields(context.Background())
	if err != nil {
		return q, err
	}
	for _, key := range slices.Sorted(maps.Keys(f.values)) {
		filter := pluginwire.TicketFieldFilter{Key: key}
		for _, raw := range f.values[key] {
			value, err := parseFieldValue(catalog, key, raw)
			if err != nil {
				return q, err
			}
			if len(f.values[key]) == 1 {
				filter.Equals = value
			} else {
				filter.In = append(filter.In, value)
			}
		}
		q.FieldFilters = append(q.FieldFilters, filter)
	}
	if order := q.FieldSort; order != nil && !slices.Contains(q.Fields, order.Key) {
		q.Fields = append(q.Fields, order.Key)
	}
	_, err = q.Compile(catalog)
	q.SchemaRevision = revision
	return q, err
}
