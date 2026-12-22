package cli

import "github.com/worksonmyai/kontora/internal/artifact"

const (
	WorkflowScenarioHelp  = "Path to JSON scenario (command condition events require node and exit_code only)"
	WorkflowTicketHelp    = "Ticket Markdown file for --scenario (uses saved execution fields, otherwise current selected fields)"
	WorkflowPreflightHelp = "Check modeled routes for rejections (command condition exits: 0 and 1)"
	PocketIDConfigHelp    = "Absolute path to a private Pocket ID credentials YAML file (overrides pocket_id)"
)

// Commands is the CLI's command table: the one description of every verb
// and the flags it takes. Both the usage text and the shell completions
// are generated from it, so a new command cannot appear in one and be missing
// from the other.
var Commands = []Command{
	{Name: "ls", Group: "Tickets", Desc: "List tickets (TUI on TTY, static table otherwise)", Config: true, Store: true, Remote: true, Flags: []Flag{
		{Name: "closed", Desc: "Show done/cancelled/closed tickets"},
		{Name: "archived", Desc: "Show archived tickets"},
		{Name: "static", Desc: "Print static table instead of interactive TUI"},
		{Name: "tui", Desc: "Open the interactive board, including in remote mode (requires a terminal and no filters)"},
		{Name: "status", Desc: "Only show tickets in this status", Value: "text"},
		{Name: "project", Desc: "Only show tickets for this configured project", Value: "project"},
		{Name: "path", Desc: "Only show tickets for this repository path", Value: "path"},
		{Name: "ready", Desc: "Only show todo tickets whose dependencies are all closed"},
		{Name: "blocked", Desc: "Only show todo tickets waiting on a dependency"},
		{Name: "attention", Desc: "Show tickets in human_review or with a live question (requires daemon)"},
		{Name: "field", Desc: "Match INSTANCE/NAME=VALUE (repeat a key for alternatives; requires daemon)", Value: "text"},
		{Name: "has-field", Desc: "Require a present INSTANCE/NAME (repeatable; requires daemon)", Value: "text"},
		{Name: "missing-field", Desc: "Require an absent INSTANCE/NAME (repeatable; requires daemon)", Value: "text"},
		{Name: "show-field", Desc: "Display INSTANCE/NAME (repeatable; requires daemon)", Value: "text"},
		{Name: "sort-field", Desc: "Order by INSTANCE/NAME[:asc|:desc], missing last (requires daemon)", Value: "text"},
		{Name: "limit", Desc: "Print at most N tickets", Value: "text"},
		{Name: "json", Desc: "Print JSON instead of a table"},
	}},
	{Name: "search", Group: "Tickets", Desc: "Search tickets by regex across frontmatter and body", Config: true, Store: true, Args: "QUERY", Flags: []Flag{
		{Name: "i", Desc: "Case-insensitive match (default is smart-case)"},
		{Name: "s", Desc: "Case-sensitive match"},
		{Name: "F", Desc: "Treat the query as a literal string, not a regex"},
		{Name: "l", Desc: "Print matching ticket IDs only"},
		{Name: "m", Desc: "Max matching lines per ticket, 0 for all", Value: "text"},
		{Name: "body", Desc: "Search the markdown body only, not the frontmatter"},
		{Name: "json", Desc: "Print results as JSON"},
		{Name: "status", Desc: "Only search tickets with this status", Value: "text"},
		{Name: "project", Desc: "Only search tickets for this configured project", Value: "project"},
		{Name: "path", Desc: "Only search tickets for this repository path", Value: "path"},
		{Name: "pipeline", Desc: "Only search tickets for this pipeline", Value: "pipeline"},
		{Name: "agent", Desc: "Only search tickets for this agent", Value: "agent"},
	}},
	{Name: "new", Group: "Tickets", Desc: "Create a ticket", Config: true, Store: true, Remote: true, Args: "TITLE", Flags: []Flag{
		{Name: "template", Desc: "Create from this template through the daemon, without a title", Value: "text"},
		{Name: "input", Desc: "Template input as ID=VALUE (repeatable)", Value: "text"},
		{Name: "input-file", Desc: "Template text input from a local file as ID=PATH (repeatable)", Value: "text"},
		{Name: "file", Desc: "Attach a local file to a template file input as ID=PATH (repeatable)", Value: "text"},
		{Name: "path", Desc: "Repository path", Value: "path"},
		{Name: "pipeline", Desc: "Pipeline name, or \"none\"", Value: "pipeline"},
		{Name: "agent", Desc: "Agent name, or \"none\"", Value: "agent"},
		{Name: "notify", Desc: "Comma-separated notification statuses (omit for project/global defaults; \"\" or \"none\" stores persistent Off as notify: [])", Value: "text"},
		{Name: "notify-channels", Desc: "Comma-separated notification channels, or \"none\" to disable delivery", Value: "text"},
		{Name: "branch", Desc: "Work branch name", Value: "text"},
		{Name: "base-branch", Desc: "Branch the work branch starts from", Value: "text"},
		{Name: "status", Desc: "Initial status", Value: "text", Choices: []string{"open", "todo"}},
		{Name: "kind", Desc: "Ticket kind", Value: "text", Choices: []string{"epic"}},
		{Name: "parent", Desc: "Epic to file this ticket under", Value: "ticket"},
		{Name: "at", Desc: "Schedule pickup for an RFC 3339 instant", Value: "text"},
		{Name: "after", Desc: "Schedule pickup this long from now, e.g. 24h", Value: "text"},
		{Name: "description-file", Desc: "Read the description from a file ('-' for stdin)", Value: "path"},
		{Name: "field", Desc: "Set INSTANCE/NAME=VALUE before pickup (repeatable; requires daemon)", Value: "text"},
		{Name: "quiet", Desc: "Print only the new ticket ID"},
	}},
	{Name: "view", Group: "Tickets", Desc: "Print ticket details", Config: true, Store: true, Remote: true, TicketID: true, Flags: []Flag{
		{Name: "fields", Desc: "Print only typed fields and revisions (requires daemon)"},
		{Name: "body", Desc: "Print only the ticket body"},
		{Name: "notes", Desc: "Print the Notes section and all later sections"},
		{Name: "last", Desc: "Print the last N notes and all later sections", Value: "text"},
		{Name: "json", Desc: "Print ticket details as JSON"},
	}},
	{Name: "edit", Group: "Tickets", Desc: "Open a ticket in $EDITOR", Config: true, Store: true, TicketID: true},
	{Name: "update", Group: "Tickets", Desc: "Update ticket body/frontmatter fields", Config: true, Store: true, Remote: true, TicketID: true, Flags: []Flag{
		{Name: "field", Desc: "Set INSTANCE/NAME=VALUE in a fields-only patch (repeatable; requires daemon)", Value: "text"},
		{Name: "unset-field", Desc: "Clear INSTANCE/NAME in a fields-only patch (repeatable; requires daemon)", Value: "text"},
		{Name: "expected-field-revision", Desc: "Require field_revision from view --fields with --expected-schema-revision", Value: "text"},
		{Name: "expected-schema-revision", Desc: "Require schema_revision from view --fields with --expected-field-revision", Value: "text"},
		{Name: "body-file", Desc: "Read the full ticket body from a file ('-' for stdin)", Value: "path"},
		{Name: "description-file", Desc: "Read the title and description from a file without replacing notes ('-' for stdin)", Value: "path"},
		{Name: "expected-body-hash", Desc: "Require the SHA-256 body_hash from ticket detail before replacing the body", Value: "text"},
		{Name: "pipeline", Desc: "Set pipeline (\"\" or \"none\" clears it)", Value: "pipeline"},
		{Name: "path", Desc: "Set repository path", Value: "path"},
		{Name: "agent", Desc: "Set agent override (\"\" or \"none\" clears it)", Value: "agent"},
		{Name: "branch", Desc: "Set branch (\"\" clears it)", Value: "text"},
		{Name: "base-branch", Desc: "Set base branch (\"\" clears it)", Value: "text"},
		{Name: "notify", Desc: "Set comma-separated notification statuses (\"\" or \"none\" stores persistent Off as notify: [])", Value: "text"},
		{Name: "notify-channels", Desc: "Set comma-separated notification channels (\"\" clears it, \"none\" disables delivery)", Value: "text"},
	}},
	{Name: "delete", Group: "Tickets", Desc: "Delete a ticket file", Config: true, Store: true, Remote: true, TicketID: true, Flags: []Flag{
		{Name: "f", Desc: "Confirm deletion (required)"},
		{Name: "yes", Desc: "Confirm deletion (required)"},
	}},
	{Name: "init", Group: "Tickets", Desc: "Set up a ticket for daemon processing", Config: true, Store: true, Remote: true, TicketID: true, Flags: []Flag{
		{Name: "pipeline", Desc: "Pipeline name, or \"none\" (required in remote mode)", Value: "pipeline"},
		{Name: "path", Desc: "Repository path on the daemon host (required in remote mode)", Value: "path"},
		{Name: "agent", Desc: "Agent name, or \"none\"", Value: "agent"},
		{Name: "stage", Desc: "Starting pipeline stage (local mode only)", Value: "stage"},
		{Name: "status", Desc: "Initial status", Value: "text", Choices: []string{"open", "todo"}},
	}},
	{Name: "run", Group: "Running work", Desc: "Enqueue a ticket for processing", Config: true, Store: true, Remote: true, TicketID: true},
	{Name: "schedule", Group: "Running work", Desc: "Set or clear a ticket's future pickup time", Config: true, Store: true, Remote: true, TicketID: true, Flags: []Flag{
		{Name: "at", Desc: "Pickup time as an RFC 3339 instant", Value: "text"},
		{Name: "after", Desc: "Pickup time this long from now, e.g. 24h", Value: "text"},
		{Name: "clear", Desc: "Remove the schedule and leave the ticket open"},
	}},
	{Name: "done", Group: "Running work", Desc: "Mark a ticket as done", Config: true, Store: true, Remote: true, TicketID: true},
	{Name: "move", Group: "Running work", Desc: "Move a ticket to any status, including custom ones", Config: true, Store: true, Remote: true, TicketID: true, Args: "STATUS"},
	{Name: "note", Group: "Tickets", Desc: "Append a note to a ticket", Config: true, Store: true, Remote: true, TicketID: true, Args: "[TEXT]", Flags: []Flag{
		{Name: "author", Desc: "Name to sign the note with", Value: "text"},
		{Name: "reply-to", Desc: "ID of the note this replies to", Value: "text"},
	}},
	{Name: "summary", Group: "Tickets", Desc: "Set a ticket's summary", Config: true, Store: true, Remote: true, TicketID: true, Args: "[TEXT]"},
	{Name: "pause", Group: "Running work", Desc: "Pause a running ticket", Config: true, Store: true, Remote: true, TicketID: true},
	{Name: "retry", Group: "Running work", Desc: "Re-queue a paused ticket", Config: true, Store: true, Remote: true, TicketID: true},
	{Name: "workflow-restart", Group: "Running work", Desc: "Restart a graph workflow at its entry or a selected node (requires daemon)", Config: true, Remote: true, TicketID: true, Flags: []Flag{
		{Name: "from", Desc: "Start the new execution at this node; refuses end nodes and conditions", Value: "text"},
		{Name: "preview", Desc: "Print the restart plan without applying it (requires --from)"},
	}},
	{Name: "release", Group: "Running work", Desc: "Release a human or plugin wait, or record deployment evidence (requires daemon)", Config: true, Remote: true, Args: "[TICKET_ID]", Flags: []Flag{
		{Name: "execution-id", Desc: "Inspected workflow execution ID", Value: "text"},
		{Name: "wait-id", Desc: "Inspected wait ID", Value: "text"},
		{Name: "revision", Desc: "Inspected workflow revision", Value: "text"},
		{Name: "request-id", Desc: "Unique per manual release on this board. Reuse only for an identical retry.", Value: "text"},
		{Name: "reason", Desc: "Manual release reason", Value: "text"},
		{Name: "port", Desc: "Outgoing graph port. Required for plugin waits; omit for human and deployment releases.", Value: "text"},
		{Name: "repo", Desc: "Local repository path for deployment evidence", Value: "path"},
		{Name: "environment", Desc: "Deployment environment", Value: "text"},
		{Name: "rev", Desc: "Full deployed commit ID", Value: "text"},
		{Name: "event-id", Desc: "Unique deployment event ID", Value: "text"},
	}},
	{Name: "skip", Group: "Running work", Desc: "Skip a stage or graph node (graphs require the daemon)", Config: true, Store: true, Remote: true, TicketID: true},
	{Name: "set-stage", Group: "Running work", Desc: "Select a stage or executable graph node (graphs require the daemon)", Config: true, Store: true, Remote: true, TicketID: true, Args: "STAGE_OR_NODE"},
	{Name: "cancel", Group: "Running work", Desc: "Cancel a ticket", Config: true, Store: true, Remote: true, TicketID: true},
	{Name: "dep", Group: "Tickets", Desc: "Make a ticket wait on another one", Config: true, Store: true, Remote: true, TicketID: true, Args: "DEPENDENCY_ID"},
	{Name: "undep", Group: "Tickets", Desc: "Drop a dependency from a ticket", Config: true, Store: true, Remote: true, TicketID: true, Args: "DEPENDENCY_ID"},
	{Name: "link", Group: "Tickets", Desc: "Relate a ticket to one or more others", Config: true, Store: true, Remote: true, TicketID: true, Args: "TICKET_ID..."},
	{Name: "unlink", Group: "Tickets", Desc: "Remove a relation between tickets", Config: true, Store: true, Remote: true, TicketID: true, Args: "TICKET_ID..."},
	{Name: "ticket", Group: "Tickets", Desc: "Read and manage tickets by source through the daemon", Args: "COMMAND", Subcommands: ticketCommands()},
	{Name: "template", Group: "Tickets", Desc: "List, inspect and preview ticket templates through the daemon", Args: "COMMAND", Subcommands: templateCommands()},
	{Name: "archive", Group: "Tickets", Desc: "Archive old done/cancelled tickets", Config: true, Store: true, Flags: []Flag{
		{Name: "days", Desc: "Required: age threshold in days", Value: "text"},
		{Name: "dry-run", Desc: "List what would be archived, write nothing"},
		{Name: "path", Desc: "Only archive tickets for this repository path", Value: "path"},
		{Name: "project", Desc: "Only archive tickets for this configured project", Value: "project"},
		{Name: "status", Desc: "Only archive tickets with this status", Value: "text", Choices: []string{"done", "cancelled", "closed"}},
		{Name: "yes", Short: "y", Desc: "Skip the confirmation prompt"},
	}},
	{Name: "logs", Group: "Inspecting a run", Desc: "Show agent logs for a ticket", Config: true, Store: true, Remote: true, TicketID: true, Flags: []Flag{
		{Name: "stage", Desc: "Show only this stage's log", Value: "stage"},
		{Name: "run", Desc: "Show this zero-based run's retained log (requires --stage and a daemon)", Value: "text"},
	}},
	{Name: "activity", Group: "Inspecting a run", Desc: "Show a stage run's transcript", Config: true, Remote: true, TicketID: true, Flags: []Flag{
		{Name: "stage", Desc: "Stage to show (omit for the newest log or ticket history)", Value: "stage"},
		{Name: "run", Desc: "Zero-based run number (requires --stage; named stages default to run 0)", Value: "text"},
		{Name: "json", Desc: "Print the daemon response as JSON without a pager"},
	}},
	{Name: "sessions", Group: "Inspecting a run", Desc: "Print the file paths behind a ticket's runs", Config: true, Store: true, TicketID: true, Flags: []Flag{
		{Name: "stage", Desc: "Only this stage", Value: "stage"},
		{Name: "run", Desc: "Only this run number within the stage", Value: "text"},
		{Name: "logs", Desc: "Print the stage log paths instead of the session files"},
		{Name: "events", Desc: "Print the activity sidecar paths instead of the session files"},
		{Name: "all", Desc: "Print every file of every run"},
	}},
	{Name: "changes", Group: "Inspecting a run", Desc: "Show a ticket's commits and changed files", Config: true, Remote: true, TicketID: true},
	{Name: "stats", Group: "Inspecting a run", Desc: "Show throughput and cycle-time figures", Config: true, Remote: true, Flags: []Flag{
		{Name: "range", Desc: "Window to report on", Value: "text", Choices: []string{"1d", "1w", "30d", "90d", "all"}},
		{Name: "project", Desc: "Only count tickets for this configured project", Value: "project"},
		{Name: "pipeline", Desc: "Only count tickets for this pipeline", Value: "pipeline"},
		{Name: "json", Desc: "Print the daemon response as JSON"},
	}},
	{Name: "estimate-compaction", Group: "Other", Desc: "Estimate token savings from checkpoint compaction", Config: true, Flags: []Flag{
		{Name: "logs-dir", Desc: "Path to logs directory (overrides config logs_dir)", Value: "path"},
		{Name: "stage", Desc: "Pipeline stage to analyze", Value: "stage"},
		{Name: "thresholds", Desc: "Comma-separated token thresholds", Value: "text"},
		{Name: "top", Desc: "Number of top sessions to show", Value: "text"},
	}},
	{Name: "publish-review", Group: "Other", Desc: "Stage local review paths for the current launch", Flags: []Flag{
		{Name: "markdown", Desc: "Worktree-relative Markdown report (required)", Value: "path"},
		{Name: "image", Desc: "Worktree-relative PNG (repeat up to four times)", Value: "path"},
		{Name: "repo", Desc: "Repository owner/repo (requires --pr)", Value: "text"},
		{Name: "pr", Desc: "Positive pull request number (requires --repo)", Value: "number"},
	}},
	{Name: "result", Group: "Other", Desc: "Report a terminal stage result for the current invocation", TicketID: true, Flags: []Flag{
		{Name: "input-file", Desc: "Absolute path to result JSON (default: stdin)", Value: "path"},
		{Name: "verdict", Desc: "Declared workflow verdict (result version 2 or 3)", Value: "text"},
	}},
	{Name: "supervisor", Group: "Other", Desc: "Run an epic supervisor turn's scoped child operation", Flags: []Flag{
		{Name: "request-id", Desc: "Unique request ID; reuse only to repeat an uncertain request", Value: "text"},
		{Name: "title", Desc: "Child or pull request title", Value: "text"},
		{Name: "body-file", Desc: "File holding the child or pull request body", Value: "path"},
		{Name: "base", Desc: "Base branch for a new child", Value: "text"},
		{Name: "dep", Desc: "Dependency on another child (repeatable)", Value: "text"},
		{Name: "commit", Desc: "Integrated commit for a takeover", Value: "text"},
		{Name: "note", Desc: "Takeover note", Value: "text"},
	}},
	{Name: "resource", Group: "Running work", Desc: "Run a local command in a named pool of slots", Args: "NAME -- COMMAND [ARG ...]", Flags: []Flag{
		{Name: "slots", Desc: "Pool size (1 to 64, default 1)", Value: "text"},
		{Name: "timeout", Desc: "How long to wait for a slot (default 15m; 0 tries once)", Value: "text"},
	}},
	{Name: "wait", Group: "Other", Desc: "Request durable suspension of the current invocation", Flags: []Flag{
		{Name: "check", Desc: "Condition command (specify once; exclusive with --until)", Value: "text"},
		{Name: "poll", Desc: "Positive Go polling duration (required with --check)", Value: "text"},
		{Name: "deadline", Desc: "Absolute RFC 3339 deadline (required with --check)", Value: "text"},
		{Name: "until", Desc: "Absolute RFC 3339 timer time (exclusive with --check)", Value: "text"},
		{Name: "next", Desc: "Continuation instructions (required)", Value: "text"},
		{Name: "summary", Desc: "Wait summary (default: concise timer/check summary)", Value: "text"},
	}},
	{Name: "phase-complete", Group: "Other", Desc: "Signal a phase boundary from inside a checkpointing run", TicketID: true, Flags: []Flag{
		{Name: "completed", Desc: "The phase that just finished", Value: "text"},
		{Name: "next", Desc: "The phase to begin next", Value: "text"},
	}},
	{Name: "review", Group: "Running work", Desc: "Open a ticket's diff in Plannotator on the daemon host", Config: true, Remote: true, TicketID: true},
	{Name: "annotate", Group: "Running work", Desc: "Open a ticket's markdown in Plannotator on the daemon host", Config: true, Remote: true, TicketID: true},
	{Name: "automation", Group: "Running work", Desc: "Manage and inspect agent automations", Subcommands: automationCommands()},
	{Name: "artifact", Group: "Running work", Desc: "Author offline HTML and React pages locally", Args: "COMMAND", Subcommands: artifactCommands()},
	{Name: "attach", Group: "Running work", Desc: "Attach to a running ticket or automation", Config: true, Store: true, Remote: true, TicketID: true, Flags: []Flag{
		{Name: "rw", Desc: "Attach in read-write mode"},
		{Name: "operator-token", Desc: "Operator credential (defaults to KONTORA_OPERATOR_TOKEN)", Value: "text"},
	}},
	{Name: "start", Group: "Getting started", Desc: "Start the daemon", Config: true, Store: true, Flags: []Flag{
		{Name: "address", Desc: "Web server listen address", Value: "text"},
		{Name: "port", Desc: "Web server port", Value: "text"},
		{Name: "pocket-id-config", Desc: PocketIDConfigHelp, Value: "path"},
	}},
	{Name: "setup", Group: "Getting started", Desc: "Create the config, or brief a coding agent with --agent", Config: true, Flags: []Flag{
		{Name: "agent", Desc: "Print setup instructions for a coding agent"},
		{Name: "recipe", Desc: SetupRecipeHelp, Value: "name"},
	}},
	{Name: "workflow-simulate", Group: "Getting started", Desc: "Check graph routes offline. Choose --recipe or --config with --pipeline, then --preflight or --scenario.", Config: true, Flags: []Flag{
		{Name: "recipe", Desc: "Built-in graph recipe name", Value: "name", Choices: []string{graphRecipeName}},
		{Name: "pipeline", Desc: "Graph pipeline name in the explicit config", Value: "pipeline"},
		{Name: "scenario", Desc: WorkflowScenarioHelp, Value: "path"},
		{Name: "ticket", Desc: WorkflowTicketHelp, Value: "path"},
		{Name: "preflight", Desc: WorkflowPreflightHelp},
	}},
	{Name: "doctor", Group: "Getting started", Desc: "Validate prerequisites and configuration", Config: true, Flags: []Flag{
		{Name: "run-plugin-doctor", Desc: "Run trusted plugin doctor callbacks with host access"},
	}},
	{Name: "config", Group: "Other", Desc: "Show effective configuration", Config: true, Remote: true, Subcommands: []Command{
		{Name: "edit", Desc: "Edit configuration", Config: true, Remote: true},
		{Name: "get", Desc: "Read one running setting", Args: "KEY", Config: true, Remote: true},
	}},
	{Name: "plugin", Group: "Other", Desc: "Develop Lua packages locally or inspect and run plugins on a daemon", Args: "COMMAND", Subcommands: []Command{
		{Name: "list", Desc: "Show live plugin status and unconfigured bundled plugins", Config: true, Remote: true},
		{Name: "catalog", Desc: "Print the daemon's applied commands, views and settings as JSON", Config: true, Remote: true, Flags: []Flag{
			{Name: "ticket", Desc: "Include the revision of this exact primary ticket", Value: "id"},
		}},
		{Name: "run", Desc: "Run a daemon command and print the result as JSON. Use plugin catalog to inspect arguments and effects.", Args: "PLUGIN/COMMAND", Config: true, Remote: true, Flags: []Flag{
			{Name: "ticket", Desc: "Exact primary ticket ID for a ticket command", Value: "id"},
			{Name: "args", Desc: "Command arguments as a JSON object", Value: "json"},
			{Name: "confirm", Desc: "Accept the command's confirmation prompt"},
			{Name: "revision", Desc: "Require this inspected catalog revision", Value: "text"},
			{Name: "target-revision", Desc: "Require this inspected ticket revision", Value: "text"},
			{Name: "request-id", Desc: "Request ID (generated if omitted). Reuse only for the same request.", Value: "id"},
		}},
		{Name: "request", Desc: "Print a saved command result as JSON without running the command again", Args: "REQUEST_ID", Config: true, Remote: true},
		{Name: "jobs", Desc: "List retained plugin jobs on the owning daemon as JSON", Config: true, Remote: true},
		{Name: "job", Desc: "Print job progress and result as JSON", Args: "JOB_ID", Config: true, Remote: true},
		{Name: "cancel-job", Desc: "Cancel a plugin job and print its status as JSON", Args: "JOB_ID", Config: true, Remote: true},
		{Name: "deliveries", Desc: "Print durable delivery status, stored identities, failures and resolutions as JSON", Config: true, Remote: true},
		{Name: "redeliver", Desc: "Requeue one exhausted event for the same subscription. This can repeat external effects.", Args: "PLUGIN/SUBSCRIPTION EVENT_ID", Config: true, Remote: true},
		{Name: "resolve-delivery", Desc: "Cancel one quarantined delivery without replay after checking the ticket and any external effects.", Args: "PLUGIN/SUBSCRIPTION EVENT_ID --identity ID --confirm", Config: true, Remote: true, Flags: []Flag{
			{Name: "identity", Desc: "Stored subscription identity from plugin deliveries", Value: "id"},
			{Name: "confirm", Desc: "Confirm you reconciled the ticket and any external effects"},
		}},
		{Name: "inspect", Desc: "Show applied versions, grants, callback and delivery counters as JSON", Args: "[NAME]", Config: true, Remote: true},
		{Name: "history", Desc: "Print recent attempts for a plugin as JSON, newest first", Args: "NAME", Config: true, Remote: true, Flags: pluginHistoryFlags()},
		{Name: "failures", Desc: "Print recent failed plugin attempts as JSON, newest first", Config: true, Remote: true, Flags: pluginHistoryFlags()},
		{Name: "trace", Desc: "Print one retained plugin attempt with timings and host operations as JSON", Args: "TRACE_ID", Config: true, Remote: true},
		{Name: "explain", Desc: "Print saved workflow state, current wait probes and historical attempts as JSON", Args: "--ticket ID", Config: true, Remote: true, Flags: []Flag{
			{Name: "ticket", Desc: "Required: exact primary ticket ID", Value: "id"},
		}},
		{Name: "logs", Desc: "Show recent host diagnostics for a configured plugin", Args: "NAME", Config: true, Remote: true},
		{Name: "permissions", Desc: "Compare requested permissions with applied grants", Args: "NAME", Config: true, Remote: true},
		{Name: "schema", Desc: "Print the Lua API 2 schema, host signatures and permissions. Add a package to include its fields.", Args: "[NAME|PATH]", Config: true, Flags: []Flag{{Name: "lua", Desc: "Generate Lua language server definitions"}}},
		{Name: "test", Desc: "Run a version 2 JSON fixture offline. Without FILE, run all tests/**/*.json in the package.", Args: "PACKAGE [FILE]"},
		{Name: "dev", Args: "DIR", Desc: "Preview a local package on loopback with disposable fixture data."},
		{Name: "state", Args: "inspect DIR | migrate DIR --from N --to N [--changes FILE]", Desc: "Inspect or migrate local state outside remote mode. Stop the daemon before migration.", Flags: []Flag{
			{Name: "from", Value: "version", Desc: "Expected current state version (0 for unversioned data)"},
			{Name: "to", Value: "version", Desc: "New state version"},
			{Name: "changes", Value: "file", Desc: "JSON array of state changes"},
		}},
		{Name: "lint", Args: "PACKAGE", Desc: "Validate a local API 2 package without loading board configuration or running callbacks."},
		{Name: "diff", Args: "OLD NEW", Desc: "Compare two local API 2 packages. Fail on potentially incompatible declarations."},
		{Name: "describe", Desc: "Load a local descriptor without calling handlers. Use package:PATH for a single API 2 file.", Args: "NAME|PATH", Config: true},
		{Name: "check", Desc: "Check a Lua script or package (use package:PATH for a single-file package)", Args: "PATH"},
		{Name: "installed", Desc: "Inspect the local store and saved references without executing Lua", Config: true, Flags: []Flag{{Name: "plugins-dir", Value: "directory", Desc: "Absolute plugin store path"}, {Name: "json", Desc: "Print JSON"}}},
		{Name: "dependencies", Args: "NAME", Desc: "Show saved bindings, packaged libraries and consumers", Config: true, Flags: []Flag{{Name: "json", Desc: "Print JSON"}}},
		{Name: "app", Args: "INSTANCE --config FILE --prefix PREFIX --project PROJECT --agent AGENT", Desc: "Preview definitions from a pinned API 2 package. Stop the daemon before applying the reviewed digest.", Config: true, Flags: []Flag{
			{Name: "prefix", Value: "text", Desc: "Local name prefix (required)"},
			{Name: "project", Value: "project", Desc: "Configured project (required)"},
			{Name: "agent", Value: "agent", Desc: "Configured agent (required)"},
			{Name: "automations", Desc: "Include automations, disabled for automatic starts"},
			{Name: "apply", Value: "digest", Desc: "Apply the reviewed preview digest after backing up the config"},
		}},
		{Name: "disable", Args: "NAME", Desc: "Preview removal from the first supplied config. Repeat --config for other consumers", Config: true, Flags: []Flag{{Name: "apply", Desc: "Back up and remove the instance"}}},
		{Name: "uninstall", Args: "DIGEST", Desc: "Preview archive removal. Supply every config sharing the offline store", Config: true, Flags: []Flag{{Name: "plugins-dir", Value: "directory", Desc: "Absolute plugin store path"}, {Name: "apply", Desc: "Remove after backup"}, {Name: "exclusive", Desc: "Confirm exclusive maintenance"}, {Name: "backup", Value: "file", Desc: "New archive backup outside the store"}}},
		{Name: "export", Desc: "Export a verified package selection without settings or grants. Requires one --config and --output.", Config: true, Flags: []Flag{{Name: "output", Value: "file", Desc: "New installation manifest"}}},
		{Name: "import", Args: "FILE", Desc: "Verify and install a selection without activation", Flags: []Flag{{Name: "sha256", Value: "digest", Desc: "Trusted manifest SHA-256"}, {Name: "archives-dir", Value: "directory", Desc: "Archives named by digest"}, {Name: "plugins-dir", Value: "directory", Desc: "Fresh unwatched plugin store"}}},
		{Name: "pack", Desc: "Pack a local Lua package and print its SHA-256", Args: "PATH", Flags: []Flag{{Name: "output", Value: "file", Desc: "Write to a new file"}}},
		{Name: "verify", Desc: "Check an offline archive and print its SHA-256", Args: "ARCHIVE", Flags: []Flag{{Name: "sha256", Value: "digest", Desc: "Compare against a trusted digest"}}},
		{Name: "install", Desc: "Install a verified archive without activating it", Args: "ARCHIVE", Flags: []Flag{
			{Name: "sha256", Value: "digest", Desc: "Required SHA-256 from an independent source"},
			{Name: "plugins-dir", Value: "directory", Desc: "Daemon plugins directory"},
		}},
		{Name: "rollback", Desc: "Verify an installed version and print the package setting to restore", Args: "DIGEST", Flags: []Flag{{Name: "plugins-dir", Value: "directory", Desc: "Daemon plugins directory"}}},
		{Name: "call", Desc: "Run probe, action, deliver or doctor locally with real host access. Use --fixture for offline calls (required for event).", Args: "NAME|PATH METHOD", Config: true, Flags: []Flag{
			{Name: "fixture", Desc: "Run offline with scripted host responses", Value: "path"},
			{Name: "with", Desc: "Settings for the wait mode, action, channel, or doctor call", Value: "json"},
			{Name: "plugin-with", Desc: "Override plugin-level settings", Value: "json"},
			{Name: "input", Desc: "Probe, action, or delivery input", Value: "json"},
			{Name: "state-dir", Desc: "Directory for state (default: a temporary directory)", Value: "path"},
		}},
		{Name: "reload", Desc: "Ask the daemon to reload its config and all configured scripts", Args: "NAME", Config: true, Remote: true},
		{Name: "new", Desc: "Create an API 2 package with --package DIR --template KIND or write a legacy Lua script to PATH.", Args: "[PATH]", Flags: []Flag{
			{Name: "package", Value: "directory", Desc: "Create a package in a new directory"},
			{Name: "template", Value: "kind", Choices: PluginTemplates, Desc: "API 2 template"},
			{Name: "wait", Desc: "Write a wait plugin (default)"},
			{Name: "channel", Desc: "Write a notification channel plugin"},
			{Name: "action", Desc: "Write an action plugin"},
		}},
	}},
	{Name: "fmt", Group: "Other", Desc: "Format stream-json from stdin"},
	{Name: "skills", Group: "Other", Desc: "Show the built-in reference docs", Subcommands: []Command{{Name: "list", Desc: "List topics or sections", Args: "[TOPIC]"}, {Name: "show", Desc: "Show a topic or section", Args: "TOPIC [SECTION]"}}},
	{Name: "version", Group: "Getting started", Desc: "Print version"},
	{Name: "completion", Group: "Other", Desc: "Generate shell completions", Subcommands: []Command{{Name: "bash", Desc: "Generate bash completions"}, {Name: "fish", Desc: "Generate fish completions"}, {Name: "zsh", Desc: "Generate zsh completions"}}},
}

