package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/worksonmyai/kontora/internal/config"
	"github.com/worksonmyai/kontora/internal/ticket"
	"github.com/worksonmyai/kontora/internal/web"
)

const sourceWorkflowFields = `kontora: true
pipeline: source-workflow
agent: agent1
stage: source-node
attempt: 2
started_at: 2020-01-01T00:00:00Z
scheduled_at: 2020-01-02T00:00:00Z
graph_state:
  version: 1
  execution_id: source-execution
  revision: 3
  definition_fingerprint: source-definition
history:
  - {stage: source-node, agent: agent1, summary: source run}
`

func startClaimSettingsFixture(t *testing.T, h *testHarness, fields string) (*Daemon, string, string, web.TicketInfo) {
	t.Helper()
	dir := t.TempDir()
	h.cfg.SecondaryTicketsDirs = []config.SecondaryTicketsDir{{Path: dir}}
	path := filepath.Join(dir, "subject.md")
	require.NoError(t, os.WriteFile(path, []byte(secondaryDocument("subject", "Claim me", fields)), 0o644))
	d := h.newDaemon(h.cfg)
	stop, err := d.startSecondary(t.Context())
	require.NoError(t, err)
	t.Cleanup(stop)
	source := d.ListTicketSources()[0].ID
	info, err := d.GetSecondaryTicket(source, "subject")
	require.NoError(t, err)
	return d, source, path, info
}

func TestSecondaryClaimWithSettings(t *testing.T) {
	h := newHarness(t)
	h.cfg.Statuses = []string{"needs_local_review"}
	h.cfg.Notifications.Channels = map[string]config.NotifyChannel{"local": {Type: config.NotifyWebhook, URL: "https://example.invalid"}}
	d, source, path, reviewed := startClaimSettingsFixture(t, h, sourceWorkflowFields+`path: /source/repo
branch: source-branch
base_branch: source-base
notify: [source-status]
notify_channels: [source-channel]
deps: [missing-dep]
`)
	_, err := d.UpdateSecondaryTicket(source, reviewed.ID, web.UpdateTicketRequest{Pipeline: new("two-stage")})
	require.ErrorContains(t, err, "saved graph execution cannot run as a legacy list")
	got, err := d.ClaimSecondaryTicket(source, reviewed.ID, web.SecondaryClaimRequest{
		Revision: reviewed.Revision,
		Settings: ticket.TransferSettings{
			Pipeline: new("two-stage"), Agent: new("agent2"), Path: &h.repoDir, Branch: new("local/branch"), BaseBranch: new("local/base"),
			Notify: []string{"needs_local_review"}, NotifyChannels: []string{"local"},
		},
	})
	require.NoError(t, err)
	assert.NoFileExists(t, path)
	assert.Empty(t, got.Source)
	assert.Equal(t, "open", got.Status)
	assert.Empty(t, got.Stage)
	assert.Equal(t, "two-stage", got.Pipeline)
	assert.True(t, got.AgentOverride)
	assert.Equal(t, "agent2", got.Agent)
	assert.Equal(t, h.repoDir, got.Path)
	assert.Equal(t, "local/branch", got.Branch)
	assert.Equal(t, "local/base", got.BaseBranch)
	assert.Equal(t, []string{"needs_local_review"}, got.Notify)
	assert.Equal(t, []string{"local"}, got.NotifyChannels)
	assert.Equal(t, []string{"missing-dep"}, got.Blockers)
	assert.Equal(t, &web.RunPreview{Stages: []string{"step1", "step2"}, Agent: "agent2", SavedAgent: "agent2", Branch: "local/branch", Repo: h.repoDir}, got.RunPreview)
	fresh, err := d.GetTicket(reviewed.ID)
	require.NoError(t, err)
	assert.Equal(t, got.RunPreview, fresh.RunPreview)
	assert.Equal(t, got.Blockers, fresh.Blockers)

	stored := h.readTask(reviewed.ID + ".md")
	assert.Equal(t, ticket.StatusOpen, stored.Status)
	assert.Empty(t, stored.Stage)
	assert.Nil(t, stored.GraphState)
	assert.Empty(t, stored.ScheduledAt)
	assert.Nil(t, stored.StartedAt)
	assert.Zero(t, stored.Attempt)
	assert.Equal(t, got.Pipeline, stored.Pipeline)
	assert.Equal(t, got.Agent, stored.Agent)
	assert.Equal(t, got.Path, stored.Path)
	assert.Equal(t, got.Branch, stored.Branch)
	assert.Equal(t, got.BaseBranch, stored.BaseBranch)
	assert.Equal(t, got.Notify, stored.Notify.Statuses)
	assert.Equal(t, got.NotifyChannels, stored.NotifyChannels)
	require.Len(t, stored.History, 1)
	assert.Equal(t, "source run", stored.History[0].Summary)
	assert.True(t, stored.IsImportedHistory(0))
	assert.Empty(t, d.queuedIDs())
}

