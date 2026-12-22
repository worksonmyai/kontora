// Run separately with a Pi SDK installed under a temporary npm prefix:
// KONTORA_PI_SDK_DIR=/path/to/node_modules/@earendil-works/pi-coding-agent \
//   node --test internal/daemon/testdata/pi_extension.sdk.test.mjs
// No provider transport is used.

import assert from "node:assert/strict";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import test from "node:test";
import { pathToFileURL } from "node:url";
import { pluginToolServer } from "./pi_plugin_tools.mjs";

assert.ok(process.env.KONTORA_PI_SDK_DIR, "Set KONTORA_PI_SDK_DIR to the isolated npm installation");
const sdkDir = path.resolve(process.env.KONTORA_PI_SDK_DIR);
const sdkImport = (file) => import(pathToFileURL(path.join(sdkDir, file)).href);
function sdkDependency(name) {
  // npm may install Pi's dependencies alongside the SDK or underneath it.
  for (const root of [path.join(sdkDir, "node_modules"), path.resolve(sdkDir, "../..")]) {
    const entry = path.join(root, name, "dist/index.js");
    if (existsSync(entry)) return import(pathToFileURL(entry).href);
  }
  throw new Error(`Missing SDK dependency: ${name}`);
}
const { createAgentSession, createExtensionRuntime, createEventBus, ModelRuntime, SessionManager, SettingsManager } = await sdkImport("dist/index.js");
const { loadExtensionFromFactory } = await sdkImport("dist/core/extensions/loader.js");
const { wrapToolDefinition } = await sdkImport("dist/core/tools/tool-definition-wrapper.js");
const { Agent } = await sdkDependency("@earendil-works/pi-agent-core");
const { convertToLlm } = await sdkImport("dist/core/messages.js");
const { InteractiveMode } = await sdkImport("dist/modes/interactive/interactive-mode.js");
const { AssistantMessageEventStream, validateToolArguments } = await sdkDependency("@earendil-works/pi-ai");
const sdkVersion = JSON.parse(readFileSync(path.join(sdkDir, "package.json"), "utf8")).version;
const raw = readFileSync(process.env.KONTORA_PI_SDK_TEST_SOURCE || new URL("../pi_extension.js", import.meta.url), "utf8");
const factory = new Function(raw.replaceAll("__CHECKPOINT_THRESHOLD__", "1")
  .replaceAll("__CHECKPOINT_ENABLED__", "true").replaceAll("__WAIT_MARKER_PATH__", '""')
  .replace("export default function", "return function"))();
const usage = { input: 200, output: 10, cacheRead: 0, cacheWrite: 0, totalTokens: 210,
  cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } };
const checkpointArgs = { completed_phase: "one", next_phase: "two" };

function fixture(t, automation = false, graph = false, wait = false, overrides = {}) {
  const cwd = mkdtempSync(path.join(tmpdir(), "kontora-pi-sdk-"));
  const resultFile = path.join(cwd, "result artifact 雪.json");
  const env = { KONTORA_RESULT_VERSION: wait ? "3" : graph ? "2" : "1", KONTORA_INVOCATION_ID: "sdk-invocation",
    KONTORA_RESULT_TICKET: automation ? "" : "sdk-ticket", KONTORA_RESULT_STAGE: automation ? "" : "review", KONTORA_RESULT_FILE: resultFile,
    KONTORA_RESULT_AUTOMATION: automation ? "sdk-automation" : "", KONTORA_RESULT_RUN_NUMBER: automation ? "7" : "",
    KONTORA_RESULT_VERDICTS: graph ? '["approve","changes"]' : "",
    KONTORA_RESULT_ALLOW_OUTPUTS: graph && !automation ? "1" : "", KONTORA_ARTIFACT_DIR: "", KONTORA_ARTIFACT_TITLE: "",
    KONTORA_PLUGIN_TOOLS: "", KONTORA_PLUGIN_TOOL_TOKEN: "", KONTORA_PLUGIN_TOOL_URL: "",
    KONTORA_WORKFLOW_EXECUTION_ID: graph ? "workflow-1" : "", KONTORA_NODE_VISIT_ID: graph ? "visit-2" : "",
    KONTORA_DEFINITION_FINGERPRINT: graph ? "abc123" : "",
    KONTORA_WAKE_MAX: wait ? "3" : "", KONTORA_CHECK_TIMEOUT: wait ? "1m" : "", ...overrides };
  const previous = Object.fromEntries(Object.keys(env).map((key) => [key, process.env[key]]));
  Object.assign(process.env, env);
  const originalFetch = globalThis.fetch;
  let networkAttempts = 0;
  globalThis.fetch = () => { networkAttempts++; throw new Error("Network disabled in Pi regression"); };
  t.after(() => {
    globalThis.fetch = originalFetch;
    for (const key of Object.keys(env)) {
      if (previous[key] === undefined) delete process.env[key];
      else process.env[key] = previous[key];
    }
    rmSync(cwd, { recursive: true, force: true });
    assert.equal(networkAttempts, 0);
  });
  return { cwd, resultFile, env };
}

