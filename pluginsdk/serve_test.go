package pluginsdk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/pluginsdk"
	"github.com/worksonmyai/kontora/pluginsdk/internal/testbridge"
)

const helperEnv = "KONTORA_TEST_PLUGIN_PROCESS"

func init() {
	mode := os.Getenv(helperEnv)
	if mode == "describe" || mode == "serve" {
		fmt.Println("plugin init")
	}
}

type buildSettings struct {
	Job string `kontora:"job,required"`
}

func TestPluginProcess(_ *testing.T) {
	switch os.Getenv(helperEnv) {
	case "":
		return
	case "cli":
		fmt.Printf("cli stdout: mode=%q config=%q tickets=%q\n", os.Getenv("KONTORA_PLUGIN_MODE"), os.Getenv("KONTORA_CONFIG"), os.Getenv("KONTORA_TICKETS_DIR"))
		os.Exit(0)
	}
	pluginsdk.Serve(examplePlugin())
}

func examplePlugin() pluginsdk.Plugin {
	return pluginsdk.Plugin{
		Name: "example", Version: "0.1.0",
		Waits: []pluginsdk.WaitMode{{
			Mode: "build", Needs: pluginsdk.NeedCommit, Ports: []string{"pass"},
			DefaultPoll: time.Minute, MinPoll: 15 * time.Second, Settings: buildSettings{}, Probe: helperProbe,
		}},
		Channels: []pluginsdk.ChannelType{{Type: "send", Deliver: func(context.Context, pluginsdk.Channel, pluginsdk.Event) error { return nil }}},
		Doctor: func(_ context.Context, p pluginsdk.PluginContext) ([]pluginsdk.DoctorRow, error) {
			return []pluginsdk.DoctorRow{{Level: "ok", Name: p.InstanceName, Detail: p.StateDir}}, nil
		},
	}
}

func helperProbe(ctx context.Context, in pluginsdk.ProbeInput) (pluginsdk.ProbeResult, error) {
	var s buildSettings
	if err := in.Settings(&s); err != nil {
		return pluginsdk.ProbeResult{}, fmt.Errorf("decode settings: %w", pluginsdk.Permanent(err))
	}
	switch s.Job {
	case "block":
		<-ctx.Done()
		return pluginsdk.ProbeResult{}, ctx.Err()
	case "temporary":
		return pluginsdk.ProbeResult{}, errors.New("unavailable")
	case "retry":
		return pluginsdk.ProbeResult{}, pluginsdk.RetryAfter(errors.New("slow down"), 30*time.Second)
	case "both":
		return pluginsdk.ProbeResult{}, pluginsdk.Permanent(pluginsdk.RetryAfter(errors.New("bad token"), 30*time.Second))
	case "oversized":
		return pluginsdk.ProbeResult{}, pluginsdk.Permanent(pluginsdk.RetryAfter(errors.New(strings.Repeat("x", pluginwire.MaxMessageSize)), 30*time.Second))
	case "undeclared", "timeout", "released":
		return pluginsdk.ProbeResult{Port: s.Job}, nil
	case "noise":
		fmt.Println("debug")
		child := exec.CommandContext(ctx, "/bin/sh", "-c", "printf 'child stdout\\n'")
		child.Stdout = os.Stdout
		if err := child.Run(); err != nil {
			return pluginsdk.ProbeResult{}, err
		}
		exe, err := os.Executable()
		if err != nil {
			return pluginsdk.ProbeResult{}, err
		}
		cli := exec.CommandContext(ctx, exe, "-test.run=^TestPluginProcess$") // #nosec G204 -- Re-executes this test binary.
		cli.Env = append(os.Environ(), helperEnv+"=cli")
		out, err := cli.Output()
		if err != nil {
			return pluginsdk.ProbeResult{}, err
		}
		fmt.Fprint(os.Stderr, string(out))
		pluginsdk.Logger().With("request", in.WaitID).WithGroup("build").Info("checked\nbuild", "job", s.Job)
	}
	return pluginsdk.ProbeResult{Port: "pass", Summary: s.Job}, nil
}

