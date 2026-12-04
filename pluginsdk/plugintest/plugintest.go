// Package plugintest runs a Kontora plugin over an in-memory pipe.
// Settings are sent as provided. Include defaulted values explicitly to simulate production input.
package plugintest

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/pluginsdk"
	"github.com/worksonmyai/kontora/pluginsdk/internal/testbridge"
)

type Options struct {
	InstanceName string
	StateDir     string
	With         map[string]any
}

// Client sends requests to a plugin. Call its methods sequentially.
// If cancellation interrupts a request in flight, start a new client.
type Client struct {
	conn net.Conn
	out  *pluginwire.Encoder
	in   *pluginwire.Decoder
	id   int
}

// Start initializes p and closes the pipe when t ends. It does not change process I/O or logging.
func Start(t testing.TB, p pluginsdk.Plugin, opts Options) *Client {
	t.Helper()
	with, err := encodeSettings(opts.With)
	if err != nil {
		t.Fatal(err)
	}
	if opts.StateDir == "" {
		opts.StateDir = t.TempDir()
	}
	if opts.InstanceName == "" {
		opts.InstanceName = p.Name
	}
	host, plugin := net.Pipe()
	done := make(chan struct{})
	var serveErr error
	go func() {
		defer close(done)
		defer plugin.Close()
		serveErr = testbridge.Serve(p, plugin)
	}()
	t.Cleanup(func() {
		_ = host.Close()
		<-done
	})
	c := &Client{conn: host, out: pluginwire.NewEncoder(host), in: pluginwire.NewDecoder(host)}
	_, err = c.call(t.Context(), pluginwire.Initialize, pluginwire.InitializeParams{
		Protocol:   pluginwire.ProtocolRange{Min: pluginwire.Version, Max: pluginwire.Version},
		PluginName: p.Name, InstanceName: opts.InstanceName, StateDir: opts.StateDir, With: with,
	})
	if err != nil {
		_ = host.Close()
		<-done
		if serveErr != nil {
			t.Fatalf("start test plugin: %v", serveErr)
		}
		t.Fatalf("initialize test plugin: %v", err)
	}
	return c
}

// Probe ignores in.Plugin and in.StateDir. The handler receives both from Start.
func (c *Client) Probe(ctx context.Context, in pluginsdk.ProbeInput, with map[string]any) (pluginsdk.ProbeResult, error) {
	settings, err := encodeSettings(with)
	if err != nil {
		return pluginsdk.ProbeResult{}, err
	}
	raw, err := c.call(ctx, pluginwire.WaitProbe, pluginwire.ProbeParams{
		Mode: in.Mode, With: settings, WaitID: in.WaitID, TicketID: in.TicketID, NodeID: in.NodeID,
		ExecutionID: in.ExecutionID, PollCount: in.PollCount, EnteredAt: in.EnteredAt, Deadline: in.Deadline,
		Worktree: in.Worktree, RepoPath: in.RepoPath, Repository: in.Repository,
		Branch: in.Branch, BaseBranch: in.BaseBranch, Commit: in.Commit,
	})
	if err != nil {
		return pluginsdk.ProbeResult{}, err
	}
	var result pluginwire.ProbeResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return pluginsdk.ProbeResult{}, err
	}
	var after time.Duration
	if result.RetryAfter != "" {
		after, err = time.ParseDuration(result.RetryAfter)
		if err != nil {
			return pluginsdk.ProbeResult{}, err
		}
	}
	return pluginsdk.ProbeResult{Port: result.Port, Summary: result.Summary, Output: result.Output, RetryAfter: after}, nil
}

// Deliver ignores ch.Plugin and ch.StateDir. The handler receives both from Start.
func (c *Client) Deliver(ctx context.Context, ch pluginsdk.Channel, e pluginsdk.Event, with map[string]any) error {
	settings, err := encodeSettings(with)
	if err != nil {
		return err
	}
	_, err = c.call(ctx, pluginwire.ChannelDeliver, pluginwire.DeliverParams{
		Channel: pluginwire.Channel{Name: ch.Name, Type: ch.Type, Secret: ch.Secret, With: settings},
		Event:   pluginwire.Event(e),
	})
	return err
}

func encodeSettings(with map[string]any) (json.RawMessage, error) {
	if with == nil {
		return nil, nil
	}
	return json.Marshal(with)
}

// RPCError exposes the plugin's error response. RetryAfter is zero if no delay was sent.
type RPCError struct {
	Code       int
	Message    string
	Permanent  bool
	RetryAfter time.Duration
	method     string
}

func (e *RPCError) Error() string { return e.method + ": " + e.Message }

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	data, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = c.conn.Close() })
	m, err := c.exchange(method, data)
	interrupted := !stop()
	if interrupted || err != nil {
		_ = c.conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	if m.Error == nil {
		return m.Result, nil
	}
	failure := &RPCError{Code: m.Error.Code, Message: m.Error.Message, method: method}
	if d := m.Error.Data; d != nil {
		failure.Permanent = d.Permanent
		if d.RetryAfter != "" {
			failure.RetryAfter, err = time.ParseDuration(d.RetryAfter)
			if err != nil {
				return nil, fmt.Errorf("%s: invalid retry_after: %w", method, err)
			}
		}
	}
	return nil, failure
}

func (c *Client) exchange(method string, data json.RawMessage) (pluginwire.Message, error) {
	c.id++
	id := strconv.Itoa(c.id)
	if err := c.out.Encode(pluginwire.Message{JSONRPC: pluginwire.JSONRPC, ID: json.RawMessage(id), Method: method, Params: data}); err != nil {
		return pluginwire.Message{}, err
	}
	for {
		m, err := c.in.Decode()
		if err != nil {
			return pluginwire.Message{}, err
		}
		if m.ID == nil {
			continue
		}
		if string(m.ID) != id {
			return pluginwire.Message{}, fmt.Errorf("test plugin response id %s, want %s", m.ID, id)
		}
		return m, nil
	}
}
