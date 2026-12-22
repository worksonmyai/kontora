# UI screenshot tests

The visual suite compares Chromium screenshots with reviewed PNGs. It serves
embedded web assets on loopback and uses synthetic tickets, settings, Assistant
threads, statistics, and terminal output. It does not start a Kontora daemon or
call a model. The existing Chromium and WebKit behavior tests run separately.

## Run comparisons

With Docker running, choose one command to run from the repository root:

```sh
make test-visual         # Compare all scenes once.
make test-visual-repeat  # Compare every scene ten times without changing PNGs.
make test-visual-update  # Capture candidates locally for human review.
```

All three commands use the same pinned Linux x64 renderer. On an Arm host,
Docker needs amd64 emulation. The first run downloads the renderer and test
dependencies. The visual commands do not write to the host `node_modules`.
Ordinary Go tests do not require Docker or Playwright.

Expected PNGs live in `internal/web/testdata/visual-baselines/linux-x64-chromium/`.
A check fails if a PNG is missing. It never creates or updates an expected PNG.
Keep the default color threshold and zero allowed differing pixels. If an
unchanged scene fluctuates, identify the changing input before changing the
comparison settings.

## iOS PWA scenes

The populated Tickets home is captured at 390 × 844 in dark and light mode.
The waiting ticket appears above In progress. Its Reply button must be usable
without scrolling. The Open selection, batch Queue sheet, blocked Run sheet,
running ticket, and Human review scenes use the same phone dataset in dark mode.
No scene confirms a write. The desktop board uses a separate seed.

The Duo scenes cover the closed home and ticket at 466 × 678, the open landscape
split at 951 × 669, and open portrait at 669 × 951. The fixture supplies a side
inset for the closed poses. Check the rail against the camera and status bar on
a device; the browser cannot measure the camera cutout.

## Review candidates

Save the failed check's pixel diff before updating, or rerun the check afterward.
Update mode replaces both local diagnostics directories and removes old candidates.
It publishes new candidate PNGs only after all captures pass. It does not change
tracked baselines.

1. Run `make test-visual-update` outside CI. Open each PNG under
   `test-results/visual-candidates/linux-x64-chromium/`. Check that the candidate
   filenames match the current scene names in `internal/web/testdata/visual.spec.mjs`.
   Account for each difference from the tracked baselines as an intended addition,
   rename, or removal.
2. For an existing baseline, compare the candidate with the tracked PNG and the
   saved pixel diff. Confirm that each change matches the intended UI change.
   For a new scene, confirm that the controls and data are visible. Check that
   the screenshot does not show loading or hover state.
3. If a candidate exposes an existing UI defect, record the defect and do not
   accept that image. Fix the defect separately before accepting a replacement.
