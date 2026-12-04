package plugintest_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/worksonmyai/kontora/pluginsdk"
	"github.com/worksonmyai/kontora/pluginsdk/plugintest"
)

func TestProbeAndDeliver(t *testing.T) {
	type config struct {
		Prefix string `kontora:"prefix"`
	}
	type waitSettings struct {
		Job string `kontora:"job,required"`
	}
	type channelSettings struct {
		Room string `kontora:"room,required"`
	}
	delivered := make(chan string, 1)
	state := t.TempDir()
	client := plugintest.Start(t, pluginsdk.Plugin{
		Name: "example", Version: "0.1.0", Settings: config{},
		Waits: []pluginsdk.WaitMode{{
			Mode: "build", Ports: []string{"pass"}, Needs: pluginsdk.NeedWorktree | pluginsdk.NeedCommit,
			Settings: waitSettings{}, DefaultPoll: time.Minute, MinPoll: 10 * time.Second,
			Probe: func(_ context.Context, in pluginsdk.ProbeInput) (pluginsdk.ProbeResult, error) {
				if in.StateDir != state || in.Plugin.InstanceName != "work" {
					return pluginsdk.ProbeResult{}, errors.New("probe did not receive the configured instance")
				}
				var p config
				if err := in.Plugin.Settings(&p); err != nil {
					return pluginsdk.ProbeResult{}, pluginsdk.Permanent(err)
				}
				var s waitSettings
				if err := in.Settings(&s); err != nil {
					return pluginsdk.ProbeResult{}, pluginsdk.Permanent(err)
				}
				return pluginsdk.ProbeResult{Summary: p.Prefix + s.Job + " at " + in.Commit, RetryAfter: 30 * time.Second}, nil
			},
		}},
		Channels: []pluginsdk.ChannelType{{
			Type: "message", Secret: true, Settings: channelSettings{},
			Deliver: func(_ context.Context, c pluginsdk.Channel, e pluginsdk.Event) error {
				var s channelSettings
				if err := c.Settings(&s); err != nil {
					return pluginsdk.Permanent(err)
				}
				if c.Name != "team" || c.Secret != "test-token" || c.StateDir != state || c.Plugin.InstanceName != "work" {
					return fmt.Errorf("delivery did not receive the configured channel and instance")
				}
				delivered <- e.Kind + " " + s.Room + ": " + e.Text
				return nil
			},
		}},
	}, plugintest.Options{With: map[string]any{"prefix": "Build "}, StateDir: state, InstanceName: "work"})

	in := pluginsdk.ProbeInput{Mode: "work/build", Commit: "abcd", StateDir: "ignored", Plugin: pluginsdk.PluginContext{InstanceName: "ignored"}}
	if _, err := client.Probe(t.Context(), in, map[string]any{"jobs": "lint"}); err == nil || !strings.Contains(err.Error(), `unknown setting "jobs"`) {
		t.Fatalf("expected settings error, got %v", err)
	}
	got, err := client.Probe(t.Context(), in, map[string]any{"job": "lint"})
	want := pluginsdk.ProbeResult{Summary: "Build lint at abcd", RetryAfter: 30 * time.Second}
	if err != nil || got != want {
		t.Fatalf("probe: %+v, %v; want %+v", got, err, want)
	}

	ch := pluginsdk.Channel{Name: "team", Type: "work/message", Secret: "test-token", StateDir: "ignored", Plugin: pluginsdk.PluginContext{InstanceName: "ignored"}}
	event := pluginsdk.Event{Kind: "status", Ticket: "ticket-1", To: "done", Text: "Build passed"}
	if err := client.Deliver(t.Context(), ch, event, map[string]any{"room": "builds"}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-delivered:
		if got != "status builds: Build passed" {
			t.Fatalf("unexpected delivery: %q", got)
		}
	default:
		t.Fatal("delivery did not reach the handler")
	}
}

func TestRPCErrorMetadata(t *testing.T) {
	for _, tc := range []struct {
		name      string
		permanent bool
		after     time.Duration
	}{
		{"temporary", false, 0},
		{"permanent", true, 0},
		{"retry delay", false, 30 * time.Second},
		{"both", true, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := plugintest.Start(t, pluginsdk.Plugin{
				Name: "example",
				Channels: []pluginsdk.ChannelType{{Type: "send", Deliver: func(context.Context, pluginsdk.Channel, pluginsdk.Event) error {
					err := pluginsdk.RetryAfter(errors.New("delivery failed"), tc.after)
					if tc.permanent {
						err = pluginsdk.Permanent(err)
					}
					return err
				}}},
			}, plugintest.Options{})
			err := client.Deliver(t.Context(), pluginsdk.Channel{Type: "send"}, pluginsdk.Event{}, nil)
			got, ok := errors.AsType[*plugintest.RPCError](err)
			if !ok || got.Code != -32000 || got.Message != "delivery failed" || got.Permanent != tc.permanent || got.RetryAfter != tc.after {
				t.Fatalf("unexpected RPC error: %+v", err)
			}
		})
	}
}

func TestClientCancellation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		inFlight bool
		want     error
	}{
		{"before request", false, context.Canceled},
		{"in flight", true, context.Canceled},
		{"deadline in flight", true, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started := make(chan struct{})
				c := plugintest.Start(t, pluginsdk.Plugin{
					Name: "example",
					Waits: []pluginsdk.WaitMode{{Mode: "wait", Probe: func(ctx context.Context, in pluginsdk.ProbeInput) (pluginsdk.ProbeResult, error) {
						if in.WaitID == "block" {
							close(started)
							<-ctx.Done()
							return pluginsdk.ProbeResult{}, ctx.Err()
						}
						return pluginsdk.ProbeResult{}, nil
					}}},
				}, plugintest.Options{StateDir: "/test-state"})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				switch {
				case !tc.inFlight:
					cancel()
				case errors.Is(tc.want, context.DeadlineExceeded):
					deadlineCtx, stop := context.WithTimeout(ctx, time.Second)
					defer stop()
					ctx = deadlineCtx
				default:
					go func() {
						<-started
						cancel()
					}()
				}
				if _, err := c.Probe(ctx, pluginsdk.ProbeInput{Mode: "wait", WaitID: "block"}, nil); !errors.Is(err, tc.want) {
					t.Fatalf("got %v, want %v", err, tc.want)
				}
				var nextErr error
				if tc.inFlight {
					<-started
					nextErr = io.ErrClosedPipe
				}
				if _, err := c.Probe(t.Context(), pluginsdk.ProbeInput{Mode: "wait"}, nil); !errors.Is(err, nextErr) {
					t.Fatalf("next call: got %v, want %v", err, nextErr)
				}
			})
		})
	}
}