func pluginCommand(t *testing.T, mode string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestPluginProcess$") // #nosec G204 -- Re-executes this test binary.
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "KONTORA_PLUGIN_MODE=") && !strings.HasPrefix(v, helperEnv+"=") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	helper := mode
	if helper == "" {
		helper = "unset"
	}
	cmd.Env = append(cmd.Env, helperEnv+"="+helper)
	if mode != "" {
		cmd.Env = append(cmd.Env, "KONTORA_PLUGIN_MODE="+mode)
	}
	return cmd
}

func TestPluginMode(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string
		code int
	}{
		{"describe", "describe", 0},
		{"unset", "", 2},
		{"unknown", "unknown", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.mode == "describe" {
				requirePluginProcess(t)
			}
			cmd := pluginCommand(t, tc.mode)
			if _, err := cmd.StdinPipe(); err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if tc.code != 0 {
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != tc.code || len(out) != 0 {
					t.Fatalf("exit %v, stdout %q, want exit %d and empty stdout", err, out, tc.code)
				}
				if strings.Count(stderr.String(), "\n") != 1 || !strings.Contains(stderr.String(), "plugins.<name>.run") {
					t.Fatalf("want one-line hint, got %q", &stderr)
				}
				return
			}
			if err != nil || stderr.String() != "plugin init\n" || bytes.Count(out, []byte("\n")) != 1 {
				t.Fatalf("describe: stdout %q, stderr %q, err %v", out, &stderr, err)
			}
			d := parseResult[pluginwire.Descriptor](t, out)
			if d.Protocol != 1 || d.SDK == "" || d.Name != "example" || d.Version != "0.1.0" || len(d.WaitModes) != 1 || d.WaitModes[0].Mode != "build" {
				t.Fatalf("unexpected descriptor: %+v", d)
			}
			want := []pluginwire.Field{{Name: "job", Type: "string", Required: true}}
			if !reflect.DeepEqual(d.WaitModes[0].Fields, want) || !reflect.DeepEqual(d.WaitModes[0].Needs, []string{"commit"}) {
				t.Fatalf("unexpected build declaration: %+v", d.WaitModes[0])
			}
		})
	}
}

type wireClient struct {
	t   *testing.T
	enc *pluginwire.Encoder
	dec *pluginwire.Decoder
}

func startPluginPipe(t *testing.T) wireClient {
	t.Helper()
	host, plugin := net.Pipe()
	if err := host.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		defer plugin.Close()
		done <- testbridge.Serve(examplePlugin(), plugin)
	}()
	t.Cleanup(func() {
		_ = host.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return wireClient{t, pluginwire.NewEncoder(host), pluginwire.NewDecoder(host)}
}

type pluginProcess struct {
	wireClient
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr *bytes.Buffer
}

func requirePluginProcess(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("plugin process modes require macOS or Linux")
	}
}

func startPlugin(t *testing.T) pluginProcess {
	t.Helper()
	requirePluginProcess(t)
	cmd := pluginCommand(t, "serve")
	cmd.Env = append(cmd.Env, "KONTORA_CONFIG=config-fixture", "KONTORA_TICKETS_DIR=tickets-fixture")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := new(bytes.Buffer)
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return pluginProcess{wireClient{t, pluginwire.NewEncoder(stdin), pluginwire.NewDecoder(stdout)}, cmd, stdin, stderr}
}

func (p wireClient) send(id, method, params string) {
	p.t.Helper()
	err := p.enc.Encode(pluginwire.Message{JSONRPC: pluginwire.JSONRPC, ID: json.RawMessage(id), Method: method, Params: json.RawMessage(params)})
	if err != nil {
		p.t.Fatal(err)
	}
}

func (p wireClient) recv(id string) pluginwire.Message {
	p.t.Helper()
	m, err := p.dec.Decode()
	if err != nil || string(m.ID) != id {
		p.t.Fatalf("receive id %q: %#v, %v", id, m, err)
	}
	return m
}