func TestSecondaryClaimWorkflowDrafts(t *testing.T) {
	for _, tc := range []struct {
		name, wantPipeline, previewErr, runErr string
		editPipeline                           *string
		stages                                 []string
	}{
		{name: "graph requires new input", editPipeline: new("local-graph"), wantPipeline: "local-graph", stages: []string{"local-entry"}, runErr: `requires input "scope"`},
		{name: "none clears pipeline", editPipeline: new("none"), stages: []string{}},
		{name: "empty clears pipeline", editPipeline: new(""), stages: []string{}},
		{name: "stored missing workflow", wantPipeline: "source-workflow", stages: []string{}, previewErr: `unknown pipeline "source-workflow"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.Pipelines["local-graph"] = config.PipelineDefinition{
				Graph: &config.WorkflowGraph{Version: 2, Entry: "local-entry", Nodes: []config.WorkflowNode{
					{ID: "local-entry", Type: "agent", Agent: "agent1", Stage: "step1"},
					{ID: "finish", Type: "end", Status: "done"},
				}, Edges: []config.WorkflowEdge{
					{From: config.WorkflowPort{Node: "local-entry", Port: "complete"}, To: "finish"},
					{From: config.WorkflowPort{Node: "local-entry", Port: "failed"}, To: "finish"},
				}},
				Inputs: []config.InputDefinition{{ID: "scope", Label: "Scope", Type: config.InputText, Required: true}},
			}
			h.cfg.Notifications.DefaultStatuses = []string{"paused"}
			d, source, _, reviewed := startClaimSettingsFixture(t, h, sourceWorkflowFields+fmt.Sprintf("path: %q\nnotify: [done]\nnotify_channels: [old-channel]\n", h.repoDir))
			got, err := d.ClaimSecondaryTicket(source, reviewed.ID, web.SecondaryClaimRequest{Revision: reviewed.Revision, Settings: ticket.TransferSettings{
				Pipeline: tc.editPipeline, Agent: new(""), Notify: []string{}, NotifyChannels: []string{},
			}})
			require.NoError(t, err)
			assert.Equal(t, "open", got.Status)
			assert.Equal(t, tc.wantPipeline, got.Pipeline)
			assert.False(t, got.AgentOverride)
			require.NotNil(t, got.RunPreview)
			assert.Equal(t, tc.stages, got.RunPreview.Stages)
			if tc.previewErr != "" {
				assert.Contains(t, got.RunPreview.Error, tc.previewErr)
			} else {
				assert.Empty(t, got.RunPreview.Error)
				assert.Equal(t, "agent1", got.RunPreview.Agent)
			}
			if tc.runErr != "" {
				require.ErrorContains(t, d.RunTicket(reviewed.ID), tc.runErr)
			}
			stored := h.readTask(reviewed.ID + ".md")
			assert.Equal(t, ticket.StatusOpen, stored.Status)
			assert.Equal(t, tc.wantPipeline, stored.Pipeline)
			assert.Empty(t, stored.Agent)
			assert.Equal(t, []string{}, stored.Notify.Statuses)
			assert.Nil(t, stored.NotifyChannels)
			assert.Empty(t, d.queuedIDs())
		})
	}
}

func TestSecondaryClaimWithSettingsRefusals(t *testing.T) {
	const linkedPR = `path: /pr/repo
branch: pr-head
base_branch: main
inputs:
  pull_request: {url: 'https://github.com/example/repo/pull/42', repo: example/repo, number: 42, branch: pr-head, base: main}
`
	const linkedBranch = `path: /branch/repo
branch: work
base_branch: main
inputs:
  target: {type: git_branch, project: repo, branch: work, source: local, base: main}
`
	for _, tc := range []struct {
		name, fields, message string
		settings              ticket.TransferSettings
		wantErr               error
		stale                 bool
	}{
		{name: "unknown workflow", settings: ticket.TransferSettings{Pipeline: new("source-only")}, wantErr: web.ErrUnknownPipeline, message: `"source-only"`},
		{name: "unknown agent", settings: ticket.TransferSettings{Agent: new("source-only")}, wantErr: web.ErrUnknownAgent, message: `"source-only"`},
		{name: "unknown notify status", settings: ticket.TransferSettings{Notify: []string{"source-only"}}, wantErr: web.ErrInvalidNotify, message: `no ticket ever reaches status "source-only"`},
		{name: "unknown notify channel", settings: ticket.TransferSettings{NotifyChannels: []string{"source-only"}}, wantErr: web.ErrInvalidNotify, message: `no channel named "source-only"`},
		{name: "epic", fields: "kind: epic\n", settings: ticket.TransferSettings{Path: new("/new-path")}, wantErr: web.ErrInvalidState, message: "while moving an epic"},
		{name: "pull request path", fields: linkedPR, settings: ticket.TransferSettings{Path: new("/new-path")}, wantErr: web.ErrInvalidState, message: "follow the pull request"},
		{name: "pull request branch", fields: linkedPR, settings: ticket.TransferSettings{Branch: new("new-branch")}, wantErr: web.ErrInvalidState, message: "follow the pull request"},
		{name: "pull request base", fields: linkedPR, settings: ticket.TransferSettings{BaseBranch: new("")}, wantErr: web.ErrInvalidState, message: "follow the pull request"},
		{name: "branch input path", fields: linkedBranch, settings: ticket.TransferSettings{Path: new("/new-path")}, wantErr: web.ErrInvalidState, message: "or branch input"},
		{name: "branch input branch", fields: linkedBranch, settings: ticket.TransferSettings{Branch: new("other")}, wantErr: web.ErrInvalidState, message: "or branch input"},
		{name: "branch input base", fields: linkedBranch, settings: ticket.TransferSettings{BaseBranch: new("release")}, wantErr: web.ErrInvalidState, message: "or branch input"},
		{name: "stale revision", stale: true, settings: ticket.TransferSettings{Pipeline: new("one-stage")}, wantErr: web.ErrInvalidState, message: "revision changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			d, source, path, reviewed := startClaimSettingsFixture(t, h, tc.fields)
			if tc.stale {
				_, err := d.UpdateSecondaryTicket(source, reviewed.ID, web.UpdateTicketRequest{Description: new("# Changed after review")})
				require.NoError(t, err)
			}
			before := coordinationBytes(t, path)
			_, err := d.ClaimSecondaryTicket(source, reviewed.ID, web.SecondaryClaimRequest{Revision: reviewed.Revision, Settings: tc.settings})
			require.ErrorIs(t, err, tc.wantErr)
			require.ErrorContains(t, err, tc.message)
			assert.Equal(t, before, coordinationBytes(t, path))
			assert.NoFileExists(t, filepath.Join(h.tasksDir, reviewed.ID+".md"))
			assert.NoDirExists(t, filepath.Join(h.tasksDir, ".kontora-transfers"))
		})
	}
}
