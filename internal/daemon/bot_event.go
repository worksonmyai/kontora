package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/worksonmyai/kontora/internal/automation"
	"github.com/worksonmyai/kontora/internal/web"
)

// Count plugins and automations together. Refuse another hop rather than
// truncating the chain, which could let a cycle start over.
const maxTriggerChainDepth = 32

type botTriggerChainKey struct{}

// withBotTriggerChain uses the stored ancestry, not the run's operator input.
// A run stores only its ancestors; its own ID is added when it performs an action.
func withBotTriggerChain(ctx context.Context, run automation.Run) context.Context {
	if run.AutomationID == "" {
		return ctx
	}
	chain := append(slices.Clone(run.TriggerChain), run.AutomationID)
	return context.WithValue(ctx, botTriggerChainKey{}, chain)
}

func botTriggerChain(ctx context.Context) []string {
	chain, _ := ctx.Value(botTriggerChainKey{}).([]string)
	if claim := executionFrom(ctx); chain == nil && claim != nil {
		return claim.triggerChain
	}
	return chain
}

func (d *Daemon) runBotAutomation(ctx context.Context, id, requestID string, input json.RawMessage) (automation.Run, error) {
	chain := botTriggerChain(ctx)
	// No allocation took place; the bot action receipt should record a refusal.
	if len(chain) >= maxTriggerChainDepth {
		return automation.Run{}, fmt.Errorf("%w: trigger chain exceeds %d hops", web.ErrBotConflict, maxTriggerChainDepth)
	}
	if slices.Contains(chain, id) {
		return automation.Run{}, fmt.Errorf("%w: automation %s is already in the bot trigger chain", web.ErrBotConflict, id)
	}
	if err := lockWithContext(ctx, &d.automationMu); err != nil {
		return automation.Run{}, err
	}
	defer d.automationMu.Unlock()
	if err := d.automationAvailableLocked(); err != nil {
		return automation.Run{}, err
	}
	if err := d.botMutationAllowedLocked(ctx); err != nil {
		return automation.Run{}, err
	}
	// Use the manual receipt namespace and store ancestry separately from input.
	return d.runAutomationLocked(ctx, id, "manual", requestID, input)
}
