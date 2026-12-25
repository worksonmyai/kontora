package cli

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/event"
	"github.com/worksonmyai/kontora/internal/plugin/fixture"
	"github.com/worksonmyai/kontora/internal/plugin/packagefs"
	"github.com/worksonmyai/kontora/internal/plugin/registry"
	"github.com/worksonmyai/kontora/internal/plugin/worker"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

func TestPluginDir(ctx context.Context, w io.Writer, target string) error {
	path := config.ExpandTilde(strings.TrimPrefix(target, "package:"))
	snapshot, err := packagefs.Load(path)
	if err != nil {
		return err
	}
	tests := fixtureNames(snapshot)
	if len(tests) == 0 {
		return fmt.Errorf("no tests found in %q: expected tests/**/*.json", path)
	}

	var failures []error
	for _, name := range tests {
		if err := ctx.Err(); err != nil {
			return err
		}
		var out strings.Builder
		seq, err := fixture.ParseSequence(name, snapshot.Files[name])
		if err == nil {
			err = testPluginSnapshot(ctx, &out, path, snapshot, seq)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", name, err))
			continue
		}
		if _, err := fmt.Fprintf(w, "%s: %s", name, out.String()); err != nil {
			return err
		}
	}
	return errors.Join(failures...)
}

func fixtureNames(snapshot packagefs.Snapshot) []string {
	var tests []string
	for _, name := range slices.Sorted(maps.Keys(snapshot.Files)) {
		if strings.HasPrefix(name, "tests/") && strings.HasSuffix(name, ".json") {
			tests = append(tests, name)
		}
	}
	return tests
}

// TestPlugin always selects the package worker, including for a single Lua
// file. Never resolve a configured plugin, its state directory or a live host.
func TestPlugin(ctx context.Context, w io.Writer, target, fixturePath string) error {
	seq, err := fixture.LoadSequence(config.ExpandTilde(fixturePath))
	if err != nil {
		return err
	}
	path := config.ExpandTilde(strings.TrimPrefix(target, "package:"))
	if path == "" {
		return errors.New("plugin test requires a package path")
	}
	snapshot, err := packagefs.Load(path)
	if err != nil {
		return err
	}
	return testPluginSnapshot(ctx, w, path, snapshot, seq)
}

func newFixtureRunner(ctx context.Context, path string, snapshot packagefs.Snapshot, seq *fixture.Sequence) (*pluginTestRunner, error) {
	opts := seq.Options()
	opts.SourcePath = path
	runtime, desc, err := worker.Load(ctx, snapshot, opts, seq.Grants)
	if err != nil {
		return nil, err
	}
	if err := desc.CheckHost(configload.HostVersion); err != nil {
		_ = runtime.Close(context.Background())
		return nil, err
	}
	r := localPluginRegistry(ctx, io.Discard, desc.Name, configload.HostVersion, registry.Spec{
		Path: path, Descriptor: desc, Runtime: runtime, With: seq.PluginWith, Grants: seq.Grants,
	})
	return &pluginTestRunner{seq: seq, registry: r, plugin: r.Interactive()[0]}, nil
}

func (r *pluginTestRunner) close() {
	_ = r.registry.Close(context.Background())
	if r.dir != "" {
		_ = os.RemoveAll(r.dir)
	}
}

func testPluginSnapshot(ctx context.Context, w io.Writer, path string, snapshot packagefs.Snapshot, seq *fixture.Sequence) error {
	runner, err := newFixtureRunner(ctx, path, snapshot, seq)
	if err != nil {
		return err
	}
	defer runner.close()
	if err := validateFixtureWith("plugin_with", seq.PluginWith, runner.plugin.Descriptor.Settings); err != nil {
		return err
	}
	for i, step := range seq.Steps {
		if err := runner.run(ctx, step); err != nil {
			return fmt.Errorf("fixture step %d (%s): %w", i+1, step.Method, err)
		}
	}
	_, err = fmt.Fprintf(w, "OK: %s (%d steps)\n", runner.plugin.Name, len(seq.Steps))
	return err
}

type pluginTestRunner struct {
	seq       *fixture.Sequence
	registry  *registry.Registry
	plugin    registry.InteractivePlugin
	inspected *fixtureView
	dir       string
	journals  map[string]*event.Journal
}