function assistant(model, content, stopReason = "stop") {
  return { role: "assistant", content, api: model.api, provider: model.provider, model: model.id,
    usage, stopReason, timestamp: Date.now() };
}

function streamMessage(message) {
  const stream = new AssistantMessageEventStream();
  queueMicrotask(() => { stream.push({ type: "done", reason: message.stopReason, message }); stream.end(); });
  return stream;
}

for (const [callback, publish] of [["complete", true], ["error", true], ["complete", false], ["error", false]]) {
  test(`installed SDK ${sdkVersion}: real ${callback} callback, terminal=${publish}`, { timeout: 5000 }, async (t) => {
    const { cwd, resultFile } = fixture(t);
    const trace = [];
    let requests = 0, shutdowns = 0, settled = 0;
    const callbackDone = Promise.withResolvers();
    const runtime = createExtensionRuntime();
    const extension = await loadExtensionFromFactory((pi) => {
      const observed = Object.create(pi);
      observed.on = (name, handler) => pi.on(name, (event, ctx) => {
        if (name !== "turn_end") return handler(event, ctx);
        const context = Object.create(ctx);
        context.compact = (options) => ctx.compact({ ...options,
          onComplete: (result) => { trace.push("onComplete"); options.onComplete(result); callbackDone.resolve(); },
          onError: (error) => { trace.push("onError"); options.onError(error); callbackDone.resolve(); },
        });
        return handler(event, context);
      });
      factory(observed);
      pi.on("agent_settled", () => { settled++; trace.push("agent_settled"); });
      pi.on("session_before_compact", (event) => {
        assert.equal(settled, 1, "real settlement precedes compaction preparation");
        if (publish) {
          writeFileSync(resultFile, JSON.stringify({ outcome: "complete", summary: "Stage done" }));
          trace.push("terminal publication");
        }
        if (callback === "error") return { cancel: true };
        return { compaction: { summary: "Offline compacted history",
          firstKeptEntryId: event.preparation.firstKeptEntryId, tokensBefore: event.preparation.tokensBefore } };
      });
    }, cwd, createEventBus(), runtime);
    const resourceLoader = {
      getExtensions: () => ({ extensions: [extension], errors: [], runtime }),
      getSkills: () => ({ skills: [], diagnostics: [] }), getPrompts: () => ({ prompts: [], diagnostics: [] }),
      getThemes: () => ({ themes: [], diagnostics: [] }), getAgentsFiles: () => ({ agentsFiles: [] }),
      getSystemPrompt: () => "Offline test", getSystemPromptSource: () => undefined,
      getAppendSystemPrompt: () => [], getAppendSystemPromptSources: () => [], extendResources() {}, async reload() {},
    };
    const modelRuntime = await ModelRuntime.create({ authPath: path.join(cwd, "auth.json"), modelsPath: null,
      modelsStorePath: path.join(cwd, "models-cache"), refreshOnCreate: false, allowModelNetwork: false });
    modelRuntime.registerProvider("offline-test", { apiKey: "unused", baseUrl: "http://localhost:1", api: "openai-completions",
      models: [{ id: "fake", name: "Fake", reasoning: false, input: ["text"], contextWindow: 200000,
        maxTokens: 4000, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 } }] });
    const model = modelRuntime.getModel("offline-test", "fake");
    const manager = SessionManager.inMemory(cwd);
    manager.appendMessage({ role: "user", content: "Previous work ".repeat(200), timestamp: Date.now() });
    manager.appendMessage(assistant(model, [{ type: "text", text: "Previous response ".repeat(200) }]));
    const { session } = await createAgentSession({ cwd, agentDir: cwd, model, thinkingLevel: "off", modelRuntime,
      resourceLoader, noTools: true, sessionManager: manager,
      settingsManager: SettingsManager.inMemory({ compaction: { enabled: false, keepRecentTokens: 1, reserveTokens: 1 },
        retry: { enabled: false }, cacheWarming: "off" }) });
    t.after(() => session.dispose());
    session.agent.streamFunction = () => {
      requests++;
      assert.equal(existsSync(resultFile), false, "no model request after terminal publication");
      trace.push(`request ${requests}`);
      return streamMessage(requests === 1
        ? assistant(model, [{ type: "toolCall", id: "cp", name: "kontora_phase_complete", arguments: checkpointArgs }], "toolUse")
        : assistant(model, [{ type: "text", text: "Done." }]));
    };
    await session.bindExtensions({ mode: "tui", shutdownHandler: () => { shutdowns++; trace.push("shutdown"); },
      onError: (error) => assert.fail(error.error) });
    await session.prompt("Call the phase checkpoint.");
    await callbackDone.promise;
    await session.waitForIdle();
    t.diagnostic(JSON.stringify({ trace, requests, settled, shutdowns, idle: session.isIdle }));
    assert.equal(session.isIdle, true);
    assert.equal(settled, publish ? 1 : 2);
    assert.equal(requests, publish ? 2 : 3);
    assert.equal(shutdowns, 1);
    if (publish) assert.deepEqual(trace.slice(-4), ["agent_settled", "terminal publication", callback === "complete" ? "onComplete" : "onError", "shutdown"]);
  });
}