func pluginHistoryFlags() []Flag {
	return []Flag{
		{Name: "limit", Desc: "Page size from 1 through 100 (default 50)", Value: "text"},
		{Name: "cursor", Desc: "Continue from the previous page's next_cursor", Value: "id"},
	}
}

func ticketCommands() []Command {
	source := Flag{Name: "source", Desc: "Required: primary or an exact secondary source ID", Value: "text"}
	secondary := Flag{Name: "source", Desc: "Required: exact secondary source ID", Value: "text"}
	primary := Flag{Name: "source", Desc: "Required: primary", Value: "text", Choices: []string{"primary"}}
	children := []Command{
		{Name: "sources", Desc: "List secondary sources as JSON (the primary source ID is primary)"},
		{Name: "lookup", Desc: "Find ticket metadata in an explicit scope and print JSON", Args: "[QUERY]", Flags: []Flag{
			{Name: "scope", Desc: "Required: all or primary", Value: "text", Choices: []string{"all", "primary"}},
			{Name: "limit", Desc: "Maximum matches (1 to 40; default 20)", Value: "text"},
		}},
		{Name: "detail", Desc: "Read one ticket by exact source and ticket ID as JSON", Args: "TICKET_ID", Flags: []Flag{source}},
		{Name: "claim", Desc: "Claim a reviewed secondary ticket into primary and print JSON", Args: "TICKET_ID", RefuseOwnTicket: true, Flags: []Flag{
			secondary, {Name: "revision", Desc: "Required: revision from the reviewed ticket detail", Value: "text"},
		}},
		{Name: "archive", Desc: "Archive one closed primary ticket and print JSON", Args: "TICKET_ID", RefuseOwnTicket: true, Flags: []Flag{
			primary, {Name: "note", Desc: "Reason to record with the archive stamp", Value: "text"},
		}},
		{Name: "restore", Desc: "Restore one archived primary ticket and print JSON", Args: "TICKET_ID", RefuseOwnTicket: true, Flags: []Flag{primary}},
		{Name: "reparent", Desc: "Move a primary ticket under an epic and print JSON", Args: "TICKET_ID EPIC_ID", RefuseOwnTicket: true, Flags: []Flag{primary}},
		{Name: "unparent", Desc: "Clear a primary ticket's parent only if it matches and print JSON", Args: "TICKET_ID", RefuseOwnTicket: true, Flags: []Flag{
			primary, {Name: "expected-parent", Desc: "Required: exact epic ID from the reviewed ticket detail", Value: "text"},
		}},
	}
	for i := range children {
		// Store flags select the board to verify in local mode, not a disk fallback.
		children[i].Config = true
		children[i].Store = true
		children[i].Remote = true
	}
	return children
}

