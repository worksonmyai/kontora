# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## General Rules

When asked to plan, analyze, or create a ticket, do NOT start implementation unless explicitly asked. Planning and implementation are separate steps.

When investigating issues, do NOT fabricate answers. If search results or tool output don't contain the answer, say so honestly. Never fill in gaps from training knowledge when the user is asking about live/runtime data.

## Build & Test

```bash
make build          # Prebuild web assets and build ./kontora
make install        # Prebuild web assets and install the binary
make test           # Run Go tests with the daemon package split across processes
make test-race      # Run the same suite with the race detector
make test-scripts   # Run shell script tests
make lint           # golangci-lint + go mod tidy -diff + govulncheck + deadcode
make fmt            # golangci-lint fmt (gofmt + goimports)
make css            # Rebuild static/app.css after changing Tailwind classes
make assets         # Re-download vendored web assets + rebuild app.css
```

`make test` and `make test-race` use eight daemon processes on machines with at least eight logical CPUs and four otherwise. Set `KONTORA_DAEMON_SHARDS=4` to limit CPU and memory use on larger machines. CI splits the eight processes between two runners and runs the other packages on a third.

Single package: `go test ./internal/process/...`
Single test: `go test ./internal/pipeline/... -run TestEvaluate/advance_on_exit_0`

### Web UI checks

