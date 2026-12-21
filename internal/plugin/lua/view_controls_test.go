package lua

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestAPI2ViewControls(t *testing.T) {
	const source = `local k = require('kontora')
return k.plugin{name='ci', api_version=2, required_features={'view_controls'},
  commands={{id='retry',label='Retry',scope='ticket',fields={{name='region',type='string'}},run=function() end}},
  views={{id='builds',kind='queue',label='Builds',commands={'retry'},features={'view_controls'},
    render=function(input)
      assert(k.features.view_controls)
      return {components={{type='table',columns={'ID'},rows={{input.id}},page_size=1,actions={{
        row=1,type='button',command='retry',ticket=input.id,preset={region='east'}}}}}}
    end}}}`
	p, d, err := loadAPI2(t, source)
	require.NoError(t, err)
	require.Equal(t, []string{"view_controls"}, d.Views[0].Features)
	raw, err := p.Invoke(t.Context(), "view", "builds", json.RawMessage(`{"id":"one"}`))
	require.NoError(t, err)
	desc := d.Views[0]
	desc.ID, desc.Commands, d.Commands[0].ID = "ci/builds", []string{"ci/retry"}, "ci/retry"
	model, err := pluginwire.DecodeView(raw, desc, map[string]bool{"one": true})
	require.NoError(t, err)
	require.NoError(t, pluginwire.ValidateViewControls(model, desc, d.Commands))
	require.Equal(t, "east", model.Components[0].Actions[0].Preset["region"])
	for _, tc := range []struct{ from, to, want string }{
		{"required_features={'view_controls'}", "required_features={'views'}", "required_features"},
		{"kind='queue'", "kind='card_badge'", "card_badge"},
		{",features={'view_controls'}", ",features={'unknown'}", "features"},
		{",features={'view_controls'}", ",features={'view_controls','view_controls'}", "duplicate"},
		{",features={'view_controls'}", ",features='view_controls'", "features"},
	} {
		_, _, err := loadAPI2(t, strings.Replace(source, tc.from, tc.to, 1))
		require.ErrorIs(t, err, ErrInvalidDescriptor, tc.to)
		require.ErrorContains(t, err, tc.want, tc.to)
	}
}
