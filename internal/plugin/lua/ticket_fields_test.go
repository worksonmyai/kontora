package lua

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestAPI2TicketFields(t *testing.T) {
	_, desc, err := loadAPI2(t, `return require('kontora').plugin{
  name='triage', api_version=2, required_features={'ticket_fields'}, ticket_fields={
    {name='priority',type='string',enum={'low','normal','high','urgent'},label='Priority',filterable=true,sortable=true},
    {name='points',type='int',label='Points',min=0,max=100,sortable=true},
    {name='review',type='bool',label='Review',doc='Needs review',filterable=true},
  }
}`)
	require.NoError(t, err)
	require.Equal(t, []pluginwire.TicketField{
		{Name: "priority", Type: "string", Enum: []string{"low", "normal", "high", "urgent"}, Label: "Priority", Filterable: true, Sortable: true},
		{Name: "points", Type: "int", Min: new(0), Max: new(100), Label: "Points", Sortable: true},
		{Name: "review", Type: "bool", Doc: "Needs review", Label: "Review", Filterable: true},
	}, desc.TicketFields)
}

func TestAPI2RejectsInvalidTicketFields(t *testing.T) {
	for _, tc := range []struct{ declaration, want string }{
		{`ticket_fields={{name='p',type='bool',default=false}}`, "default"},
		{`ticket_fields={{name='p',type='string',sensitive=true}}`, "sensitive"},
		{`ticket_fields={p={type='int'}}`, "ticket_fields"},
		{`ticket_fields={{field={name='p',type='int'}}}`, `unknown key "field"`},
		{`ticket_fields={{name='p',type='int',label=true}}`, "label must be a string"},
		{`ticket_fields={{name='p',type='int',sortable=1}}`, "sortable must be a boolean"},
		{`ticket_fields={{name='p',type='int',filterable='yes'}}`, "filterable must be a boolean"},
		{`ticket_fields={{name='p',type='int',min=1.5}}`, "min must be an integer"},
		{`settings={{name='p',type='int',sortable=true}}`, `unknown key "sortable"`},
	} {
		_, _, err := loadAPI2(t, `return require('kontora').plugin{name='triage',api_version=2,required_features={'ticket_fields'},`+tc.declaration+`}`)
		require.ErrorIs(t, err, ErrInvalidDescriptor, tc.declaration)
		require.ErrorContains(t, err, tc.want, tc.declaration)
	}
	_, _, err := loadAPI2(t, `return require('kontora').plugin{name='triage',api_version=2,ticket_fields={{name='p',type='int'}}}`)
	require.ErrorContains(t, err, "required_features")
	const legacy = `return require('kontora').plugin{name='triage',api_version=1,ticket_fields={}}`
	_, _, err = Load(t.Context(), scriptFS("legacy.lua", legacy), "legacy.lua", Options{})
	require.ErrorContains(t, err, `unknown key "ticket_fields"`)
}