for (const callback of ["onComplete", "onError"]) {
  for (const transport of ["tool", "file"]) {
    for (const [outcome, response] of ["complete", "blocked"].flatMap((outcome) =>
      ["stop", "length", "blocked tool"].map((response) => [outcome, response]))) {
      test(`installed TUI ${sdkVersion}: prequeued ${callback}, ${transport} ${outcome}, ${response}`, { timeout: 5000 }, async (t) => {
        const { cwd, resultFile, env } = fixture(t);
        const trace = [];
        let pi, compaction, requests = 0, aborts = 0, shutdowns = 0, sentinelExecutions = 0;
        const runtime = createExtensionRuntime();
        const extension = await loadExtensionFromFactory((api) => {
          pi = api;
          const observed = Object.create(api);
          observed.on = (name, handler) => api.on(name, (event, ctx) => {
            const context = Object.create(ctx);
            context.compact = (options) => { compaction = options; };
            return handler(event, context);
          });
          observed.exec = async (_command, args) => {
            const payload = JSON.parse(readFileSync(args[2], "utf8"));
            writeFileSync(resultFile, JSON.stringify(payload), { flag: "wx" });
            trace.push("terminal publication");
            return { code: 0, killed: false, truncated: false, stderr: "",
              stdout: JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID, outcome }) };
          };
          factory(observed);
          api.registerTool({ name: "publish_file", label: "Publish file", description: "Offline file result",
            parameters: { type: "object", properties: {} },
            execute: async () => {
              writeFileSync(resultFile, JSON.stringify({ outcome, summary: "Done" }));
              trace.push("terminal publication");
              return { content: [{ type: "text", text: "Published" }], details: undefined };
            } });
          api.registerTool({ name: "sentinel", label: "Sentinel", description: "Count unexpected execution",
            parameters: { type: "object", properties: {} },
            execute: async () => {
              sentinelExecutions++;
              return { content: [{ type: "text", text: "Unexpected execution" }], details: undefined };
            } });
          api.on("tool_execution_end", (event) => {
            if (event.toolName === "sentinel") trace.push(`sentinel finalized, isError=${event.isError}`);
          });
          api.on("message_end", (event) => {
            if (event.message.role === "assistant") trace.push(`message_end ${event.message.stopReason}`);
          });
          api.on("agent_settled", () => trace.push("agent_settled"));
        }, cwd, createEventBus(), runtime);
        const resourceLoader = {
          getExtensions: () => ({ extensions: [extension], errors: [], runtime }),
          getSkills: () => ({ skills: [], diagnostics: [] }), getPrompts: () => ({ prompts: [], diagnostics: [] }),
          getThemes: () => ({ themes: [], diagnostics: [] }), getAgentsFiles: () => ({ agentsFiles: [] }),
          getSystemPrompt: () => "Offline test", getSystemPromptSource: () => undefined,
          getAppendSystemPrompt: () => [], getAppendSystemPromptSources: () => [], extendResources() {}, async reload() {},
        };
        const modelRuntime = await ModelRuntime.create({ authPath: path.join(cwd, "auth.json"), modelsPath: null,
          modelsStorePath: path.join(cwd, "models-cache"), refreshOnCreate: false, allowModelNetwork: false });
        modelRuntime.registerProvider("offline-test", { apiKey: "unused", baseUrl: "http://localhost:1", api: "openai-completions",
          models: [{ id: "fake", name: "Fake", reasoning: false, input: ["text"], contextWindow: 200000,
            maxTokens: 4000, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 } }] });
        const model = modelRuntime.getModel("offline-test", "fake");
        const manager = SessionManager.inMemory(cwd);
        const { session } = await createAgentSession({ cwd, agentDir: cwd, model, thinkingLevel: "off", modelRuntime,
          resourceLoader, noTools: true, sessionManager: manager,
          settingsManager: SettingsManager.inMemory({ compaction: { enabled: false },
            retry: { enabled: false }, cacheWarming: "off" }) });
        t.after(() => session.dispose());
        // Use Pi's TUI queue cancellation code, with only terminal rendering replaced.
        const host = Object.create(InteractiveMode.prototype);
        Object.defineProperty(host, "session", { value: session });
        Object.assign(host, { compactionQueuedMessages: [], updatePendingMessagesDisplay() {},
          createExtensionUIContext() {}, setupAutocompleteProvider() {}, setupExtensionShortcuts() {},
          showLoadedResources() {}, showStartupNoticesIfNeeded() {},
          showExtensionError: (_path, error) => assert.fail(error),
          shutdown: () => { shutdowns++; trace.push("shutdown"); },
          restoreQueuedMessagesToEditor(options) {
            aborts++;
            trace.push("abort");
            return InteractiveMode.prototype.restoreQueuedMessagesToEditor.call(this, options);
          },
        });
        await host.bindCurrentSessionExtensions();
        session.agent.streamFunction = (_model, _context, options) => {
          requests++;
          trace.push(`request ${requests}`);
          assert.equal(options.signal.aborted, false, "ordinary response must not start aborted");
          if (requests === 1) return streamMessage(assistant(model,
            [{ type: "toolCall", id: "cp", name: "kontora_phase_complete", arguments: checkpointArgs }], "toolUse"));
          if (requests === 2) {
            compaction[callback](new Error("Offline compaction failure"));
            for (let i = 0; i < 2; i++) pi.sendMessage({ customType: "kontora-continuation",
              content: `Previously dispatched checkpoint ${i}`, display: false }, { triggerTurn: true, deliverAs: "followUp" });
            assert.equal(session.agent.hasQueuedMessages(), true, "SDK must own the queued continuations");
            trace.push("follow-ups queued");
            return streamMessage(assistant(model, [{ type: "toolCall", id: "result",
              name: transport === "tool" ? "kontora_result" : "publish_file",
              arguments: transport === "tool" ? { outcome, summary: "Done", next_step: "Provide access" } : {} }], "toolUse"));
          }
          if (requests > 3) return streamMessage(assistant(model,
            [{ type: "text", text: "Unexpected queued continuation." }]));
          if (response === "blocked tool") return streamMessage(assistant(model,
            [{ type: "toolCall", id: "sentinel", name: "sentinel", arguments: {} }], "toolUse"));
          const message = assistant(model, [{ type: "text", text: "Ordinary final response." }], response);
          const stream = new AssistantMessageEventStream();
          queueMicrotask(() => {
            stream.push({ type: "start", partial: { ...message, content: [] } });
            setImmediate(() => {
              assert.equal(options.signal.aborted, false, "do not abort while the ordinary final answer is streaming");
              trace.push("ordinary final response delivered");
              stream.push({ type: "done", reason: response, message });
              stream.end();
            });
          });
          return stream;
        };
        await session.prompt("Finish the stage.");
        await session.waitForIdle();
        t.diagnostic(JSON.stringify({ trace, requests, aborts, shutdowns, sentinelExecutions, idle: session.isIdle }));
        assert.equal(sentinelExecutions, 0, "tools must not execute after terminal publication");
        if (response === "blocked tool") {
          const blocked = session.messages.find((message) => message.role === "toolResult" && message.toolName === "sentinel");
          assert.ok(blocked, "the installed SDK must finalize the attempted tool call");
          assert.equal(blocked.isError, true);
          assert.match(blocked.content[0].text, /terminal Kontora result/);
        }
        assert.equal(requests, 3, "no provider request from a queued continuation after the terminal response");
        assert.equal(session.agent.hasQueuedMessages(), false);
        assert.equal(session.isIdle, true);
        assert.equal(aborts, 1);
        assert.equal(shutdowns, 1);
        const final = manager.getBranch().filter((entry) => entry.type === "message" && entry.message.role === "assistant").at(-1).message;
        assert.equal(final.stopReason, response === "blocked tool" ? "toolUse" : response);
        if (response === "blocked tool") {
          assert.ok(trace.indexOf("abort") > trace.indexOf("sentinel finalized, isError=true"));
        } else {
          assert.equal(session.getLastAssistantText(), "Ordinary final response.");
          assert.ok(trace.indexOf("abort") > trace.indexOf("ordinary final response delivered"));
        }
      });
    }
  }
}

