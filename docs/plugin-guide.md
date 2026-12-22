# Lua plugins

Start with the command that matches your task. You don't need a daemon to write and test a package.

## Check your version

This site follows `main`. The CLI, daemon and examples in a release can differ from this guide.

```sh
kontora version
kontora plugin -h
kontora skills list plugins
```

If `plugin -h` lists `schema` and `test`, you can inspect the installed API 2 contract and run fixtures. If it lists only `list`, `describe`, `check`, `call`, `reload` and `new`, use the installed script guide or [upgrade before enabling API 2](plugins.md#migrate-one-plugin-at-a-time).

Check `kontora plugin new -h` separately. Older versions can run packages but only generate legacy scripts. For examples from a checkout, use the binary built from that checkout.

## Use an existing plugin

| I want to | Start here |
| --- | --- |
| Send Slack notifications | [Configure the bundled Slack channel](plugins.md#send-notifications-to-slack) |
| Wait for CI before advancing a workflow | [Wait for checks on a fixed commit](plugins.md#wait-for-github-checks) |
| Compare saved review evidence with current GitHub checks | [Set up GitHub Review](plugins.md#github-review). Refreshing checks does not advance a workflow. |
| Read and approve a Final Outcome from Telegram | [Add `review` to a Telegram channel](configuration.md#review-from-telegram). Lua is optional. |
| Show another server's views and commands | [Configure access on the ticket owner](remote.md#use-studios-plugins-on-macbook) |

## Try API 2 offline

If `plugin new -h` lists `--package`, run these commands in a scratch directory outside any watched package. Choose a directory where `report` doesn't exist.

```sh
kontora plugin new --package ./report --template action
kontora plugin lint ./report
kontora plugin test ./report
```

Read `report/plugin.lua` and `report/tests/action.json` together. Change the expected port in the fixture and run `test` again. It should fail. Restore the original port and check that the test passes.

To test the workflow separately, run `kontora skills show plugins 'Test a workflow action'`. The fixture runs Lua with scripted inputs. The simulator checks graph routes without calling Lua handlers.

## Build your integration

| Task | Guide |
| --- | --- |
| Add a button or panel | [Commands and views](plugin-development.md#add-commands-and-views), [row actions](plugin-development.md#add-row-actions) and [review reports](plugin-development.md#bind-a-view-to-a-saved-report) |
| Share a result across workflow steps | [Bind inputs](plugin-development.md#bind-workflow-inputs-and-publish-outputs) and [pass results between plugins](plugin-development.md#pass-results-between-plugins) |
| Let a Pi stage explain an accepted result | [Read-only tools](plugin-development.md#explain-accepted-evidence) |
| React to a ticket or provider change | [Lifecycle events](plugin-development.md#subscribe-to-lifecycle-events), [topics](plugin-development.md#publish-a-topic) and [signed webhooks](api.md#plugin-webhooks) |
| Connect to an external service | [Provider bindings](configuration.md#plugin-providers) and [permissions](plugin-development.md#api-2-permissions-and-resources) |
| Test without live credentials | [Fixture operations](plugin-fixture-operations.md) and [local preview](plugin-development.md#preview-a-package-with-local-libraries) |
| Upgrade an existing script | [Port a script to API 2](plugin-development.md#port-a-script-to-api-2) |

## Deploy and troubleshoot

1. Review the source and grants. [Verify and install the archive](plugins.md#install-an-api-2-package). Installation does not activate it.
2. [Reload and check the running version](plugins.md#reload-and-troubleshoot). `plugin installed` inspects saved files. `plugin inspect` reports what the daemon uses.
3. If a callback fails, [inspect the attempt](plugins.md#inspect-plugin-attempts) before retrying. A lost response does not mean the operation failed.
4. Before upgrading or removing a package, check [state migration](plugins.md#migrate-stored-state), [rollback](plugins.md#roll-back-a-package-or-downgrade-kontora) and [store maintenance](plugins.md#maintain-a-local-package-store).
