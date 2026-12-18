package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/worksonmyai/kontora/internal/pluginwire"
	"github.com/worksonmyai/kontora/internal/runoutput"
	"github.com/worksonmyai/kontora/internal/session"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/worktree"
)

func freezeWorkflowInputs(t *ticket.Ticket, state *ticket.GraphState, bindings []string, path string) (*ticket.WorkflowInputs, error) {
	if len(bindings) == 0 {
		return nil, nil
	}
	if err := pluginwire.CheckList("inputs", bindings, pluginwire.ValidWorkflowInput); err != nil {
		return nil, err
	}
	delivery := slices.Contains(bindings, "delivery.commit")
	commit := slices.Contains(bindings, "commit")
	if delivery && commit {
		return nil, errors.New("commit and delivery.commit cannot both supply the workflow commit")
	}
	inputs := &ticket.WorkflowInputs{Bindings: slices.Clone(bindings), Producer: state.Producer.Clone()}
	if slices.Contains(bindings, "previous.outputs") {
		outputs := workflowProducerOutputs(t, state)
		if outputs == nil {
			return nil, errors.New("previous.outputs requires outputs from the preceding executable")
		}
		if err := session.ValidateOutputs(outputs); err != nil {
			return nil, fmt.Errorf("invalid previous.outputs: %w", err)
		}
		inputs.Outputs = outputs.Clone()
	}
	if !commit && !delivery && !slices.Contains(bindings, "worktree") {
		return inputs, nil
	}
	if path == "" {
		return nil, fmt.Errorf("workflow inputs require a worktree with branch %q checked out", t.Branch)
	}
	repo := expandTilde(t.Path)
	if t.Branch != "" {
		if err := worktree.CheckBranch(repo, path, t.Branch); err != nil {
			return nil, err
		}
	}
	repository, head, err := worktree.DeploymentEvidence(repo, path)
	if err != nil {
		return nil, err
	}
	inputs.Repository = repository
	switch {
	case delivery:
		inputs.Commit, err = workflowDeliveryCommit(t, state, path, repository, head)
		if err != nil {
			return nil, err
		}
	case commit:
		inputs.Commit = head
	}
	return inputs, nil
}

func workflowProducerOutputs(t *ticket.Ticket, state *ticket.GraphState) *runoutput.Outputs {
	p := state.Producer
	if p == nil || p.Outcome != "complete" || p.ExitCode == nil || *p.ExitCode != 0 ||
		state.ExecutionID == "" || state.DefinitionFingerprint == "" || p.NodeID == "" || p.VisitID == "" || p.InvocationID == "" {
		return nil
	}
	for i := len(t.History) - 1; i >= 0 && !t.IsImportedHistory(i); i-- {
		h := &t.History[i]
		if h.Kind != "" || h.WorkflowExecutionID != state.ExecutionID || h.DefinitionFingerprint != state.DefinitionFingerprint ||
			h.Stage != p.NodeID || h.NodeVisitID != p.VisitID || h.InvocationID != p.InvocationID {
			continue
		}
		if h.RunOutcome != ticket.RunOutcomeComplete || h.ExitCode != 0 {
			return nil
		}
		return h.Outputs
	}
	return nil
}

func workflowDeliveryCommit(t *ticket.Ticket, state *ticket.GraphState, path, repository, head string) (string, error) {
	// A nil producer asks selectDelivery for the latest report, which can belong to a different visit.
	var delivery deliveryEvidence
	if state.Producer != nil {
		delivery = selectDelivery(t, state, state.Producer)
	}
	if delivery == (deliveryEvidence{}) {
		return "", errors.New("delivery.commit requires a commit or pull request from the preceding executable")
	}
	if err := delivery.validate(); err != nil {
		return "", fmt.Errorf("invalid delivery output: %w", err)
	}
	if pr := delivery.pullRequest; pr != (runoutput.PullRequest{}) {
		link, ok := parseGitHubPRURL(pr.URL)
		if !ok || pr.HeadBranch != t.Branch {
			return "", fmt.Errorf("delivery pull request must match ticket branch %q", t.Branch)
		}
		if err := worktree.CheckPullRequestOrigin(context.Background(), path, link.repo); err != nil {
			return "", fmt.Errorf("delivery pull request must match the ticket repository: %w", err)
		}
	}
	sha := delivery.commitSHA(t.Branch)
	if sha != head {
		ok, err := worktree.DeploymentMatches(path, repository, sha, head)
		if err != nil {
			return "", fmt.Errorf("cannot verify delivery commit %s: %w", sha, err)
		}
		if !ok {
			return "", fmt.Errorf("delivery commit %s is not an ancestor of the ticket worktree HEAD", sha)
		}
	}
	return sha, nil
}