test(`installed Agent ${sdkVersion}: only valid plugin arguments reach the daemon`, { timeout: 5000 }, async (t) => {
  const { env, requests } = await pluginToolServer(t);
  const { cwd } = fixture(t, false, true, false, env);
  const tools = {};
  factory({ on() {}, registerTool: (tool) => { tools[tool.name] = tool; } });
  assert.equal(process.env.KONTORA_PLUGIN_TOOL_TOKEN, undefined, "child processes must not inherit the token");
  const name = "kontora_plugin_explain_ci";
  const args = { format: "short", passed: true, limit: 3 };
  const attempts = [
    { ...args, passed: "true" }, { ...args, limit: "3" }, { ...args, limit: null },
    { ...args, ticket_id: "other" }, { ...args, format: "other" }, { ...args, limit: 0 }, {}, args,
  ];
  const model = { id: "fake", provider: "offline-test", api: "offline-test" };
  let turn = 0;
  const agent = new Agent({
    initialState: { model, tools: [wrapToolDefinition(tools[name], () => ({ cwd }))] },
    convertToLlm, streamFn: () => streamMessage(++turn === 1 ? assistant(model,
      attempts.map((input, i) => ({ type: "toolCall", id: `ci-${i}`, name, arguments: input })), "toolUse") :
      assistant(model, [{ type: "text", text: "Done." }])),
  });
  t.after(() => agent.abort());
  await agent.prompt("Explain the accepted CI checks.");
  const results = agent.state.messages.filter((message) => message.role === "toolResult");
  assert.deepEqual(results.map((result) => result.isError), attempts.map((input) => input !== args));
  assert.equal(results.at(-1).content[0].text, "CI passed. 雪");
  assert.doesNotMatch(JSON.stringify(agent.state.messages), /ktool_offline|api\/plugin-tools/);
  assert.deepEqual(requests.map((request) => request.body), [{
    ticket_id: "sdk-ticket", invocation_id: "sdk-invocation", visit_id: "visit-2", tool: "explain_ci", args,
  }]);
});

