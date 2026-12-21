package daemon

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/configload"
	"github.com/worksonmyai/kontora/internal/plugin/jobs"
	"github.com/worksonmyai/kontora/internal/plugin/lua"
	"github.com/worksonmyai/kontora/internal/pluginwire"
)

const jobTestSource = `return k.plugin{name='ci',api_version=2,required_features={'jobs'},permissions={'jobs.run'},
 jobs={{name='scan',step=function(i)
   assert(i.args.branch=='main' and i.args.limit==5)
   if not i.checkpoint then return {checkpoint={cursor='private-cursor'},progress='Halfway'} end
   assert(i.checkpoint.cursor=='private-cursor')
   return {result='Ready'}
 end}},
 commands={{id='start',label='Scan',scope='board',confirmation='Scan?',job='scan',
 fields={{name='branch',type='string',required=true},{name='limit',type='int',default=5}}}}}`

type jobTestStep func(context.Context, string, pluginwire.JobInput) (pluginwire.JobStep, error)
type jobTestRuntime struct {
	pluginwire.Runtime
	step jobTestStep
}

func (r jobTestRuntime) JobStep(ctx context.Context, id string, in pluginwire.JobInput) (pluginwire.JobStep, error) {
	return r.step(ctx, id, in)
}

type jobFixture struct {
	dir, lock, path string
}

func newJobFixture(t *testing.T) jobFixture {
	return jobFixture{dir: t.TempDir(), lock: filepath.Join(t.TempDir(), "owner.lock"), path: writeHookPlugin(t, t.TempDir(), "ci", jobTestSource)}
}

func (f jobFixture) daemon(t *testing.T, step jobTestStep, names ...string) *Daemon {
	t.Helper()
	if len(names) == 0 {
		names = []string{"ci"}
	}
	cfg := &config.Config{InstanceName: "owner", TicketsDir: f.dir, LogsDir: t.TempDir(), Plugins: map[string]config.Plugin{}}
	plugins := configload.Plugins{}
	for _, name := range names {
		entry := config.Plugin{Package: f.path, Grants: []string{"jobs.run"}}
		cfg.Plugins[name] = entry
		plugin, err := configload.LoadConfigured(t.Context(), name, f.path, entry, lua.Options{})
		require.NoError(t, err)
		if step != nil {
			plugin.Runtime = jobTestRuntime{plugin.Runtime, step}
		}
		plugins[name] = plugin
	}
	d := New(cfg, WithLockPath(f.lock), WithLogger(testLogger(t)))
	stop, err := d.startPlugins(t.Context(), cfg, plugins)
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, d.openPluginJobs())
	return d
}

func jobRequest(t *testing.T, d *Daemon) pluginwire.CommandRequest {
	t.Helper()
	features := []string{"jobs"}
	catalog, err := d.pluginCatalog(t.Context(), "", features)
	require.NoError(t, err)
	return pluginwire.CommandRequest{Features: features, Source: "primary", Board: catalog.Board, Revision: catalog.Revision, Command: "ci/start", RequestID: rand.Text(), Confirmed: true, Args: json.RawMessage(`{"branch":"main"}`)}
}

func launchJob(t *testing.T, d *Daemon, req pluginwire.CommandRequest) string {
	t.Helper()
	out, err := d.RunPlugin(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, "complete", out.Status)
	var result map[string]string
	require.NoError(t, json.Unmarshal(out.Result, &result))
	require.Len(t, result, 1)
	require.NotEmpty(t, result["job_id"])
	return result["job_id"]
}

func runJobScheduler(t *testing.T, d *Daemon) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); d.runPluginJobs(ctx) }()
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("scheduler did not stop")
		}
	})
	t.Cleanup(stop)
	return stop
}

func awaitJob(t *testing.T, d *Daemon, id, status string) pluginwire.JobStatus {
	t.Helper()
	var got pluginwire.JobStatus
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var err error
		got, err = d.PluginJob(t.Context(), id)
		require.NoError(c, err)
		require.Equal(c, status, got.Status, "%+v", got)
	}, 6*time.Second, 10*time.Millisecond)
	return got
}

