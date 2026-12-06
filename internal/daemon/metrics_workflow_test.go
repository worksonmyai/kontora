package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/metrics"
	"github.com/worksonmyai/kontora/internal/process"
	"github.com/worksonmyai/kontora/internal/ticket"
)

func TestMetricsBugHuntM2GraphInterruptedRuns(t *testing.T) {
	for _, tc := range []struct {
		name         string
		interruption error
		outcome      string
	}{
		{name: "timeout", interruption: context.DeadlineExceeded, outcome: metrics.OutcomeFailure},
		{name: "runner cancelled", interruption: context.Canceled, outcome: metrics.OutcomeCancelled},
		{name: "operator pause", outcome: metrics.OutcomeCancelled},
		{name: "daemon shutdown", outcome: metrics.OutcomeCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: workflowTestGraph()}
			cfg := loadWorkflowTestConfig(t, h.cfg)
			started := make(chan struct{})
			runner := func(ctx context.Context, _ RunnerParams) (process.Result, error) {
				now := time.Now()
				close(started)
				result := process.Result{StartedAt: now, ExitedAt: now.Add(2 * time.Second), Termination: process.TerminationProcessGroupGone}
				if tc.interruption == nil {
					<-ctx.Done()
				}
				result.Interruption = tc.interruption
				return result, nil
			}
			d, collect := h.newMetricsDaemon(cfg, WithRunner(runner))
			h.writeTicket("tst-m2.md", h.taskMD("tst-m2", "todo", "graph"))

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			errCh := make(chan error, 1)
			go func() { errCh <- d.Run(ctx) }()
			stop := sync.OnceFunc(func() { cancel(); require.NoError(t, <-errCh) })
			defer stop()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("graph agent did not start")
			}
			switch tc.name {
			case "operator pause":
				require.NoError(t, d.PauseTicket("tst-m2"))
				waitForAgentsDone(t, d, 5*time.Second)
			case "daemon shutdown":
			default:
				h.waitForStatus("tst-m2.md", ticket.StatusPaused, 5*time.Second)
			}
			stop()

			measured := collect()
			requireWorkflowRunMetrics(t, measured, map[string]int64{tc.outcome: 1},
				map[string]int64{"implement": 1}, map[string]int64{"agent1": 1})
			require.Equal(t, float64(2), histogramPoint(t, measured["kontora.stage.duration"]).Sum)
			require.NotContains(t, measured, "kontora.stage.transitions")
		})
	}
}
