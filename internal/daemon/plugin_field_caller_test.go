package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

// Capture an authorized host call before it enters the daemon. Ignore cancellation
// to model a callback whose retirement signal has not reached the host yet.
type delayedFieldHost struct {
	*pluginHost
	read, write context.Context
	input       json.RawMessage
}

func (h *delayedFieldHost) Resource(ctx context.Context, op string, input json.RawMessage) (json.RawMessage, error) {
	switch op {
	case "tickets.query":
		h.read = context.WithoutCancel(ctx)
	case "tickets.patch_fields":
		h.write, h.input = context.WithoutCancel(ctx), input
	}
	return json.RawMessage(`{}`), nil
}

func TestPluginFieldCallerRetirement(t *testing.T) {
	h := newReloadHarness(t)
	path := filepath.Join(t.TempDir(), "provider.lua")
	require.NoError(t, os.WriteFile(path, []byte(`local k = require('kontora')
return k.plugin{name='provider',api_version=2,required_features={'ticket_fields'},
 permissions={'tickets.read','tickets.write','tickets.fields.write:triage/rank'},
 ticket_fields={{name='rank',type='int'}},
 waits={{mode='rank',default_poll='1m',ports={'pass'},probe=function()
  k.tickets.query{source='primary'}
  k.tickets.patch_fields{id='tst-missing',source='primary',request_id='one',revision='rev',
   field_revision='fields',schema_revision='schema',set={['triage/rank']=1}}
  return {port='pass'}
 end}}}`), 0o600))
	config := func(grants string) string {
		return h.yaml(configOpts{extra: fmt.Sprintf("plugins: {triage: {package: %q, grants: [%s]}}\n", path, grants)})
	}
	granted := config("tickets.read, tickets.write, tickets.fields.write:triage/rank")
	d := h.newDaemonWithConfig(t, granted)
	original := d.startupPlugins["triage"].Runtime
	stop, err := d.startPlugins(t.Context(), d.config(), d.startupPlugins)
	require.NoError(t, err)
	d.startupPlugins = nil
	t.Cleanup(stop)
	host := &delayedFieldHost{pluginHost: &pluginHost{d: d, name: "triage"}}
	original.SetHost(host)
	_, err = d.plugins().Probe(t.Context(), pluginwire.ProbeInput{Mode: "triage/rank"})
	require.NoError(t, err)
	check := func(ctx context.Context, want string) {
		t.Helper()
		require.NotNil(t, ctx)
		_, err := host.pluginHost.Resource(ctx, "tickets.patch_fields", host.input)
		var failure *pluginwire.ResourceError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, want, failure.Code, failure.Message)
	}
	check(t.Context(), "denied")
	check(host.read, "denied")     // The same callback's read cannot authorize a patch.
	check(host.write, "not_found") // Active call reached the ticket lookup.
	for _, cfg := range []string{config("tickets.write"), granted} {
		h.writeConfig(t, cfg)
		require.NoError(t, d.reloadConfig())
		// The retired generation cannot even replay its own receipt, including
		// after the operator restores the exact same permissions and source.
		check(host.write, "denied")
	}
}
