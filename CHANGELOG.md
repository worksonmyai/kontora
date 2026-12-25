# Changelog

## Unreleased

- Run `kontora archive` while the daemon is running. The command used to ask for confirmation and then refuse. It now sends the reviewed tickets to the daemon through the new `POST /api/tickets/archive`, which archives none of them if one changed. Restart the daemon after you upgrade.
- Add five artifact templates: `codebase-tour`, `concept-explainer`, `runbook`, `threat-model` and `release-notes`. Add `data-migration` as an example for `scenario-simulator` and `trace-explorer` for `benchmark-report`. The catalog is now version 4, so finish active workflows with artifact nodes before you upgrade when possible.
- Send only changed cards between connected servers, compressed. Each change used to send the whole board. Servers on older versions still work and get the whole board.
- Release workflow waits, restart workflows, and archive, restore or delete tickets on another server from the combined board. The board also shows the cost and captured result files of server tickets. Upgrade Kontora on both machines to use these.
- Say why a server connection failed, for example a refused connection, an untrusted certificate or a rejected token. `kontora doctor` now tests every `remote_servers` entry.
- Report an unknown result when a remote CLI command sends a change and gets no reply. The CLI used to say that the daemon was not reachable, even if the daemon saved the change.
- Keep the web board and API running when one address in `web.listen_hosts` is unavailable. The daemon serves the other addresses and retries the missing one in the background, so a Tailscale address that appears after startup needs no restart.
- Read the `web.token` file from the local CLI and TUI when `KONTORA_TOKEN` is not set, so commands on the daemon host need no extra setup.
- Add `web.trust_loopback` to open the board and use the API on this machine without the web token. It is off by default. Network clients and plugin commands still need a token, and bots cannot run with it.
- Connect remote boards over HTTP on Tailscale IPs without a TLS proxy. Set `transport: tailnet-http` on both ends. Owners with native Pocket ID still require loopback.
- Replace the New ticket page with a dialog over the board. Templates move into a searchable picker that shows whether each one may push. Project, workflow, agent and branch become one row of buttons, and the footer chooses Draft, Queue or Schedule. Optional template inputs stay hidden until you add them.
- Type `filter` in the command palette to set board filters or apply a saved view. Open the palette with an empty query to change, save, or clear active filters. The board filter bar now includes Agent.
- Filter the desktop board by project from the sidebar. Command-click or Ctrl-click adds or removes a project.
- Embed a daemon that requires `web.token` in bb Desktop, including a remote daemon over HTTPS. Sign in from the dashboard prompt inside bb.
- Retry tmux window checks after an uncertain shutdown so eligible workflow agent visits can resume.
- Let Run, the setup form, and `kontora move ID todo` clear a stopped invocation on an open graph ticket. Explain in `last_error` when a move or execution edit stops a graph run.
- Let graph Retry and Restart at entry clear a former instance claim when a matching local launch record proves the work stopped or never started. Point legacy-stage refusals to `kontora workflow-restart`.
- Compare legacy pipelines and graphs in the built-in reference and the configuration docs, and show how to convert a legacy pipeline to a graph.
- Send `KONTORA_TOKEN` from local daemon commands when `web.token` is empty, so a daemon started with `KONTORA_WEB_TOKEN` does not need the token in the config. A refused connection now suggests `kontora start`.
- Fix and extend the built-in reference for agents: graph node fields and `handoff`, the Lua plugin API, automation event input, default failure patterns, Slack incoming webhooks, and all six hook events in `kontora setup --agent`.
- Run plugin actions in workflow graphs and route by the returned port. Interrupted actions pause for inspection.
- Add asynchronous hooks and automation triggers for ticket creation, status changes, and worktree removal.
- Let Lua plugins read and change Kontora state, run automations with input, and handle lifecycle events.
- Reject graph conditions that can run without a compatible result. Verdict comparisons must use declared values, and exit-code comparisons must use integers from 0 to 255. An invalid config prevents startup. If a reload fails, the daemon keeps its previous config.

## [0.45.0](https://github.com/worksonmyai/kontora/compare/v0.44.0...v0.45.0) - 2026-12-21