func templateCommands() []Command {
	children := []Command{
		{Name: "list", Desc: "List the daemon's ticket templates", Flags: []Flag{{Name: "json", Desc: "Print JSON"}}},
		{Name: "show", Desc: "Show a template and its inputs", Args: "TEMPLATE", Flags: []Flag{{Name: "json", Desc: "Print JSON"}}},
		{Name: "preview", Desc: "Show the ticket a template would create, without creating it", Args: "TEMPLATE", Flags: []Flag{
			{Name: "path", Desc: "Repository path on the daemon host", Value: "path"},
			{Name: "input", Desc: "Input as ID=VALUE (repeatable)", Value: "text"},
			{Name: "input-file", Desc: "Text input from a local file as ID=PATH (repeatable)", Value: "text"},
			{Name: "file", Desc: "Local file for a file input as ID=PATH; preview reads only its size and digest", Value: "text"},
			{Name: "status", Desc: "Initial status", Value: "text", Choices: []string{"open", "todo"}},
			{Name: "agent", Desc: "Agent name, or \"none\"", Value: "agent"},
			{Name: "parent", Desc: "Epic to file this ticket under", Value: "ticket"},
			{Name: "json", Desc: "Print JSON"},
		}},
	}
	for i := range children {
		// Store flags select the board to verify in local mode, not a disk fallback.
		children[i].Config = true
		children[i].Store = true
		children[i].Remote = true
	}
	return children
}

