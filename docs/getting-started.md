# Getting started

Kontora runs coding agents on tickets. A ticket describes the work; a pipeline splits that work into steps such as implementation and review. The daemon is the service that starts agents and updates the board.

Start with one repository and one ticket. You do not need projects, hooks, epics, or recurring automations for this walkthrough.

## Install and check your tools

You need macOS or Linux, Git, tmux, and an installed coding agent. Sign in to the agent and check that it works before configuring Kontora. Agent usage uses your account and can incur charges.

```sh
git --version
tmux -V
```

Ticket window creation and identity checks were tested with tmux 3.4 on Ubuntu 24.04 and tmux 3.8 on macOS.
If you are upgrading an existing daemon, [drain the board before upgrading](configuration.md#upgrading-ticket-terminal-recovery).

Install with Homebrew:

```sh
brew tap worksonmyai/kontora https://github.com/worksonmyai/kontora
brew install kontora
kontora version
```

This site follows `main`. A release or Homebrew installation may have fewer commands. Check `kontora skills list` for the reference that ships with your binary. Use `kontora help COMMAND` to check a command before running it.

For a source build, see the [README](https://github.com/worksonmyai/kontora#install).

## Set up one agent

```sh
kontora setup
```

Choose your agent and the `default` pipeline. Leave the dashboard on `127.0.0.1` for local use. Consider setting concurrency to `1` while learning the workflow; the wizard starts at `3` workers.

The wizard writes four pipelines. It preselects `default` for new tickets.

| Default choice | What happens |
|--------|--------------|
| `default` | One implementation and test run, up to 30 minutes, then `human_review`. Failure pauses the ticket. |
| `implement-review-commit` | Implement, review, fix, and commit, then `human_review`. This uses more agent runs and commits before your review. |
| `implement-review` | Implement and test, then review the uncommitted changes in a separate run in the same checkout. Stops at `human_review` without a commit. |
| No default pipeline | Ordinary tickets without another pipeline run once and finish as `done` on success. There is no stage timeout. |

All four remain available regardless of your selection. Choose `plan-only` per ticket to get a plan in the ticket notes without implementation. None of the four pipelines asks the agent to push. A timeout limits duration, not spending.

These are legacy pipelines: each one runs a fixed list of agent steps. Use a [workflow graph](configuration.md#legacy-pipelines-and-graphs) to route on test results or review verdicts. If you already have tickets, [try the graph under a new name](workflow-migration.md) before changing any defaults.

The wizard's Claude arguments include `--dangerously-skip-permissions`. Kontora gives each ticket a separate checkout but does not restrict filesystem or network access. Configure agent permissions or an external sandbox before running on sensitive repositories. A `human_review` status does not prevent earlier steps from changing files or making network requests.

The usual config path is `~/.config/kontora/config.yaml`. Existing files are not overwritten. To have an agent help edit one, give it the output of `kontora setup --agent`. See [config selection](configuration.md) if you use a custom path.

Check the result:

```sh
kontora doctor
```

Resolve failed checks before starting. A busy web port can mean a daemon is already running. `doctor` does not check agent authentication or parse stage prompt templates.

If you already have a config or use the stock Docker profile, [print and merge a starter recipe](configuration.md#adding-a-starter-recipe).

## Start the daemon

```sh
kontora start
```

Keep this terminal open. The command runs until Ctrl-C. It can pick up existing `todo` tickets as soon as it starts.

Open http://127.0.0.1:8080 for the board. A different configured port changes that URL.

To show the board beside bb's navigation, open http://127.0.0.1:8080/?ui=bb. The `ui=bb` hint is not saved. It applies while the page URL has it, including after reloads, filter changes and ticket navigation:

- At desktop widths, the sidebar runs the full height and holds **New ticket** and **Upload**. The header keeps search, **Filter**, and the running count.
- The header has no sidebar, command palette, Assistant, or theme button. The command palette (⌘K on a Mac, Ctrl+K elsewhere) and Assistant (⌘J or Ctrl+J) shortcuts still work.
- The Assistant starts closed. The normal board's saved sidebar state and the Assistant's open state and width do not change. Chats and the Assistant permission mode are shared with the normal board.
- Colors follow the device's light or dark setting. In this layout, Settings and the phone **More** page do not offer theme controls, and the `web.theme` setting does not change.
- **Browser** opens the same page without the hint in a new window. **Copy link** also copies the link without the hint.
- In the phone layout, for example below 768 px wide, the colors and the theme handling change. The other phone controls stay the same.

Open a URL without `ui=bb` to get the normal board back.

On desktop, click a project under **Projects** to show only that project. Command-click on a Mac or Ctrl-click elsewhere to add or remove a project.

In the command palette (Command+K or Ctrl+K), type `filter` to see the available filters, or type a value such as `unmerged`. Press Tab to open the list for a filter. Press Enter on a value to replace the current values for that filter, or Command+Enter or Ctrl+Enter to add or remove it. Last activity accepts one value, such as `6h` or `2026-12-01..now`.

Open the palette with an empty query to change, remove, or save the active filters.

## Create a draft, then run it

On the web board, select **New ticket**. Type a title, then select **Project** to choose a configured project or enter a repository path. **Save draft** keeps the ticket Open without starting it. On desktop, open the draft and select **Run…** to review the saved run settings. Select **Run** to start, or **Queue** if a dependency still blocks it. On a phone, use **Queue** on the draft’s board row to run with its saved settings.

To queue work at creation, choose **Queue** and select **Queue ticket**. This works even when automatic pickup is off. A scheduled ticket stays Open until its scheduled time, then becomes Queued and follows the automatic pickup setting.

To create a draft from the command line, enter your repository's main checkout in another terminal:

```sh
cd ~/projects/myrepo
kontora new --status open "Add a health check endpoint"
```

The command prints an ID. Replace `TICKET_ID` in the remaining commands with that ID.

```sh
kontora edit TICKET_ID
```

Add enough detail to judge the result. For example:

> Add `GET /health` to the existing HTTP server. Return status 200 and the JSON body `{"status":"ok"}`. Add a test. Do not change authentication for other routes.

Check the ticket, then start it:

```sh
kontora view TICKET_ID
kontora run TICKET_ID
```

`open` is a draft. `todo` is eligible to run. Without `--status open`, `kontora new` creates a `todo` ticket, which the daemon normally picks up immediately.

Kontora creates the work branch from the repository's default branch, not necessarily your checked-out branch. Use `--base-branch BRANCH` at creation when the work must start elsewhere. Uncommitted changes in your checkout are not copied into the ticket's worktree.

## Follow the run

Use the web board or run `kontora` for the terminal board. These commands also help:

| Command | Use |
|---------|-----|
| `kontora view TICKET_ID` | Read status, notes, and the current stage. |
| `kontora logs TICKET_ID` | Read the latest stage output. |
| `kontora attach TICKET_ID` | Open the live terminal. |
| `kontora changes TICKET_ID` | List commits and committed file changes. |
| `kontora pause TICKET_ID` | Stop the ticket and keep its work for later. |

On failure, read the error and logs before retrying. For an interrupted run,
use **Retry** or **Run again** in the dashboard or send `kontora retry TICKET_ID`
to the running daemon. The daemon checks that the previous work stopped before
starting a replacement. See [retry](cli.md#kontora-retry-ticket_id) for daemon
connections and offline limits.

## Review and finish

On success, the starter pipelines stop in `human_review`. Read the ticket notes for review findings or a plan. `human_review` does not mean approval and can release dependent tickets. Do not use a `plan-only` ticket as a dependency that must wait for implementation or human approval.

For a primary ticket in Human review, open **Changes** and look under **Review the worktree** for the repository and branch. If either is missing, the panel says which one. From the command line, use `kontora view TICKET_ID` to look up the repository and branch.

On the daemon host, run `git worktree list` from the stored repository. Find the ticket's branch and enter that worktree's directory.

For `plan-only`, read the plan and confirm the worktree is unchanged. If you accept the plan, run `kontora done TICKET_ID` and skip the commit and integration steps below.

The `default` and `implement-review` pipelines leave changes uncommitted. Inspect each layer separately:

```sh
git diff --cached HEAD
git diff
git ls-files --others --exclude-standard
```

Read the listed untracked files directly and run any remaining checks in the worktree. A single `git diff HEAD` can hide a staged change that an unstaged change reverses.

**Changes** and `kontora changes` show only committed branch changes. An empty committed comparison does not mean the worktree is clean.

Kontora does not automatically merge the branch. Commit and integrate the changes using your repository's normal process. Push or open a pull request only when you intend to publish.

After accepting and saving the work:

```sh
kontora done TICKET_ID
```

Completion removes a clean worktree but keeps the branch. Kontora preserves a worktree with uncommitted changes. `done` does not commit or merge for you.

On the desktop board, the Done column marks branches that local Git checks report as unmerged. An edited squash merge can still show this mark.

For another edit pass, add requirements to the ticket's notes and retry the appropriate stage. If you use Plannotator, the [review integration](configuration.md#reviewing-the-code) can send feedback to a rework stage.

## Set defaults for your repositories

A project entry saves you from selecting a pipeline for every ticket. Add one under `projects:` in your existing config:

```yaml
projects:
  myrepo:
    path: ~/projects/myrepo
    pipeline: default
```

Use the main checkout's absolute path, or a path beginning with `~`. A linked worktree or subdirectory does not match that project entry. From elsewhere, create tickets with `--path ~/projects/myrepo`.

An optional project `agent` overrides the agent on every pipeline step. Leave it out when different steps should use different agents.

For repositories without a project entry, `default_pipeline` chooses the workflow. Without that setting, those tickets run standalone and can finish without human review. Config changes affect future tickets; they do not replace a pipeline already stored on a ticket.

See [Configuration](configuration.md) for complete examples, models, wrappers, and reload behavior. Read [Remote access](remote.md) before exposing the dashboard beyond your machine.
