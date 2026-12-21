package worker

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type resourcePolicyHost struct {
	pluginwire.Host
	calls []string
}

func (h *resourcePolicyHost) Resource(_ context.Context, op string, _ json.RawMessage) (json.RawMessage, error) {
	h.calls = append(h.calls, op)
	return json.RawMessage(`{"revision":"next"}`), nil
}

func TestResourceGrantBoundaries(t *testing.T) {
	for _, tc := range []struct{ grant, operations string }{
		{"tickets.note", "tickets.note"},
		{"tickets.edit", "tickets.update"},
		{"tickets.relations", "tickets.depend tickets.undepend tickets.link tickets.unlink tickets.parent"},
		{"tickets.pause", "tickets.pause"},
		{"tickets.write", "tickets.note tickets.update tickets.create tickets.depend tickets.undepend tickets.link tickets.unlink tickets.parent tickets.pause"},
	} {
		t.Run(tc.grant, func(t *testing.T) {
			h := new(resourcePolicyHost)
			allowed := map[string]bool{tc.grant: true}
			want := strings.Fields(tc.operations)
			call := func(op, data string) {
				t.Helper()
				_, err := parentCall(t.Context(), lua.Options{Host: h}, allowed, op, json.RawMessage(data))
				if slices.Contains(want, op) && data == `{}` {
					require.NoError(t, err, op)
					return
				}
				var denied *pluginwire.ResourceError
				require.ErrorAs(t, err, &denied, op)
				require.Equal(t, "denied", denied.Code, op)
			}
			for _, d := range pluginwire.ResourceDefinitions() {
				call(d.Name, `{}`)
			}
			call("tickets.create", `{"status":"todo"}`)
			call("tickets.move", `{}`)
			require.ElementsMatch(t, want, h.calls)
		})
	}
}

func TestResourceCallbackPolicyAndRefusals(t *testing.T) {
	pkg := source(`
local function check(input)
  local ok, result = pcall(k.tickets.note, {id='demo',source='primary',revision='rev',request_id='id',text='done'})
  if ok then assert(result.revision=='next') else assert(result.code=='denied') end
  if input.refuse then return k.refuse('missing') end
  return {allowed=ok}
end
return k.plugin{name='example',api_version=2,permissions={'tickets.note'},
 commands={{id='check',label='Check',scope='board',refusals={missing='Missing'},run=check}},
 views={{id='badge',kind='card_badge',label='Badge',render=check}}}`)
	for _, tc := range []struct {
		name, grant, kind, id string
		allowed               bool
	}{
		{"declared and granted", "tickets.note", "command", "check", true},
		{"missing grant", "", "command", "check", false},
		{"undeclared grant", "tickets.edit", "command", "check", false},
		{"view", "tickets.note", "view", "badge", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := new(resourcePolicyHost)
			p, _, err := Load(t.Context(), pkg, lua.Options{Host: h}, []string{tc.grant})
			require.NoError(t, err)
			defer p.Close(t.Context())
			out, err := p.Invoke(t.Context(), tc.kind, tc.id, json.RawMessage(`{}`))
			require.NoError(t, err)
			if tc.allowed {
				require.JSONEq(t, `{"allowed":true}`, string(out))
				require.Equal(t, []string{"tickets.note"}, h.calls)
			} else {
				require.JSONEq(t, `{"allowed":false}`, string(out))
				require.Empty(t, h.calls)
			}
			if tc.kind == "command" {
				entries := 0
				ctx := lua.WithCallbackAttempt(t.Context(), func() { entries++ })
				_, err = p.Invoke(ctx, tc.kind, tc.id, json.RawMessage(`{"refuse":true}`))
				require.ErrorContains(t, err, "uncertain")
				require.Equal(t, 1, entries)
				if !tc.allowed {
					require.Empty(t, h.calls)
				}
			}
		})
	}
}

func TestResourceEffects(t *testing.T) {
	for _, d := range pluginwire.ResourceDefinitions() {
		require.Equal(t, d.Mutation, hostMayHaveEffect(d.Name), d.Name)
	}
	for _, op := range []string{"provider.http", "provider.exec", "events.emit", "state", "http", "exec", "log", "unknown"} {
		require.True(t, hostMayHaveEffect(op), op)
	}
}