const ArtifactDirHelp = "Output directory (default: KONTORA_ARTIFACT_DIR; use a private directory outside the checkout)"

func artifactCommands() []Command {
	dir := Flag{Name: "dir", Value: "path", Desc: ArtifactDirHelp}
	build := []Flag{
		dir,
		{Name: "runtime", Value: "name", Desc: "Source runtime (default: auto; react requires a TSX default export)", Choices: []string{"auto", "html", "react"}},
		{Name: "style", Value: "name", Desc: "Catalog style (default: native)", Choices: artifact.Styles},
		{Name: "title", Value: "text", Desc: "Document title (fixed by the artifact node; default outside a workflow: Artifact)"},
	}
	return []Command{
		{Name: "list", Args: "[TEMPLATE|STYLE|library]", Desc: "List the offline catalog or show interaction checks, art direction or library examples"},
		{Name: "init", Args: "TEMPLATE", Desc: "Create editable source.html from a catalog example without overwriting existing work", Flags: []Flag{dir}},
		{Name: "build", Args: "[SOURCE]", Desc: "Compile SOURCE (default: source.html in the output directory) to page.html and print the outputs.documents entry as JSON", Flags: build},
		{Name: "check", Args: "[SOURCE]", Desc: "Recompile with the same build options and compare page.html without executing it", Flags: build[:3:3]},
		{Name: "gallery", Desc: "Generate gallery.html from the bundled examples", Flags: []Flag{dir}},
	}
}