func (r *pluginTestRunner) run(ctx context.Context, step fixture.Step) error {
	if err := r.seq.Begin(step); err != nil {
		return err
	}
	switch step.Method {
	case "probe", "action", "deliver", "doctor", "event":
		if step.ID != "" {
			return errors.New("set the callback selector in input, not id")
		}
		call, err := prepareFixtureCall(r.seq.Fixture, r.plugin.Name, step.Method, r.plugin.Descriptor)
		if err != nil {
			return err
		}
		result, err := call(ctx, r.registry)
		return r.seq.CheckStep(ctx, step, result, err)
	}
	if step.With != nil {
		return errors.New("with is only valid for probe, action and deliver")
	}
	switch step.Method {
	case "command":
		return r.command(ctx, step)
	case "job":
		return r.job(ctx, step)
	case "tool":
		return r.tool(ctx, step)
	case pluginwire.TelegramRender, pluginwire.TelegramClick:
		return r.telegram(ctx, step)
	case "view":
		return r.view(ctx, step)
	case "hook":
		return r.hook(ctx, step)
	case "schedule":
		return r.schedule(ctx, step)
	case "subscription", "retry":
		return r.subscription(ctx, step)
	default:
		return errors.New("unknown fixture method")
	}
}

func (r *pluginTestRunner) invoke(ctx context.Context, kind, id string, input map[string]any) (json.RawMessage, error) {
	return r.registry.Invoke(ctx, kind, id, r.plugin.Generation, func(_ context.Context, info pluginwire.PluginContext) (json.RawMessage, error) {
		input["plugin"] = info
		return json.Marshal(input)
	})
}

func (r *pluginTestRunner) schedule(ctx context.Context, step fixture.Step) error {
	id, _, err := selectFixtureType(r.plugin.Name, step.ID, "id", r.plugin.Descriptor.Schedules, func(d pluginwire.ScheduleDescriptor) string { return d.ID })
	if err != nil {
		return err
	}
	if err := decodeFixtureObject(r.seq.Input, "input", &struct{}{}); err != nil {
		return err
	}
	at := r.seq.Now()
	key := id + "/schedule/" + at.Format(time.RFC3339Nano)
	out, err := r.invoke(ctx, "schedule", id, map[string]any{
		"id": id, "source": "primary", "scheduled_for": at,
		"request_id": fmt.Sprintf("schedule-%x", sha256.Sum256([]byte(key))),
	})
	return r.seq.CheckStep(ctx, step, out, err)
}

func (r *pluginTestRunner) hook(ctx context.Context, step fixture.Step) error {
	id, desc, err := selectFixtureType(r.plugin.Name, step.ID, "id", r.plugin.Descriptor.Hooks, func(d pluginwire.HookDescriptor) string { return d.ID })
	if err != nil {
		return err
	}
	var input struct {
		TicketID     string `json:"ticket_id"`
		TicketFile   string `json:"ticket_file"`
		Worktree     string `json:"worktree"`
		RepoPath     string `json:"repo_path"`
		Branch       string `json:"branch"`
		Stage        string `json:"stage"`
		Agent        string `json:"agent"`
		Project      string `json:"project"`
		RunOutcome   string `json:"run_outcome"`
		AutomationID string `json:"automation_id"`
		RunNumber    uint64 `json:"run_number"`
		ExitCode     *int   `json:"exit_code"`
	}
	if err := decodeFixtureObject(r.seq.Input, "input", &input); err != nil {
		return err
	}
	args := map[string]any{
		"id": id, "event": desc.Event, "source": "primary", "ticket_id": input.TicketID,
		"ticket_file": input.TicketFile, "worktree": input.Worktree, "repo_path": input.RepoPath,
		"branch": input.Branch, "stage": input.Stage, "agent": input.Agent, "project": input.Project, "run_outcome": input.RunOutcome,
	}
	if input.AutomationID != "" {
		args["automation_id"], args["run_number"] = input.AutomationID, input.RunNumber
	}
	if input.ExitCode != nil {
		args["exit_code"] = *input.ExitCode
	}
	ctx = pluginwire.WithScope(ctx, pluginwire.Scope{Ticket: input.TicketID})
	out, err := r.invoke(ctx, "hook", id, args)
	if err == nil {
		switch string(out) {
		case "null", "true":
		case "false":
			err = errors.New("plugin refused")
		default:
			err = pluginwire.ErrHookDecision
		}
	}
	return r.seq.CheckStep(ctx, step, out, err)
}