const deliverySHA = "a".repeat(40);
const deliveryOutputs = {
  commit: { sha: deliverySHA, subject: "SDK delivery 雪" },
  pull_request: {
    url: "https://github.com/acme/widget/pull/42", base_branch: "main",
    head_branch: "feature/delivery", head_sha: "B".repeat(64),
  },
  ci: [{ name: "Tests", url: "https://ci.example.test/42", sha: deliverySHA, status: "failed" }],
  artifacts: [{ name: "Report", path: "out/report.json", media_type: "application/json", sha256: "c".repeat(64) }],
  documents: [{ title: "Notes", path: "docs/notes.md", kind: "runbook" }, { title: "Decision", url: "https://docs.example.test/42" }],
  issues: [{ title: "Follow up", url: "https://issues.example.test/42" }],
  pushes: [{ repository: "https://git.example.test/acme/widget", branch: "feature/delivery", sha: deliverySHA }],
  previews: [{ url: "https://preview.example.test/42", sha: deliverySHA, environment: "review", expires_at: "2026-02-01T04:05:06Z" }],
  deployments: [{ environment: "staging", sha: deliverySHA, url: "https://staging.example.test/42", deployed_at: "2026-02-01T04:05:06Z" }],
  releases: [{ tag: "v1", sha: deliverySHA, url: "https://release.example.test/42", version: "1.0" }],
};
const requiredOutputFields = {
  commit: ["sha", "subject"], pull_request: ["url", "base_branch", "head_branch", "head_sha"],
  ci: ["name", "url", "sha", "status"], artifacts: ["name", "path"], documents: ["title", "path"],
  issues: ["title", "url"], pushes: ["repository", "branch", "sha"], previews: ["url", "sha"],
  deployments: ["environment", "sha", "url"], releases: ["tag", "sha", "url"],
};