func TestPluginJobAdmissionAndRestart(t *testing.T) {
	f := newJobFixture(t)
	d := f.daemon(t, nil)
	req := jobRequest(t, d)
	for _, change := range []func(*pluginwire.CommandRequest){
		func(r *pluginwire.CommandRequest) { r.Features = nil },
		func(r *pluginwire.CommandRequest) { r.Confirmed = false },
		func(r *pluginwire.CommandRequest) { r.Args = json.RawMessage(`{"branch":42}`) },
	} {
		bad := req
		change(&bad)
		_, err := d.RunPlugin(t.Context(), bad)
		require.Error(t, err)
	}
	const count = 12
	out := make([]pluginwire.CommandResponse, count)
	errs := make([]error, count)
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() { out[i], errs[i] = d.RunPlugin(t.Context(), req) })
	}
	wg.Wait()
	for i := range count {
		require.NoError(t, errs[i])
		require.Equal(t, out[0], out[i])
	}
	id := launchJob(t, d, req)
	rows, err := d.pluginJobs.store.List()
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "prepared", rows[0].Status)
	require.JSONEq(t, `{"branch":"main","limit":5}`, string(rows[0].Args))
	changed := req
	changed.Args = json.RawMessage(`{"branch":"other"}`)
	_, err = d.RunPlugin(t.Context(), changed)
	require.ErrorContains(t, err, "conflict")
	// A second prepare lost the publication race. A third never published.
	orphan := rows[0]
	orphan.ID = rand.Text()
	require.NoError(t, d.pluginJobs.store.Save(orphan))
	orphan.ID, orphan.RequestID = rand.Text(), "never-published"
	require.NoError(t, d.pluginJobs.store.Save(orphan))
	restarted := f.daemon(t, nil)
	recovered, err := restarted.PluginJobs(t.Context())
	require.NoError(t, err)
	require.Len(t, recovered, 1)
	require.Equal(t, "queued", recovered[0].Status)
	require.Equal(t, id, launchJob(t, restarted, req), "the original catalog generation no longer exists")
	// Persist a checkpoint and emulate a crash after claiming the next attempt.
	q := &restarted.pluginJobs
	q.mu.Lock()
	q.dispatch(t.Context(), restarted, &wg)
	q.mu.Unlock()
	wg.Wait()
	row, err := q.store.Get(id)
	require.NoError(t, err)
	require.Equal(t, "Halfway", row.Progress)
	require.JSONEq(t, `{"cursor":"private-cursor"}`, string(row.Checkpoint))
	status, err := restarted.PluginJob(t.Context(), id)
	require.NoError(t, err)
	data, err := json.Marshal(status)
	require.NoError(t, err)
	require.NotContains(t, string(data), "private-cursor")
	require.NotContains(t, string(data), "branch")
	row.Status = "running"
	row.Attempt++
	require.NoError(t, q.store.Save(row))
	resume := f.daemon(t, nil)
	runJobScheduler(t, resume)
	got := awaitJob(t, resume, id, "complete")
	require.Equal(t, 3, got.Attempt)
	require.Equal(t, "Ready", got.Result)
	result, err := resume.PluginRequest(t.Context(), req.RequestID)
	require.NoError(t, err)
	require.Equal(t, out[0], result)
}