4. Copy only human-approved PNGs into the expected image directory. Include the
   reviewed PNGs with the change. In the [Baseline review](#baseline-review)
   section of this file, record the reviewer, the date, and the scenes they approved.
5. Run `make test-visual` and `time make test-visual-repeat`. Expect ten passing
   comparisons per scene in the repeat run, with no skips or retries. Record
   the elapsed time when adding scenes.

The separate `visual` CI job only checks baselines. Leave existing PNGs
unchanged when adding scenes unless you are also reviewing an intended UI change.

## Refresh the README screenshots

Run `make test-browser-install` if you do not have the browser dependencies.
From the repository root, capture twice and keep both output directories:

```sh
capture_dir=$(mktemp -d /tmp/kontora-readme-captures.XXXXXX)
KONTORA_MOBILE_CAPTURE_DIR="$capture_dir" KONTORA_BROWSER_TEST_FILTER='^README screenshots$' make test-browser BROWSER_ENGINE=chromium
verify_dir=$(mktemp -d /tmp/kontora-readme-captures.XXXXXX)
KONTORA_MOBILE_CAPTURE_DIR="$verify_dir" KONTORA_BROWSER_TEST_FILTER='^README screenshots$' make test-browser BROWSER_ENGINE=chromium
```

Confirm that `README screenshots` passes in both runs. Compare the filenames,
dimensions, and visible ticket states in `$capture_dir` and `$verify_dir`.
Host Chromium output can vary by platform. The capture uses synthetic data
and does not start Kontora, an agent, or tmux. It does not update the docs
or visual regression baselines.

Review the five candidates at GitHub README width before copying them:

| Candidate under `$capture_dir` | Size | Destination |
| --- | --- | --- |
| `chromium/1280-dark/readme-board.png` | 1280 × 740 | `docs/dark.png` |
| `chromium/1280-light/readme-board.png` | 1280 × 740 | `docs/light.png` |
| `chromium/1280-dark/readme-summary.png` | 1280 × 820 | `docs/ticket-summary.png` |
| `chromium/1280-dark/readme-session.png` | 1280 × 540 | `docs/dark-tmux.png` |
| `chromium/1280-dark/readme-review.png` | 1280 × 920 | `docs/ticket-review.png` |

Preview the shared images in a temporary copy of the landing page:

```sh
preview_dir=$(mktemp -d /tmp/kontora-landing-preview.XXXXXX)
cp docs/index.html "$preview_dir/index.html"
cp "$capture_dir/chromium/1280-dark/readme-board.png" "$preview_dir/dark.png"
cp "$capture_dir/chromium/1280-dark/readme-session.png" "$preview_dir/dark-tmux.png"
```

Open `index.html` from `$preview_dir` in a browser. Check the board and the
full session transcript at desktop, 899 px, and phone widths. The landing page
crops the session image from the top left. After review, copy the approved
candidates to the destinations in the table.

## Baseline review

Alexander Akhmetov approved the original 12 baseline images on November 18, 2026.

On November 19, 2026, Alexander Akhmetov approved four more scenes:

- Short Archive confirmation
- Mobile Notes recovery
- Mobile completed Automation log
- Mobile terminal composer

The ten-repeat check passed all 160 comparisons in 8 minutes 41 seconds on
an Arm Mac using Docker's amd64 emulation.

On November 20, 2026, Alexander Akhmetov approved updates for the [ticket UI
changes in #106](https://github.com/worksonmyai/kontora/pull/106):

- Desktop board, mobile board, and empty mobile board
- Desktop ticket panel and recorded Assistant thread
- Mobile Notes recovery
- Read-only mobile terminal at both viewport heights

On November 24, 2026, Alexander Akhmetov approved the populated mobile board,
empty mobile board, and mobile Assistant screenshots for the In progress first
view.

On November 28, 2026, Alexander Akhmetov approved 31 baselines for the phone and
Duo redesign, including six refreshed desktop baselines. The mobile epic
screenshot did not change. All 320 repeat comparisons passed in 19 minutes
26 seconds on an Arm Mac using Docker's amd64 emulation.

On November 30, 2026, Alexander Akhmetov approved the machine tag changes to
`board-desktop-dark` and `automation-desktop-sidebar-dark`.

On December 2, 2026, Alexander Akhmetov approved the mobile dark and desktop
light Activity baselines for the [tool result changes in
#131](https://github.com/worksonmyai/kontora/pull/131).

On December 4, 2026, Alexander Akhmetov approved the `board-desktop-dark`
baseline showing merge state in the Done column, including the revised contrast
for merged cards.

On December 6, 2026, Alexander Akhmetov approved the desktop filter changes in
`board-desktop-dark`, `stats-desktop-light`, `archive-confirm-short-desktop-light`,
and `automation-desktop-sidebar-dark`.

On December 7, 2026, Alexander Akhmetov approved the Activity timeline baselines
`activity-desktop-light` and `activity-mobile-dark`.

On December 9, 2026, Alexander Akhmetov approved `ticket-panel-desktop-light`,
`activity-desktop-light`, and `assistant-recorded-desktop-light` for the desktop
ticket layout in [#192](https://github.com/worksonmyai/kontora/pull/192).

On December 9, 2026, Alexander Akhmetov approved the updated
`settings-general-mobile-light` baseline and three new desktop scenes:
`settings-general-desktop-dark`, `settings-agents-desktop-dark`, and
`settings-access-desktop-light`.

On December 9, 2026, Alexander Akhmetov approved seven updates for Bots
navigation and the sign-in wording in Server & access:

- `board-bb-desktop-dark` and `board-bb-desktop-light`
- `automation-desktop-sidebar-dark`
- `more-mobile-dark`
- `settings-general-desktop-dark`, `settings-agents-desktop-dark`, and
  `settings-access-desktop-light`

On December 9, 2026, Alexander Akhmetov approved 21 baseline updates for the
[Today navigation](https://github.com/worksonmyai/kontora/pull/200) and
[Duo controls](https://github.com/worksonmyai/kontora/pull/203). He also approved
`today-desktop-dark` and `today-mobile-light` as new baselines.

On December 9, 2026, Alexander Akhmetov approved the two floating chat scenes
`chat-bot-desktop-dark` and `chat-launcher-unread-desktop-dark`, and updates to:

- `activity-desktop-light`, `archive-confirm-short-desktop-light`, and `assistant-recorded-desktop-light`
- `automation-desktop-sidebar-dark` and `board-desktop-dark`
- `settings-access-desktop-light`, `settings-agents-desktop-dark`, and `settings-general-desktop-dark`
- `stats-desktop-light`, `ticket-panel-desktop-light`, and `today-desktop-dark`

The ten-repeat check passed all 420 comparisons in 21 minutes 30 seconds on
an Arm Mac using Docker's amd64 emulation.

On December 10, 2026, Alexander Akhmetov approved the workflow wording updates:

- `archive-list-mobile-light` and `queue-sheet-mobile-dark`
- `settings-access-desktop-light`, `settings-agents-desktop-dark`,
  `settings-general-desktop-dark`, and `settings-general-mobile-light`
- `stats-desktop-light` and `stats-mobile-light`

On December 11, 2026, Alexander Akhmetov approved the machine identity updates:

- `activity-desktop-light`, `archive-confirm-short-desktop-light`, and `assistant-recorded-desktop-light`
- `automation-desktop-sidebar-dark` and `board-desktop-dark`
- `chat-bot-desktop-dark` and `chat-launcher-unread-desktop-dark`
- `settings-access-desktop-light`, `settings-agents-desktop-dark`, and `settings-general-desktop-dark`
- `stats-desktop-light`, `ticket-panel-desktop-light`, and `today-desktop-dark`

On December 11, 2026, Alexander Akhmetov approved the epic sidebar updates:

- `automation-desktop-sidebar-dark`
- `board-bb-desktop-dark` and `board-bb-desktop-light`
- `settings-access-desktop-light`, `settings-agents-desktop-dark`, and `settings-general-desktop-dark`
- `today-desktop-dark`

On December 16, 2026, Alexander Akhmetov approved five updates for desktop
Needs input cards:

- `board-desktop-dark`, `board-bb-desktop-dark`, and `board-bb-desktop-light`
- `chat-bot-desktop-dark` and `chat-launcher-unread-desktop-dark`

He also approved five updates for the [Projects sidebar in #219](https://github.com/worksonmyai/kontora/pull/219):

- `automation-desktop-sidebar-dark` and `today-desktop-dark`
- `settings-access-desktop-light`, `settings-agents-desktop-dark`, and `settings-general-desktop-dark`

On December 16, 2026, Alexander Akhmetov approved the new
`epic-overview-desktop-dark` baseline and the updated `epic-overview-mobile-dark`
baseline. Both Epic scenes passed ten comparisons each in the pinned renderer
in 2 minutes 21 seconds. The full check and repeat stopped at
`board-bb-desktop-dark`, which also failed on clean `main`.

On December 16, 2026, Alexander Akhmetov approved six new scenes:

- `archive-ticket-desktop-dark`, `automation-editor-desktop-dark`, and `bot-reply-preview-desktop-dark`
- `new-ticket-desktop-dark`, `new-ticket-mobile-dark`, and `ticket-status-menu-desktop-dark`

He also approved updates to:

- `activity-desktop-light`, `archive-confirm-short-desktop-light`, and `assistant-recorded-desktop-light`
- `automation-completed-log-mobile-light` and `automation-desktop-sidebar-dark`
- `duo-closed-ticket-dark`, `duo-open-landscape-dark`, and `running-ticket-mobile-dark`
- `notes-recovery-mobile-light`, `stats-desktop-light`, and `ticket-panel-desktop-light`

All 49 scenes passed the full check. The full repeat run hit the 25-minute
limit. The 17 approved scenes passed ten comparisons each in the pinned
renderer in 11 minutes 42 seconds.

On December 18, 2026, Alexander Akhmetov approved the New ticket dialog
baselines: updates to `new-ticket-desktop-dark` and `new-ticket-mobile-dark`,
and the new `new-ticket-picker-desktop-light` scene. All 50 scenes passed the
full check. The full repeat run hit the 25-minute limit. The three approved
scenes passed ten comparisons each in the pinned renderer in 2 minutes
48 seconds.

On December 20, 2026, Alexander Akhmetov approved six desktop updates for the
[board card states in #238](https://github.com/worksonmyai/kontora/pull/238):

- `board-desktop-dark`, `board-bb-desktop-dark`, and `board-bb-desktop-light`
- `archive-confirm-short-desktop-light`, `chat-bot-desktop-dark`, and `chat-launcher-unread-desktop-dark`

On December 21, 2026, Alexander Akhmetov approved seven updates for ticket
states and filters on phones and Duo:

- `board-mobile-dark`, `board-mobile-light`, and `board-empty-mobile-light`
- `human-review-mobile-dark`
- `duo-closed-home-dark`, `duo-open-landscape-dark`, and `duo-open-portrait-dark`

On December 21, 2026, Alexander Akhmetov approved the Plugins button in
`stats-desktop-light` and `stats-mobile-light`. Both scenes passed ten
comparisons each in the pinned renderer in 1 minute 53 seconds. The full
check and repeat runs stopped at `assistant-recorded-mobile-dark`. The
unchanged base produced the same Assistant screenshot.

On December 22, 2026, Alexander Akhmetov approved the baseline update.
The saved comparisons from the contrast change showed four differences:

- `archive-confirm-short-desktop-light`: the Cancel button has a solid focus ring.
- `archive-list-mobile-light`: the filter buttons are 44px tall instead of 36px.
- `assistant-approval-mobile-short-dark` and `assistant-recorded-mobile-dark`:
  the Inbox, Chat and History buttons are 44px tall instead of 34px.

## Read failures

- Screenshot mismatches save actual, expected, and diff PNGs in `test-results/visual/`.
  Playwright retains recorded traces for failed scenes. If a failure is caught
  before unload and the page is still open, the test also tries to save
  `pre-cleanup.png`.
- Open `playwright-report/index.html`. If attachments do not load, use
  Playwright's `show-report` command if Node.js and the locked Playwright package
  are installed on the host. Otherwise, inspect `test-results/visual/` directly.
- Reports, traces, and screenshots stay local. The CI job must not upload them.

## Upgrade the renderer

Update the Playwright pin in `internal/web/testdata/package.json` and regenerate
its lockfile. In `hack/visual.Dockerfile`, update the Playwright image tag,
digest, and `KONTORA_VISUAL_PLAYWRIGHT_VERSION` together. Match the Go image tag,
digest, and `KONTORA_VISUAL_GO_VERSION` to `go.mod`. Capture and review candidates
with the upgraded renderer. Do not reuse images from a different renderer.

On December 8, 2026, Alexander Akhmetov asked to add the `board-bb-desktop-dark`
and `board-bb-desktop-light` baselines for the [bb layout in
#186](https://github.com/worksonmyai/kontora/pull/186) to fix CI on `main`. He
did not review the images first. They match the layout that #186 describes.