- Release 0.45.0
- Group plugin help by task and align agent guidance with daemon behavior
- Keep Show more in place during board refreshes
- Add review evidence and GitHub checks (#253)
- Test remote plugin commands and workflow recovery (#254)
- Add local plugin package lifecycle commands (#252)
- Compose release workflows with portable API 2 plugins
- Add remote plugin views and ticket commands (#250)
- Trace plugin attempts and explain workflow waits (#251)
- Refresh plugin views by instance (#249)
- Preserve plugin wait trigger chains and align diagnostics (#248)
- Fix plugin API 2 execution and recovery errors (#246)
- Defer WebKit checks to PR CI when local startup fails
- Split out workflow probe recovery for tickets without a wait
- Fix Forge and board checks on main
- Apply failure policies to dropped Claude streams (#243)
- Fix ticket scheduling and workflow recovery (#244)
- Add remote Kontora servers to the web board (#245)
- Index ticket relations and query board snapshots outside lock (#242)
- Dim other projects' tickets when hovering a sidebar project
- Show ticket states and filter by state on the phone board
- Show why a ticket paused and what to do next
- Prevent stale ticket autosaves and reduce phone rendering work (#240)
- Reduce idle file checks, Git processes and hidden tab refreshes (#241)
- Show ticket state first and group desktop board cards by state (#238)
- Reduce terminal redraws and release idle background viewers
- Start Git comparisons alongside off-page ticket lookups
- Share concurrent Git comparisons after checking the current refs
- Defer release highlights until the board can show them
- Ship the Settings YAML codec with the Settings screen
- Read cost and dependencies alongside off-page ticket lookups
- Use promoted activity fields in the bootstrap test fixture
- Return the first review outcome with the queue and read each next outcome on demand
- Warm screen and terminal assets on navigation intent
- Request phone lists immediately on Home and column navigation
- Load the first board windows and activity counts with one bootstrap query
- Discard obsolete startup reads when the event stream changes
- Render long phone descriptions in complete Markdown blocks
- Let Archive, Stats, Today and Settings open before board counters arrive
- Load Settings, Stats and Automations data alongside their templates
- Adapt search delays to typing speed and response time
- Read dependencies and branch changes alongside ticket details
- Prefetch the next outcome in the review queue
- Refresh visible Activity when a running ticket writes output
- Load board windows and counters while the event stream connects
- Render phone columns in batches and keep rows mounted for Back
- Read direct tickets while the browser subscribes to updates
- Load secondary screens on demand and prioritize startup scripts
- Prebuild web assets for Make, Docker and release binaries
- Open the review queue from one ordered snapshot of ticket IDs
- Share Stats queries and reuse completed run usage across polls
- Skip unchanged stopped launches in journal polls
- Share tmux window polling across runs on the same server
- Check board ownership once for ordinary ticket writes
- Check Git merge state only when ticket inputs change
- Speed up ticket reads, Archive refreshes and terminal startup
- Support unattended runs and defer launches when storage is low
- Speed up ticket and chat loading, archive queries and automation saves
- Page ticket Activity and keep long chats and ticket navigation responsive
- Make the floating chat button draggable (#237)
- Speed up Activity, ticket details and web startup
- Load web terminal history on demand and stop flashing during redraws
- Clear stopped graph runs on Run and explain exits (#236)
- Update agent guidance for Lua plugins and workflow graphs (#235)
- Extend Lua plugin API for workflows, commands and views (#232)
- Speed up web board updates, startup and ticket details (#234)
- Speed up web terminal attachment and replay (#231)
- Replace the New ticket page with a composer dialog (#233)
- Let pull request and branch tickets take over a Done ticket's checkout
- Stop non-ticket notes from blocking worktree cleanup

## [0.42.0](https://github.com/worksonmyai/kontora/compare/v0.41.0...v0.42.0) - 2026-12-08

- Ignore WebKit's cancelled fetch errors in browser tests
- Recover graph agents after uncertain daemon shutdown
- Add bb layout visual baselines and an Assistant preference test (#189)
- Add baselines for the bb board screenshots
- Fix secondary handoff setup and stale browser tests
- Fix flaky PTY scan and notification tests
- Sort test-go script calls in byte order
- Retry failed tmux window checks while an agent runs (#188)
- Add a bb dashboard layout to the web board (#186)
- Add an optional blocked port to graph agent nodes (#184)
- Accept former daemon claims for graph recovery (#185)
- Allow bb Desktop to embed the local dashboard
- Support stage overrides and node inspection in workflow graphs (#182)
- Show board progress for branching workflow graphs
- Allow approved PR pushes despite test failures
- Test plugins offline and expose runtime diagnostics (#183)
- Speed up the Go test suite (#181)
- Narrow the workflow inspector and hide the cursor text
- Copy the ticket ID from the header breadcrumb
- Show board progress for flat workflow graphs (#180)
- Make blocked results a last resort
- Restart workflow graphs from a selected node (#179)
- Detect child branches merged through an epic
- Filter and page ticket lists on the server (#177)
- Keep open tickets visible when filtering by machine
- Attribute lifecycle events to plugin writes (#178)
- Test condition recovery without a recorded window
- Allow workflow recovery after an instance rename
- Resume interrupted workflows after daemon restart
- Give the desktop Session terminal more space (#176)
- Fix plugin waits, notification retries, and graph diagnostics (#175)
- Keep the board open after dragging a secondary ticket to In progress

## [0.41.0](https://github.com/worksonmyai/kontora/compare/v0.40.0...v0.41.0) - 2026-12-07

- Remove manual workflow recovery
- Restart workflows without separate recovery when the prior run stopped
- Group Activity transcripts into steps (#170)
- Redesign the ticket Summary around stopped runs (#169)
- Remove avoidable waits from daemon and CLI tests
- Restore the live terminal when a ticket resumes
- Continue graph workflows after definition changes (#168)
- Add URL-backed filters to the desktop board (#167)
- screen design guidelines
- Fix ticket recovery, usage accounting, and worktree cleanup (#166)
- Link CLI help to the official docs (#165)
- Compare legacy pipelines and graphs in the docs (#164)
- Fix and extend the built-in reference for agents (#163)
- Wait for Assistant requests in browser tests
- Add plugin actions, lifecycle events and automation triggers (#162)
- Use CLI help and running settings in Assistant chat (#161)
- Add configurable final outcome summaries (#160)
- Fix graph workflow bugs from the 2026-12-05 bug hunt (#159)
- Run epics to one PR without pausing (#158)

## [0.40.0](https://github.com/worksonmyai/kontora/compare/v0.39.0...v0.40.0) - 2026-12-05

- Add an embedded plugin guide for agents (#156)
- Document plugins and add author example (#155)
- Add bundled GitHub checks plugin (#154)
- Release plugin waits through a chosen port (#153)
- Add bundled Slack plugin (#151)
- Use UTC for workflow wait retry test deadlines (#152)
- Add plugin CLI, API and doctor checks (#150)
- Keep Claude tasks foreground and release rejected tmux launches
- Create the tmux session when no target exists
- Add plugin polling wait modes for workflow graphs (#149)
- Add plugin notification channel types (#148)
- Add Lua host modules for HTTP, exec, and state (#147)
- Add the plugin registry to the daemon (#146)
- Remember the board machine filter across reloads
- Add plugin catalog and config validation (#145)
- Add the Lua plugin runtime (#144)
- Load archived secondary tickets lazily and reuse one terminal (#143)
- Add the plugin SDK and wire protocol (#142)
- Detect squash merges by commit title
- Show merge state on Done cards (#140)
- Mark runs owned by other machines on the board (#139)
- Allow in-place status changes for secondary tickets
- Fix clipped machine names in the Run here dialog
- Confirm secondary ticket moves and runs in one step (#137)
- Wait for the Activity scroll restore in the phone reveal test
- Update Activity screenshot baselines for #131
- Keep the compaction drain wait as the compaction wait
- Keep mobile Live terminal at latest output after pi full redraws (#132)
- Fix tmux launch, attachment, and recovery (#133)
- Keep the next heatmap tooltip open when the pointer moves
- Record Assistant Activity polls before checking the UI
- Fix missing and mispaired tool results in Activity (#131)
- Show machine tags for tickets from secondary folders (#130)
- Fix browser checks for project Settings and Archive
- Manage projects in web Settings (#128)
- Add command conditions to graph workflows (#127)
- Add in and not_equals operators to graph conditions (#126)
- Keep mobile ticket controls visible on short screens (#125)
- Keep mobile ticket controls visible on short screens (#124)
- Allow 30 minutes per browser test suite (#123)
- Add kontora ls --attention (#122)
- Separate mobile swipe and button activation in browser tests (#121)
- Verify the daemon's board in local CLI commands (#120)
- Deduplicate the kontora skills reference topics (#119)
- Implement the Kontora mobile design handoff (#118)
- Fill gaps in the agent reference and verb help (#117)
- Make graph workflows easier to inspect and run (#112)
- Document polling for ticket attention (#116)
- Polish the board, ticket page, and run flow (#115)
- Redesign the mobile ticket experience (#114)
- Isolate the small-phone review ticket fixture (#113)
- Show running tickets first on mobile
- Refresh screenshots for the mobile layout
- Show running tickets on the mobile board
- Improve mobile layout across all PWA screens (#111)
- Wait for ticket actions to settle in browser tests
- Make mobile tickets easier to refresh and navigate (#110)
- Make the mobile web app installable (#109)
- Align desktop stage bars and prevent hover layout shifts (#108)
- Hide desktop stage ribbon scrollbar (#107)
- Refresh screenshot baselines for the ticket UI
- Add starter pipelines for review and planning (#105)
- Fix browser ticket creation, review, and live questions (#106)
- Run the browser test command directly in CI
- Use the pinned Playwright image for browser CI
- Test Stats filters in the CLI and browser
- Cover ticket activity, changes, and transfer recovery
- Support device light and dark mode (#104)
- Refresh README screenshots (#103)
- Add UI screenshot regression cases (#102)
- Update OpenTelemetry and other Go dependencies (#101)
- Add screenshot comparisons for UI regressions (#100)
- Fix web UI exports, recovery, and responsive interactions (#99)
- Fix WebKit upload and redirect fixtures
- Preserve web UI request ownership (#98)
- Make mobile terminal the primary workspace (#97)
- Fix browser CI timeouts
- Reduce transcript and assistant UI work (#86)
- Restore desktop ticket sidebar details (#96)
- Fix supervised logging and CI verification handoffs (#95)
- Preserve terminal probes in browser fixture snapshots (#94)
- Complete mobile management and Assistant parity (#92)
- Fix crowded desktop stage ribbon layout (#93)
- Restore mobile ticket controls and inspection (#91)
- Add global notification defaults and start-dialog preselection (#90)
- Add durable workflow waits and release handling (#89)
- Enable graph workflow execution (#88)
- Show initial board and mobile ticket loading feedback (#87)
- Add workflow graph execution with conditions and loops (#84)

### Dependencies

- Bump github.com/charmbracelet/lipgloss from 1.1.0 to 1.1.1 (#134)
- Bump github.com/charmbracelet/bubbles from 1.0.0 to 1.0.1 (#141)
- Bump github.com/charmbracelet/bubbletea from 1.3.10 to 1.3.11 (#135)
- Bump github.com/charmbracelet/log from 1.0.0 to 1.0.1 (#136)
- Bump github.com/charmbracelet/x/ansi from 0.11.10 to 0.12.0 (#129)

## [0.39.0](https://github.com/worksonmyai/kontora/compare/v0.38.0...v0.39.0) - 2026-11-12

- web: improve settings configuration workflows (#83)
- Run pipeline stages in custom status columns (#82)
- Improve mobile terminal and description editing (#81)
- Fix ticket notes, agent labels, and partial views (#79)
- Add notification defaults and command-made status notifications (#80)
- cli: complete automation support (#78)
- Add kontora view --notes
- Name unmerged human_review dependencies in the prompt
- Ask for shorter handoff notes
- docs: remove standing orchestrator components page

## [0.38.0](https://github.com/worksonmyai/kontora/compare/v0.37.0...v0.38.0) - 2026-11-11

- Restore mobile colors and progress parity (#76)
- web: keep the mobile supervisor run selector touch-sized
- web: simplify mobile styling (#74)
- Clarify first-run setup and document safe ticket workflows
- Update Go to 1.27.4 to fix GO-2026-6859
- Fix tmux compatibility checks and browser test deadlines
- Fix older tmux snapshots and WebKit log export fixtures
- Stream agent panes through tmux control mode
- web: improve phone terminal controls
- Add agent automations (#73)
- Keep mobile ticket cards at their content height
- websocket: enable compression
- Apply config changes on reload
- Hide Kotik when observation is disabled
- Keep terminal grids inside their fitting hosts
- Fix read-only web terminal sizing
- Disable start-dialog notifications without channels
- Speed up the web UI on phones and remote daemons
- fix ci
- Remove folder selector and secondary-ticket relationship forms
- Remove large-board stalls and secondary-source refresh amplification

## [0.37.0](https://github.com/worksonmyai/kontora/compare/v0.36.0...v0.37.0) - 2026-11-10

- Allow primary aliases in secondary ticket folders
- Keep mobile board status selection visible
- Fix mobile terminal layout and input lifecycle
- Use an integer range for tmux inspection retries
- Handle tmux shutdown races and await creation navigation
- Fix mobile epic teardown and browser navigation waits
- Fix CI toolchain vulnerabilities and browser timeout
- Fix mobile web behavior and improve phone and tablet usability
- Fix dependency resolution across ticket folders
- Fix mobile web behavior and improve phone and tablet usability
- fix css max width
- Add secondary ticket folders with safe claiming
- Require explicit results for supervised runs
- Preserve deletion approval across shell syntax
- Guard execution claims against stale ticket state
- Preserve notes when editing ticket descriptions
- Reject mismatched worktree reuse
- Serialize ordinary ticket mutations and dependency decisions
- Verify selected board before TUI attachment
- Add project defaults for epic child pipelines
- Use the parent epic's repository for new child tickets
- Allow epic supervisors to make local Git decisions without approval
- Expose epic supervisor output and clarify board progress
- Record user answers in ticket notes immediately
- Skip unparseable discovery files during epic activation
- Run epics with coding-agent supervisors
- Fix Escape navigation from ticket details
- Fix tmux window inspection under the C locale
- Add always-on companion inbox
- Add checked orchestrator delivery and controls
- Add standing orchestrator control components
- Expand ticket chains by default
- Add shell-safe ticket handoffs
- Add epic context to child-agent prompts

## [0.33.0](https://github.com/worksonmyai/kontora/compare/v0.32.0...v0.33.0) - 2026-08-16

- fix linter

## [0.30.0](https://github.com/worksonmyai/kontora/compare/v0.29.0...v0.30.0) - 2026-08-13

- Rebuild start ticket modal on structured design
- Stop the watcher debounce test from splitting a write burst
- Give the config reload test one deadline for its six tickets
- Regenerate landing page screenshots
- Add lifecycle hooks: run user scripts at worktree and stage boundaries
- Show a ticket's sub-tickets and relations on the ticket page
- Rewrite landing page copy in plain terms
- Add time/tokens toggle to Stats stage breakdown panel
- Rebuild landing page on dashboard palette and rewrite copy
- Split Stats tokens by category and record pi usage
- Annotate a ticket kontora has not adopted

## [0.29.0](https://github.com/worksonmyai/kontora/compare/v0.28.0...v0.29.0) - 2026-08-12

- Add a Stats view for throughput, agent quality and live capacity
- Allow ticket annotation only in open
- Give a stage its own model, injected as --model
- Export daemon and pipeline metrics over OTLP
- Generate CHANGELOG.md and update it with each release
- Colour the [tag] prefix in a ticket's hover card
- Annotate a ticket in Plannotator and have an agent rewrite it
- Show a ticket's deps, links and parent in the details rail
- Make the wordmark a second way back to the board
- Add a setup command that can brief a coding agent
- Synthesize one ticket-level summary from the recorded run summaries
- Match a self-write by content instead of counting writes
- fix sidebar
- Start every tab pane on the rail's first label
- Start the commit rail at the first stage card
- Default branch naming to slug mode
- Put a dragged card back when the Start ticket form is dismissed
- Show the branch a ticket will run on before the run starts

## [0.28.0](https://github.com/worksonmyai/kontora/compare/v0.27.0...v0.28.0) - 2026-08-10

- Add readable ticket branch names
- Show the running stage's transcript live in the activity tab
- Show one header on the ticket page
- Link pull request numbers in summary prose
- Chip ticket ids in summary prose
- Chip summary entities by what the summaries say
- Show one summary card per stage run
- Hide the frontmatter separator in the body editor
- Give the xterm test double the key event handler
- Add an optional per-ticket base branch
- Make Escape leave read-write mode before closing the ticket
- Give the ticket body one look in both of its states
- Start the tickets watcher before the initial scan
- Highlight the ticket source and hold the body to a reading measure
- Widen the ticket tab column to 960px
- Focus the palette input once its panel is on screen
- Keep ticket bodies out of the board list

## [0.27.0](https://github.com/worksonmyai/kontora/compare/v0.26.0...v0.27.0) - 2026-08-08

- Cache rendered ticket markdown by its source
- Filter the board on the frame instead of after a delay
- Take the vendored libraries off the critical path
- Serve the web UI compressed and revalidated
- Keep the board rendered while the ticket page is open
- Keep the ticket body in place when edit mode ends
- Window the activity transcript to its newest events
- Show resolved values in the new-ticket form
- Show resolved values in the start-ticket modal
- Apply project defaults when the ticket path changes
- Drop the config reformat advisory from Settings
- Fix the Settings view failing to load with a clone error

## [0.26.0](https://github.com/worksonmyai/kontora/compare/v0.25.0...v0.26.0) - 2026-08-08

- Add a command palette to the web UI
- Replace the ticket drawer with a full-page ticket view
- Add per-run stage activity to the daemon and web API
- Resume an interrupted agent session after a daemon restart
- Add a Settings view to the web UI
- Show the ticket summary on its own tab
- Scope tmux window cleanup and give each daemon its own session
- Confirm before archiving tickets
- Filter archived tickets by repository and status
- Speed up the tmux terminal in the web UI
- Let a project override the branch prefix
- Stop the release from merging the formula PR

### Dependencies

- Bump github.com/mattn/go-isatty from 0.0.21 to 0.0.24 (#46)
- Bump golang.org/x/term from 0.44.0 to 0.45.0 (#44)
- Bump github.com/coder/websocket from 1.8.14 to 1.8.15 (#37)

## [0.25.0](https://github.com/worksonmyai/kontora/compare/v0.24.0...v0.25.0) - 2026-08-07

- Default a new ticket's pipeline and agent from its project
- Keep the ticket body in place when clicking to edit
- Summarize each stage run and show it in the web UI
- Give each pi stage its own session directory
- Toggle the theme with the c-t key sequence
- Sort the Human Review column by finish time

## [0.24.0](https://github.com/worksonmyai/kontora/compare/v0.23.0...v0.24.0) - 2026-08-03

- Hot-reload prompts, agents, and pipelines without a restart (#48)
- Patch board cards instead of rebuilding whole columns (#49)

## [0.23.0](https://github.com/worksonmyai/kontora/compare/v0.22.0...v0.23.0) - 2026-07-24

- Wrap the sleep agent in sh -c in the claim test
- Bump Go to 1.26.5 for the crypto/tls ECH fix
- Detect agent type behind wrapper binaries
- redesign
- Guard tickets with per-instance claims for multi-machine safety
- Pause tickets when a clean agent exit hid a quota/API error

## [0.22.0](https://github.com/worksonmyai/kontora/compare/v0.21.0...v0.22.0) - 2026-06-22

- Persist the web auth cookie and mark it Secure over HTTPS
- Keep ticket body scroll position when entering edit mode

## [0.21.0](https://github.com/worksonmyai/kontora/compare/v0.20.0...v0.21.0) - 2026-06-21

- Fill remote-CLI gaps: delete, update, init, config edit
- Add a token login modal to the web UI
- Add openssh-client to docker image

## [0.20.0](https://github.com/worksonmyai/kontora/compare/v0.19.0...v0.20.0) - 2026-06-21

- Allow to pass web token via env
- De-Alpine the kanban card list for large-board performance

## [0.19.0](https://github.com/worksonmyai/kontora/compare/v0.18.0...v0.19.0) - 2026-06-21

- Add a phone-width mobile web UI

## [0.18.0](https://github.com/worksonmyai/kontora/compare/v0.17.0...v0.18.0) - 2026-06-20

- Fix remote client edge cases
- Add remote mode to drive a kontora daemon over the network (#38)
- Bump bundled agent and tool versions
- Apply the canonical filename guard to foreign tickets too
- Unify status colors and polish the ticket detail panel
- Ignore md files which are not matching kontora ticket filenames

## [0.17.0](https://github.com/worksonmyai/kontora/compare/v0.16.0...v0.17.0) - 2026-06-10

- Load the xterm.js WebGL renderer in the web terminal
- Optimize web board for large ticket counts (#35)
- Self-host and embed web UI assets
- go 1.26.4
- Stop the agent when moving a running ticket to open
- Cache per-column board lists and batch SSE updates

## [0.16.0](https://github.com/worksonmyai/kontora/compare/v0.15.0...v0.16.0) - 2026-05-21

- Highlight drop-target column while dragging a card
- fix test
- Add archive command for old closed tickets
- Sort HUMAN REVIEW column by last update time
- Hide non-Kontora badge for open tickets on board
- Bump Go to 1.26.3
- fix linter
- Show non-Kontora tickets in lists
- Drop 'in flight' phrasing in empty-state text
- Add stats bar above the board
- Auto-fill agent from picked pipeline
- Use inline ∅ dashed box for empty columns
- Add hideable sidebar and new-ticket page
- Restyle main board to match design handoff
- Decouple plannotator review from the branch worktree
- Improve kontora board UX (#30)
- Key worktrees by branch instead of ticket ID (#29)
- Pass passthrough agent lookup in remaining daemon tests
- Recognise plannotator approve and cancel markers
- Resolve agent binary before spawn
- Launch plannotator in a disposable review worktree
- Fall back to common install paths when locating plannotator
- Move plannotator button to detail sidebar
- Gate plannotator review on human_review status
- Surface agent log path when a run fails (#28)
- Add plannotator review integration for code review (#27)
- Promote human_review to a first-class status
- Park completed tickets in human_review by default (#26)
- go vendor
- Pluralize 'agent/agents' in web UI status bar

### Dependencies

- Bump github.com/mattn/go-isatty from 0.0.20 to 0.0.21 (#25)

## [0.15.0](https://github.com/worksonmyai/kontora/compare/v0.14.0...v0.15.0) - 2026-03-28

- Add auto_pick_up config option and kontora run command
- Add custom pipeline statuses (#23)
- Use static landing page with MkDocs for docs only
- Add MkDocs Material docs site with matching theme
- Add GitHub Pages landing page
- Fix stale terminology in docs and testdata
- Fix formula update workflow for retries and missing auto-merge (#22)

## [0.14.0](https://github.com/worksonmyai/kontora/compare/v0.13.0...v0.14.0) - 2026-03-23

- Kill agent when running ticket moved to open or done (#20)
- Rename role to stage across codebase (#19)
- README.md
- Open PR instead of pushing directly in formula update (#17)

### Dependencies

- Bump github.com/charmbracelet/log from 0.4.2 to 1.0.0 (#15)

## [0.13.0](https://github.com/worksonmyai/kontora/compare/v0.12.0...v0.13.0) - 2026-03-21

_No changes._

## [0.12.0](https://github.com/worksonmyai/kontora/compare/v0.11.0...v0.12.0) - 2026-03-21

- Add Docker build workflow pushing to GHCR (#16)
- Configure Dependabot for Go modules with daily updates (#14)
- Persist last_error in ticket YAML frontmatter (#13)
- Add llms.txt for agent-guided installation
- Add screenshots to README
- Add Lucide icon license notice
- Fix config path typo and document set-stage API endpoint

## [0.11.0](https://github.com/worksonmyai/kontora/compare/v0.10.0...v0.11.0) - 2026-03-20

- Dim kanban board when detail sidebar is open
- Add icons to form labels, replace tooltip buttons with inline hints
- Add repo badge and meta icons to kanban cards
- Add Lucide icons throughout the web UI
- Add glowing top border to kanban cards by column status (#12)
- Add empty-state icons and column separators to kanban board
- Improve detail sidebar readability
- Widen default detail panel to 66% of viewport
- Redesign card layout and split detail panel into two columns
- Sort tickets by started_at for in-progress, created_at for others
- Fix web terminal rendering corruption after browser resize

## [0.10.0](https://github.com/worksonmyai/kontora/compare/v0.9.0...v0.10.0) - 2026-03-19

- Set LANG=en_US.UTF-8 on tmux commands to fix Unicode rendering
- Add header row to ticket tab for consistent layout

## [0.9.0](https://github.com/worksonmyai/kontora/compare/v0.8.0...v0.9.0) - 2026-03-18

- Add fullscreen expand/collapse toggle for ticket details tab (#10)
- Show branch in detail panel metadata (#9)

## [0.8.0](https://github.com/worksonmyai/kontora/compare/v0.7.0...v0.8.0) - 2026-03-17

- Sort tickets by created date descending, then title, then ID
- Show confirm dialog instead of error when moving open ticket to running
- Remove background tint from running column
- Fix web terminal failing to load with Unicode11 addon
- Use linked tmux session for web terminal viewer
- Load Unicode11Addon in web terminal for correct glyph rendering
- Remove background tint from paused and done columns

## [0.7.0](https://github.com/worksonmyai/kontora/compare/v0.6.0...v0.7.0) - 2026-03-17

- Add dotted underline to clickable pipeline stage chips
- Add dashed underline to click-to-copy elements
- Standardize tooltip mechanism on pipeline stages
- Improve contrast of tx-4 text color
- Rename "Do ticket" modal to "Start ticket"
- Use h1 for page title to fix heading hierarchy
- Show loading indicator when fetching ticket details
- Add loading state to action buttons (pause/retry/skip)
- Improve contrast of surface-600 color for readability
- Improve visual contrast and distinction across UI

## [0.6.0](https://github.com/worksonmyai/kontora/compare/v0.5.0...v0.6.0) - 2026-03-17

- Make tooltip info buttons slightly more visible
- Standardize modal close buttons to SVG icons
- Add hover hint to click-to-edit ticket body
- Associate form labels with inputs via for/id
- Add role="alert" to error toast for screen readers
- Use <main> landmark for primary content area
- Respect prefers-reduced-motion for animations
- Increase error toast auto-dismiss from 5s to 10s
- Add focus-visible styles for keyboard navigation
- Make ticket cards keyboard-accessible
- Add ARIA dialog semantics to modals
- Switch dark theme from Catppuccin Mocha to Macchiato
- Extract Agent.IsClaude/IsPi to handle full binary paths
- Fix hook injection when agent binary is a full path
- Add missing matcher field to Stop hook settings
- Allow overriding the branch name for a ticket (#8)
- Fix lint issues in shared ticket service
- Add tests for configDirs() XDG_CONFIG_HOME behavior
- Fix PR review issues in shared ticket service
- Introduce shared ticket application service
- Fix pipeline and agent selects not restoring value on reopen
- Derive lock path from config dir and fix XDG_CONFIG_HOME support
- Make the interface slightly bigger
- fix linter
- Handle SetField error and verify stage forwarding in test
- Fix lastError preservation condition and error banner overflow
- Set kontora: true on ticket transitions in web UI
- Broadcast SSE on pause and preserve lastError across disk refreshes
- Add set-stage command to move tickets to any pipeline stage
- Fix Copilot terminal startup review
- Add last_error field to ticket info and display in web UI
- Extract web app JS and harden terminal reconnects
- Warn about defaults with --dangerously-skip-permissions
- Move to worksonmyai org

## [0.5.0] - 2026-03-11

- Move to worksonmyai org
- Initial commit