func TestPluginJobSharedBoard(t *testing.T) {
	f := newJobFixture(t)
	a := f.daemon(t, nil)
	f.lock = filepath.Join(t.TempDir(), "second.lock")
	b := f.daemon(t, nil)
	left, right := jobRequest(t, a), jobRequest(t, b)
	require.Equal(t, left.Board, right.Board)
	right.RequestID = left.RequestID
	var wg sync.WaitGroup
	var errA, errB error
	wg.Go(func() { _, errA = a.RunPlugin(t.Context(), left) })
	wg.Go(func() { _, errB = b.RunPlugin(t.Context(), right) })
	wg.Wait()
	if errA != nil {
		a, b = b, a
		left, right = right, left
		errA, errB = errB, errA
	}
	require.NoError(t, errA)
	require.ErrorContains(t, errB, "conflict") // different catalog generations
	id := launchJob(t, a, left)
	require.Equal(t, id, launchJob(t, b, left))
	rows, err := b.pluginJobs.store.List()
	require.NoError(t, err)
	require.Empty(t, rows)
	_, err = b.CancelPluginJob(t.Context(), id)
	require.ErrorContains(t, err, "not_found")
	f.lock = a.lockPath
	f.dir = t.TempDir()
	other := f.daemon(t, nil)
	rows, err = other.pluginJobs.store.List()
	require.NoError(t, err)
	require.Empty(t, rows)
	blockers, err := jobs.Blockers(f.lock, "ci", "")
	require.NoError(t, err)
	require.Len(t, blockers, 1)
	require.Contains(t, blockers[0], id)
}

func TestPluginJobDaemonReloadAndRestart(t *testing.T) {
	h := newReloadHarness(t)
	dir := t.TempDir()
	path := writeHookPlugin(t, dir, "ci", jobTestSource)
	granted := h.yaml(configOpts{extra: fmt.Sprintf("plugins_dir: %q\nplugins: {ci: {package: %q, grants: [jobs.run]}}\n", dir, path)})
	revoked := strings.Replace(granted, "[jobs.run]", "[]", 1)
	d := h.newDaemonWithConfig(t, granted)
	started := make(chan struct{})
	plugin := d.startupPlugins["ci"]
	plugin.Runtime = jobTestRuntime{plugin.Runtime, func(ctx context.Context, _ string, _ pluginwire.JobInput) (pluginwire.JobStep, error) {
		close(started)
		<-ctx.Done()
		return pluginwire.JobStep{Result: "retired"}, nil
	}}
	d.startupPlugins["ci"] = plugin
	stop := startDaemon(t, d)
	req := jobRequest(t, d)
	id := launchJob(t, d, req)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler did not start")
	}
	h.writeConfigAtomic(t, revoked)
	require.NoError(t, d.reloadConfig())
	require.Empty(t, awaitJob(t, d, id, "paused").Result)
	_, err := d.RunPlugin(t.Context(), jobRequest(t, d))
	require.ErrorContains(t, err, "jobs.run")
	stop()

	restarted := h.newDaemonWithConfig(t, revoked)
	startDaemon(t, restarted)
	require.Equal(t, id, launchJob(t, restarted, req))
	require.Equal(t, 1, awaitJob(t, restarted, id, "paused").Attempt)
	h.writeConfigAtomic(t, granted)
	require.NoError(t, restarted.reloadConfig())
	require.Equal(t, "Ready", awaitJob(t, restarted, id, "complete").Result)
}

func TestPluginJobReplacementPauses(t *testing.T) {
	f := newJobFixture(t)
	d := f.daemon(t, nil)
	id := launchJob(t, d, jobRequest(t, d))
	writeHookPlugin(t, filepath.Dir(f.path), "ci", jobTestSource+"\n-- changed source")
	replacement := f.daemon(t, nil)
	paused, err := replacement.PluginJob(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, "paused", paused.Status)
	require.Zero(t, paused.Attempt)
	writeHookPlugin(t, filepath.Dir(f.path), "ci", jobTestSource)
	original := f.daemon(t, nil)
	runJobScheduler(t, original)
	awaitJob(t, original, id, "complete")
}