func (p wireClient) initialize() pluginwire.Descriptor {
	p.t.Helper()
	p.send("1", pluginwire.Initialize, `{"protocol":{"min":1,"max":2,"MIN":99},"plugin_name":"example","instance_name":"ci","state_dir":"/plugin-state","STATE_DIR":[],"future_field":true}`)
	return parseResult[pluginwire.Descriptor](p.t, p.recv("1").Result)
}

func (p pluginProcess) exit() {
	p.t.Helper()
	if m, err := p.dec.Decode(); !errors.Is(err, io.EOF) {
		p.t.Fatalf("want EOF, got %#v, %v", m, err)
	}
	if err := p.cmd.Wait(); err != nil {
		p.t.Fatalf("plugin exit: %v, stderr %q", err, p.stderr)
	}
}

func parseResult[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode result %q: %v", raw, err)
	}
	return out
}

func TestPluginServe(t *testing.T) {
	p := startPlugin(t)
	d := p.initialize()
	if d.Protocol != 1 || !reflect.DeepEqual(d.Capabilities, []string{"doctor"}) {
		t.Fatalf("unexpected descriptor: %+v", d)
	}
	p.send("2", pluginwire.WaitProbe, `{"mode":"ci/build","wait_id":"w1","with":{"job":"noise"}}`)
	log := p.recv("")
	if log.Method != pluginwire.Log {
		t.Fatalf("expected log notification, got %#v", log)
	}
	attrs := map[string]any{"request": "w1", "build": map[string]any{"job": "noise"}}
	if got := parseResult[pluginwire.LogParams](t, log.Params); got.Level != "INFO" || got.Msg != "checked\nbuild" || !reflect.DeepEqual(got.Attrs, attrs) {
		t.Fatalf("unexpected log notification: %+v", got)
	}
	if got := parseResult[pluginwire.ProbeResult](t, p.recv("2").Result); got.Port != "pass" {
		t.Fatalf("unexpected probe result: %+v", got)
	}
	p.send("3", pluginwire.Doctor, "")
	want := pluginwire.DoctorResult{{Level: "ok", Name: "ci", Detail: "/plugin-state"}}
	if got := parseResult[pluginwire.DoctorResult](t, p.recv("3").Result); !reflect.DeepEqual(got, want) {
		t.Fatalf("doctor rows %+v, want %+v", got, want)
	}
	p.send("4", pluginwire.Shutdown, "")
	if got := p.recv("4"); got.Error != nil || string(got.Result) != "null" {
		t.Fatalf("unexpected shutdown response: %#v", got)
	}
	p.exit()
	if got := p.stderr.String(); got != "plugin init\ndebug\nchild stdout\ncli stdout: mode=\"\" config=\"config-fixture\" tickets=\"tickets-fixture\"\n" {
		t.Fatalf("unexpected plugin stderr: %q", got)
	}
}

func TestPluginNegotiation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rangeJSON string
		want      string
	}{
		{"older plugin", `{"min":2,"max":4}`, "Kontora supports protocol 2-4, plugin supports protocol 1: the plugin is older"},
		{"older Kontora", `{"min":0,"max":0}`, "Kontora supports protocol 0-0, plugin supports protocol 1: Kontora is older"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := startPluginPipe(t)
			p.send("0", pluginwire.Initialize, `{"protocol":`+tc.rangeJSON+`}`)
			if r := p.recv("0"); r.Error == nil || !strings.Contains(r.Error.Message, tc.want) {
				t.Fatalf("unexpected initialize response: %+v", r.Error)
			}
			p.initialize()
		})
	}
}

func TestPluginCancellation(t *testing.T) {
	p := startPluginPipe(t)
	p.initialize()
	p.send(`"blocked"`, pluginwire.WaitProbe, `{"mode":"build","with":{"job":"block"}}`)
	p.send(`"next"`, pluginwire.WaitProbe, `{"mode":"build","with":{"job":"next"},"MODE":true}`)
	if got := parseResult[pluginwire.ProbeResult](t, p.recv(`"next"`).Result); got.Summary != "next" {
		t.Fatalf("unexpected concurrent probe result: %+v", got)
	}
	p.send("", pluginwire.Cancel, `{"id":"\u0062locked","ID":"extension"}`)
	if r := p.recv(`"blocked"`); r.Error == nil || r.Error.Message != "context canceled" {
		t.Fatalf("unexpected canceled response: %+v", r.Error)
	}
}