test(`installed SDK ${sdkVersion}: artifact document schema`, (t) => {
  fixture(t, false, true, false, { KONTORA_ARTIFACT_DIR: '/private/output', KONTORA_ARTIFACT_TITLE: 'Review', KONTORA_RESULT_VERDICTS: '[]' });
  const tools = {};
  factory({ on() {}, registerTool: tool => { tools[tool.name] = tool; } });
  const tool = tools.kontora_result;
  const page = { title: 'Review', path: 'page.html', kind: 'kontora-page-v1', sha256: 'a'.repeat(64) };
  const validate = documents => validateToolArguments(tool, { name: tool.name, arguments: {
    outcome: 'complete', summary: 'Review', outputs: { documents },
  } });
  assert.deepEqual(validate([page]).outputs.documents, [page]);
  for (const documents of [[], [page, page], [{ ...page, title: 'Other' }], [{ ...page, sha256: 'bad' }], [{ ...page, path: '../page.html' }]]) {
    assert.throws(() => validate(documents), /Validation failed for tool/);
  }
});

for (const version of [2, 3]) {
  test(`installed SDK ${sdkVersion}: graph v${version} typed output schema`, (t) => {
    fixture(t, false, true, version === 3);
    const tools = {};
    factory({ on() {}, registerTool: (tool) => { tools[tool.name] = tool; } });
    const tool = tools.kontora_result;
    const args = { outcome: "complete", summary: "Done", verdict: "changes" };
    const validate = (arguments_) => validateToolArguments(tool, { name: tool.name, arguments: arguments_ });
    assert.deepEqual(validate(args), args, "outputs may be omitted");
    const mixed = { ...args, outputs: deliveryOutputs };
    assert.deepEqual(validate(mixed), mixed);
    for (const [kind, value] of Object.entries(deliveryOutputs)) {
      const params = { ...args, outputs: { [kind]: value } };
      assert.deepEqual(validate(params), params);
      const list = Array.isArray(value);
      const schema = tool.parameters.properties.outputs.properties[kind];
      if (list) {
        assert.equal(schema.type, "array");
        assert.equal(schema.items.additionalProperties, false);
        assert.throws(() => validate({ ...args, outputs: { [kind]: [] } }), /Validation failed for tool/, `${kind} must not be empty`);
      }
      for (const field of requiredOutputFields[kind]) {
        const incomplete = { ...(list ? value[0] : value) };
        delete incomplete[field];
        assert.throws(() => validate({ ...args, outputs: { [kind]: list ? [incomplete] : incomplete } }), /Validation failed for tool/,
          `${kind}.${field} is required in this entry`);
      }
    }
    for (const [name, outputs] of [
      ["empty outputs", {}],
      ["array outputs", []],
      ["unknown output", { ...deliveryOutputs, tag: "v1" }],
      ["short commit SHA", { commit: { ...deliveryOutputs.commit, sha: "abc123" } }],
      ["unknown commit field", { commit: { ...deliveryOutputs.commit, branch: "main" } }],
      ["short PR head SHA", { pull_request: { ...deliveryOutputs.pull_request, head_sha: "abc123" } }],
      ["unknown PR field", { pull_request: { ...deliveryOutputs.pull_request, draft: true } }],
      ["unknown list entry field", { documents: [{ ...deliveryOutputs.documents[0], draft: true }] }],
      ["both references", { documents: [{ ...deliveryOutputs.documents[0], url: "https://docs.example.test/42" }] }],
      ["invalid CI status", { ci: [{ ...deliveryOutputs.ci[0], status: "green" }] }],
    ]) {
      assert.throws(() => validate({ ...args, outputs }), /Validation failed for tool/, name);
    }
  });
}