func TestPluginJobCancellationAndRevocation(t *testing.T) {
	for _, action := range []string{"cancel", "revoke", "shutdown"} {
		t.Run(action, func(t *testing.T) {
			started, stopped := make(chan struct{}), make(chan struct{})
			f := newJobFixture(t)
			d := f.daemon(t, func(ctx context.Context, _ string, _ pluginwire.JobInput) (pluginwire.JobStep, error) {
				close(started)
				<-ctx.Done()
				close(stopped)
				return pluginwire.JobStep{Result: "late reply"}, nil
			})
			id := launchJob(t, d, jobRequest(t, d))
			stop := runJobScheduler(t, d)
			select {
			case <-started:
			case <-time.After(4 * time.Second):
				t.Fatal("step never started")
			}
			want := "cancelled"
			switch action {
			case "cancel":
				row, err := d.CancelPluginJob(t.Context(), id)
				require.NoError(t, err)
				require.Equal(t, want, row.Status)
			case "revoke":
				d.pluginRuntime.Load().Replace(nil)
				want = "paused"
			case "shutdown":
				stop()
				want = "queued"
			}
			select {
			case <-stopped:
			case <-time.After(4 * time.Second):
				t.Fatal("step not cancelled")
			}
			stop()
			row, err := d.pluginJobs.store.Get(id)
			require.NoError(t, err)
			require.Equal(t, want, row.Status)
			require.Equal(t, 1, row.Attempt)
			require.Empty(t, row.Result)
			if action == "cancel" {
				restarted := f.daemon(t, nil)
				got, err := restarted.CancelPluginJob(t.Context(), id)
				require.NoError(t, err)
				require.Equal(t, "cancelled", got.Status)
			}
		})
	}
}

func TestPluginJobLostClaim(t *testing.T) {
	release := make(chan struct{})
	d := newJobFixture(t).daemon(t, func(ctx context.Context, _ string, _ pluginwire.JobInput) (pluginwire.JobStep, error) {
		select {
		case <-release:
			return pluginwire.JobStep{Result: "late result"}, nil
		case <-ctx.Done():
			return pluginwire.JobStep{}, ctx.Err()
		}
	})
	id := launchJob(t, d, jobRequest(t, d))
	q := &d.pluginJobs
	var workers sync.WaitGroup
	q.mu.Lock()
	q.dispatch(t.Context(), d, &workers)
	q.mu.Unlock()
	// The durable claim has been superseded, but the callback still believes
	// it owns the step. The successful reply must not replace the new state.
	r, err := q.store.Get(id)
	require.NoError(t, err)
	require.Equal(t, "running", r.Status)
	r.Status = "cancelled"
	require.NoError(t, q.store.Save(r))
	close(release)
	workers.Wait()
	require.ErrorContains(t, q.failure, "claim changed")
	got, err := q.store.Get(id)
	require.NoError(t, err)
	require.Equal(t, r, got)
}

func TestPluginJobSlots(t *testing.T) {
	entered := make(chan string, 10)
	names := []string{"ci", "beta", "gamma", "delta", "fifth"}
	d := newJobFixture(t).daemon(t, func(ctx context.Context, id string, _ pluginwire.JobInput) (pluginwire.JobStep, error) {
		entered <- id
		<-ctx.Done()
		return pluginwire.JobStep{}, ctx.Err()
	}, names...)
	var first string
	for i, name := range append([]string{"ci"}, names...) {
		req := jobRequest(t, d)
		req.Command = name + "/start"
		id := launchJob(t, d, req)
		if i == 0 {
			first = id
		}
	}
	runJobScheduler(t, d)
	var running []string
	for range pluginJobSlots {
		select {
		case id := <-entered:
			running = append(running, id)
		case <-time.After(3 * time.Second):
			t.Fatal("blocked step")
		}
	}
	require.ElementsMatch(t, []string{"ci/scan", "beta/scan", "gamma/scan", "delta/scan"}, running)
	rows, err := d.PluginJobs(t.Context())
	require.NoError(t, err)
	var queued int
	for _, r := range rows {
		if r.Status == "queued" {
			queued++
		}
	}
	require.Equal(t, 2, queued)
	_, err = d.CancelPluginJob(t.Context(), first)
	require.NoError(t, err)
	select {
	case id := <-entered:
		require.Equal(t, "ci/scan", id)
	case <-time.After(3 * time.Second):
		t.Fatal("slot not released")
	}
}

