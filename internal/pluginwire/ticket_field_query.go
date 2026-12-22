package pluginwire

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
)

type TicketFieldQuery struct {
	Fields         []string            `json:"fields,omitempty"`
	FieldFilters   []TicketFieldFilter `json:"field_filters,omitempty"`
	FieldSort      *TicketFieldSort    `json:"field_sort,omitempty"`
	SchemaRevision string              `json:"schema_revision,omitempty"`
}

type TicketFieldFilter struct {
	Key     string `json:"key"`
	Equals  any    `json:"equals,omitempty"`
	In      []any  `json:"in,omitempty"`
	Present *bool  `json:"present,omitempty"`
}

func (f *TicketFieldFilter) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	type plain TicketFieldFilter
	return jsonv2.UnmarshalDecode(dec, (*plain)(f), TicketFieldNumbers(dec.Options()))
}

type TicketFieldSort struct {
	Key  string `json:"key"`
	Desc bool   `json:"desc,omitempty"`
}

func (q TicketFieldQuery) Active() bool {
	return len(q.Fields) != 0 || len(q.FieldFilters) != 0 || q.FieldSort != nil || q.SchemaRevision != ""
}

func (q TicketFieldQuery) Keys() []string {
	keys := slices.Clone(q.Fields)
	for _, f := range q.FieldFilters {
		keys = append(keys, f.Key)
	}
	if q.FieldSort != nil {
		keys = append(keys, q.FieldSort.Key)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

type CompiledFieldQuery struct {
	fields  []string
	filters []TicketFieldFilter
	order   TicketFieldSort
	field   Field
}

func (q TicketFieldQuery) Compile(c TicketFieldCatalog) (*CompiledFieldQuery, error) {
	if !q.Active() {
		return nil, nil
	}
	if q.SchemaRevision != "" && q.SchemaRevision != c.Revision() {
		return nil, errors.New("ticket field schema changed; reload the query")
	}
	if len(q.Fields) > MaxTicketFields || len(q.FieldFilters) > MaxTicketFields {
		return nil, errors.New("too many ticket fields or filters")
	}
	out := &CompiledFieldQuery{fields: slices.Clone(q.Fields)}
	for _, k := range q.Fields {
		if _, ok := c[k]; !ok {
			return nil, fmt.Errorf("unknown ticket field %q", k)
		}
	}
	for _, filter := range q.FieldFilters {
		f := c[filter.Key]
		if !f.Filterable {
			return nil, fmt.Errorf("cannot filter on ticket field %q", filter.Key)
		}
		switch {
		case filter.Present != nil && filter.Equals == nil && filter.In == nil:
			filter.Present = new(*filter.Present)
		case filter.Equals != nil && filter.Present == nil && filter.In == nil:
			filter.In = []any{filter.Equals}
		case filter.Equals == nil && filter.Present == nil && len(filter.In) > 0 && len(filter.In) <= MaxTicketFields:
			filter.In = slices.Clone(filter.In)
		default:
			return nil, fmt.Errorf("%s: specify equals, in (1 to %d choices), or present", filter.Key, MaxTicketFields)
		}
		for i, v := range filter.In {
			value, err := ValidateTicketFieldValue(f.Field, v)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", filter.Key, err)
			}
			filter.In[i] = value
		}
		out.filters = append(out.filters, filter)
	}
	if q.FieldSort != nil {
		f := c[q.FieldSort.Key]
		if !f.Sortable {
			return nil, fmt.Errorf("cannot sort by ticket field %q", q.FieldSort.Key)
		}
		out.order, out.field = *q.FieldSort, f.Clone().Field
	}
	return out, nil
}

func (q *CompiledFieldQuery) Matches(values map[string]any) bool {
	if q == nil {
		return true
	}
	for _, filter := range q.filters {
		v, ok := values[filter.Key]
		if filter.Present != nil {
			if *filter.Present != ok {
				return false
			}
		} else if !ok || !slices.Contains(filter.In, v) {
			return false
		}
	}
	return true
}

// Missing and invalid values sort last in both directions. The caller breaks
// ties using the section's usual order.
func (q *CompiledFieldQuery) Compare(a, b map[string]any) int {
	if q == nil || q.order.Key == "" {
		return 0
	}
	x, xok := a[q.order.Key]
	y, yok := b[q.order.Key]
	switch {
	case !xok && !yok:
		return 0
	case !xok:
		return 1
	case !yok:
		return -1
	}
	n := CompareTicketFieldValues(q.field, x, y)
	if q.order.Desc {
		return -n
	}
	return n
}

func (q *CompiledFieldQuery) Select(values map[string]any) map[string]any {
	if q == nil || len(q.fields) == 0 {
		return nil
	}
	out := make(map[string]any)
	for _, key := range q.fields {
		if v, ok := values[key]; ok {
			out[key] = v
		}
	}
	return out
}