func automationCommands() []Command {
	name := Flag{Name: "name", Desc: "Display name", Value: "text"}
	enabled := Flag{Name: "enabled", Desc: "Enable automatic runs (default false)"}
	schedule := Flag{Name: "schedule", Desc: "Numeric five-field cron or whole-minute interval", Value: "text"}
	timezone := Flag{Name: "timezone", Desc: "IANA timezone (default UTC)", Value: "text"}
	spec := []Flag{
		name,
		{Name: "prompt-file", Desc: "Prompt template file ('-' for stdin)", Value: "path"},
		{Name: "path", Desc: "Repository path on the daemon host", Value: "path"},
		{Name: "agent", Desc: "Configured agent name", Value: "agent"},
		{Name: "model", Desc: "Model override (empty clears it)", Value: "text"},
		schedule,
		timezone,
		{Name: "workspace", Desc: "Workspace mode (default worktree)", Value: "text", Choices: []string{"worktree", "repo"}},
		{Name: "overlap", Desc: "Overlap policy (default skip)", Value: "text", Choices: []string{"skip", "queue", "replace"}},
		{Name: "timeout", Desc: "Positive run timeout (default 30m)", Value: "text"},
		{Name: "bot-id", Desc: "Bot profile ID (empty detaches it)", Value: "text"},
		{Name: "unattended", Desc: "Grant board writes to future attached runs (default false)"},
		enabled,
	}
	updateSpec := append([]Flag{}, spec...)
	for i := range updateSpec {
		switch updateSpec[i].Name {
		case "enabled":
			updateSpec[i].Desc = "Enable automatic runs; omitted preserves the current value"
		case "unattended":
			updateSpec[i].Desc = "Grant board writes to future attached runs; omitted preserves the current grant"
		case "timezone":
			updateSpec[i].Desc = "IANA timezone; omitted preserves the current value"
		case "workspace":
			updateSpec[i].Desc = "worktree or repo; omitted preserves the current value"
		case "overlap":
			updateSpec[i].Desc = "skip, queue or replace; omitted preserves the current value"
		case "timeout":
			updateSpec[i].Desc = "Positive run timeout; omitted preserves the current value"
		}
	}
	requestID := Flag{Name: "request-id", Desc: "Stable request identity for retries", Value: "text"}
	key := Flag{Name: "key", Desc: "Configuration key (derived from name when omitted)", Value: "text"}
	revision := Flag{Name: "revision", Desc: "Expected positive definition revision", Value: "text"}
	run := Flag{Name: "run", Desc: "Positive run number (required)", Value: "text"}
	children := []Command{
		{Name: "ls", Desc: "List automations", Flags: []Flag{
			{Name: "state", Desc: "Scheduling state (default all)", Value: "text", Choices: []string{"all", "enabled", "paused"}},
			{Name: "query", Desc: "Case-insensitive text filter", Value: "text"},
			{Name: "project", Desc: "Exact configured project filter", Value: "project"},
			{Name: "agent", Desc: "Exact agent filter", Value: "agent"},
		}},
		{Name: "view", Desc: "Show specification, revision, runs, and statistics", Args: "REF"},
		{Name: "new", Desc: "Create an automation with automatic runs disabled by default", Flags: append(append([]Flag{}, spec...), key, requestID)},
		{Name: "update", Desc: "Update explicitly supplied fields; preserve omitted fields", Args: "REF", Flags: append(updateSpec, revision)},
		{Name: "duplicate", Desc: "Copy an automation with automatic runs disabled by default", Args: "REF", Flags: []Flag{name, key, enabled, requestID}},
		{Name: "delete", Desc: "Delete a definition and retain history and logs", Args: "REF", Flags: []Flag{
			{Name: "yes", Desc: "Confirm deletion (required unless -f)"},
			{Name: "f", Desc: "Confirm deletion (alternative to --yes)"}, revision,
		}},
		{Name: "pause", Desc: "Disable automatic runs without cancelling accepted runs", Args: "REF", Flags: []Flag{revision}},
		{Name: "resume", Desc: "Enable future automatic runs", Args: "REF", Flags: []Flag{revision}},
		{Name: "run", Desc: "Request a manual run, including while paused", Args: "REF", Flags: []Flag{requestID, {Name: "input-file", Desc: "JSON input file ('-' for stdin)", Value: "path"}}},
		{Name: "stop", Desc: "Request termination of an exact run", Args: "REF", Flags: []Flag{run}},
		{Name: "runs", Desc: "Show a page of run history", Args: "REF", Flags: []Flag{
			{Name: "offset", Desc: "History offset (default 0)", Value: "text"},
			{Name: "limit", Desc: "Page size from 1 through 200 (default 20)", Value: "text"},
		}},
		{Name: "logs", Desc: "Show composed logs for an exact run", Args: "REF", Flags: []Flag{run, {Name: "raw", Desc: "Print unchanged text (incompatible with --json)"}}},
		{Name: "preview", Desc: "Preview four future occurrences using the daemon clock", Flags: []Flag{schedule, timezone}},
		{Name: "terminal", Desc: "Inspect server-resolved terminal metadata for an exact run", Args: "REF", Flags: []Flag{run}},
		{Name: "attach", Desc: "Attach to the current or specified run (read-only by default)", Args: "REF", Flags: []Flag{
			{Name: "run", Desc: "Positive run number (default current run)", Value: "text"},
			{Name: "rw", Desc: "Attach in read-write mode"},
		}},
	}
	for i := range children {
		children[i].Config = true
		children[i].Remote = true
		children[i].Flags = append(children[i].Flags, Flag{Name: "operator-token", Desc: "Operator credential (defaults to KONTORA_OPERATOR_TOKEN)", Value: "text"})
		if children[i].Name != "attach" {
			children[i].Flags = append(children[i].Flags, Flag{Name: "json", Desc: "Print API objects as JSON"})
		}
	}
	return children
}