func TestPluginJobLimits(t *testing.T) {
	f := newJobFixture(t)
	d := f.daemon(t, func(context.Context, string, pluginwire.JobInput) (pluginwire.JobStep, error) {
		return pluginwire.JobStep{}, errors.New("private provider failure")
	})
	req := jobRequest(t, d)
	id := launchJob(t, d, req)
	q := &d.pluginJobs
	var wg sync.WaitGroup
	for i := range pluginJobRetries + 1 {
		q.mu.Lock()
		q.dispatch(t.Context(), d, &wg)
		q.mu.Unlock()
		wg.Wait()
		r := q.rows[id]
		require.Equal(t, i+1, r.Failures)
		require.Empty(t, r.Progress+r.Result)
		if i < pluginJobRetries {
			require.Equal(t, "queued", r.Status)
			require.Equal(t, time.Second<<i, r.Next.Sub(r.Updated))
			r.Next = time.Now().UTC()
			require.NoError(t, q.save(r))
		}
	}
	require.Equal(t, "failed", q.rows[id].Status)
	unfinished := launchJob(t, d, jobRequest(t, d))
	for i := range pluginJobHistory {
		r := q.rows[id]
		r.ID, r.RequestID, r.Updated = rand.Text(), fmt.Sprintf("final-%d", i), time.Now().UTC()
		require.NoError(t, q.save(r))
	}
	q.prune()
	require.NoError(t, q.failure)
	require.Contains(t, q.rows, unfinished)
	require.NotContains(t, q.rows, id)
	require.Equal(t, id, launchJob(t, d, req))
	require.NotContains(t, q.rows, id)
	for i := range pluginJobQueueLimit - 1 {
		r := q.rows[unfinished]
		r.ID, r.RequestID, r.Status = rand.Text(), fmt.Sprintf("paused-%d", i), "paused"
		q.rows[r.ID] = r
	}
	_, err := d.RunPlugin(t.Context(), jobRequest(t, d))
	require.ErrorContains(t, err, "queue is full")
	for _, change := range []func(*jobs.Record){
		func(r *jobs.Record) { r.Attempt = pluginJobAttempts },
		func(r *jobs.Record) { r.Created = time.Now().Add(-pluginJobLifetime) },
	} {
		r := q.rows[unfinished]
		change(&r)
		reconcileJob(&r, d.jobPlugins()[r.Plugin], true, time.Now())
		require.Equal(t, "failed", r.Status)
	}
}

func TestPluginJobReceiptFingerprintRequired(t *testing.T) {
	f := newJobFixture(t)
	d := f.daemon(t, nil)
	id := launchJob(t, d, jobRequest(t, d))
	r := d.pluginJobs.rows[id]
	other := f
	other.lock = filepath.Join(t.TempDir(), "other.lock")
	copyStore := jobs.Store{LockPath: other.lock, Board: r.Board}
	require.NoError(t, copyStore.Save(r))
	copied := other.daemon(t, nil)
	require.Empty(t, copied.pluginJobs.rows)

	r.Args = json.RawMessage(`{"branch":"substituted"}`)
	matched, err := d.jobAdmitted(r)
	require.NoError(t, err)
	require.False(t, matched)
	store := d.pluginReceipts()
	namespace := "command:" + r.Board
	record, err := store.Lookup(namespace, r.RequestID)
	require.NoError(t, err)
	record.Fingerprint = strings.Repeat("0", 64)
	require.NoError(t, store.Finish(namespace, record, record.Result, nil))
	restarted := f.daemon(t, nil)
	rows, err := restarted.PluginJobs(t.Context())
	require.NoError(t, err)
	require.Empty(t, rows)
}
