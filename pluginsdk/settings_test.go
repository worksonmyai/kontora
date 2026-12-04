package pluginsdk

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type allSettings struct {
	Job      string        `kontora:"job,required,default=test,enum=test|lint" doc:"Job to watch"`
	Trace    bool          `kontora:"trace,default=false,sensitive"`
	Limit    int           `kontora:"limit,default=3"`
	Patience time.Duration `kontora:"patience,default=2m"`
	Ignore   []string      `kontora:"ignore,default=lint|style"`
	Ignored  string
}

func TestDescribeSettings(t *testing.T) {
	got, err := describeSettings(allSettings{})
	if err != nil {
		t.Fatal(err)
	}
	want := []pluginwire.Field{
		{Name: "job", Type: "string", Required: true, Default: "test", Enum: []string{"test", "lint"}, Doc: "Job to watch"},
		{Name: "trace", Type: "bool", Default: false, Sensitive: true},
		{Name: "limit", Type: "int", Default: 3},
		{Name: "patience", Type: "duration", Default: "2m"},
		{Name: "ignore", Type: "string_list", Default: []string{"lint", "style"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fields %#v, want %#v", got, want)
	}
}

func TestInvalidSettingsDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name string
		decl any
		want string
	}{
		{"nested", struct {
			Job struct{ Name string } `kontora:"job"`
		}{}, "Job"},
		{"duplicate", struct {
			First string `kontora:"name"`
			Other string `kontora:"name"`
		}{}, `duplicate setting "name"`},
		{"invalid default", struct {
			Count int `kontora:"count,default=many"`
		}{}, "invalid int default"},
		{"unknown option", struct {
			Job string `kontora:"job,optional"`
		}{}, `invalid option "optional"`},
		{"empty name", struct {
			Job string `kontora:",required"`
		}{}, "kontora tag must start with a setting name"},
		{"valued required", struct {
			Job string `kontora:"job,required=false"`
		}{}, `option "required" is a flag; omit =<value>`},
		{"valued sensitive", struct {
			Job string `kontora:"job,sensitive=true"`
		}{}, `option "sensitive" is a flag; omit =<value>`},
		{"bare default", struct {
			Job string `kontora:"job,default"`
		}{}, `option "default" requires =<value>`},
		{"bare enum", struct {
			Job string `kontora:"job,enum"`
		}{}, `option "enum" requires =<value>`},
		{"default outside enum", struct {
			Job string `kontora:"job,enum=build|lint,default=deploy"`
		}{}, "default is not in the enum"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := describeSettings(tc.decl)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestProbeSettings(t *testing.T) {
	for _, tc := range []struct {
		name string
		with string
		want allSettings
		err  string
	}{
		{"all types", `{"job":"lint","trace":true,"limit":4,"patience":"3s","ignore":["style"]}`, allSettings{"lint", true, 4, 3 * time.Second, []string{"style"}, "untagged"}, ""},
		{"omitted", ``, allSettings{Job: "initial", Ignored: "untagged"}, ""},
		{"unknown", `{"job":"x","jobs":"y"}`, allSettings{}, "jobs"},
		{"nested value", `{"job": {"name":"x"}}`, allSettings{}, "job"},
		{"nested list", `{"ignore":[["x"]]}`, allSettings{}, `setting "ignore": expected a JSON array of strings`},
		{"null list item", `{"ignore":[null]}`, allSettings{}, `setting "ignore": expected a JSON array of strings`},
		{"null scalar", `{"trace":null}`, allSettings{}, "trace"},
		{"bad duration", `{"patience":"soon"}`, allSettings{}, `setting "patience": expected a JSON string containing a Go duration`},
		{"duration as int", `{"patience":3}`, allSettings{}, `setting "patience": expected a JSON string containing a Go duration`},
		{"fraction", `{"limit":2.5}`, allSettings{}, "limit"},
		{"not an object", `[]`, allSettings{}, "JSON object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initial := allSettings{Job: "initial", Ignored: "untagged"}
			got := initial
			in := ProbeInput{with: json.RawMessage(tc.with)}
			err := in.Settings(&got)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) || !reflect.DeepEqual(got, initial) {
					t.Fatalf("got %#v, %v; want unchanged settings and error containing %q", got, err, tc.err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, %v; want %#v", got, err, tc.want)
			}
		})
	}
}

func TestInvalidPluginDeclaration(t *testing.T) {
	probe := func(context.Context, ProbeInput) (ProbeResult, error) { return ProbeResult{}, nil }
	deliver := func(context.Context, Channel, Event) error { return nil }
	for _, tc := range []struct {
		name     string
		waits    []WaitMode
		channels []ChannelType
		want     string
	}{
		{"timeout", []WaitMode{{Mode: "build", Ports: []string{"timeout"}}}, nil, `port "timeout" is reserved`},
		{"released", []WaitMode{{Mode: "build", Ports: []string{"released"}}}, nil, `port "released" is reserved`},
		{"duplicate wait modes", []WaitMode{{Mode: "build", Probe: probe}, {Mode: "build", Probe: probe}}, nil, `duplicate plugin type "build"`},
		{"duplicate channels", nil, []ChannelType{{Type: "send", Deliver: deliver}, {Type: "send", Deliver: deliver}}, `duplicate plugin type "send"`},
		{"duplicate across kinds", []WaitMode{{Mode: "build", Probe: probe}}, []ChannelType{{Type: "build", Deliver: deliver}}, `duplicate plugin type "build"`},
		{"missing probe", []WaitMode{{Mode: "build"}}, nil, `wait mode "build" requires a Probe handler`},
		{"missing delivery", nil, []ChannelType{{Type: "send"}}, `channel type "send" requires a Deliver handler`},
		{"unknown needs", []WaitMode{{Mode: "build", Needs: Needs(4), Probe: probe}}, nil, "WaitMode.Needs accepts only NeedWorktree and NeedCommit (or zero)"},
		{"empty type name", []WaitMode{{Probe: probe}}, nil, "declare a non-empty name without a slash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := descriptor(Plugin{Name: "example", Waits: tc.waits, Channels: tc.channels})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}
}
