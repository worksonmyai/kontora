package daemon

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/process"
)

func TestWorkflowFieldLaunchRelease(t *testing.T) {
	for _, tc := range []struct {
		name          string
		scoped, drift bool
	}{
		{"current", false, false}, {"reload", false, true},
		{"existing scope", true, false}, {"reload inside existing scope", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.AutoPickUp = new(false)
			g := workflowAdmissionGraph()
			selectWorkflowPriority(g)
			h.cfg.Pipelines["graph"] = config.PipelineDefinition{Graph: g}
			const id = "tst-field-release"
			path := h.writeTicket(id+".md", h.taskMD(id, "todo", "graph"))
			d := h.newDaemon(h.cfg)
			d.journalRunner = true
			require.NoError(t, d.initialScan(h.tasksDir))
			ctx, cancel, current, _, _, err := d.claimExecution(t.Context(), h.cfg, id, testLogger(t))
			require.NoError(t, err)
			t.Cleanup(cancel)
			require.Contains(t, current.GraphState.TicketFields, "route")
			reload := func() {
				next := *d.config()
				next.Pipelines = map[string]config.PipelineDefinition{"graph": {Graph: workflowAdmissionGraph()}}
				d.cfg.Store(&next)
			}
			params := RunnerParams{Dir: h.repoDir}
			var scoped, released bool
			if tc.scoped {
				params.withLaunchScope = func(release func() error) error {
					d.mu.Lock()
					defer d.mu.Unlock()
					scoped = true
					if tc.drift {
						reload()
					}
					return release()
				}
			}
			d.runner = func(_ context.Context, p RunnerParams) (process.Result, error) {
				require.NoError(t, p.OnWindowCreated(conditionTestWindow))
				require.NoError(t, p.BeforeRelease())
				if tc.drift && !tc.scoped {
					reload()
				}
				require.NotNil(t, p.withLaunchScope)
				err := p.withLaunchScope(func() error {
					released = true
					if d.mu.TryLock() {
						d.mu.Unlock()
						t.Error("release did not exclude reload")
					}
					return nil
				})
				return process.Result{Termination: process.TerminationWindowGone}, err
			}
			_, err = d.runTicketLaunch(ctx, current, path, params, ticketLaunchBinding{})
			if tc.drift {
				require.ErrorContains(t, err, "no longer selected")
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.scoped, scoped)
			require.Equal(t, !tc.drift, released)
		})
	}
}

func TestPluginWaitReleaseFrozenFields(t *testing.T) {
	h := pluginWaitFixture(t, "", "return nil", nil)
	selectWorkflowPriority(h.cfg.Pipelines["plugin"].Graph)
	d := h.newDaemon(h.cfg, WithWorkflowWaitClock(newWorkflowWaitTestClock()))
	parked := enterPluginWait(t, h, d, false)
	require.Contains(t, parked.GraphState.TicketFields, "route")
	info, err := d.GetTicket(parked.ID)
	require.NoError(t, err)
	require.NotNil(t, info.PluginRelease)
	facts := newPluginReleaseFacts(parked)
	delete(parked.GraphState.TicketFields, "route")
	require.NotNil(t, facts.info(d.config(), d.instanceName, 1, d.waitNow()))
	require.Nil(t, d.pluginReleaseInfo(d.config(), parked))
}