for (const [name, outputs, message, context = {}] of [
  ["null outputs", null, /outputs must be a JSON object/],
  ["numeric subject", { commit: { ...deliveryOutputs.commit, subject: 42 } }, /outputs\.commit\.subject must be a string/],
  ["null commit beside valid PR", { ...deliveryOutputs, commit: null }, /outputs\.commit must be a JSON object/],
  ["numeric base branch", { pull_request: { ...deliveryOutputs.pull_request, base_branch: 42 } }, /outputs\.pull_request\.base_branch must be a string/],
  ["null list", { documents: null }, /outputs\.documents must be an array/],
  ["object instead of list", { documents: deliveryOutputs.documents[0] }, /outputs\.documents must be an array/],
  ["null list entry", { documents: [deliveryOutputs.documents[0], null] }, /outputs\.documents\[1\] must be a JSON object/],
  ["numeric document title", { documents: [{ title: 42, path: "notes.md" }] }, /outputs\.documents\[0\]\.title must be a string/],
  ["null document title", { documents: [{ title: null, path: "notes.md" }] }, /outputs\.documents\[0\]\.title must be a string/],
  ["null optional field", { documents: [{ ...deliveryOutputs.documents[1], kind: null }] }, /outputs\.documents\[0\]\.kind must be a string/],
  ...[
    ["legacy ticket", { graph: false }],
    ["graph check", { overrides: { KONTORA_RESULT_ALLOW_OUTPUTS: "" } }],
    ["graph automation", { automation: true, overrides: { KONTORA_RESULT_ALLOW_OUTPUTS: "1" } }],
    ["supervisor", { graph: false, overrides: { KONTORA_RESULT_VERSION: "4" } }],
  ].map(([kind, context]) => [`outputs from ${kind}`, deliveryOutputs, /Outputs require a complete graph agent result/, context]),
]) {
  test(`installed SDK ${sdkVersion}: result dispatch rejects ${name}`, { timeout: 5000 }, async (t) => {
    const { automation = false, graph = true, overrides } = context;
    const { cwd, resultFile, env } = fixture(t, automation, graph, false, overrides);
    const tools = {};
    const submissions = [];
    factory({ on() {}, registerTool: (tool) => { tools[tool.name] = tool; },
      exec: async (_command, args) => {
        const payload = JSON.parse(readFileSync(args[2], "utf8"));
        submissions.push(payload);
        writeFileSync(resultFile, JSON.stringify(payload));
        return { code: 0, stdout: JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID,
          outcome: payload.outcome, verdict: payload.verdict }) };
      } });
    const model = { id: "fake", provider: "offline-test", api: "offline-test" };
    let requests = 0;
    const agent = new Agent({ initialState: { model, tools: [wrapToolDefinition(tools.kontora_result, () => ({ cwd }))] },
      convertToLlm, streamFn: () => streamMessage(++requests === 1 ? assistant(model,
        [{ type: "toolCall", id: "result", name: "kontora_result",
          arguments: { outcome: "complete", summary: "Done", verdict: "changes", outputs } }], "toolUse") :
        assistant(model, [{ type: "text", text: "Done." }])) });
    t.after(() => agent.abort());
    await agent.prompt("Submit the result.");
    const result = agent.state.messages.find((message) => message.role === "toolResult");
    assert.ok(result);
    assert.equal(result.isError, true);
    assert.match(result.content[0].text, message);
    assert.deepEqual(submissions, []);
    assert.equal(existsSync(resultFile), false);
  });
}