func (r *pluginTestRunner) subscription(ctx context.Context, step fixture.Step) error {
	id, desc, err := selectFixtureType(r.plugin.Name, step.ID, "id", r.plugin.Descriptor.Subscriptions, func(d pluginwire.SubscriptionDescriptor) string { return d.ID })
	if err != nil {
		return err
	}
	if desc.Topic != "" {
		if !slices.Contains(r.plugin.Grants, "events.subscribe:"+desc.Topic) {
			return fmt.Errorf("subscription requires events.subscribe:%s", desc.Topic)
		}
		ctx = fixture.WithTopicSubscription(ctx)
	}
	var e event.Event
	if step.Method == "retry" {
		if !desc.Durable {
			return errors.New("retry requires a durable subscription")
		}
		if err := decodeFixtureObject(r.seq.Input, "input", &struct{}{}); err != nil {
			return err
		}
	} else {
		e, err = r.subscriptionEvent(desc)
		if err != nil {
			return err
		}
	}
	d := event.Delivery{Subscription: id, Identity: r.plugin.Identity, Event: e, Attempts: 1}
	if desc.Durable {
		d, err = r.claim(d)
		if err != nil {
			return err
		}
	}
	out, callErr := r.invoke(ctx, "subscription", id, map[string]any{"event": d.Event, "attempt": d.Attempts})
	if desc.Durable {
		outcome := event.Outcome{Failed: callErr != nil}
		if detail, ok := errors.AsType[*pluginwire.CallError](callErr); ok {
			outcome.Permanent, outcome.RetryAfter = detail.Permanent, detail.RetryAfter
		}
		if err := r.journals[id].Finish(d, r.seq.Now(), outcome); err != nil {
			return err
		}
	}
	return r.seq.CheckStep(ctx, step, out, callErr)
}

func (r *pluginTestRunner) subscriptionEvent(desc pluginwire.SubscriptionDescriptor) (event.Event, error) {
	kind := event.Kind(cmp.Or(desc.Topic, desc.Event))
	contract := r.plugin.Descriptor.Topics[desc.Topic]
	e := event.Event{Kind: kind, At: r.seq.Now(), Version: contract.Version}
	method := "event"
	if desc.Topic != "" {
		method = "subscription"
	}
	if err := decodeFixtureInput(r.seq.Input, method, &e); err != nil {
		return e, err
	}
	if strings.TrimSpace(e.ID) == "" || e.Kind != kind {
		return e, errors.New("subscription requires an event id and matching kind")
	}
	if desc.Topic == "" {
		return e, nil
	}
	if e.Version != contract.Version {
		return e, fmt.Errorf("fixture input.version must match topic %q version %d", desc.Topic, contract.Version)
	}
	data, err := contract.ValidateData(e.Data)
	if err != nil {
		return e, fmt.Errorf("fixture input.data for topic %q: %w", desc.Topic, err)
	}
	e.Data = data
	return e, nil
}

// Use the real retry budget and backoff. Separate private journals let a step
// select a subscription without claiming due work for a different callback.
func (r *pluginTestRunner) claim(d event.Delivery) (event.Delivery, error) {
	var err error
	if r.dir == "" {
		r.dir, err = os.MkdirTemp("", "kontora-fixture-*")
		if err != nil {
			return d, err
		}
		r.journals = make(map[string]*event.Journal)
	}
	j := r.journals[d.Subscription]
	if j == nil {
		j, err = event.OpenJournal(filepath.Join(r.dir, fmt.Sprint(len(r.journals))), "")
		if err != nil {
			return d, err
		}
		r.journals[d.Subscription] = j
	}
	if d.Event.ID != "" {
		d.Attempts = 0
		if err := j.Record([]event.Delivery{d}); err != nil {
			return d, err
		}
	}
	got, ok, err := j.Claim(r.seq.Now())
	if err != nil {
		return d, err
	}
	if !ok || d.Event.ID != "" && got.Attempts != 1 {
		return d, errors.New("no matching delivery due; use retry and advance the fixture clock after a transient failure")
	}
	return got, nil
}