// CommandGroups are the headings `kontora help` prints, in the order it prints
// them. Every entry in Commands names one.
var CommandGroups = []string{"Getting started", "Tickets", "Running work", "Inspecting a run", "Other"}

// Command is one verb.
type Command struct {
	Name string
	Desc string
	// Group names a CommandGroups heading for top-level verbs; children leave it empty.
	Group string
	// TicketID is true when the first positional is a ticket ID, which is what
	// makes the verb eligible for dynamic ID completion.
	TicketID bool
	// Args names positionals for usage, after the ticket ID when TicketID is true.
	Args string
	// Config is true when the verb reads the local config file, and so takes
	// --config.
	Config bool
	// Store is true when the verb reads or writes the local ticket store, and so
	// takes --tickets-dir. A verb that only drives the daemon does not: the
	// daemon owns the store, so pointing the client elsewhere would be a lie.
	Store bool
	// Remote is true when the verb can drive a remote daemon, and so takes
	// --url and --token.
	Remote bool
	// RefuseOwnTicket applies to exact-ID mutations issued by a stage agent.
	RefuseOwnTicket bool
	// Subcommands describe one level of child commands, including offline help.
	Subcommands []Command
	Flags       []Flag
}

// Flag is one command-scoped flag. A flag with an empty Value is a boolean.
type Flag struct {
	Name  string
	Short string
	Desc  string
	// Value names the kind of argument the flag takes: "path" completes files,
	// anything else is an opaque string.
	Value string
	// Choices are the only valid values, offered as completions.
	Choices []string
}

// TakesValue reports whether the flag is followed by an argument.
func (f Flag) TakesValue() bool { return f.Value != "" }