for (const callback of ["onComplete", "onError"]) {
  for (const transport of ["tool", "automation tool", "graph tool", "graph v3 tool", "wait tool", "file", "none", "tool malicious", "file malicious"]) {
    test(`installed Agent ${sdkVersion}: busy ${callback}, terminal=${transport}`, { timeout: 5000 }, async (t) => {
      const automation = transport === "automation tool";
      const waiting = transport === "wait tool";
      const version3 = waiting || transport === "graph v3 tool";
      const graph = transport === "graph tool" || version3;
      const { cwd, resultFile, env } = fixture(t, automation, graph, version3);
      const mode = automation || graph ? "tool" : transport.split(" ")[0];
      const terminalTool = waiting ? "kontora_wait" : "kontora_result";
      const malicious = transport.endsWith("malicious");
      const handlers = {}, tools = {}, sent = [];
      let compaction, agent, requests = 0, sentinelExecutions = 0, finalResponses = 0, shutdowns = 0;
      const trace = [];
      const ctx = { cwd, mode: "tui", getContextUsage: () => ({ tokens: 200 }), compact: (options) => { compaction = options; },
        isIdle: () => !agent.state.isStreaming, abort: () => agent.abort(),
        shutdown: () => { shutdowns++; }, sessionManager: { getBranch: () => [] } };
      const api = {
        on: (name, handler) => { (handlers[name] ??= []).push(handler); },
        registerTool: (tool) => { tools[tool.name] = tool; }, appendEntry() {},
        sendMessage: (message) => {
          sent.push(message);
          trace.push("SDK follow-up dispatched");
          agent.followUp({ role: "custom", ...message, timestamp: Date.now() });
        },
        exec: async (_command, args) => {
          let payload;
          if (waiting) {
            assert.deepEqual(args, ["wait", "--until", "2099-01-01T00:00:00Z", "--next", "Resume checks."]);
            payload = { outcome: "waiting", summary: "Waiting for timer.", next_step: "Resume checks.", wait: { kind: "timer", until: args[2] } };
          } else {
            assert.equal(args[3], automation ? "sdk-automation" : "sdk-ticket");
            payload = JSON.parse(readFileSync(args[2], "utf8"));
            if (graph) {
              assert.equal(payload.verdict, "changes");
              assert.deepEqual(payload.outputs, deliveryOutputs);
            }
          }
          writeFileSync(resultFile, JSON.stringify(payload), { flag: "wx" });
          trace.push("terminal publication");
          return { code: 0, killed: false, truncated: false, stderr: "",
            stdout: JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID, outcome: payload.outcome,
              ...(graph && !waiting ? { verdict: payload.verdict } : {}) }) };
        },
      };
      factory(api);
      if (graph) assert.deepEqual(tools.kontora_result.parameters.properties.verdict.enum, ["approve", "changes"]);
      const fire = async (event) => {
        for (const handler of handlers[event.type] ?? []) await handler(event, ctx);
      };
      const model = { id: "fake", provider: "offline-test", api: "offline-test" };
      agent = new Agent({ initialState: { model, tools: [
        { ...tools[terminalTool], execute: (...args) => tools[terminalTool].execute(...args, ctx) },
        { name: "sentinel", description: "In-memory counter", parameters: { type: "object", properties: {} },
          execute: async () => { sentinelExecutions++; return { content: [{ type: "text", text: "ran" }], details: undefined }; } },
      ] }, convertToLlm, beforeToolCall: async ({ toolCall, args }) => {
        for (const handler of handlers.tool_call ?? []) {
          const result = await handler({ toolName: toolCall.name, input: args }, ctx);
          if (result?.block) return result;
        }
      }, transformContext: async (messages) => {
        for (const handler of handlers.context ?? []) messages = (await handler({ messages }, ctx))?.messages ?? messages;
        return messages;
      }, streamFn: () => {
        requests++;
        trace.push(`request ${requests}`);
        if (requests === 1) {
          compaction[callback](new Error("Offline compaction failure"));
          if (mode === "tool") return streamMessage(assistant(model,
            [{ type: "toolCall", id: "result", name: terminalTool, arguments: waiting
              ? { until: "2099-01-01T00:00:00Z", next: "Resume checks." }
              : { outcome: "complete", summary: "Done", ...(graph ? { verdict: "changes", outputs: deliveryOutputs } : {}) } }], "toolUse"));
          if (mode === "file") {
            writeFileSync(resultFile, "{}");
            trace.push("terminal publication");
          }
        }
        const responseIndex = finalResponses++;
        if (!malicious && responseIndex === 0) return streamMessage(assistant(model, [{ type: "text", text: "Ordinary final response." }]));
        if (responseIndex === (malicious ? 0 : 1)) return streamMessage(assistant(model,
          [{ type: "toolCall", id: "sentinel", name: "sentinel", arguments: {} }], "toolUse"));
        return streamMessage(assistant(model, [{ type: "text", text: "Unexpected continuation finished." }]));
      } });
      t.after(() => agent.abort());
      agent.subscribe(fire);
      await tools.kontora_phase_complete.execute("cp", checkpointArgs, undefined, undefined, ctx);
      await fire({ type: "turn_end" });
      await agent.prompt("Finish the stage.");
      // AgentSession owns settlement; the installed Agent above owns request/tool ordering.
      await fire({ type: "agent_settled" });
      t.diagnostic(JSON.stringify({ trace, requests, sentinelExecutions, dispatched: sent.length, shutdowns }));
      const expectedRequests = mode === "tool" ? 2 : 1;
      assert.equal(requests, expectedRequests);
      assert.equal(sentinelExecutions, 0);
      assert.equal(sent.length, mode === "none" ? 1 : 0);
      assert.equal(shutdowns, mode === "none" ? 0 : 1);
      if (malicious) {
        const blocked = agent.state.messages.find((message) => message.role === "toolResult" && message.toolName === "sentinel");
        assert.equal(blocked.isError, true);
        assert.match(blocked.content[0].text, /terminal Kontora result/);
      }
    });
  }
}
