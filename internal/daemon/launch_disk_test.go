package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestLowDiskDefersTicketLaunch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.cfg.MinFreeDiskMiB = new(2048)
		h.cfg.AutoPickUp = new(false)
		const id = "tst-space"
		h.writeTicket(id+".md", h.taskMD(id, "todo", "one-stage"))
		var logs bytes.Buffer
		started := make(chan string, 1)
		d := h.newDaemon(h.cfg, WithLogger(slog.New(slog.NewTextHandler(&logs, nil))), WithRunner(func(ctx context.Context, p RunnerParams) (process.Result, error) {
			started <- p.TicketID
			<-ctx.Done()
			return process.Result{Termination: process.TerminationProcessGroupGone}, nil
		}))
		require.NoError(t, d.initialScan(h.tasksDir))
		recovery := time.Now().Add(5 * time.Second)
		d.disk.freeMiB = func(path string) (uint64, error) {
			if path == h.logsDir && time.Now().Before(recovery) {
				return 2047, nil
			}
			return 2048, nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		defer func() { cancel(); wg.Wait() }()
		d.enqueue(d.tickets[id].ticket)
		wg.Go(func() { d.scheduler(ctx, &wg) })
		synctest.Wait()
		require.Empty(t, started)
		info, err := d.GetTicket(id)
		require.NoError(t, err)
		require.Contains(t, info.LaunchDelay, "2047 MiB")
		require.Empty(t, info.LastError)
		d.mu.Lock()
		used, running := d.sem.used, len(d.running)
		d.mu.Unlock()
		require.Zero(t, used)
		require.Zero(t, running)
		require.Equal(t, ticket.StatusTodo, h.readTask(id+".md").Status)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.Len(t, started, 1)
		require.Nil(t, d.disk.notice.Load())
		require.Equal(t, id, <-started)
		cancel()
		wg.Wait()
		require.Contains(t, logs.String(), "free_mib=2047")
		require.Contains(t, logs.String(), h.logsDir)
		require.Contains(t, logs.String(), "resuming ticket launches")
	})
}

func TestLowDiskDeferralStopsOnPauseOrShutdown(t *testing.T) {
	for _, reason := range []string{"pause", "shutdown"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t)
				h.cfg.MinFreeDiskMiB = new(2048)
				h.cfg.AutoPickUp = new(false)
				const id = "tst-defer"
				path := h.writeTicket(id+".md", h.taskMD(id, "todo", "one-stage"))
				d := h.newDaemon(h.cfg)
				require.NoError(t, d.initialScan(h.tasksDir))
				d.disk.freeMiB = func(string) (uint64, error) { return 0, nil }
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				d.runTicket(ctx, id)
				synctest.Wait()
				if reason == "pause" {
					h.writeTicket(id+".md", h.taskMD(id, "paused", "one-stage"))
					d.handleFileChanged(path)
				} else {
					cancel()
				}
				d.background.Wait()
				require.Empty(t, d.queue)
				require.Empty(t, d.running)
			})
		})
	}
}

func TestLaunchDiskBackoff(t *testing.T) {
	h := newHarness(t)
	h.cfg.MinFreeDiskMiB = new(1024)
	calls := 0
	g := launchDiskGuard{freeMiB: func(string) (uint64, error) {
		calls++
		return 0, syscall.EIO
	}}
	synctest.Test(t, func(t *testing.T) {
		for i, seconds := range []int{5, 10, 20, 40, 60, 60} {
			want := time.Duration(seconds) * time.Second
			require.Equal(t, want, g.launchDelay(h.cfg, testLogger(t)))
			require.Equal(t, want, g.launchDelay(h.cfg, testLogger(t)))
			require.Equal(t, i+1, calls)
			time.Sleep(want)
		}
		h.cfg.MinFreeDiskMiB = new(0)
		require.Zero(t, g.launchDelay(h.cfg, testLogger(t)))
		require.Equal(t, 6, calls)
	})
	_, err := availableDiskMiB(filepath.Join(h.wtDir, "not-created", "yet"))
	require.NoError(t, err)
}
