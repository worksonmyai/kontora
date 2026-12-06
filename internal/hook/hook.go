// Package hook runs the shell commands a user configures at a ticket's
// lifecycle boundaries.
package hook

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/worksonmyai/kontora/internal/process"
)

// Spec is one command to run at a lifecycle event.
type Spec struct {
	// Name labels the hook in logs and errors. A hook without one is labelled
	// by its event and position in the sequence.
	Name    string
	Run     string
	Timeout time.Duration
	// Fatal marks a hook whose failure stops the sequence: the resolved
	// on_failure policy is pause rather than warn.
	Fatal bool
}

// Context supplies the hook environment and working directory.
type Context struct {
	Event      string
	From       string
	To         string
	Dir        string // overrides Worktree as the working directory
	TicketID   string
	TicketFile string
	Worktree   string
	RepoPath   string
	Branch     string
	Stage      string
	Agent      string
	Project    string
	ExitCode   *int // Nil omits KONTORA_EXIT_CODE.
	// RunOutcome is the pre-hook agent outcome; later validation may reject it.
	RunOutcome   string
	AutomationID string
	RunNumber    uint64
	// RequireTermination opts into verified process-group shutdown, even on success.
	// Uncertainty stops the sequence regardless of a hook's Fatal policy.
	RequireTermination bool
}

func (c Context) env() []string {
	env := []string{
		"KONTORA_EVENT=" + c.Event,
		"KONTORA_TICKET_ID=" + c.TicketID,
		"KONTORA_TICKET_FILE=" + c.TicketFile,
		"KONTORA_WORKTREE=" + c.Worktree,
		"KONTORA_REPO_PATH=" + c.RepoPath,
		"KONTORA_BRANCH=" + c.Branch,
		"KONTORA_STAGE=" + c.Stage,
		"KONTORA_AGENT=" + c.Agent,
		"KONTORA_PROJECT=" + c.Project,
		"KONTORA_FROM_STATUS=" + c.From,
		"KONTORA_TO_STATUS=" + c.To,
		"KONTORA_RUN_OUTCOME=" + c.RunOutcome,
	}
	env = append(env, "KONTORA_AUTOMATION_ID="+c.AutomationID)
	runNumber := ""
	if c.RunNumber != 0 {
		runNumber = strconv.FormatUint(c.RunNumber, 10)
	}
	env = append(env, "KONTORA_RUN_NUMBER="+runNumber)
	if c.ExitCode != nil {
		env = append(env, "KONTORA_EXIT_CODE="+strconv.Itoa(*c.ExitCode))
	}
	return env
}

// Run executes specs in order, appending the combined output of each to out. It
// stops at the first Fatal spec that fails and returns its error; the failure of
// a non-fatal spec is reported by label through onWarn and the sequence continues.
// A cancelled ctx stops the sequence whatever the policy, and its error is
// returned so the caller can tell a cancellation from a hook that went wrong.
func Run(ctx context.Context, specs []Spec, hc Context, out io.Writer, onWarn func(string, error)) error {
	return run(ctx, specs, hc, out, onWarn, runOne)
}

func run(ctx context.Context, specs []Spec, hc Context, out io.Writer, onWarn func(string, error), execute func(context.Context, Spec, Context, []string, io.Writer, string) error) error {
	env := hc.env()
	for i, spec := range specs {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := label(hc.Event, spec, i)
		err := execute(ctx, spec, hc, env, out, name)
		if err == nil {
			continue
		}
		err = fmt.Errorf("hook %s: %w", name, err)
		if spec.Fatal || ctx.Err() != nil || (hc.RequireTermination && errors.Is(err, process.ErrTerminationUncertain)) {
			return err
		}
		if onWarn != nil {
			onWarn(name, err)
		}
	}
	return nil
}

func runOne(ctx context.Context, spec Spec, hc Context, env []string, out io.Writer, name string) error {
	// Every hook of every event of a ticket appends to one file, so each run
	// announces itself: without this the output of one hook cannot be told from
	// the next one's.
	fmt.Fprintf(out, "\n=== %s %s %s ===\n", time.Now().UTC().Format(time.RFC3339), hc.Event, name)

	runCtx := ctx
	if spec.Timeout > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, spec.Timeout)
		defer cancel()
	}

	// The timeout is left to runCtx rather than process.RunParams.Timeout so
	// that a killed command is reported as a timeout instead of as the exit
	// code its termination signal produces. Both routes terminate the same way.
	result, err := process.Run(runCtx, process.RunParams{
		Binary:             "/bin/sh",
		Args:               []string{"-c", spec.Run},
		Dir:                cmp.Or(hc.Dir, hc.Worktree),
		Stdout:             out,
		Stderr:             out,
		Env:                env,
		RequireTermination: hc.RequireTermination,
	})
	return executionError(ctx.Err(), runCtx.Err(), spec.Timeout, result, err, hc.RequireTermination)
}

func executionError(ctxErr, runCtxErr error, timeout time.Duration, result process.Result, err error, requireTermination bool) error {
	// Cancellation and timeout must not erase an uncertain shutdown. Preserve
	// legacy warning behavior unless the caller opted into termination safety.
	var evidence error
	if requireTermination {
		evidence = err
		if result.Termination != process.TerminationNotStarted && result.Termination != process.TerminationProcessGroupGone {
			evidence = errors.Join(evidence, process.ErrTerminationUncertain)
		}
	}
	switch {
	case ctxErr != nil:
		return errors.Join(ctxErr, evidence)
	case errors.Is(runCtxErr, context.DeadlineExceeded):
		return errors.Join(fmt.Errorf("timed out after %s: %w", timeout, context.DeadlineExceeded), evidence)
	case evidence != nil:
		return evidence
	case err != nil:
		return err
	case result.ExitCode != 0:
		return fmt.Errorf("exited with code %d", result.ExitCode)
	}
	return nil
}

// label identifies a hook in logs and errors. A hook that omits its name is
// named by event and position, the form the config validation errors use.
func label(event string, spec Spec, index int) string {
	if spec.Name != "" {
		return spec.Name
	}
	return fmt.Sprintf("%s[%d]", event, index)
}
