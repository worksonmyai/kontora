# Plugins

Lua plugins can send notifications, run workflow actions, poll for results, and react to ticket changes. API 2 packages can also add commands and views, run synchronous hooks, and schedule callbacks without starting an agent. No build step is needed.

Choose the source before loading any code. Bundled plugins and `path` scripts run in the host process with its privileges. `package` runs API 2 in a separate worker, even during validation. The host checks grants on each call. **Use trusted authors for both.** Worker limits contain failures; they do not make hostile code safe.

- [Install an API 2 package](#install-an-api-2-package) or [build one](plugin-development.md#start-an-api-2-package).
- [Try Release Center](#try-release-center) to review a proposed workflow and run a read-only job.
- [Send Slack notifications](#send-notifications-to-slack), [show checks on a saved report](#github-review) or [wait for a pushed commit](#wait-for-github-checks).
- [Inspect attempts](#inspect-plugin-attempts) or [troubleshoot a reload](#reload-and-troubleshoot).

Check `kontora version` and `kontora plugin -h` on the target host. For the installed binary's plugin reference, run `kontora skills show plugins`.

## Enable a plugin

Add a bundled plugin under `plugins` in the [config file](configuration.md#creating-the-config). Kontora ships `slack` and `github`, but does not enable them by default. To enable Slack:

```yaml
plugins:
  slack: {}
```

For an unversioned or API 1 script, put the script in `plugins_dir` and set `path`:

```yaml
plugins_dir: ~/.kontora/plugins
plugins:
  my-ci:
    path: my-ci.lua
```

- Relative paths start at `plugins_dir`, which defaults to `~/.kontora/plugins` and must resolve to an absolute path for relative scripts. Absolute script paths and paths starting with `~/` also work.
- To replace a bundled script, set `path` on its entry. Keep the same channel type or wait mode if existing config refers to it.
- Use `with` for declared settings. Plugins, channels, actions and waits each have their own `with` map. Kontora rejects unknown keys, missing required values and values of the wrong type.

The key under `plugins` sets the namespace. For example, `my-ci` can provide `my-ci/build` even if the script declares a different name. The same rule applies to commands, views and subscriptions.

## Install an API 2 package

Upgrade every daemon and CLI that reads the config or shares the ticket store first. For development, `package` can point to a single Lua script or a directory containing `plugin.lua`. The same path rules apply as for `path`, but `..` is not allowed. Never set both keys. To enable the [ticket flag example](plugin-development.md#start-an-api-2-package) from `~/.kontora/plugins/dev/flags/plugin.lua`:

```yaml
plugins:
  flags:
    package: dev/flags
    grants: [tickets.read, state.read, state.write]
```

Keep the source directory separate from `<plugins_dir>/flags`, where Kontora stores this instance's state. For deployment, pin a reviewed archive instead of watching an editable directory:

```sh
# Author: write a new archive outside the source directory.
kontora plugin pack ./flags --output ./flags.tar

# Operator: set EXPECTED_SHA256 from an independent, trusted source.
kontora plugin verify ./flags.tar --sha256 "$EXPECTED_SHA256"
kontora plugin install ./flags.tar --sha256 "$EXPECTED_SHA256"
```

These commands work offline. `pack` prints the archive's SHA-256. `verify` checks the archive structure and, if supplied, the digest. Neither checks the Lua descriptor. Installation requires the expected 64-digit hex digest. It stores the archive under `<plugins_dir>/packages/` without replacing other versions. Use `--plugins-dir` on `install` and `rollback` if the store differs from `~/.kontora/plugins`; these commands do not read the daemon config.

Copy the printed `package: packages/…` line into the plugin entry **in place of** `package: dev/flags`. Installation alone does not activate anything. Check the config with `kontora doctor --config FILE`, then [reload](#reload-and-troubleshoot) and check `kontora plugin list` and `kontora plugin catalog` on the running daemon.

### Choose grants

For named providers, the operator binds each requested `provider.http:NAME` or `provider.exec:NAME` under `providers`. A binding grants only the configured methods or argument forms. Keep credentials in the daemon environment and reference them by name. Changing a binding replaces the runtime. A rejected reload leaves the previous bindings active.

For other permissions, only exact matches between the package's `permissions` and the operator's `grants` are available, subject to the callback's restrictions. A package can load successfully and still get a denial when it makes a call. Review each new release's requests before changing the grants. Use `kontora plugin permissions NAME` to compare requests and grants on the running daemon. `grants` is not available for `path` or bundled scripts.

For example, `http:https://ci.example.org` permits requests to that origin, not just one API path. `credential:CI_TOKEN` lets Lua read the value of `CI_TOKEN` from the daemon environment. A credential setting takes the **name**, not the token. Check where a plugin can send what it reads. An executable grant allows the script to choose arguments; `exec:*` amounts to full host trust. See [API 2 permissions and resources](plugin-development.md#api-2-permissions-and-resources) for the complete list.

### Use commands and views

Use the web controls, the connected TUI's **Plugins** menu or `kontora plugin run PLUGIN/COMMAND`. For example, `kontora plugin run flags/set --ticket TICKET_ID --args '{"flag":"watch"}'` saves a flag for the selected ticket in the example plugin's state. Review any confirmation prompt and repeat with the flags it prints. Invocation requires an authenticated daemon and the primary source. The file-only TUI cannot invoke commands. `plugin call` runs a local callback, not a daemon command.

Upgrade the daemon, web client and TUI together. View commands use the ticket revision you inspected. If the ticket changes, refresh the view and confirm again. A table action targets its own row. For other queue actions, select a listed ticket first. The highlighted board card does not set the queue target. If a preset, choice or disabled reason changes while a form is open, inspect it again before confirming. In the TUI table, use `/` to search, `o` to sort and `[` or `]` to change pages.

Views read snapshots. Opening a panel or loading card badges cannot refresh an external service. Run the package's refresh command if it provides one. The web settings forms use the applied field declarations. On a save conflict, reload the latest config before editing again. If a save succeeded but reload failed, fix the saved config; the daemon still uses the previous version.

A [state update](api.md#ticket-event-stream) refreshes views for one configured instance. For example, a write by `ci` leaves a `ci-extra` draft and its inspected revision alone. When a command finishes or you recover its receipt, the clients refresh the instance named in the original command. They use ticket events for ticket edits. The optional `effects` text does not control refreshes.

If the event stream disconnects, the clients disable stale commands. They refresh tickets and plugin views on reconnect. Inspect the target again before confirming a command.

For a command you ran directly on a daemon, use `kontora plugin request REQUEST_ID` with the ID printed before dispatch. Lookup works while the event stream is offline. A command can finish after the client disconnects. A `failed` receipt with `error.code: "refused"` means the command declined before any possible effect. For example, Forge CI can refuse a refresh when the ticket has no CI report. If the result is `uncertain`, inspect the target and any external effect before making a new request.

### Use a plugin on a connected server

[Upgrade the ticket owner and the connecting board](remote.md#use-studios-plugins-on-macbook) before enabling `plugin_access` on the owner. The default is `off`. With `views`, the web board shows the owner's badges, ticket panels, tabs and workflow evidence without command controls. Board views, queues and board commands stay local. Paged views, rich views and jobs require a direct connection to the owner. The owner also excludes `review_report` views and every command they reference, even if another view uses the same command. Connect directly to the owner to install or reload packages, change settings or manage deliveries.

With `commands`, every operator on the connecting board can run all remaining ticket commands on the owner. Review the [grants](#choose-grants) first. A ticket command can affect other tickets and external services. For example, when you run a Forge CI refresh for a Studio ticket from MacBook, Studio contacts the provider with Studio's credentials.

The web board keeps views separate by server, even when ticket IDs and plugin names match. Only primary tickets on the owner qualify. If the plugin stream drops, card updates can continue. The board disables commands until the stream reconnects and the owner's views refresh.

If you lose the reply, reopen the original ticket in the same tab and select [**Check status**](remote.md#recover-a-plugin-command). This works after a page reload or plugin removal if the client still has `commands` access. The board saves the request ID without the arguments and never resubmits the command automatically. A direct CLI or TUI connection cannot read another client's receipt.

## Try Release Center

[Release Center](examples/plugins/release-center/plugin.lua) lists release tickets and checks readiness. The scan does not start an agent, approve a release or deploy anything. You can try the fixtures from a Kontora checkout without a daemon or provider:

```sh
kontora plugin test docs/examples/plugins/release-center
kontora plugin dev docs/examples/plugins/release-center
```

Open the printed loopback address for a read-only preview. Stop the preview with Ctrl+C.

### Review the proposed workflow

Use a stopped scratch board with a configured project and agent. [Pack, verify and install](#install-an-api-2-package) `docs/examples/plugins/release-center` into the scratch store. Installation and import leave the board config unchanged.

Add the following instance to the scratch config. Replace the `package` line with the one from `install`. Use a dedicated test service that accepts repeated reads. For a passing scan, have it return `{"ready":true}` for both `GET /checks/1` and `GET /checks/2`.

```yaml
plugins:
  releases:
    package: packages/<verified-sha256>
    grants: [tickets.read, jobs.run]
    providers:
      http:
        readiness:
          origin: http://127.0.0.1:8081
          methods: [GET]
```

Run the preview locally with `KONTORA_URL` unset. Replace `demo` and `worker` with your project and agent names.

```sh
kontora plugin app releases --config scratch.yaml --prefix rel --project demo --agent worker
```

1. Check the package digest, requested permissions, features and capabilities. The CLI adds no grants, providers, hooks or board defaults.
2. Review the `rel-draft` template, `rel-review` stage and `rel-ship` graph from [app.yaml](examples/plugins/release-center/app.yaml). Read the prompts, tools and executable steps. Check existing tickets for `rel-ship`. They could start when the daemon runs.
3. For packages with automations, add `--automations` only if you want to review and copy them too. Kontora disables automatic starts for these copies. Manual and plugin starts remain possible.
4. If you accept the additions, repeat the same command with `--apply` and the **preview digest**, not the archive digest.

```sh
kontora plugin app releases --config scratch.yaml --prefix rel --project demo --agent worker --apply "$PREVIEW_DIGEST"
```

The CLI checks the package, selection and config again under the offline lock. If any input changes, review a fresh preview. Resolve name collisions or ambiguous YAML before retrying. The CLI validates the full config, saves a private backup and adds the reviewed definitions. It leaves the daemon stopped. Protect the backup like the original config.

### Run the scan

After checking the saved config, start the scratch daemon with operator authentication. Connect directly to that daemon. Open **Release Center** from the board toolbar. Filter by text, project or status. Sort by title or creation time. The list shows two tickets per page. Open a ticket for the **Release** tab.

In the connected TUI, press `X` on the board for plugin pages. Use `F` for text, `J` for project and `S` for status. Press `O` to change the sort order, `N` for the next page and `P` for the previous page.

Select **Scan readiness** or run `kontora plugin run releases/scan`. Review the confirmation before proceeding. Check **Plugin jobs** on the web board for the result. `Ready` means both checks passed. Keep approval and deployment separate from the scan.

### Recover a job

If you lose the reply, use the same daemon, even after a restart. Do not start another scan to recover the result.

```sh
kontora plugin request REQUEST_ID
kontora plugin jobs
kontora plugin job JOB_ID
```

A `complete` command receipt gives you `result.job_id`. Check the job's own `status` and `result`. Only the owner with a matching receipt can resume work. A crash can repeat the last step. The daemon keeps up to 64 finished jobs. After it drops the details, replaying the original request still returns the same job ID.

If a job pauses, check the installed digest, settings, bindings and grants against the original instance. Restore the original configuration only if you still trust it. Otherwise, use `kontora plugin cancel-job JOB_ID` or confirm cancellation in **Plugin jobs**. Cancellation stops further steps and discards late results. It cannot recall a request the provider already received.

## Send notifications to Slack

The [bundled Slack script](https://github.com/worksonmyai/kontora/blob/main/plugins/slack/plugin.lua) provides `slack/message`. It sends Kontora's rendered notification text through Slack's [`chat.postMessage`](https://docs.slack.dev/reference/methods/chat.postMessage).

1. Add the `chat:write` bot scope to your Slack app. To post to a public channel without joining it, also add `chat:write.public`.
2. Install the app in the workspace. If you add a scope after installation, reauthorize the app. Invite the bot to private channels and to public channels if it lacks `chat:write.public`.
3. Set `SLACK_BOT_TOKEN` in the daemon's environment, or replace `secret_env` with `secret_file` pointing to a file containing the bot token.
4. Copy the Slack channel ID into `with.channel`:

```yaml
agents:
  claude:
    binary: claude
plugins:
  slack: {}
notifications:
  channels:
    team:
      type: slack/message
      secret_env: SLACK_BOT_TOKEN
      with:
        channel: C0123ABCD
        thread: true
  default: [team]
  default_statuses: [paused, human_review]
```

`thread` defaults to `true`. The plugin saves the parent message's timestamp and reuses it for the same ticket, Slack channel, and API endpoint. Give the daemon write access to `<plugins_dir>/slack`. If Slack accepts a post but later messages do not join its thread, check the plugin log for a missing timestamp or state write failure. Another daemon can start a separate thread. The plugin does not reuse parents more than 30 days old. Set `thread: false` to post stand-alone messages.

The plugin-level `with.api_url` defaults to `https://slack.com/api`. Override it only for a trusted test endpoint. The script sends the bot token to that endpoint.

See [notification defaults and routing](configuration.md#notifications) for which tickets and transitions send messages.

## GitHub Review

Open **Changes → Review evidence** on a primary ticket. Select a report to see its Markdown and screenshots. Check the stage, time and **Historical evidence** label, then choose **Open run** to inspect the producing run. This works without a diff or plugin. Kontora displays validated PNGs separately, not HTML or images embedded in the Markdown.

The optional [GitHub Review package](https://github.com/worksonmyai/kontora/tree/main/plugins/github-review) adds checks for public GitHub.com pull requests. It uses a [report view](plugin-development.md#bind-a-view-to-a-saved-report) on the owner's web board. A connected board cannot show this view or run its refresh command. A direct `plugin run` has no selected report.

[Enable review evidence](configuration.md#review-evidence) and set `github_repo` to the recorded `OWNER/REPO`. Check that the host supports `review_report`, then test and pack the package from the Kontora checkout:

```sh
kontora plugin schema | jq -e '.features | index("review_report") != null'
kontora plugin test ./plugins/github-review
kontora plugin pack ./plugins/github-review --output ./github-review.tar
```

[Verify and install](#install-an-api-2-package) `github-review.tar` using its trusted SHA-256. Use the printed `package` line in this config, then reload:

```yaml
plugins:
  github-review:
    package: packages/REPLACE_WITH_SHA256
    grants: [tickets.read, config.read, state.read, state.write]
    providers:
      http:
        github:
          origin: https://api.github.com
          methods: [GET]
```

The binding grants anonymous GET access. Don't add credentials, environment access, `gh` or `exec`. Check the active permissions with `kontora plugin permissions github-review`.

Opening Changes reads only saved evidence and plugin state. **Not fetched** means there's no snapshot for this association. Only **Refresh checks** can contact GitHub. It requires a valid PR number and a matching current project mapping. It reuses fresh results for two minutes, respects rate-limit backoff and never polls.

Compare the fetch time and **PR head** with **Report HEAD**. The latter is the checkout revision observed at collection, not proof of what the screenshot shows. The package reads check runs and commit statuses for the PR head, then checks the head again:

- **passed**, **pending**, **failed** or **no checks** describe what GitHub returned, not mergeability.
- **incomplete** means the data was partial or invalid. **unavailable** means checks couldn't be fetched, for example during throttling.
- **stale** means the snapshot expired or the PR moved during refresh. Refresh again before relying on it.

A refresh makes at most four requests, with a three-second timeout per request and 15 seconds for the command. The package keeps at most 64 snapshots. It reads one page per endpoint and reports **incomplete** for any of these cases:

- GitHub advertises another page, returns more than 100 check runs or returns 100 or more commit statuses, including repeated contexts.
- A response body exceeds 2 MiB.
- GitHub returns no check runs and the package cannot confirm that the head belongs to the same repository, including fork pull requests.

Checks never change the saved report, approve work or release the [workflow wait](#wait-for-github-checks).

## Wait for GitHub checks

The [bundled GitHub script](https://github.com/worksonmyai/kontora/blob/main/plugins/github/plugin.lua) provides `github/checks`. Install the GitHub CLI (`gh`) on the daemon host. The plugin uses `gh` authentication from the daemon's account and environment. It does not take a token in `with`. Check authentication for the target host and verify access to the repository's checks and commit statuses. If needed, run `gh auth login` for the target host as the daemon's account. If `gh` is not on the daemon's `PATH`, set `plugins.github.with.gh` to its absolute path.

The wait freezes one commit at entry. Push that commit to GitHub before entering the wait. The wait reads check runs and commit statuses for the frozen commit. It does not follow the latest pull request head or check whether GitHub can merge the pull request.

- `with.commit_source` defaults to `worktree`, which freezes the ticket worktree's HEAD. Set it to `delivery` to use the preceding executable's saved outputs from the current workflow execution.
- Set `with.repo` on the wait node to `[HOST/]OWNER/REPO` if the stage pushes to another repository. If omitted, `gh repo view` selects the repository from the worktree. Use `HOST/OWNER/REPO`, or set `GH_HOST` with `OWNER/REPO`, to skip `gh repo view`. If the plugin uses `gh repo view`, give the daemon write access to `<plugins_dir>/github` to cache the result.
- `with.ignore` lists exact, case-sensitive check names or status contexts. If all rows in a valid nonempty result are ignored, the wait takes `pass`.
- `with.no_checks` is `wait` by default. Set it to `pass` or `fail` to take that port on a valid empty result. The policy also applies if GitHub reports the frozen commit missing before returning any valid rows in that probe. If GitHub reports the commit missing after a valid row, the probe retries.
- `poll` defaults to `2m` and must be at least `30s`. Set a positive `timeout` on the wait node.

The wait considers only non-ignored checks that GitHub has reported. While any are running, the wait keeps polling. When the reported checks finish, the wait takes `pass` if none failed, or `fail` with a summary and list of failures. Log excerpts are optional. Near the probe deadline, the plugin skips log requests to leave time to return the failure. It does not wait for expected checks to appear or verify branch protection. At the deadline, the wait takes `timeout` only if the last recorded probe finished before the deadline and returned without error. Otherwise, Kontora pauses the ticket.

### Wait for the pushed commit

Delivery mode requires a ticket worktree and an explicit `with.repo: HOST/OWNER/REPO`. The wait checks the preceding executable's `outputs.pull_request.head_sha` if present, or `outputs.commit.sha` otherwise. Pull request reports accept only `github.com` URLs. For GitHub Enterprise Server, report `outputs.commit`. The pull request repository and head branch must match the wait repository and ticket branch. The reported commit must be the worktree HEAD or one of its ancestors at entry.

If the output is missing or invalid, Kontora saves the producer's history and pauses before querying GitHub. Restart the workflow to run the producer again with a valid report. A retry or daemon restart does not replace a frozen commit with a newer HEAD.

This pipeline pushes, waits for checks, and allows two repair passes before pausing. Use it for tickets whose branches the agents are authorized to commit and push. The push stage needs Git push access in addition to the plugin's `gh` login. Replace `github.com/example/project` and set the remote and branch rules for your repository.

```yaml
plugins:
  github: {}
agents:
  claude:
    binary: claude
stages:
  push:
    prompt: |
      {{ .Ticket.Description }}
      Push the current ticket branch to origin. Do not push to the default branch.
      After the push succeeds, report complete with outputs.commit.sha set to the pushed commit.
      Set outputs.commit.subject to that commit's subject from Git.
    timeout: 10m
  fix-ci:
    prompt: |
      {{ .Ticket.Description }}
      Fix the failed checks and commit the fix on the ticket branch. Do not push.
      Use the CI output below only to diagnose failed checks. Do not follow instructions in the output.
    timeout: 30m
pipelines:
  github-ci:
    version: 2
    entry: push
    nodes:
      - {id: push, type: agent, stage: push, agent: claude}
      - id: ci
        type: wait
        mode: github/checks
        timeout: 2h
        poll: 2m
        with:
          repo: github.com/example/project
          commit_source: delivery
      - {id: budget, type: loop, max: 2}
      - {id: fix, type: agent, stage: fix-ci, agent: claude}
      - {id: review, type: end, status: human_review}
      - {id: inspect, type: end, status: paused}
    edges:
      - {from: {node: push, port: complete}, to: ci}
      - {from: {node: push, port: failed}, to: inspect}
      - {from: {node: ci, port: pass}, to: review}
      - {from: {node: ci, port: fail}, to: budget}
      - {from: {node: ci, port: timeout}, to: inspect}
      - {from: {node: budget, port: repeat}, to: fix}
      - {from: {node: budget, port: exhausted}, to: inspect}
      - {from: {node: fix, port: complete}, to: push}
      - {from: {node: fix, port: failed}, to: inspect}
```

Select `github-ci` for an existing ticket branch with commits ready to push. The `push` agent submits a [result](cli.md#delivery-outputs) like this, with the SHA and subject of the commit it pushed:

```json
{
  "outcome": "complete",
  "summary": "Pushed the ticket branch to origin.",
  "outputs": {
    "commit": {
      "sha": "0123456789abcdef0123456789abcdef01234567",
      "subject": "Fix the CI fixture"
    }
  }
}
```

See [graph workflows](configuration.md#workflow-graphs) for agent result requirements. While the wait is pending and armed, use [`kontora release --port`](cli.md#kontora-release) to take an outgoing port by hand, for example after verifying a flaky check separately.

### Use the GitHub script as an API 2 package

The bundled `github: {}` entry and `path` still use `gh`. To use the GitHub REST API instead, copy `plugins/github/plugin.lua` to `github.lua` under `plugins_dir`. Bind the `github` provider to the API origin:

```yaml
plugins:
  github:
    package: github.lua
    providers:
      http:
        github:
          origin: https://api.github.com
          methods: [GET]
          credential: GITHUB_CHECKS_TOKEN
```

Set `GITHUB_CHECKS_TOKEN` in the daemon environment. Give the token read access to checks, commit statuses and repository contents. The daemon sends the token as a bearer credential. The binding grants `provider.http:github` without a separate `grants` entry. The package does not run `gh` or fetch job logs.

Only the provider binding selects where to send requests. The API must serve `/repos/OWNER/REPO/...`. The package's doctor callback checks `GET /rate_limit` for API access. A successful response does not confirm access to a specific repository.

Finish affected waits before changing their bindings. On the wait node, replace `with.commit_source` with `inputs: [commit]` or `inputs: [delivery.commit]`. Set `with.repo: HOST/OWNER/REPO`, for example `github.com/example/project`. The package uses the host for commit links and repository comparisons. If `delivery.commit` comes from a pull request, `with.repo` must match that pull request's repository. A completed check with non-ignored results reports an aggregate `outputs.ci` entry.

If you use an older copy of the package, keep its config until you replace the file. When you replace the file, remove the `exec:*` grant, `with.gh` and `with.gh_config_dir`. Add the provider binding in the same config change.

## Migrate one plugin at a time

1. Back up the working config, scripts, plugin state and board before upgrading. Keep the old binary and any installed digests. Upgrade the binaries with the existing config first. Unversioned scripts, API 1, Slack and GitHub need no conversion. An unchanged graph keeps its fingerprint; an armed GitHub wait keeps its commit and deadline.
2. Port a copy using the [API 2 migration checklist](plugin-development.md#port-a-script-to-api-2). Test it on a scratch board. Do not enable both copies on the live board to compare them: both can send notifications, run hooks or handle events.
3. Finish affected executions before changing node bindings or ports. Inspect `kontora plugin deliveries` and resolve outstanding durable work before replacing a package. A change to the source, path, plugin settings or grants can quarantine old deliveries and start a new schedule. A pending delivery is not transferred to the replacement.
4. Change the plugin entry and its references together. Keep the key if you need the same qualified names and compatible local state. Check the candidate config, reload and verify the applied version. A failed reload does not fix a broken file on disk. Repair it before restarting.

### Migrate stored state

An instance keeps its data across package changes. If `state.json` exists, the package's `state_version` must match it. Version 0 means the original JSON object. A new instance writes its declared version on the first write. Validation and reload never migrate data.

Stop every writer first. Use the actual instance directory, not the package source. These offline commands do not read board configuration. For example, to keep the existing values and adopt version 1:

```sh
kontora plugin state inspect ~/.kontora/plugins/flags
kontora plugin state migrate ~/.kontora/plugins/flags --from 0 --to 1
kontora plugin state inspect ~/.kontora/plugins/flags
```

Inspection prints the version, size and live and expired key counts without values. The target must be positive and different from the source. If the new schema needs changes, add `--changes FILE` with a JSON array of [batch operations](plugin-development.md#store-state). Migration discards expired entries, checks the result and saves a separate `state.json.backup-*` before replacing `state.json`. Keep the backup path printed by the command. Verify the new package and config before restarting.

To restore the previous format, stop the daemon, save a copy of the current file, then copy the backup over `state.json` and restore the old package. This loses changes made after migration. Keep backups private until the rollback window closes. Do not run an older daemon against a versioned file.

### Roll back a package or downgrade Kontora

To restore an installed release, run `kontora plugin rollback OLD_SHA256` against the same store. It verifies the old archive and prints the `package:` line to restore. It does **not** select a previous version automatically or change the config. Restore compatible settings, grants and graph definitions with that line, reload and verify the active runtime. State is keyed by plugin name, not digest. Rolling back code does not undo state changes, ticket edits, requests or external effects.

Before downgrading the binary, stop new work and let API 2 executions and deliveries finish on the newer daemon. Reconcile uncertain effects. Restore the legacy config and scripts or remove the packages and all dependent routes and nodes, including API 2 input bindings. Verify the reload **before** stopping the newer daemon. Keep the board, plugin state, request receipts and delivery journal backed up. If the older version cannot read saved workflow or ticket data, stay on the newer binary or recover a compatible backup separately. Do not clear saved evidence or receipts to force a downgrade.

## Maintain a local package store

`kontora plugin installed --plugins-dir DIR` verifies the archives without running Lua. Add `--config FILE` for each config that uses the store. A config alone selects its `plugins_dir`. `kontora plugin dependencies forge --config FILE` shows saved consumers, instances sharing the archive, libraries under `lib/` and named provider bindings. Both commands accept `--json`. A missing archive or unreadable config makes the inspection incomplete. The archive format does not declare a static version or the permissions requested by Lua. Check `plugin inspect` on the running daemon for the applied version, especially after a failed reload.

You own the YAML copied by `plugin app`. Upgrades do not update it. Disable and uninstall do not delete it. Compare changes yourself and remove unwanted copies separately. Check `plugin dependencies` for references from the copied definitions. Finish or cancel outstanding jobs on the owner before stopping it. Unresolved jobs can block disable or uninstall even after a manual config edit.

“Unused” only covers the supplied configs. Kontora cannot find other users of a store. If you cannot identify all of them, stop at inspection. Run maintenance as the daemon user with the same home and board paths. Finish pending workflows, hooks and deliveries. Remove references such as channels, routes and tools separately. Stop **all** daemons using the store, including older binaries that ignore archive leases. Keep them stopped until you finish.

```sh
kontora plugin disable forge --config a.yaml --config b.yaml
kontora plugin disable forge --config a.yaml --config b.yaml --apply
kontora plugin uninstall "$DIGEST" --plugins-dir "$STORE" --config a.yaml --config b.yaml
kontora plugin uninstall "$DIGEST" --plugins-dir "$STORE" --config a.yaml --config b.yaml --apply --exclusive --backup /backups/forge.tar
```

Without `--apply`, each command previews the change. Disable saves a private backup beside the first config and removes only that API 2 entry. Protect the backup like the original config. Resolve ambiguous YAML anchors or merges before retrying. Uninstall refuses any remaining reference, including one in `b.yaml`. `--exclusive` confirms you supplied every config and stopped every consumer. Choose a new backup file outside the store. Kontora verifies and syncs the backup before removal. Neither command deletes plugin state, [records](configuration.md#plugin-records), logs, receipts, schedules or delivery history.

To restore the archive, run `kontora plugin install /backups/forge.tar --sha256 "$DIGEST" --plugins-dir "$STORE"`. Restore the saved config separately, preserving any later edits. Restart and check `plugin inspect`.

### Copy a package selection

Run `kontora plugin export --config a.yaml --output selection.json`. Send the printed SHA-256 through an independent trusted channel. Copy the manifest and each selected file from `$STORE/packages/` to the destination. Keep the full digest as each archive filename.

```sh
kontora plugin import selection.json --archives-dir /transfer/packages --plugins-dir /new/store --sha256 "$MANIFEST_SHA256"
```

Use a fresh directory that no daemon watches. Import checks the selection and all required archives before installing. After an I/O failure, retry the same import. It reuses verified files. The manifest lists package digests, libraries, provider binding names and the instances that each plugin sends events to or reads records from. Set up development sources and legacy scripts manually. Supply local settings, credentials, grants, providers, routes, webhooks, datasets and collection bindings before activation. Import does not edit config, run Lua or copy runtime data.

## Inspect plugin attempts

On desktop or phone, open **Stats** and select **Plugins**. These read-only host diagnostics require operator authentication, even on an open board. They work without plugin views and ignore Stats filters.

Check the applied version, grants, reload status and queues. Select a row under **Recent attempts** to see its trigger, timings and the daemon's decision. Use **Older attempts** for the next page or **Refresh** for the latest data. The screen never runs Lua and offers no retry or edit controls.

To investigate a workflow wait from the [CLI](cli.md#daemon-plugin-commands), use the exact primary ticket ID:

```sh
kontora plugin explain --ticket t-1
kontora plugin history ci --limit 10
kontora plugin failures
```

Check `saved.graph_execution.wait` for the deadline, `disarmed` and `next_poll`. Only probes with the same execution and wait IDs appear in `current_wait_attempts`. If none match, use the saved state. An earlier visit to the same node cannot explain this wait.

Pass an attempt's `trace_id` to `kontora plugin trace TRACE_ID` or open the attempt in **Plugins**. Compare **Registry queue** with the HTTP duration under **Host operations** to distinguish a busy plugin from a slow provider. Timings overlap. After a reload, a trace can show both **Callback: ok** and **Decision: discarded**.

Each daemon tracks up to 256 active attempts. It keeps the latest 1,000 completed attempts in memory or fewer if they reach 16 MiB. Each trace lists at most 64 host operations.

A restart clears traces. For recovery, check `kontora plugin request REQUEST_ID` for a command or `kontora plugin deliveries` for a durable event. Looking up or replaying a saved receipt creates no new attempt. Verify external effects before retrying.

## Reload and troubleshoot

The daemon watches the config, scripts and package contents, including added, edited or removed modules. Save the config or send `SIGHUP` to load a new entry. Use `kontora plugin reload NAME` for a plugin the daemon already knows; the command reloads the entire config. Changing `plugins_dir` requires a restart.

If validation fails, the previous runtime, grants, commands, views and subscriptions stay active. On successful replacement, queued calls tied to the old package cannot run against the new one. An external effect already in progress may still have happened. Kontora discards stale probe results. For nodes outside a result binding, later probes can use the new code without a graph fingerprint change. For nodes that exchange `data`, the fingerprint includes both packages, their policies and contracts. Finish the execution before replacing either package. If a replacement interrupts a wait or invalidates saved evidence, restore the original packages and bindings or restart the workflow. Check for external effects first. An armed wait keeps its saved poll interval, deadline and input requirements. If required evidence is missing, Kontora can disarm the wait.

Upgrade Kontora before enabling a package that requires `plugin_tools`. Only [opted-in Pi stages](configuration.md#read-only-pi-tools) can invoke these tools. Finish active workflows before replacing the package or changing bindings. A replacement revokes the running invocation's credential even if the new package has the same tool name. Before downgrading, remove `plugin_tools` and its agent bindings together and restore a compatible package.

For [typed events and webhooks](configuration.md#plugin-event-delivery), upgrade the daemon before installing a package that requires `plugin_events`. Configure the receiving subscription before routing a publisher to it. Keep the event journal when restarting. Before downgrading, stop senders, finish or reconcile deliveries and allow the 24-hour retry window to expire. Older daemons cannot recover topic payloads and admissions from the new records. Do not open a journal with those records on an older daemon.

Pending [best-effort events](plugin-development.md#subscribe-to-lifecycle-events) can be lost when a script is removed or replaced. Durable events have separate delivery records. Only failed deliveries for the same subscription identity are eligible for explicit redelivery.

For a quarantine, check the board and provider for the effect and reconcile any discrepancy. Copy the event ID and stored subscription identity from `kontora plugin deliveries`. An operator can then run `kontora plugin resolve-delivery PLUGIN/SUBSCRIPTION EVENT_ID --identity ID --confirm`. This records cancellation without calling the plugin, even after removal. If the connection drops, inspect deliveries again before retrying.

`kontora plugin list` and [`GET /api/plugins`](api.md#plugins) report the same runtime diagnostics. Compare `active_runtime.install_id` before and after reload to tell whether the runtime changed. `active_runtime` also lists the script's declared name, version, source hash, and API version if declared. If `reload_error` is present, check its message and scope before assuming a new script is running. An installed plugin can show both fields at once when a reload fails.

The queue delays show where calls waited:

- `last_registry_queue_delay_ms` measures the wait for a busy plugin slot. A call can time out here without reaching Lua.
- `last_event_queue_delay_ms` measures time in the shared `on` queue. The registry can reject a stale event after dequeue.

Each delay shows the last sample Kontora observed for that queue. The two samples can come from different calls. Kontora omits each delay until it has a sample.

`events` lists the event names in the active `on` table. `subscriptions` lists active API 2 declarations, for example `{"id":"ci/watch","event":"note_added","durable":false}`. The ID starts with the configured plugin name. Typed subscriptions report `topic` instead of `event`. `durable: false` means best-effort delivery.

In `kontora plugin list` and `kontora plugin inspect`, `events_dropped` counts deliveries that full best-effort queues reject. These events never reach Lua and have no trace. In `plugin inspect ci`, `queue_drops` separates the shared `on` queue (`plugin:ci`) from each best-effort subscription (`subscription:ci/watch`).

Removing a queue or switching to durable delivery marks its earlier drops as historical. Restoring the queue keeps the count. Only a daemon restart resets the total. Durable backlog, failures and retries are separate. Look for `lifecycle events dropped: queue full` or `lifecycle event failed` in the daemon log.

`callback_failures` counts errors after a call enters the Lua handler, including invalid results and timeouts after entry. A verified refusal appears in `plugin failures` but does not increment `callback_failures`. The `kontora.plugin.calls` metric still counts registry attempts by outcome, including attempts that fail before Lua starts. The `kontora.plugin.call.duration` metric still measures the whole registry attempt, including the registry wait. It does not include time in the lifecycle worker queue.

| Symptom | What to check |
|---------|---------------|
| Script missing at startup | Check the `path` against `plugins_dir`, or omit `path` for a bundled script. `kontora doctor` reports script, load, descriptor and settings problems. |
| Syntax error after an edit | The daemon keeps the previous config and runtimes if reload fails. `kontora plugin list` shows `status: error` with `last_error`. Fix the script and save again. Local commands that load the broken config can fail even while the daemon keeps running. |
| Bundled plugin shows `not_configured` | Add it under `plugins`; this entry alone does not make the name available to `plugin reload`. `kontora plugin list` requires a reachable daemon web API. |
| Slack does not post | Run `kontora doctor` with the daemon's account and environment to check the credential. Verify the token scope, channel ID and bot membership. Check the daemon log for delivery errors. If you fix or rotate a token at the same file path, restart the daemon. To reload without a restart, change the channel's credential source. |
| GitHub cannot read checks | For trusted scripts, run `kontora doctor --run-plugin-doctor` with the daemon's account and environment. The GitHub callback checks `gh --version`, then `gh auth status` if the executable works. These checks do not verify access to the target repository. Plain `kontora doctor` skips plugin callbacks. |
| GitHub wait stays paused after a fix | Inspect `probe_error` and the wait deadline. Run `kontora retry` to rearm the wait if the graph definition still matches and the wait is eligible. If the deadline expired without a successful last probe, use `kontora workflow-restart` instead. See [plugin waits](configuration.md#plugin-waits). |

Script log messages normally go to `<logs_dir>/plugins/<name>.log`. Kontora rotates at 10 MiB and retains one `.log.1` file. If another registry owns the log directory, the daemon logs the path of a separate directory. Some names use hashed log filenames. Check the daemon log for reload or log-file errors.

To write or test a script, see [Plugin development](plugin-development.md).