func TestPluginEOF(t *testing.T) {
	p := startPlugin(t)
	p.initialize()
	p.send("5", pluginwire.WaitProbe, `{"mode":"build","with":{"job":"block"}}`)
	if err := p.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	// The canceled worker may send its response before the process exits.
	if r, err := p.dec.Decode(); err == nil {
		if string(r.ID) != "5" || r.Error == nil || r.Error.Message != "context canceled" {
			t.Fatalf("unexpected response after EOF: %#v", r)
		}
	} else if !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	p.exit()
}

func TestPluginInvalidParams(t *testing.T) {
	for _, tc := range []struct {
		method string
		params string
		want   string
	}{
		{pluginwire.Initialize, `{"protocol":{"min":"private"}}`, `"/protocol/min" expected a JSON integer`},
		{pluginwire.WaitProbe, `{"mode":"build","poll_count":"private"}`, `"/poll_count" expected a JSON integer`},
		{pluginwire.WaitProbe, `{"mode":"build","entered_at":"private"}`, `"/entered_at" expected an RFC 3339 timestamp string`},
		{pluginwire.ChannelDeliver, `{"channel":{"type":false,"secret":"private"}}`, `"/channel/type" expected a JSON string`},
	} {
		t.Run(tc.method+"/"+tc.want, func(t *testing.T) {
			p := startPluginPipe(t)
			if tc.method != pluginwire.Initialize {
				p.initialize()
			}
			p.send("2", tc.method, tc.params)
			err := p.recv("2").Error
			if err == nil || err.Code != pluginwire.InvalidParams || !strings.Contains(err.Message, tc.want) || strings.Contains(err.Message, "private") {
				t.Fatalf("unexpected response: %+v", err)
			}
		})
	}
}

func TestPluginHandlerErrors(t *testing.T) {
	p := startPluginPipe(t)
	p.initialize()
	for _, tc := range []struct {
		name string
		with string
		msg  string
		code int
		data *pluginwire.ErrorData
	}{
		{"temporary", `{"job":"temporary"}`, "unavailable", pluginwire.HandlerError, &pluginwire.ErrorData{}},
		{"permanent", `{"job":"x","jobs":"y"}`, `unknown setting "jobs"`, pluginwire.HandlerError, &pluginwire.ErrorData{Permanent: true}},
		{"retry", `{"job":"retry"}`, "slow down", pluginwire.HandlerError, &pluginwire.ErrorData{RetryAfter: "30s"}},
		{"both", `{"job":"both"}`, "bad token", pluginwire.HandlerError, &pluginwire.ErrorData{Permanent: true, RetryAfter: "30s"}},
		{"oversized", `{"job":"oversized"}`, pluginwire.ErrMessageTooLarge.Error(), pluginwire.HandlerError, &pluginwire.ErrorData{Permanent: true, RetryAfter: "30s"}},
		{"undeclared port", `{"job":"undeclared"}`, `returned undeclared port "undeclared"`, pluginwire.InternalError, nil},
		{"reserved timeout port", `{"job":"timeout"}`, `returned undeclared port "timeout"`, pluginwire.InternalError, nil},
		{"reserved released port", `{"job":"released"}`, `returned undeclared port "released"`, pluginwire.InternalError, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p.send("2", pluginwire.WaitProbe, `{"mode":"build","with":`+tc.with+`}`)
			r := p.recv("2")
			if r.Error == nil || r.Error.Code != tc.code || !strings.Contains(r.Error.Message, tc.msg) || !reflect.DeepEqual(r.Error.Data, tc.data) {
				t.Fatalf("unexpected probe error: %+v", r.Error)
			}
		})
	}
}