Use the [screen design guidelines](.design-sync/conventions.md#screen-design) when changing the web UI.

```bash
go test ./internal/web                   # Go and JavaScript tests; Node.js on PATH
make test-browser-install                # Install pinned Playwright and browsers if missing
make test-browser                        # Run behavior tests in Chromium and WebKit
KONTORA_BROWSER_TEST_FILTER='^phone home previews' make test-browser BROWSER_ENGINE=chromium
make test-visual                         # Compare screenshots in the pinned Linux x64 Docker renderer
make test-visual-update                  # Generate candidates without changing baselines
make test-visual-repeat                  # Repeat every screenshot comparison ten times
```

Replace `KONTORA_BROWSER_TEST_FILTER` with a test name or regex. Browser tests use a loopback fixture server and do not need a daemon.

Local runs use up to three workers per engine. Set `KONTORA_BROWSER_SHARDS=1` to run each engine in one worker. To repeat one CI job, use `KONTORA_BROWSER_SHARD=2 KONTORA_BROWSER_SHARDS=5 make test-browser BROWSER_ENGINE=chromium`. The first shard also runs the tooltip tests and, in Chromium, the frame tests.

Run the affected browser tests locally in Chromium and WebKit. If the local environment or sandbox prevents WebKit from starting or opening a page, defer WebKit verification to PR CI. Do not retry in the same environment or pause the workflow for this startup failure. Report WebKit as pending in the PR and check the WebKit job for the changed code before merging. Investigate test failures as usual.

For screenshot updates, follow [the visual test workflow](docs/visual-tests.md). Review the candidates under `test-results/visual-candidates/linux-x64-chromium/`. Get human approval before copying the changed PNGs into the baseline directory, then run the check and repeat commands. Allow about 11 minutes for the repeat run on an Arm Mac. Run visual commands one at a time because they share report directories.

## Architecture

Kontora is an agent orchestration daemon that coordinates AI coding agents through multi-stage pipelines, managing ticket lifecycle with retries, rollbacks, and git worktree isolation. Inspired by [wedow/ticket](https://github.com/wedow/ticket) — tickets are markdown files, no database.

### How the pieces fit together

`cmd/kontora/main.go` dispatches on `os.Args[1]` (no framework, just stdlib `flag`). All commands are flat top-level verbs.

**Config** (`internal/config`) — YAML with `KnownFields(true)` (unknown fields rejected). Paths store `~` literally; tilde expansion is deferred to the daemon/CLI layer.

**Tickets** (`internal/ticket`) — markdown files with YAML frontmatter. Uses `yaml.Node` for round-trip preservation — the daemon updates status/stage/branch without clobbering user-added custom fields or field order.

**Pipeline engine** (`internal/pipeline`) — pure state machine: `Evaluate(ticket, pipeline, event) → Action`. No side effects — all state changes are expressed as field updates in the returned Action.

**Daemon** (`internal/daemon`) — acquires a file lock (single instance), recovers from crashes (resets `in_progress` → `todo`, cleans tmux windows orphaned by its own previous run), schedules via FIFO min-heap bounded by semaphore. Self-write tracking (`selfWrites`) skips its own file change events from the watcher.

Do not create an orchestrator authority registry on a live board. Daemon startup refuses boards that have one.

**Runner abstraction** — `RunnerFunc` injected via `WithRunner()`. Production uses `tmuxRunner` (detached tmux sessions). Tests use `DirectRunner` (wraps `process.Run`).

**Inter-stage communication** — stages share a git worktree. Artifacts are passed as files (e.g., plan stage writes `PLAN.md`, code stage reads it via `{{ file "PLAN.md" }}` in its prompt template).

## Web UI assets

The web UI is a single-page Alpine app served by the daemon: markup and vendored assets in `internal/web/static/`, component sources in `internal/web/ui/`. Both are embedded into the binary (`//go:embed static`, `//go:embed ui` in `internal/web/server.go`), so the page makes no external CDN requests at runtime. This keeps the localhost UI fast and fully offline.

- **The JS is bundled, not served file by file.** `internal/web/ui/*.js` are ES modules; `bundle.go` compiles the startup modules with esbuild (linked as a Go library, so `go build` stays offline) into the IIFE that `buildAssets` inserts as the synthetic `/app.js`. Nothing under `ui/` is served raw. The output must stay an IIFE: `index.html` loads `/app.js` as a plain non-deferred tag and Alpine is `defer`, so a `type="module"` bundle would run after Alpine started. The server minifies the embedded bundle and preloads its versioned URL with a `Link` header. The bundle links `/app.js.map` so DevTools can show the original modules without adding the map to every page load. Set `KONTORA_WEB_DIR=<repo root>` to serve the UI from that working copy on every request instead of from the embed: `/app.js` is recompiled without minification, and every other asset is re-read from `internal/web/static/`, so a markup edit or a `make css` run shows up on the same reload. The overlay only serves files listed in the embedded asset table. A dev build that fails answers 500 and writes the esbuild message to the daemon log.
- **The component is a set of mixins.** Each `ui/*.js` exports a factory returning part of one flat Alpine object; `ui/index.js` merges them and assigns `kontora`, `termState` and `statsDerive` to `globalThis`. No two mixins may define the same key — `merge()` throws on a repeat, and `testdata/ui_mixins.test.mjs` names both owners. A key repeated inside one mixin is an esbuild warning, which fails the build. The assistant pane is `ui/assistant.js`; every key it defines is prefixed `assistant*` or `_assistant*`, because `ui/activity.js` already owns the unprefixed tool-row helpers (`toolKey`, `toolExpanded`, `toolFailed`, `toggleTool`, `eventTime`) for the ticket transcript.
- **Vendored libs** live under `static/vendor/<name>@<version>/`. The version sits in the path so a bump is an obvious diff. `static/index.html` and the dynamic `import()`s in `ui/terminal.js` (xterm) and `ui/screens.js` (yaml) reference these local paths. Only a dynamic `import()` reaches them: `bundle.go` rejects a static one, which esbuild would compile into a `__require()` call that throws in the browser, and it rejects a path with no embedded file behind it.
- **Tailwind is precompiled**, not loaded from the Play CDN. `make css` runs the standalone Tailwind 4 CLI against `hack/tailwind.css` and writes the committed `static/app.css`. The browser does no runtime JIT compile. Run `make css` after changing Tailwind classes in `index.html` or `ui/`, otherwise the new classes have no styles.
- `startup_assets.go` combines tips and the deferred scripts into `/bundle/runtime.js`. Keep Alpine last. Settings, Stats, Automations and Bots keep their outer templates in the document. The router loads their contents as separate modules before switching views. Navigation intent may preload static modules, never private data. Production builds bundle `ui/settings_codec.js` with the Settings template and link its own source map. Keep routing and edit guards in the startup bundle. Close each outer template at its opening indentation, with nested templates indented further. Development pages keep all four templates and the codec inline.
- **Stylesheets** stay separate in `static/index.html` for live reload with `KONTORA_WEB_DIR`. `buildAssets` combines the embedded stylesheets into `/bundle/app.css` in link order, before the first inline style. Keep the original links in the document and use root-relative URLs in new stylesheets.
- `make build`, `make install`, GoReleaser and Docker generate `internal/web/assets.bin` before building with `prebuilt_web`. The pack includes the original bytes, gzip and Brotli. Run `make prebuild-assets` before testing this tag. Plain Go builds ignore the pack, generate gzip at startup and prepare Brotli in the background. The server uses Brotli when the client accepts it and the result is smaller than gzip. Asset URLs use the original content hash. Each encoding has its own ETag. `KONTORA_WEB_DIR` keeps development reloads independent of the worker.
- **Fonts** (DM Sans, JetBrains Mono) are self-hosted woff2 under `static/vendor/fonts/`, wired up with local `@font-face` in `fonts.css`. The stylesheet bundle uses root-relative font URLs. Production lets CSS request the fonts so the initial scripts and configuration can load first.

Build inputs (Tailwind config, vendoring scripts) live in `hack/`; the downloaded Tailwind CLI is written to `bin/` (gitignored). To bump a version: edit `hack/vendor-assets.sh` (or `hack/build-css.sh` for the Tailwind CLI), run `make assets` to re-download and rebuild, then update the matching `/vendor/<name>@<version>/` paths in `index.html`, `ui/terminal.js` and `ui/screens.js`.

These regeneration steps are NOT part of `go build`: the outputs are committed and embedded, so `go build` and `go install` stay offline and reproducible.

## Go dependencies

`go mod vendor` overwrites Kontora's patches in `vendor/github.com/yuin/gopher-lua/`. Preserve that directory when updating other modules, then run `go test ./vendor/github.com/yuin/gopher-lua`.

## Go Version

This project uses Go 1.27. Notable language features:
- `new(value)` is valid — returns a pointer to the given value (e.g., `new(true)` returns `*bool`).

## Git Operations

Test failures and timeouts do not block an approved push to a branch for an existing or planned pull request. Report known failures and timeouts when asking for push approval. Lint failures still block the push. This exception does not apply to pushes to the default branch.

After resolving merge/rebase conflicts, always do a second pass grep for leftover conflict markers (<<<<<<, >>>>>>, ======) before committing.

## Workflow

When working on ticket workflows, follow the sequence: plan → create ticket → refine ticket → STOP. Do not proceed to implementation without explicit user instruction.

## Conventions

### Tests
- Before a stage starts a preview Kontora daemon, unset `KONTORA_TICKETS_DIR` and `TICKETS_DIR`. The inherited live store overrides `tickets_dir` in the preview config. `auto_pick_up: false` does not stop stale self-claim recovery. Use `env -u KONTORA_TICKETS_DIR -u TICKETS_DIR KONTORA_CONFIG=<path> kontora start`.
- Use table test cases pattern as much as possible.
- Prefer high-level tests that cover behaviour over testing implementation details.
- Daemon tests use `testHarness`: `newHarness(t)` → `h.newDaemon(cfg, opts...)` → `go func() { errCh <- d.Run(ctx) }()`, with `DirectRunner` to avoid a tmux dependency. End with `cancel(); require.NoError(t, <-errCh)`.
- To assert on metrics, use `h.newMetricsDaemon(cfg)`, which injects a `ManualReader`. Collect only after the daemon has stopped; reading while it runs races the goroutines still recording.

### Code
- Leaf packages (`process`, `worktree`, `prompt`) accept primitives, not config types — the daemon wires them.
