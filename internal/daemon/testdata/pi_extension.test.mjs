// State-machine tests for the Kontora pi extension.
//
// These evaluate the rendered JavaScript extension against a fake ExtensionAPI
// without starting pi or an LLM. The Go wrapper passes both rendered variants
// through environment variables. A direct Node run renders the same variants
// from ../pi_extension.js.
//
// Run with:  node --test internal/daemon/testdata/pi_extension.test.mjs

import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { explainCI, pluginToolServer } from "./pi_plugin_tools.mjs";

// ─── Fake ExtensionAPI ──────────────────────────────────────────────────────

function createFakeAPI() {
  const handlers = {};
  const tools = {};
  const entries = [];
  const messages = [];
  const execCalls = [];

  const api = {
    handlers,
    tools,
    entries,
    messages,
    execCalls,
    execResult: { code: 0, killed: false, stdout: "", stderr: "" },

    async exec(command, args, options) {
      execCalls.push({ command, args, options });
      if (api.execHandler) return api.execHandler(command, args, options);
      return api.execResult;
    },

    on(event, handler) {
      if (!handlers[event]) handlers[event] = [];
      handlers[event].push(handler);
    },

    registerTool(def) {
      tools[def.name] = def;
    },

    appendEntry(customType, data) {
      entries.push({ customType, data });
    },

    sendMessage(msg, opts) {
      messages.push({ msg, opts });
    },

    // Helpers for tests to fire events.
    async fire(event, eventObj, ctx) {
      const hs = handlers[event] || [];
      let result;
      for (const h of hs) {
        const next = await h(eventObj || {}, ctx);
        if (next !== undefined) result = next;
      }
      return result;
    },
  };

  return api;
}

function createFakeContext(overrides) {
  let shutdownCalled = 0;
  let abortCalled = 0;
  let compactCalls = [];

  const ctx = {
    cwd: "/scratch/worktree",
    mode: "tui",
    shutdownCalled: () => shutdownCalled,
    abortCalled: () => abortCalled,
    compactCalls: () => compactCalls,

    abort() {
      abortCalled++;
      return new Promise(() => {});
    },

    shutdown() {
      shutdownCalled++;
    },

    getContextUsage() {
      if (overrides && "contextUsage" in overrides) {
        return overrides.contextUsage;
      }
      return { tokens: 50000, contextWindow: 200000, percent: 25 };
    },

    compact(opts) {
      compactCalls.push(opts);
    },

    sessionManager: {
      getBranch() {
        if (overrides && overrides.branch) return overrides.branch;
        return [];
      },
    },

    isIdle() {
      return true;
    },
  };

  return ctx;
}

// Load the rendered extension source from the Go test wrapper.
const RESULT_ENV_KEYS = [
  "KONTORA_RESULT_VERSION", "KONTORA_INVOCATION_ID", "KONTORA_RESULT_TICKET",
  "KONTORA_RESULT_STAGE", "KONTORA_RESULT_FILE",
];

function loadExtension(source, ticketID, resultEnv = {}) {
  const api = createFakeAPI();

  // The extension uses `export default function (pi) { ... }`.
  // We need to strip the ESM export syntax and wrap it for eval.
  // Replace "export default function (pi)" with an assignment.
  const wrappedSource = source.replace(
    /export\s+default\s+function\s*\(/,
    "var __factory = function("
  );

  // Evaluate and extract the factory.
  const fullSource = wrappedSource + "\n__factory;";

  // Use Function constructor to avoid strict-mode issues with eval.
  const factory = new Function(fullSource + "\nreturn __factory;")();
  const env = { ...resultEnv, KONTORA_TICKET_ID: ticketID };
  const keys = [...RESULT_ENV_KEYS, "KONTORA_UNATTENDED", "KONTORA_RESULT_AUTOMATION", "KONTORA_RESULT_RUN_NUMBER", "KONTORA_TICKET_ID",
    "KONTORA_RESULT_VERDICTS", "KONTORA_RESULT_ALLOW_OUTPUTS", "KONTORA_ARTIFACT_DIR", "KONTORA_ARTIFACT_TITLE", "KONTORA_WORKFLOW_EXECUTION_ID", "KONTORA_NODE_VISIT_ID", "KONTORA_DEFINITION_FINGERPRINT",
    "KONTORA_WAKE_MAX", "KONTORA_CHECK_TIMEOUT", "KONTORA_EXIT_CODE_COMPLETION", "KONTORA_ALLOW_STAGE_FAILURE",
    "KONTORA_PLUGIN_TOOLS", "KONTORA_PLUGIN_TOOL_TOKEN", "KONTORA_PLUGIN_TOOL_URL"];
  const previous = Object.fromEntries(keys.map((key) => [key, process.env[key]]));
  try {
    for (const key of keys) {
      if (env[key] === undefined) delete process.env[key];
      else process.env[key] = env[key];
    }
    factory(api);
  } finally {
    for (const key of keys) {
      if (previous[key] === undefined) delete process.env[key];
      else process.env[key] = previous[key];
    }
  }
  return api;
}

const ENABLED_THRESHOLD = 150000;

function renderLocally(threshold, enabled, waitFile) {
  const here = path.dirname(fileURLToPath(import.meta.url));
  const raw = readFileSync(path.join(here, "..", "pi_extension.js"), "utf8");
  return raw
    .replaceAll("__CHECKPOINT_THRESHOLD__", String(threshold))
    .replaceAll("__CHECKPOINT_ENABLED__", String(enabled))
    .replaceAll("__WAIT_MARKER_PATH__", JSON.stringify(waitFile || ""));
}

function checkRendered(name, source, threshold, enabled) {
  if (typeof source !== "string" || source.trim() === "") {
    throw new Error(`${name}: extension source is empty`);
  }
  if (source.includes("__CHECKPOINT_") || source.includes("__WAIT_MARKER_")) {
    throw new Error(`${name}: extension source still contains a placeholder`);
  }
  if (!source.includes(`const THRESHOLD = ${threshold};`)) {
    throw new Error(`${name}: expected threshold ${threshold}`);
  }
  if (!source.includes(`const ENABLED = ${enabled};`)) {
    throw new Error(`${name}: expected enabled=${enabled}`);
  }
  return source;
}

function loadSources() {
  const enabled = process.env.KONTORA_PI_EXT_ENABLED;
  const disabled = process.env.KONTORA_PI_EXT_DISABLED;
  if ((enabled && !disabled) || (!enabled && disabled)) {
    throw new Error(
      "partial environment wiring: set both KONTORA_PI_EXT_ENABLED and " +
        "KONTORA_PI_EXT_DISABLED, or set neither"
    );
  }

  const enabledSource = enabled || renderLocally(ENABLED_THRESHOLD, true);
  const disabledSource = disabled || renderLocally(0, false);
  return {
    enabled: checkRendered(
      "enabled extension",
      enabledSource,
      ENABLED_THRESHOLD,
      true
    ),
    disabled: checkRendered("disabled extension", disabledSource, 0, false),
  };
}

const { enabled: ENABLED_SOURCE, disabled: DISABLED_SOURCE } = loadSources();
if (!process.env.KONTORA_PI_EXT_ENABLED) {
  process.env.KONTORA_PI_EXT_ENABLED = ENABLED_SOURCE;
  process.env.KONTORA_PI_EXT_DISABLED = DISABLED_SOURCE;
}

const HANDOFF_TICKET = "test-abcd";
const HANDOFFS = [
  { verb: "note", acknowledgement: "note added" },
  { verb: "summary", acknowledgement: "summary set" },
];

for (const [checkpoint, source] of [["enabled", ENABLED_SOURCE], ["disabled", DISABLED_SOURCE]]) {
  for (const ticketID of [undefined, "", HANDOFF_TICKET]) {
    test(`handoff registration: checkpoint ${checkpoint}, ticket ${ticketID || "absent"}`, () => {
      const api = loadExtension(source, ticketID);
      for (const { verb } of HANDOFFS) {
        const tool = api.tools[`kontora_${verb}`];
        assert.equal(Boolean(tool), Boolean(ticketID));
        if (tool) {
          assert.equal(tool.executionMode, "sequential");
          assert.deepEqual(Object.keys(tool.parameters.properties), ["text"]);
          assert.deepEqual(tool.parameters.required, ["text"]);
          assert.equal(tool.parameters.properties.text.type, "string");
        }
      }
    });
  }
}

for (const { verb, acknowledgement } of HANDOFFS) {
  test(`${verb} sends literal text to the captured ticket`, async () => {
    const api = loadExtension(DISABLED_SOURCE, HANDOFF_TICKET);
    api.execResult.stdout = `${HANDOFF_TICKET} ${acknowledgement}\n`;
    const ctx = createFakeContext();
    const signal = new AbortController().signal;
    const text = "  `touch sentinel` $(touch sentinel) 'single' \"double\" \\ $HOME\nUnicode: 雪😀\n";
    const result = await api.tools[`kontora_${verb}`].execute(
      "call", { text, ticketID: "wrong-ticket" }, signal, undefined, ctx
    );
    assert.deepEqual(api.execCalls, [{
      command: "kontora",
      args: [verb, "--", HANDOFF_TICKET, text],
      options: { cwd: ctx.cwd, signal, timeout: 30_000 },
    }]);
    assert.equal(result.details, undefined);
    assert.equal(result.content[0].text, `${HANDOFF_TICKET} ${acknowledgement}.`);
  });

  for (const [name, text, valid] of [
    ["empty", "", false],
    ["whitespace", " \n\t\u2003", false],
    ["NUL", "text\0tail", false],
    ["non-string", 12, false],
    ["byte limit", "😀".repeat(8192), true],
    ["over byte limit", "😀".repeat(8192) + "a", false],
  ]) {
    test(`${verb} input: ${name}`, async () => {
      const api = loadExtension(ENABLED_SOURCE, HANDOFF_TICKET);
      api.execResult.stdout = `${HANDOFF_TICKET} ${acknowledgement}\n`;
      const call = () => api.tools[`kontora_${verb}`].execute(
        "call", { text }, undefined, undefined, createFakeContext()
      );
      if (valid) await call();
      else await assert.rejects(call, /text/i);
      assert.equal(api.execCalls.length, valid ? 1 : 0);
    });
  }

  for (const [name, result] of [
    ["nonzero", { code: 1, killed: false, stdout: `${HANDOFF_TICKET} ${acknowledgement}\n` }],
    ["killed", { code: 0, killed: true, stdout: `${HANDOFF_TICKET} ${acknowledgement}\n` }],
    ["no acknowledgement", { code: 0, killed: false, stdout: "" }],
    ["wrong ticket", { code: 0, killed: false, stdout: `test-other ${acknowledgement}\n` }],
    ["partial acknowledgement", { code: 0, killed: false, stdout: `prefix ${HANDOFF_TICKET} ${acknowledgement}\n` }],
    ["wrong verb", { code: 0, killed: false, stdout: `${HANDOFF_TICKET} other acknowledgement\n` }],
    ["rejected execution", null],
  ]) {
    test(`${verb} execution: ${name} never retries`, async () => {
      const api = loadExtension(DISABLED_SOURCE, HANDOFF_TICKET);
      api.execResult = result;
      if (result === null) api.execHandler = async () => { throw new Error("spawn failed"); };
      await assert.rejects(
        () => api.tools[`kontora_${verb}`].execute("call", { text: "payload" }, undefined, undefined, createFakeContext()),
        /write outcome may be unknown.*read the ticket before resubmitting/i
      );
      assert.equal(api.execCalls.length, 1);
    });
  }

  test(`${verb} accepts colored acknowledgement lines`, async () => {
    const api = loadExtension(DISABLED_SOURCE, HANDOFF_TICKET);
    api.execResult.stdout = `other output\n\x1b[36m${HANDOFF_TICKET}\x1b[0m \x1b[2m${acknowledgement}\x1b[0m\r\n`;
    await api.tools[`kontora_${verb}`].execute("call", { text: "payload" }, undefined, undefined, createFakeContext());
    assert.equal(api.execCalls.length, 1);
  });

  test(`${verb} rejects pre-execution cancellation`, async () => {
    const api = loadExtension(DISABLED_SOURCE, HANDOFF_TICKET);
    const controller = new AbortController();
    controller.abort();
    await assert.rejects(
      () => api.tools[`kontora_${verb}`].execute("call", { text: "payload" }, controller.signal, undefined, createFakeContext()),
      /cancelled.*not submitted/i
    );
    assert.equal(api.execCalls.length, 0);
  });

  test(`${verb} propagates in-flight cancellation without retry`, async () => {
    const api = loadExtension(DISABLED_SOURCE, HANDOFF_TICKET);
    const controller = new AbortController();
    api.execHandler = async (_command, _args, options) => {
      assert.equal(options.signal, controller.signal);
      return new Promise((resolve) => {
        options.signal.addEventListener("abort", () => resolve({ code: 0, killed: true, stdout: "" }), { once: true });
        controller.abort();
      });
    };
    await assert.rejects(
      () => api.tools[`kontora_${verb}`].execute("call", { text: "payload" }, controller.signal, undefined, createFakeContext()),
      /write outcome may be unknown.*read the ticket before resubmitting/i
    );
    assert.equal(api.execCalls.length, 1);
  });
}

// ─── Tests: invocation-bound terminal results ───────────────────────────────

function resultFixture(t, source = ENABLED_SOURCE, overrides = {}) {
  const dir = mkdtempSync(path.join(tmpdir(), "kontora-result-test-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const env = {
    KONTORA_RESULT_VERSION: "1",
    KONTORA_INVOCATION_ID: "invocation-123",
    KONTORA_RESULT_TICKET: "result-ticket",
    KONTORA_RESULT_STAGE: "implement",
    KONTORA_RESULT_FILE: path.join(dir, "result artifact 雪.json"),
    ...overrides,
  };
  const api = loadExtension(source, "different-note-ticket", env);
  api.execResult = {
    code: 0, killed: false,
    stdout: JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID, outcome: "complete" }),
  };
  const ctx = createFakeContext({ contextUsage: { tokens: 200000 } });
  const submit = (params = { outcome: "complete", summary: "Done." }, signal) =>
    api.tools.kontora_result.execute("result-call", params, signal, undefined, ctx);
  const checkpoint = () => api.tools.kontora_phase_complete.execute(
    "checkpoint-call", { completed_phase: "Phase 1", next_phase: "Phase 2" }, undefined, undefined, ctx
  );
  return { api, ctx, env, submit, checkpoint };
}

for (const [name, source] of [["enabled", ENABLED_SOURCE], ["disabled", DISABLED_SOURCE], ["zero threshold", renderLocally(0, true)]]) {
  test(`result registration is independent of checkpoints: ${name}`, (t) => {
    assert.equal(loadExtension(source, HANDOFF_TICKET).tools.kontora_result, undefined);
    const { api } = resultFixture(t, source);
    const tool = api.tools.kontora_result;
    assert.equal(tool.executionMode, "sequential");
    assert.match(tool.description, /ask one concrete question before reporting blocked/);
    assert.match(tool.description, /decision, access, or evidence you need/);
    assert.match(tool.description, /Wait for the reply in the same invocation, within the stage deadline/);
    assert.match(tool.description, /If no live reply is possible or the obstacle remains, report blocked with next_step/);
    assert.deepEqual(tool.parameters.required, ["outcome", "summary"]);
    assert.deepEqual(tool.parameters.properties.outcome.enum, ["complete", "blocked"]);
    assert.deepEqual(Object.keys(tool.parameters.properties), ["outcome", "summary", "next_step"]);
  });
}

for (const version of ["1", "2", "3"]) {
  test(`v${version} stage failure needs permission and ends the invocation`, async (t) => {
    const context = {
      KONTORA_RESULT_VERSION: version, KONTORA_RESULT_VERDICTS: '["approve"]',
      ...(version === "3" ? {
        KONTORA_WORKFLOW_EXECUTION_ID: "workflow-1", KONTORA_NODE_VISIT_ID: "visit-2",
        KONTORA_WAKE_MAX: "3", KONTORA_CHECK_TIMEOUT: "1m", KONTORA_DEFINITION_FINGERPRINT: "abc123",
      } : {}),
    };
    const payload = { outcome: "failed", summary: "Migration failed" };
    const old = resultFixture(t, DISABLED_SOURCE, context);
    assert.deepEqual(old.api.tools.kontora_result.parameters.properties.outcome.enum, ["complete", "blocked"]);
    assert.doesNotMatch(old.api.tools.kontora_result.description, /Use failed/);
    await assert.rejects(() => old.submit(payload), /complete or blocked/);
    const { api, ctx, env, submit } = resultFixture(t, DISABLED_SOURCE, { ...context, KONTORA_ALLOW_STAGE_FAILURE: "1" });
    const tool = api.tools.kontora_result;
    assert.deepEqual(tool.parameters.properties.outcome.enum, ["complete", "blocked", "failed"]);
    assert.match(tool.description, /Use failed/);
    if (version !== "1") {
      const prompt = await api.fire("before_agent_start", { systemPrompt: "Original" }, ctx);
      assert.match(prompt.systemPrompt, /Use failed/);
    }
    for (const extra of [{ next_step: "" }, { verdict: "approve" }, { outputs: null }, { wait: {} }, { reason: "extra" }]) {
      assert.throws(() => tool.prepareArguments({ ...payload, ...extra }), /only outcome and summary/);
      await assert.rejects(() => submit({ ...payload, ...extra }), /only outcome and summary/);
    }
    await assert.rejects(() => submit({ ...payload, summary: " " }), /nonblank/);
    api.execHandler = async (_command, args) => {
      assert.deepEqual(JSON.parse(readFileSync(args[2], "utf8")), payload);
      return { code: 0, stdout: JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID, outcome: "failed" }) };
    };
    assert.match((await submit(payload)).content[0].text, /accepted: failed/);
    await assert.rejects(() => submit(payload), /terminal.*blocked/i);
  });
}

for (const key of RESULT_ENV_KEYS) {
  for (const value of [undefined, "", " \t"]) {
    test(`partial result context errors: ${key}=${JSON.stringify(value)}`, (t) => {
      const { env } = resultFixture(t);
      assert.throws(() => loadExtension(DISABLED_SOURCE, undefined, { ...env, [key]: value }), new RegExp(key));
    });
  }
}

function automationResultEnv(t) {
  const { env } = resultFixture(t, DISABLED_SOURCE);
  delete env.KONTORA_RESULT_TICKET;
  delete env.KONTORA_RESULT_STAGE;
  return { ...env, KONTORA_RESULT_AUTOMATION: "auto-123", KONTORA_RESULT_RUN_NUMBER: "7" };
}

for (const outcome of ["complete", "blocked"]) {
  test(`automation result binds its subject without a ticket: ${outcome}`, async (t) => {
    const env = automationResultEnv(t);
    const api = loadExtension(DISABLED_SOURCE, "inherited-ticket-must-not-be-used", env);
    assert.equal(api.tools.kontora_note, undefined);
    assert.equal(api.tools.kontora_summary, undefined);
    assert.equal(api.tools.kontora_result.label, "Automation Result");
    api.execHandler = async (_command, args) => {
      assert.equal(args[3], "auto-123");
      assert.equal(JSON.parse(readFileSync(args[2], "utf8")).outcome, outcome);
      return { code: 0, stdout: JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID, outcome }) };
    };
    const result = await api.tools.kontora_result.execute("call", {
      outcome, summary: "Done", next_step: "Provide access", automation_id: "untrusted", ticket_id: "fake", run_number: 999,
    }, undefined, undefined, createFakeContext());
    assert.match(result.content[0].text, /automation run result accepted/);
  });
}

for (const [key, value] of [
  ["KONTORA_RESULT_AUTOMATION", ""], ["KONTORA_RESULT_AUTOMATION", "../auto"],
  ["KONTORA_RESULT_RUN_NUMBER", ""], ["KONTORA_RESULT_RUN_NUMBER", "0"],
  ["KONTORA_RESULT_RUN_NUMBER", "01"], ["KONTORA_RESULT_RUN_NUMBER", "-1"],
  ["KONTORA_RESULT_RUN_NUMBER", "18446744073709551616"],
  ["KONTORA_RESULT_TICKET", "fake"], ["KONTORA_RESULT_STAGE", "fake"],
]) {
  test(`invalid automation result context: ${key}=${JSON.stringify(value)}`, (t) => {
    const env = automationResultEnv(t);
    assert.throws(() => loadExtension(DISABLED_SOURCE, undefined, { ...env, [key]: value }));
  });
}

for (const version of ["2", "3"]) {
for (const verdicts of [[], ["approve", "changes"]]) {
  for (const outcome of ["complete", "blocked"]) {
    test(`graph v${version} result schema, context and literal submission: ${JSON.stringify(verdicts)} ${outcome}`, async (t) => {
      const { api, ctx, env, submit } = resultFixture(t, DISABLED_SOURCE, {
        KONTORA_RESULT_VERSION: version, KONTORA_RESULT_VERDICTS: JSON.stringify(verdicts),
        KONTORA_WORKFLOW_EXECUTION_ID: "workflow-1", KONTORA_NODE_VISIT_ID: "visit-2",
        ...(version === "3" ? { KONTORA_WAKE_MAX: "3", KONTORA_CHECK_TIMEOUT: "1m", KONTORA_DEFINITION_FINGERPRINT: "abc123" } : {}),
      });
      const properties = api.tools.kontora_result.parameters.properties;
      if (verdicts.length) assert.deepEqual(properties.verdict.enum, verdicts);
      else assert.equal(properties.verdict, undefined);
      const prompt = await api.fire("before_agent_start", { systemPrompt: "Original prompt" }, ctx);
      assert.match(prompt.systemPrompt, /^Original prompt/);
      assert.match(prompt.systemPrompt, /Report this graph node with kontora_result before ending/);
      assert.match(prompt.systemPrompt, /ask one concrete question before reporting blocked/);
      assert.match(prompt.systemPrompt, /decision, access, or evidence you need/);
      assert.match(prompt.systemPrompt, /Wait for the reply in the same invocation, within the stage deadline/);
      assert.match(prompt.systemPrompt, /If no live reply is possible or the obstacle remains, report blocked with next_step/);
      assert.match(prompt.systemPrompt, /no additional Git permissions/);
      assert.match(prompt.systemPrompt, /workflow-1/);
      assert.match(prompt.systemPrompt, /visit-2/);
      if (verdicts.length) assert.match(prompt.systemPrompt, /supply exactly one declared verdict/);
      else assert.match(prompt.systemPrompt, /omit verdict/);
      const payload = { outcome, summary: "Review done", next_step: "Provide access" };
      if (verdicts.length && outcome === "complete") payload.verdict = "changes";
      api.execHandler = async (_command, args) => {
        assert.deepEqual(JSON.parse(readFileSync(args[2], "utf8")), payload);
        assert.equal(args[3], env.KONTORA_RESULT_TICKET);
        return { code: 0, stdout: JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID,
          outcome, ...(payload.verdict ? { verdict: payload.verdict } : {}) }) };
      };
      await submit(payload);
      assert.equal(api.execCalls.length, 1);
    });
  }
}

}

test("unattended Pi refuses live questions without ending the turn or claiming a wait", async (t) => {
  const marker = path.join(mkdtempSync(path.join(tmpdir(), "kontora-unattended-")), "wait.json");
  t.after(() => rmSync(path.dirname(marker), { recursive: true, force: true }));
  const { api, ctx, submit, env } = resultFixture(t, renderLocally(0, false, marker), {
    KONTORA_RESULT_VERSION: "2", KONTORA_RESULT_VERDICTS: "[]", KONTORA_EXIT_CODE_COMPLETION: "1", KONTORA_UNATTENDED: "1",
  });
  const prompt = await api.fire("before_agent_start", { systemPrompt: "Keep the scope." }, ctx);
  assert.match(prompt.systemPrompt, /^Keep the scope\./);
  for (const text of [prompt.systemPrompt, api.tools.kontora_result.description]) {
    assert.match(text, /Do not ask live questions/);
    assert.match(text, /all feasible checks/);
    assert.match(text, /Never assume approval/);
    assert.match(text, /ticket note/);
    assert.match(text, /blocked.*next_step/);
    assert.doesNotMatch(text, /ask one concrete question|Wait for the reply/);
  }
  for (const name of ["ask_user_question", "question"]) {
    const event = start(name, "call", { question: "Proceed?" });
    const result = await api.fire("tool_call", event, ctx);
    assert.equal(result.block, true);
    assert.ok(!result.terminate);
    assert.match(result.reason, /Unattended run/);
    await api.fire("tool_execution_start", event, ctx);
    assert.equal(existsSync(marker), false);
  }
  for (const toolName of ["bash", "kontora_note", "kontora_result"]) {
    assert.equal(await api.fire("tool_call", { toolName }, ctx), undefined);
  }
  assert.equal(api.execCalls.length, 0);
  api.execResult.stdout = JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID, outcome: "blocked" });
  await submit({ outcome: "blocked", summary: "Local checks passed", next_step: "Approve the target account" });
  assert.equal((await api.fire("tool_call", { toolName: "question" }, ctx)).terminate, true);
  await api.fire("agent_settled", {}, ctx);
  assert.equal(ctx.shutdownCalled(), 1);
});

test("question enforcement is opt-in and does not require marker or result support", async (t) => {
  for (const mode of [undefined, "", "0", "true", "1"]) {
    const api = loadExtension(DISABLED_SOURCE, "ticket", { KONTORA_UNATTENDED: mode });
    const result = await api.fire("tool_call", { toolName: "ask_user_question" });
    assert.equal(!!result?.block, mode === "1");
  }
  const { api } = resultFixture(t, DISABLED_SOURCE, { KONTORA_RESULT_VERSION: "4", KONTORA_UNATTENDED: "1" });
  assert.match((await api.fire("tool_call", { toolName: "question" })).reason, /yield with a question/);
  const automation = loadExtension(DISABLED_SOURCE, undefined, { ...automationResultEnv(t), KONTORA_UNATTENDED: "1" });
  assert.doesNotMatch(automation.tools.kontora_result.description, /ticket note|live reply/);
});

test("an exit-code graph question can return without reporting a result", async (t) => {
  const marker = path.join(mkdtempSync(path.join(tmpdir(), "kontora-exit-question-")), "wait.json");
  t.after(() => rmSync(path.dirname(marker), { recursive: true, force: true }));
  const { api, ctx, submit, env } = resultFixture(t, renderLocally(0, false, marker), {
    KONTORA_RESULT_VERSION: "2", KONTORA_RESULT_VERDICTS: "[]", KONTORA_EXIT_CODE_COMPLETION: "1",
  });
  const prompt = await api.fire("before_agent_start", { systemPrompt: "Resume prompt" }, ctx);
  assert.match(prompt.systemPrompt, /normal runner exit with status 0 can complete this node/);
  assert.doesNotMatch(prompt.systemPrompt, /Report this graph node with kontora_result before ending/);
  assert.match(prompt.systemPrompt, /ask one concrete question before reporting blocked/);
  assert.match(prompt.systemPrompt, /decision, access, or evidence you need/);
  assert.match(prompt.systemPrompt, /Wait for the reply in the same invocation, within the stage deadline/);
  assert.match(prompt.systemPrompt, /If no live reply is possible or the obstacle remains, report blocked with next_step/);
  await api.fire("tool_execution_start", start("question", "call", { question: "Which option?" }));
  assert.equal(readMarker(marker).question, "Which option?");
  await api.fire("tool_execution_end", end("question", "call"));
  assert.equal(existsSync(marker), false);
  assert.equal(api.execCalls.length, 0);
  api.execHandler = async () => ({ code: 0, stdout: JSON.stringify({
    accepted: true, invocation_id: env.KONTORA_INVOCATION_ID, outcome: "blocked",
  }) });
  await submit({ outcome: "blocked", summary: "Cannot finish", next_step: "Provide access" });
  assert.equal(api.execCalls.length, 1);
});

for (const [name, verdicts, payload] of [
  ["missing verdict", ["approve"], { outcome: "complete", summary: "Done" }],
  ["undeclared verdict", ["approve"], { outcome: "complete", summary: "Done", verdict: "changes" }],
  ["empty verdict", ["approve"], { outcome: "complete", summary: "Done", verdict: "" }],
  ["wrong type", ["approve"], { outcome: "complete", summary: "Done", verdict: 1 }],
  ["no declarations", [], { outcome: "complete", summary: "Done", verdict: "approve" }],
  ["blocked undeclared", ["approve"], { outcome: "blocked", summary: "No access", next_step: "Grant access", verdict: "changes" }],
]) {
  test(`graph result rejects ${name} before execution`, async (t) => {
    const { api, submit } = resultFixture(t, DISABLED_SOURCE, {
      KONTORA_RESULT_VERSION: "2", KONTORA_RESULT_VERDICTS: JSON.stringify(verdicts),
    });
    await assert.rejects(() => submit(payload), /verdict/i);
    assert.equal(api.execCalls.length, 0);
  });
}

for (const raw of [undefined, "", "null", "{}", '[null]', '[1]', '[""]', '[" "]', '["a","a"]', '["a\\u0000b"]', '["\\ud800"]']) {
  test(`graph result rejects invalid declarations: ${raw}`, (t) => {
    const { env } = resultFixture(t);
    assert.throws(() => loadExtension(DISABLED_SOURCE, undefined, {
      ...env, KONTORA_RESULT_VERSION: "2", KONTORA_RESULT_VERDICTS: raw,
    }), /KONTORA_RESULT_VERDICTS/);
  });
}

for (const ackVerdict of [undefined, "approve"]) {
  test(`graph result acknowledgement must match verdict: ${ackVerdict}`, async (t) => {
    const { api, env, submit } = resultFixture(t, DISABLED_SOURCE, {
      KONTORA_RESULT_VERSION: "2", KONTORA_RESULT_VERDICTS: '["approve","changes"]',
    });
    api.execResult.stdout = JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID,
      outcome: "complete", verdict: ackVerdict });
    await assert.rejects(() => submit({ outcome: "complete", summary: "Done", verdict: "changes" }), /acknowledgement does not match/);
    assert.equal(api.execCalls.length, 1);
  });
}

function waitFixture(t, overrides = {}, source = ENABLED_SOURCE) {
  const fixture = resultFixture(t, source, {
    KONTORA_RESULT_VERSION: "3", KONTORA_RESULT_VERDICTS: "[]",
    KONTORA_WORKFLOW_EXECUTION_ID: "workflow-1", KONTORA_NODE_VISIT_ID: "visit-2",
    KONTORA_DEFINITION_FINGERPRINT: "abc123", KONTORA_WAKE_MAX: "3", KONTORA_CHECK_TIMEOUT: "1m",
    ...overrides,
  });
  return { ...fixture, wait: (params, signal) => fixture.api.tools.kontora_wait.execute("wait-call", params, signal, undefined, fixture.ctx) };
}

const graphAgent = {
  KONTORA_RESULT_VERSION: "2", KONTORA_RESULT_VERDICTS: "[]", KONTORA_RESULT_ALLOW_OUTPUTS: "1",
  KONTORA_WORKFLOW_EXECUTION_ID: "workflow-1", KONTORA_NODE_VISIT_ID: "visit-2",
};

for (const version of [2, 3]) {
  test(`graph v${version} registers only selected plugin tools and uses the captured invocation`, async (t) => {
    const { env, requests } = await pluginToolServer(t);
    const tools = [explainCI, { ...explainCI, name: "other",
      parameters: { type: "object", additionalProperties: false, properties: {}, required: [] } }];
    const grant = { ...env, KONTORA_PLUGIN_TOOLS: JSON.stringify(tools), KONTORA_RESULT_ALLOW_OUTPUTS: "1" };
    const { api, ctx, submit } = version === 3 ? waitFixture(t, grant) : resultFixture(t, DISABLED_SOURCE, { ...graphAgent, ...grant });
    assert.deepEqual(Object.keys(api.tools).filter((key) => key.startsWith("kontora_plugin_")),
      ["kontora_plugin_explain_ci", "kontora_plugin_other"]);
    for (const [index, descriptor] of tools.entries()) {
      const args = index === 0 ? { format: "short", passed: false, limit: 3 } : {};
      const tool = api.tools["kontora_plugin_" + descriptor.name];
      assert.equal(tool.label, descriptor.label);
      assert.equal(tool.description, descriptor.description);
      assert.deepEqual(tool.parameters, descriptor.parameters);
      const result = await tool.execute("call", args);
      assert.deepEqual(result, { content: [{ type: "text", text: "CI passed. 雪" }], details: undefined });
      const request = requests[index];
      assert.equal(request.method, "POST");
      assert.equal(request.url, "/api/plugin-tools");
      assert.equal(request.headers.authorization, "Bearer " + env.KONTORA_PLUGIN_TOOL_TOKEN);
      assert.equal(request.headers["content-type"], "application/json");
      assert.deepEqual(request.body, { ticket_id: "result-ticket", invocation_id: "invocation-123",
        visit_id: "visit-2", tool: descriptor.name, args });
    }
    assert.deepEqual(api.execCalls, []);
    const prompt = await api.fire("before_agent_start", { systemPrompt: "Start" }, ctx);
    assert.doesNotMatch(JSON.stringify({ prompt, tools: api.tools, entries: api.entries }), /ktool_offline|api\/plugin-tools/);
    await submit();
    await assert.rejects(api.tools.kontora_plugin_explain_ci.execute("late", { format: "short" }), /no longer available/);
    assert.equal(requests.length, tools.length);
  });
}

test("plugin tools require a graph agent, a complete grant and the dedicated loopback route", async (t) => {
  const { env } = await pluginToolServer(t);
  const { env: stage } = resultFixture(t, DISABLED_SOURCE, graphAgent);
  const automation = { ...stage, ...automationResultEnv(t), KONTORA_RESULT_TICKET: "", KONTORA_RESULT_STAGE: "", KONTORA_RESULT_VERSION: "2" };
  for (const [kind, context] of [
    ["automation", automation], ["supervisor", { ...stage, KONTORA_RESULT_VERSION: "4" }],
    ["legacy ticket", { ...stage, KONTORA_RESULT_VERSION: "1" }], ["check", { ...stage, KONTORA_RESULT_ALLOW_OUTPUTS: "" }],
    ["no grant", { ...stage, KONTORA_PLUGIN_TOOLS: undefined }], ["no token", { ...stage, KONTORA_PLUGIN_TOOL_TOKEN: "" }],
    ["no visit", { ...stage, KONTORA_NODE_VISIT_ID: "" }], ["no URL", { ...stage, KONTORA_PLUGIN_TOOL_URL: "" }],
    ["remote", { ...stage, KONTORA_PLUGIN_TOOL_URL: "http://127.0.0.1.example.org/api/plugin-tools" }],
    ["operator route", { ...stage, KONTORA_PLUGIN_TOOL_URL: "http://127.0.0.1/api/tickets" }],
    ["invalid JSON", { ...stage, KONTORA_PLUGIN_TOOLS: "{" }],
    ["duplicate", { ...stage, KONTORA_PLUGIN_TOOLS: JSON.stringify([explainCI, explainCI]) }],
    ["qualified ID", { ...stage, KONTORA_PLUGIN_TOOLS: JSON.stringify([explainCI, { ...explainCI, name: "ci/explain" }]) }],
  ]) {
    const api = loadExtension(DISABLED_SOURCE, undefined, { ...env, ...context });
    assert.deepEqual(Object.keys(api.tools).filter((key) => key.startsWith("kontora_plugin_")), [], kind);
    assert.ok(api.tools.kontora_result, kind);
  }
});

test("plugin tools refuse scope overrides, invalid scalars and retired calls before dispatch", async (t) => {
  const { env, requests } = await pluginToolServer(t);
  const stage = resultFixture(t, ENABLED_SOURCE, { ...graphAgent, ...env });
  const tool = stage.api.tools.kontora_plugin_explain_ci;
  const args = { format: "full" };
  for (const extra of [{ ticket_id: "other" }, { tool: "other" }, { snapshot: {} }, { limit: 1.5 },
    { passed: "false" }, { passed: null }, { format: "😀".repeat(2048) }]) {
    await assert.rejects(tool.execute("bad", { ...args, ...extra }), /arguments/);
  }
  await assert.rejects(tool.execute("aborted", args, AbortSignal.abort()), /no longer available/);
  writeFileSync(stage.env.KONTORA_RESULT_FILE, "{}");
  await assert.rejects(tool.execute("late", args), /no longer available/);
  assert.deepEqual(requests, []);
});

test("a terminal report discards a plugin response already in flight", async (t) => {
  const { env } = await pluginToolServer(t, (res) => {
    writeFileSync(stage.env.KONTORA_RESULT_FILE, "{}");
    res.end(JSON.stringify({ text: "Late reply" }));
  });
  const stage = resultFixture(t, ENABLED_SOURCE, { ...graphAgent, ...env });
  await assert.rejects(stage.api.tools.kontora_plugin_explain_ci.execute("call", { format: "short" }), /no longer available/);
});

for (const cancel of ["agent", "session"]) {
  test(`plugin tool cancels an in-flight call on ${cancel} cancellation`, { timeout: 2000 }, async (t) => {
    const controller = new AbortController();
    const { env, requests } = await pluginToolServer(t, () => {
      if (cancel === "agent") controller.abort();
      else void api.fire("session_shutdown");
    });
    const { api } = resultFixture(t, DISABLED_SOURCE, { ...graphAgent, ...env });
    await assert.rejects(api.tools.kontora_plugin_explain_ci.execute("call", { format: "short" }, controller.signal), /could not return/);
    assert.equal(requests.length, 1);
  });
}

for (const [name, status, body] of [
  ["denied", 403, '{"text":"ktool_offline"}'], ["redirect", 307, ""], ["malformed", 200, "ktool_offline"],
  ["wrong type", 200, '{"text":{}}'], ["over 8 KiB", 200, JSON.stringify({ text: "😀".repeat(2049) })],
]) {
  test(`plugin tool does not expose or retry a failed response: ${name}`, async (t) => {
    const { env, requests } = await pluginToolServer(t, (res) => {
      res.writeHead(status, { Location: "/api/tickets" });
      res.end(body);
    });
    const { api } = resultFixture(t, DISABLED_SOURCE, { ...graphAgent, ...env });
    await assert.rejects(api.tools.kontora_plugin_explain_ci.execute("call", { format: "short" }),
      { message: "Kontora could not return a plugin tool result." });
    assert.equal(requests.length, 1);
  });
}

const deliverySHA = "a".repeat(40);
const deliveryOutputs = {
  commit: { sha: deliverySHA, subject: 'Ship "typed" output 雪 — $HOME' },
  pull_request: {
    url: "https://github.com/acme/widget/pull/42", base_branch: "main",
    head_branch: "feature/delivery", head_sha: "B".repeat(64),
  },
  ci: [{ name: "Tests", url: "https://ci.example.test/runs/42", sha: deliverySHA, status: "failed" }],
  artifacts: [{ name: "Report", path: "out/report.json", media_type: "application/json", sha256: "c".repeat(64) }],
  documents: [{ title: "Notes", path: "docs/notes.md", kind: "runbook" }, { title: "Decision", url: "https://docs.example.test/42" }],
  issues: [{ title: "Follow up", url: "https://issues.example.test/42" }],
  pushes: [{ repository: "https://git.example.test/acme/widget", branch: "feature/delivery", sha: deliverySHA }],
  previews: [{ url: "https://preview.example.test/42", sha: deliverySHA, expires_at: "2026-02-01T04:05:06Z" }],
  deployments: [{ environment: "staging", sha: deliverySHA, url: "https://staging.example.test/42" }],
  releases: [{ tag: "v1", sha: deliverySHA, url: "https://release.example.test/42" }],
};
test('artifact agents report only the document from the local builder', (t) => {
  const { api } = resultFixture(t, DISABLED_SOURCE, {
    KONTORA_RESULT_VERSION: '2', KONTORA_RESULT_ALLOW_OUTPUTS: '1', KONTORA_RESULT_VERDICTS: '[]', KONTORA_ARTIFACT_DIR: '/private/output', KONTORA_ARTIFACT_TITLE: 'Review',
  });
  const tool = api.tools.kontora_result;
  const args = { outcome: 'complete', summary: 'Walkthrough' };
  assert.throws(() => tool.prepareArguments(args), /outputs.documents/);
  assert.throws(() => tool.prepareArguments({ ...args, outputs: deliveryOutputs }), /Unknown outputs/);
  const doc = { title: 'Review', kind: 'kontora-page-v1', path: 'page.html', sha256: 'a'.repeat(64) };
  assert.throws(() => tool.prepareArguments({ ...args, outputs: { documents: [{ ...doc, title: 'Other' }] } }), /title must match/);
  const payload = { ...args, outputs: { documents: [doc] } };
  assert.equal(tool.prepareArguments(payload), payload);
  assert.equal(tool.prepareArguments({ outcome: 'failed', summary: 'Build failed' }).outcome, 'failed');
});

// Opt in to the same assertions against a freshly built Kontora binary (absolute path).
const resultTestCLI = process.env.KONTORA_PI_TEST_CLI;
for (const version of ["2", "3"]) {
  for (const backend of ["stub CLI", "real CLI"]) {
    const useCLI = backend === "real CLI";
    test(`graph v${version} typed output transport and terminal interlock: ${backend}`, {
      skip: useCLI && !resultTestCLI ? "set KONTORA_PI_TEST_CLI to a built Kontora binary" : false,
    }, async (t) => {
      const capability = { KONTORA_RESULT_ALLOW_OUTPUTS: "1" };
      const { api, ctx, env, submit } = version === "3" ? waitFixture(t, capability, DISABLED_SOURCE) :
        resultFixture(t, DISABLED_SOURCE, { KONTORA_RESULT_VERSION: "2", KONTORA_RESULT_VERDICTS: "[]", ...capability });
      ctx.cwd = path.dirname(env.KONTORA_RESULT_FILE);
      if (useCLI) assert.ok(path.isAbsolute(resultTestCLI));
      const payload = { outcome: "complete", summary: "Done", outputs: deliveryOutputs };
      const tool = api.tools.kontora_result;
      for (const [kind, items] of Object.entries(deliveryOutputs)) {
        if (!Array.isArray(items)) continue;
        const schema = tool.parameters.properties.outputs.properties[kind];
        assert.equal(schema.type, "array");
        assert.equal(schema.minItems, 1);
        assert.equal(schema.items.type, "object");
        assert.equal(schema.items.additionalProperties, false);
      }
      assert.strictEqual(tool.prepareArguments(payload), payload);
      for (const [documents, error] of [
        [null, /outputs\.documents must be an array/],
        [deliveryOutputs.documents[0], /outputs\.documents must be an array/],
        [[deliveryOutputs.documents[0], null], /outputs\.documents\[1\] must be a JSON object/],
        [[deliveryOutputs.documents[0], { title: null, path: "notes.md" }], /outputs\.documents\[1\]\.title must be a string/],
        [[{ title: 42, path: "notes.md" }], /outputs\.documents\[0\]\.title must be a string/],
      ]) {
        assert.throws(() => tool.prepareArguments({ ...payload, outputs: { ...deliveryOutputs, documents } }), error);
      }
      const ack = { accepted: true, invocation_id: env.KONTORA_INVOCATION_ID, outcome: "complete" };
      const inputs = [];
      let inputFile;
      api.execHandler = async (command, args, options) => {
        assert.equal(command, "kontora");
        inputFile = args[2];
        assert.ok(path.isAbsolute(inputFile));
        assert.deepEqual(args, ["result", "--input-file", inputFile, env.KONTORA_RESULT_TICKET]);
        inputs.push(JSON.parse(readFileSync(inputFile, "utf8")));
        if (!useCLI) return api.execResult;
        const { status, signal, stdout, stderr, error } = spawnSync(resultTestCLI, args, {
          cwd: options.cwd, env, encoding: "utf8", timeout: options.timeout, maxBuffer: options.maxBuffer,
        });
        assert.ifError(error);
        return { code: status, killed: signal !== null, stdout, stderr };
      };

      await assert.rejects(() => submit({ ...payload, outcome: "blocked", next_step: "Grant access" }), /outputs require a complete graph agent result/i);
      assert.equal(api.execCalls.length, 0);
      const badPR = { ...deliveryOutputs, pull_request: { ...deliveryOutputs.pull_request, url: "https://example.test/acme/widget/pull/42" } };
      const invalid = [
        [{ ...payload, outputs: null }, "outputs must be a JSON object"],
        [{ ...payload, outputs: badPR }, "outputs.pull_request.url"],
      ];
      for (const [invalidPayload, message] of invalid) {
        // Call execute directly to isolate CLI validation from Pi's argument checks.
        api.execResult = { code: 1, stdout: "", stderr: message };
        await assert.rejects(() => submit(invalidPayload), (error) =>
          error.message.includes("execution did not succeed") && error.message.includes(message));
        assert.equal(existsSync(inputFile), false);
        assert.equal(existsSync(env.KONTORA_RESULT_FILE), false);
        assert.equal(await api.fire("tool_call", {}, ctx), undefined);
      }

      api.execResult = { code: 0, stdout: JSON.stringify(ack) };
      assert.deepEqual((await submit(payload)).details, ack);
      assert.equal(existsSync(inputFile), false);
      if (useCLI) assert.deepEqual(JSON.parse(readFileSync(env.KONTORA_RESULT_FILE, "utf8")), payload);
      // Unlike CLI resubmission, Pi must not invoke the CLI a second time.
      await assert.rejects(() => submit(payload), /terminal.*blocked/i);
      assert.deepEqual(inputs, [...invalid.map(([input]) => input), payload]);
      assert.equal(api.execCalls.length, inputs.length);
    });
  }
}

for (const [name, overrides] of [
  ["legacy ticket", {}],
  ["graph check", { KONTORA_RESULT_VERSION: "2", KONTORA_RESULT_VERDICTS: "[]" }],
  ["graph automation", {
    KONTORA_RESULT_VERSION: "2", KONTORA_RESULT_VERDICTS: "[]", KONTORA_RESULT_TICKET: undefined,
    KONTORA_RESULT_STAGE: undefined, KONTORA_RESULT_AUTOMATION: "auto-123", KONTORA_RESULT_RUN_NUMBER: "7",
  }],
  ["supervisor", { KONTORA_RESULT_VERSION: "4" }],
]) {
  test(`${name} does not advertise or submit delivery outputs`, async (t) => {
    const { api, submit } = resultFixture(t, DISABLED_SOURCE, overrides);
    assert.equal(api.tools.kontora_result.parameters.properties.outputs, undefined);
    await assert.rejects(() => submit({ outcome: "complete", summary: "Done", outputs: deliveryOutputs }), /outputs require a complete graph agent result/i);
    assert.equal(api.execCalls.length, 0);
  });
}

for (const source of [ENABLED_SOURCE, DISABLED_SOURCE]) {
  for (const params of [
    { until: "2099-01-01T00:00:00Z", next: "Repeat production checks." },
    { check: "test -f 'DONE'; echo '$HOME 雪'", poll: "10m", deadline: "2099-01-01T00:00:00Z", next: "Read data.\nReport result.", summary: "Collecting data." },
  ]) {
    test(`wait submits literal flags and shares terminal latch: ${JSON.stringify(params)} enabled=${source === ENABLED_SOURCE}`, async (t) => {
      const { api, ctx, env, wait, submit } = waitFixture(t, {}, source);
      assert.equal(api.tools.kontora_wait.executionMode, "sequential");
      assert.equal(api.tools.kontora_wait.parameters.additionalProperties, false);
      api.execHandler = async (command, args, options) => {
        assert.equal(command, "kontora");
        assert.equal(args[0], "wait");
        const actual = Object.fromEntries(Array.from({ length: (args.length - 1) / 2 }, (_, i) => [args[i * 2 + 1].slice(2), args[i * 2 + 2]]));
        assert.deepEqual(actual, params);
        assert.equal(args.includes(env.KONTORA_RESULT_TICKET), false);
        assert.equal(options.cwd, ctx.cwd);
        assert.equal(options.maxBuffer, 32768);
        return { code: 0, stdout: JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID, outcome: "waiting" }) };
      };
      const result = await wait(params);
      assert.equal(result.details.outcome, "waiting");
      await assert.rejects(() => submit(), /terminal.*blocked/i);
      await assert.rejects(() => wait(params), /terminal.*blocked/i);
      const blocked = await api.fire("tool_call", { toolName: "bash" }, ctx);
      assert.equal(blocked.block, true);
      assert.equal(blocked.terminate, true);
      await api.fire("agent_settled", {}, ctx);
      assert.equal(ctx.shutdownCalled(), 1);
      assert.equal(api.execCalls.length, 1);
    });
  }
}

test("result publication blocks wait and checkpoints", async (t) => {
  const { api, ctx, wait, submit, checkpoint } = waitFixture(t);
  await submit();
  await assert.rejects(() => wait({ until: "2099-01-01T00:00:00Z", next: "Resume." }), /terminal.*blocked/i);
  checkpoint();
  await api.fire("turn_end", {}, ctx);
  assert.equal(ctx.compactCalls().length, 0);
  assert.equal(api.execCalls.length, 1);
});

test("wait in flight excludes a concurrent result", async (t) => {
  const { api, env, wait, submit } = waitFixture(t);
  let finish;
  api.execHandler = () => new Promise((resolve) => { finish = resolve; });
  const pending = wait({ until: "2099-01-01T00:00:00Z", next: "Resume." });
  await assert.rejects(() => submit(), /terminal.*blocked/i);
  finish({ code: 0, stdout: JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID, outcome: "waiting" }) });
  await pending;
  assert.equal(api.execCalls.length, 1);
});

for (const params of [
  undefined, {}, { next: "Resume." }, { check: "test", until: "2099-01-01T00:00:00Z", next: "Resume." },
  { check: "test", poll: "10m", next: "Resume." }, { check: "test", deadline: "2099-01-01T00:00:00Z", next: "Resume." },
  { until: "2099-01-01T00:00:00Z", poll: "10m", next: "Resume." },
  { until: "2099-01-01T00:00:00Z", deadline: "2099-01-02T00:00:00Z", next: "Resume." },
  ...["", " ", "nul\0", "\ud800", 1, null].map((next) => ({ until: "2099-01-01T00:00:00Z", next })),
  { until: "2099-01-01T00:00:00Z", next: "Resume.", summary: " " },
  { until: "2099-01-01T00:00:00Z", next: "Resume.", verdict: "approve" },
  { until: "2099-01-01T00:00:00Z", next: "Resume.", outputs: deliveryOutputs },
  { until: "2099-01-01T00:00:00Z", next: "Resume.", invocation_id: "fake" },
  { until: "2099-01-01T00:00:00Z", next: "雪".repeat(32768) },
]) {
  test(`wait rejects invalid parameters: ${JSON.stringify(params)?.slice(0, 150)}`, async (t) => {
    const { api, wait } = waitFixture(t);
    await assert.rejects(() => wait(params));
    assert.equal(api.execCalls.length, 0);
  });
}

for (const override of [
  { code: 1, stderr: "invalid duration" }, { killed: true }, { truncated: true },
  { stdout: "not json" }, { stdout: JSON.stringify({ accepted: true, invocation_id: "stale", outcome: "waiting" }) },
  { stdout: JSON.stringify({ accepted: true, invocation_id: "invocation-123", outcome: "complete" }) },
  { stdout: JSON.stringify({ accepted: true, invocation_id: "invocation-123", outcome: "waiting", verdict: "approve" }) },
]) {
  test(`wait refuses uncertain or invalid acknowledgement: ${JSON.stringify(override)}`, async (t) => {
    const { api, ctx, wait } = waitFixture(t);
    api.execResult = { code: 0, stdout: JSON.stringify({ accepted: true, invocation_id: "invocation-123", outcome: "waiting" }), ...override };
    await assert.rejects(() => wait({ until: "2099-01-01T00:00:00Z", next: "Resume." }), /unknown.*Inspect/s);
    assert.equal(await api.fire("tool_call", {}, ctx), undefined);
  });
}

test("uncertain wait with a published artifact still blocks tools", async (t) => {
  const { api, ctx, env, wait } = waitFixture(t);
  api.execHandler = async () => {
    writeFileSync(env.KONTORA_RESULT_FILE, JSON.stringify({ outcome: "waiting", summary: "Waiting for timer.", next_step: "Resume.", wait: { kind: "timer", until: "2099-01-01T00:00:00Z" } }));
    return { code: 0, killed: true, stdout: "" };
  };
  await assert.rejects(() => wait({ until: "2099-01-01T00:00:00Z", next: "Resume." }), /unknown/);
  assert.equal((await api.fire("tool_call", {}, ctx)).block, true);
});

test("aborted wait does not execute", async (t) => {
  const { api, wait } = waitFixture(t);
  const controller = new AbortController();
  controller.abort();
  await assert.rejects(() => wait({ until: "2099-01-01T00:00:00Z", next: "Resume." }, controller.signal), /cancelled/);
  assert.equal(api.execCalls.length, 0);
});

for (const key of ["KONTORA_WAKE_MAX", "KONTORA_CHECK_TIMEOUT", "KONTORA_WORKFLOW_EXECUTION_ID", "KONTORA_NODE_VISIT_ID", "KONTORA_DEFINITION_FINGERPRINT"]) {
  test(`wait requires captured capability: ${key}`, (t) => {
    assert.throws(() => waitFixture(t, { [key]: "" }), new RegExp(key));
  });
}

for (const version of ["1", "2"]) {
  test(`wait not registered for v${version}`, (t) => {
    const { api } = resultFixture(t, DISABLED_SOURCE, { KONTORA_RESULT_VERSION: version, KONTORA_RESULT_VERDICTS: "[]" });
    assert.equal(api.tools.kontora_wait, undefined);
  });
}

test("unsupported result context version errors", (t) => {
  const { env } = resultFixture(t);
  assert.throws(() => loadExtension(DISABLED_SOURCE, undefined, { ...env, KONTORA_RESULT_VERSION: "5" }), /version/i);
});

test("supervisor results refuse an automation subject", (t) => {
  const env = automationResultEnv(t);
  assert.throws(() => loadExtension(DISABLED_SOURCE, undefined, { ...env, KONTORA_RESULT_VERSION: "4" }), /epic ticket invocation/);
});

const supervisorEvidence = { head: "a".repeat(40), verification: "go test passed", children: [{ id: "kon-c1", commit: "b".repeat(40) }] };
for (const [name, params, error] of [
  ["yield question", { outcome: "yield", summary: "Asked.", next_step: "Apply the answer.", question: { text: "Keep it?", recommendation: "Yes." } }],
  ["yield children", { outcome: "yield", summary: "Started.", next_step: "Integrate.", children: ["kon-c1"] }],
  ["complete evidence", { outcome: "complete", summary: "Done.", evidence: supervisorEvidence }],
  ["blocked", { outcome: "blocked", summary: "Stuck.", next_step: "Grant access." }],
  ["yield without next_step", { outcome: "yield", summary: "Asked.", children: ["kon-c1"] }, /Yield results require a nonblank next_step/],
  ["waiting", { outcome: "waiting", summary: "Waiting.", next_step: "Later." }, /yield, complete or blocked/],
]) {
  test(`supervisor result: ${name}`, async (t) => {
    const { api, env, submit } = resultFixture(t, DISABLED_SOURCE, { KONTORA_RESULT_VERSION: "4" });
    const tool = api.tools.kontora_result;
    assert.deepEqual(tool.parameters.properties.outcome.enum, ["yield", "complete", "blocked"]);
    assert.match(tool.description, /yield parks the epic/);
    if (error) {
      await assert.rejects(() => submit(params), error);
      assert.equal(api.execCalls.length, 0);
      return;
    }
    api.execHandler = async (_command, args) => {
      assert.deepEqual(JSON.parse(readFileSync(args[2], "utf8")), params);
      return { code: 0, stdout: JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID, outcome: params.outcome }) };
    };
    const result = await submit(params);
    assert.match(result.content[0].text, new RegExp("accepted: " + params.outcome));
  });
}

test("supervisor fields are refused outside a supervisor turn", async (t) => {
  const { api, submit } = resultFixture(t, DISABLED_SOURCE);
  await assert.rejects(() => submit({ outcome: "complete", summary: "Done.", evidence: supervisorEvidence }), /only valid in an epic supervisor turn/);
  assert.equal(api.execCalls.length, 0);
});

for (const outcome of ["complete", "blocked"]) {
  test(`result ${outcome} uses a private temporary literal payload and JSON acknowledgement`, async (t) => {
    const { api, ctx, env, submit } = resultFixture(t, DISABLED_SOURCE);
    const signal = new AbortController().signal;
    const payload = {
      outcome,
      summary: "  `touch sentinel` $(touch sentinel) 'single' \"double\" \\ $HOME\nUnicode: 雪😀\n",
      next_step: "Provide the missing resource.\n",
    };
    let inputFile;
    api.execHandler = async (command, args, options) => {
      assert.equal(command, "kontora");
      assert.equal(args[0], "result");
      assert.equal(args[1], "--input-file");
      assert.equal(args[3], env.KONTORA_RESULT_TICKET);
      assert.equal(args.length, 4);
      inputFile = args[2];
      assert.ok(path.isAbsolute(inputFile));
      assert.notEqual(inputFile, env.KONTORA_RESULT_FILE);
      assert.equal(statSync(inputFile).mode & 0o777, 0o600);
      assert.equal(statSync(path.dirname(inputFile)).mode & 0o777, 0o700);
      assert.deepEqual(JSON.parse(readFileSync(inputFile, "utf8")), payload);
      assert.deepEqual(options, { cwd: ctx.cwd, signal, timeout: 30_000, maxBuffer: 32768 });
      return { code: 0, killed: false, stdout: JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID, outcome }) + "\n" };
    };
    const result = await submit({ ...payload, invocation_id: "wrong", ticket: "wrong", stage: "wrong", version: 99 }, signal);
    assert.equal(result.isError, undefined);
    assert.equal(result.terminate, undefined);
    assert.match(result.content[0].text, /accepted/);
    assert.equal(existsSync(path.dirname(inputFile)), false);
    assert.equal(ctx.shutdownCalled(), 0, "report must not shut down the agent");
    await api.fire("agent_settled", {}, ctx);
    assert.equal(ctx.shutdownCalled(), 1, "normal settlement still shuts down");
  });
}

for (const [name, params] of [
  ["missing params", undefined],
  ["v1 verdict", { outcome: "complete", summary: "Done", verdict: "approve" }],
  ["invalid outcome", { outcome: "done", summary: "Done" }],
  ["empty summary", { outcome: "complete", summary: "" }],
  ["blank summary", { outcome: "complete", summary: " \n\t" }],
  ["non-string summary", { outcome: "complete", summary: 42 }],
  ["missing next step", { outcome: "blocked", summary: "Blocked" }],
  ["blank next step", { outcome: "blocked", summary: "Blocked", next_step: " \n" }],
  ["non-string next step", { outcome: "complete", summary: "Done", next_step: 42 }],
  ["NUL summary", { outcome: "complete", summary: "a\0b" }],
  ["NUL next step", { outcome: "blocked", summary: "Blocked", next_step: "a\0b" }],
  ["oversized UTF-8", { outcome: "complete", summary: "😀".repeat(8192) }],
  ["oversized escaped JSON", { outcome: "complete", summary: "\n".repeat(16384) }],
]) {
  test(`result rejects ${name} without execution`, async (t) => {
    const { api, ctx } = resultFixture(t);
    await assert.rejects(() => api.tools.kontora_result.execute("call", params, undefined, undefined, ctx));
    assert.equal(api.execCalls.length, 0);
  });
}

test("result byte limit includes the JSON envelope", async (t) => {
  const { api, submit } = resultFixture(t);
  const overhead = Buffer.byteLength(JSON.stringify({ outcome: "complete", summary: "" }));
  await submit({ outcome: "complete", summary: "a".repeat(32768 - overhead) });
  await assert.rejects(() => submit({ outcome: "complete", summary: "a".repeat(32769 - overhead) }), /32,768/);
  assert.equal(api.execCalls.length, 1);
});

for (const [name, override] of [
  ["nonzero", { code: 7 }],
  ["killed", { killed: true }],
  ["truncated", { truncated: true }],
  ["missing acknowledgement", { stdout: "" }],
  ["malformed JSON", { stdout: "not JSON" }],
  ["non-JSON preamble", { stdout: 'accepted\n{"accepted":true}' }],
  ["null acknowledgement", { stdout: "null" }],
  ["not accepted", { stdout: JSON.stringify({ accepted: false, invocation_id: "invocation-123", outcome: "complete" }) }],
  ["string accepted", { stdout: JSON.stringify({ accepted: "true", invocation_id: "invocation-123", outcome: "complete" }) }],
  ["wrong invocation", { stdout: JSON.stringify({ accepted: true, invocation_id: "old", outcome: "complete" }) }],
  ["wrong outcome", { stdout: JSON.stringify({ accepted: true, invocation_id: "invocation-123", outcome: "blocked" }) }],
  ["execution throws", null],
]) {
  test(`result ${name}: error, no retry, temp cleanup, checkpoints remain enabled`, async (t) => {
    const { api, ctx, env, submit, checkpoint } = resultFixture(t);
    let inputFile;
    api.execHandler = async (_command, args) => {
      inputFile = args[2];
      assert.equal(existsSync(inputFile), true);
      if (override === null) throw new Error("spawn kontora ENOENT");
      return { ...api.execResult, stderr: "result rejected: invalid invocation", ...override };
    };
    await assert.rejects(submit, (error) => {
      assert.match(error.message, /outcome may be unknown.*do not retry automatically/i);
      assert.ok(error.message.includes(JSON.stringify(env.KONTORA_RESULT_FILE)));
      if (override === null) assert.match(error.message, /spawn kontora ENOENT/);
      else {
        const result = { ...api.execResult, ...override };
        assert.ok(error.message.includes(`Exit status=${result.code}, killed=${!!result.killed}, truncated=${!!result.truncated}`));
        assert.match(error.message, /result rejected: invalid invocation/);
      }
      return true;
    });
    assert.equal(api.execCalls.length, 1);
    assert.equal(existsSync(path.dirname(inputFile)), false);
    assert.equal(ctx.shutdownCalled(), 0);
    await checkpoint();
    await api.fire("turn_end", {}, ctx);
    ctx.compactCalls()[0].onComplete({});
    assert.equal(api.messages.length, 1);
  });
}

test("result rejects pre-execution cancellation", async (t) => {
  const { api, submit } = resultFixture(t);
  const controller = new AbortController();
  controller.abort();
  await assert.rejects(() => submit(undefined, controller.signal), /cancelled.*not submitted/i);
  assert.equal(api.execCalls.length, 0);
});

test("result in-flight cancellation cleans temp and never retries", async (t) => {
  const { api, submit } = resultFixture(t);
  const controller = new AbortController();
  let inputFile;
  api.execHandler = async (_command, args, options) => {
    inputFile = args[2];
    assert.equal(options.signal, controller.signal);
    controller.abort();
    return { code: 0, killed: true, stdout: api.execResult.stdout };
  };
  await assert.rejects(() => submit(undefined, controller.signal), /outcome may be unknown/i);
  assert.equal(api.execCalls.length, 1);
  assert.equal(existsSync(path.dirname(inputFile)), false);
});

for (const transport of ["tool complete", "tool blocked", "result file"]) {
  for (const timing of ["before checkpoint", "pending checkpoint", "compaction complete", "compaction error", "queued followup"]) {
    test(`terminal ${transport} clears checkpoint state and stale context: ${timing}`, async (t) => {
      const { api, ctx, env, submit, checkpoint } = resultFixture(t);
      if (timing !== "before checkpoint") await checkpoint();
      if (["compaction complete", "compaction error", "queued followup"].includes(timing)) {
        await api.fire("turn_end", {}, ctx);
      }
      if (timing === "queued followup") ctx.compactCalls()[0].onComplete({});
      if (transport.startsWith("tool")) {
        const outcome = transport.endsWith("blocked") ? "blocked" : "complete";
        api.execResult.stdout = JSON.stringify({ accepted: true, invocation_id: env.KONTORA_INVOCATION_ID, outcome });
        await submit({ outcome, summary: "Final stage result", ...(outcome === "blocked" ? { next_step: "Provide access" } : {}) });
      } else writeFileSync(env.KONTORA_RESULT_FILE, "{}");
      if (timing === "before checkpoint") {
        assert.match((await checkpoint()).content[0].text, /suppressed/);
        assert.equal(api.entries.length, 0);
      }
      await api.fire("turn_end", {}, ctx);
      if (timing === "pending checkpoint" || timing === "before checkpoint") {
        assert.equal(ctx.compactCalls().length, 0);
      }
      if (timing === "compaction complete") ctx.compactCalls()[0].onComplete({});
      if (timing === "compaction error") ctx.compactCalls()[0].onError(new Error("provider timeout"));
      if (timing !== "queued followup") assert.equal(api.messages.length, 0);
      const ordinary = { role: "user", content: "original request" };
      const terminal = { role: "toolResult", toolName: "kontora_result", content: "accepted" };
      const messages = [ordinary, ...api.messages.map(({ msg }) => ({ role: "custom", ...msg })), terminal];
      const filtered = await api.fire("context", { messages }, ctx);
      assert.deepEqual(filtered.messages, [ordinary, terminal], "filtering removes stale instructions, not the queued SDK request");
      assert.equal(messages.length, timing === "queued followup" ? 3 : 2, "do not mutate persisted context");
      assert.equal(ctx.shutdownCalled(), 0);
      await api.fire("agent_settled", {}, ctx);
      assert.equal(ctx.shutdownCalled(), 1, "terminal checkpoint state must not hold shutdown open");
      await api.fire("agent_start", {}, ctx);
      assert.match((await checkpoint()).content[0].text, /suppressed/);
    });
  }
}

for (const callback of ["onComplete", "onError"]) {
  for (const transport of ["tool", "file"]) {
    test(`terminal ${transport} after settlement finishes deferred shutdown: ${callback}`, async (t) => {
      const { api, ctx, env, submit, checkpoint } = resultFixture(t);
      await checkpoint();
      await api.fire("turn_end", {}, ctx);
      await api.fire("agent_settled", {}, ctx);
      assert.equal(ctx.shutdownCalled(), 0);
      if (transport === "tool") await submit();
      else writeFileSync(env.KONTORA_RESULT_FILE, "{}");
      const options = ctx.compactCalls()[0];
      options[callback](new Error("compaction failed"));
      options.onComplete({});
      options.onError(new Error("duplicate callback"));
      assert.equal(ctx.shutdownCalled(), 1);
      assert.equal(api.messages.length, 0);
    });
  }

  for (const terminal of [false, true]) {
    test(`busy ${callback} holds continuation outside Pi until settlement: terminal=${terminal}`, async (t) => {
      const { api, ctx, env, checkpoint } = resultFixture(t);
      let idle = false;
      ctx.isIdle = () => idle;
      await checkpoint();
      await api.fire("turn_end", {}, ctx);
      ctx.compactCalls()[0][callback](new Error("compaction failed"));
      assert.equal(api.messages.length, 0, "do not queue a model turn while busy");
      if (terminal) writeFileSync(env.KONTORA_RESULT_FILE, "{}");
      idle = true;
      await api.fire("agent_settled", {}, ctx);
      assert.equal(api.messages.length, terminal ? 0 : 1);
      assert.equal(ctx.shutdownCalled(), terminal ? 1 : 0);
      if (!terminal) {
        await api.fire("agent_start", {}, ctx);
        await api.fire("agent_settled", {}, ctx);
        assert.equal(ctx.shutdownCalled(), 1);
      }
    });
  }
}

for (const [checkpointMode, source] of [["enabled", ENABLED_SOURCE], ["disabled", DISABLED_SOURCE]]) {
  for (const terminal of ["none", "file", "accepted tool"]) {
    test(`final-turn abort: checkpoints ${checkpointMode}, terminal=${terminal}`, { timeout: 1000 }, async (t) => {
      const { api, ctx, env, submit } = resultFixture(t, source);
      await api.fire("turn_start", {}, ctx);
      if (terminal === "file") writeFileSync(env.KONTORA_RESULT_FILE, "{}");
      if (terminal === "accepted tool") await submit();
      const publishing = { role: "assistant", stopReason: "toolUse", content: [{ type: "toolCall", name: "kontora_result" }] };
      await api.fire("turn_end", { message: publishing }, ctx);
      assert.equal(ctx.abortCalled(), 0, "the publishing tool must still receive its final response");
      let expectedAborts = 0;
      for (const message of [
        { role: "user", content: "Request" },
        { role: "toolResult", content: [] },
        { role: "assistant", stopReason: "toolUse", content: [{ type: "toolCall", name: "probe_tool" }] },
        { role: "assistant", stopReason: "stop", content: [{ type: "toolCall", name: "probe_tool" }] },
        { role: "assistant", stopReason: "error", content: [] },
        { role: "assistant", stopReason: "length", content: [] },
        { role: "assistant", stopReason: "aborted", content: [] },
        { role: "assistant", stopReason: "stop", content: [{ type: "text", text: "Done." }] },
      ]) {
        await api.fire("turn_start", {}, ctx);
        await api.fire("turn_end", { message }, ctx);
        if (terminal !== "none" && message.role === "assistant") expectedAborts++;
        assert.equal(ctx.abortCalled(), expectedAborts, "every post-publication response must cancel queues");
      }
      assert.equal(publishing.stopReason, "toolUse", "do not rewrite the publishing turn");
      assert.equal(ctx.shutdownCalled(), 0, "shutdown still waits for settlement");
      await api.fire("agent_settled", {}, ctx);
      assert.equal(ctx.shutdownCalled(), 1);
    });
  }
}

for (const toolName of ["bash", "kontora_result", "kontora_summary", "probe_tool"]) {
  test(`terminal publication blocks further ${toolName} execution`, async (t) => {
    const { api, ctx, env } = resultFixture(t);
    assert.equal(await api.fire("tool_call", { toolName }, ctx), undefined);
    writeFileSync(env.KONTORA_RESULT_FILE, "{}");
    const decision = await api.fire("tool_call", { toolName }, ctx);
    assert.equal(decision.block, true);
    assert.equal(decision.terminate, true);
    assert.match(decision.reason, /terminal Kontora result/);
  });
}

test("accepted result without an artifact still invalidates both late compaction callbacks", async (t) => {
  const { api, ctx, submit, checkpoint } = resultFixture(t);
  await checkpoint();
  await api.fire("turn_end", {}, ctx);
  await submit();
  const entryCount = api.entries.length;
  ctx.compactCalls()[0].onComplete({});
  ctx.compactCalls()[0].onError(new Error("Already compacted"));
  assert.equal(api.entries.length, entryCount);
  assert.equal(api.messages.length, 0);
});

test("publication suppresses callbacks while result execution is still awaiting acknowledgement", async (t) => {
  const { api, ctx, env, submit, checkpoint } = resultFixture(t);
  await checkpoint();
  await api.fire("turn_end", {}, ctx);
  api.execHandler = async () => {
    writeFileSync(env.KONTORA_RESULT_FILE, "{}");
    ctx.compactCalls()[0].onError(new Error("provider timeout"));
    assert.equal(api.messages.length, 0);
    assert.equal(ctx.shutdownCalled(), 0);
    // Publication succeeded but the acknowledgement was lost. Presence, not
    // just a successful tool return, must stop continuation.
    return { code: 1, killed: false, stdout: "" };
  };
  await assert.rejects(submit, /outcome may be unknown/i);
  assert.match((await checkpoint()).content[0].text, /suppressed/);
  assert.equal(api.messages.length, 0);
});

test("terminal result presence is latched even if the artifact is later retired", async (t) => {
  const { api, ctx, env, checkpoint } = resultFixture(t);
  writeFileSync(env.KONTORA_RESULT_FILE, "{}");
  assert.match((await checkpoint()).content[0].text, /suppressed/);
  rmSync(env.KONTORA_RESULT_FILE);
  await api.fire("agent_start", {}, ctx);
  assert.match((await checkpoint()).content[0].text, /suppressed/);
  assert.equal(api.entries.length, 0);
});

test("unreported invocations preserve checkpoint messages in context", async (t) => {
  const { api, ctx, checkpoint } = resultFixture(t);
  await checkpoint();
  await api.fire("turn_end", {}, ctx);
  ctx.compactCalls()[0].onComplete({});
  const messages = api.messages.map(({ msg }) => msg);
  assert.equal(await api.fire("context", { messages }, ctx), undefined);
});

// ─── Tests: disabled extension ──────────────────────────────────────────────

test("disabled extension registers no checkpoint tool", () => {
  const api = loadExtension(DISABLED_SOURCE);
  assert.equal(api.tools["kontora_phase_complete"], undefined);
  assert.ok(api.handlers["agent_settled"], "should register agent_settled");
});

// ─── Tests: enabled extension ───────────────────────────────────────────────

test("enabled extension registers checkpoint tool", () => {
  const api = loadExtension(ENABLED_SOURCE);
  assert.ok(api.tools["kontora_phase_complete"], "should register tool");
  assert.ok(api.handlers["agent_settled"], "should register agent_settled");
  assert.ok(api.handlers["turn_end"], "should register turn_end");
  assert.ok(api.handlers["session_start"], "should register session_start");
  assert.ok(
    api.handlers["session_shutdown"],
    "should register session_shutdown"
  );
});

test("invalid checkpoint call is rejected", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({ contextUsage: { tokens: 200000 } });
  const tool = api.tools["kontora_phase_complete"];
  const result = await tool.execute(
    "tc1",
    { completed_phase: "", next_phase: "Phase 2" },
    undefined,
    undefined,
    ctx
  );

  assert.equal(result.isError, true);
  assert.equal(api.entries.length, 0);
  assert.equal(ctx.compactCalls().length, 0);
});

test("duplicate checkpoint call is rejected", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({ contextUsage: { tokens: 200000 } });

  // Fire session_start to init state
  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  const result1 = await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);

  assert.ok(
    result1.content[0].text.includes("Compaction will start"),
    "first call should request compaction"
  );

  const result2 = await tool.execute("tc2", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);

  assert.ok(
    result2.content[0].text.includes("already checkpointed"),
    "duplicate should be rejected"
  );
});

test("pending checkpoint blocks second tool call", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({ contextUsage: { tokens: 200000 } });
  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);

  const result = await tool.execute("tc2", {
    completed_phase: "Phase 2",
    next_phase: "Phase 3",
  }, undefined, undefined, ctx);

  assert.ok(
    result.content[0].text.includes("already pending"),
    "should reject while pending"
  );
});

test("unknown context usage skips compaction", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({ contextUsage: undefined });
  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  const result = await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);

  assert.ok(
    result.content[0].text.includes("unknown"),
    "should mention unknown context"
  );
  assert.equal(api.entries.length, 1);
  assert.equal(api.entries[0].data.outcome, "skipped");
});

test("below-threshold usage skips compaction", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  // Threshold in the enabled source is 150000
  const ctx = createFakeContext({
    contextUsage: { tokens: 100000, contextWindow: 200000, percent: 50 },
  });
  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  const result = await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);

  assert.ok(
    result.content[0].text.includes("within threshold"),
    "should indicate within threshold"
  );
  assert.equal(api.entries[0].data.outcome, "skipped");
});

test("above-threshold triggers single-flight compaction at turn_end", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({
    contextUsage: { tokens: 200000, contextWindow: 200000, percent: 100 },
  });
  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);

  assert.equal(api.entries[0].data.outcome, "requested");
  assert.equal(api.entries[0].data.context_tokens, 200000);

  // Fire turn_end to consume the pending checkpoint
  await api.fire("turn_end", {}, ctx);

  assert.equal(ctx.compactCalls().length, 1, "should call compact once");

  // Fire turn_end again — should NOT start another compaction
  await api.fire("turn_end", {}, ctx);
  assert.equal(
    ctx.compactCalls().length,
    1,
    "second turn_end should not start another compaction"
  );
});

test("completion callback enqueues one continuation", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({
    contextUsage: { tokens: 200000, contextWindow: 200000, percent: 100 },
  });
  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);
  await api.fire("turn_end", {}, ctx);

  const opts = ctx.compactCalls()[0];
  assert.ok(opts.onComplete, "should have onComplete callback");

  opts.onComplete({
    usage: { input: 30000, output: 900, cacheRead: 0, cacheWrite: 0 },
    estimatedTokensAfter: 38000,
  });

  assert.equal(api.messages.length, 1, "should send one continuation");
  assert.ok(
    api.messages[0].msg.content.includes("Continue with Phase 2"),
    "continuation should reference next phase"
  );
  assert.equal(
    api.messages[0].msg.customType,
    "kontora-continuation"
  );
  assert.equal(api.messages[0].opts.triggerTurn, true);
  assert.equal(api.messages[0].opts.deliverAs, "followUp");
  const compacted = api.entries.find(
    (entry) => entry.data && entry.data.outcome === "compacted"
  );
  assert.deepEqual(compacted.data.compaction_usage, {
    input: 30000,
    output: 900,
    cacheRead: 0,
    cacheWrite: 0,
  });
  assert.equal(compacted.data.estimated_post_compaction_tokens, 38000);
  assert.equal(compacted.data.context_tokens, 200000);

  // Second callback should not enqueue another continuation
  opts.onComplete({});
  assert.equal(api.messages.length, 1, "should not send duplicate continuation");
});

test("failure callback enqueues one continuation", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({
    contextUsage: { tokens: 200000, contextWindow: 200000, percent: 100 },
  });
  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);
  await api.fire("turn_end", {}, ctx);

  const opts = ctx.compactCalls()[0];
  opts.onError(new Error("provider timeout"));

  assert.equal(api.messages.length, 1, "should send one continuation on error");
  // Should record a "failed" entry
  const failedEntries = api.entries.filter(
    (e) => e.data && e.data.outcome === "failed"
  );
  assert.equal(failedEntries.length, 1, "should record failed outcome");
});

test("agent_settled does not shut down during compaction", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({
    contextUsage: { tokens: 200000, contextWindow: 200000, percent: 100 },
  });
  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);
  await api.fire("turn_end", {}, ctx);

  // Compaction is in flight — agent_settled should NOT shut down
  await api.fire("agent_settled", {}, ctx);
  assert.equal(ctx.shutdownCalled(), 0, "should not shut down during compaction");
});

test("final settlement shuts down", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext();
  await api.fire("session_start", { reason: "startup" }, ctx);

  // No checkpoint, no compaction — settlement should trigger shutdown.
  await api.fire("agent_settled", {}, ctx);
  assert.equal(ctx.shutdownCalled(), 1, "should shut down on final settlement");
});

test("branch reconstruction rejects consumed checkpoint", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({
    branch: [
      {
        type: "custom",
        customType: "kontora-phase-checkpoint",
        data: { completed_phase: "Phase 1", outcome: "compacted" },
      },
    ],
    contextUsage: { tokens: 200000, contextWindow: 200000, percent: 100 },
  });

  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  const result = await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);

  assert.ok(
    result.content[0].text.includes("already checkpointed"),
    "should reject consumed checkpoint from branch"
  );
});

test("shutdown invalidates late callbacks", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({
    contextUsage: { tokens: 200000, contextWindow: 200000, percent: 100 },
  });
  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);
  await api.fire("turn_end", {}, ctx);

  const opts = ctx.compactCalls()[0];

  // Simulate session shutdown before the callback fires
  await api.fire("session_shutdown", {}, ctx);

  // Now fire the callback — it should be discarded
  opts.onComplete({});
  assert.equal(
    api.messages.length,
    0,
    "late callback should not enqueue continuation after shutdown"
  );
});

test("already-compacted error continues once", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({
    contextUsage: { tokens: 200000, contextWindow: 200000, percent: 100 },
  });
  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);
  await api.fire("turn_end", {}, ctx);

  const opts = ctx.compactCalls()[0];
  opts.onError(new Error("Already compacted"));

  assert.equal(api.messages.length, 1, "should enqueue continuation");
  const compactedEntries = api.entries.filter(
    (e) => e.data && e.data.outcome === "compacted"
  );
  assert.equal(
    compactedEntries.length,
    1,
    "already-compacted should record compacted, not failed"
  );
});

test("continuation-pending state remains non-terminal until agent_start", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({
    contextUsage: { tokens: 200000, contextWindow: 200000, percent: 100 },
  });
  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);
  await api.fire("turn_end", {}, ctx);

  const opts = ctx.compactCalls()[0];
  opts.onComplete({});

  // Continuation has been queued but agent_start hasn't fired yet
  assert.equal(api.messages.length, 1);

  // agent_settled fires before agent_start — should NOT shut down
  await api.fire("agent_settled", {}, ctx);
  assert.equal(
    ctx.shutdownCalled(),
    0,
    "should not shut down while continuation is pending"
  );

  // agent_start fires — clears continuation pending
  await api.fire("agent_start", {}, ctx);

  // Now agent_settled should shut down
  await api.fire("agent_settled", {}, ctx);
  assert.equal(ctx.shutdownCalled(), 1, "should shut down after agent_start");
});

test("disabled extension still shuts down on agent_settled", async () => {
  const api = loadExtension(DISABLED_SOURCE);
  const ctx = createFakeContext();
  await api.fire("session_start", { reason: "startup" }, ctx);

  await api.fire("agent_settled", {}, ctx);
  assert.equal(ctx.shutdownCalled(), 1, "disabled ext should shut down");
});

test("compaction in flight blocks second checkpoint from starting", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({
    contextUsage: { tokens: 200000, contextWindow: 200000, percent: 100 },
  });
  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);
  await api.fire("turn_end", {}, ctx);

  // Compaction is in flight — try another checkpoint
  const result = await tool.execute("tc2", {
    completed_phase: "Phase 2",
    next_phase: "Phase 3",
  }, undefined, undefined, ctx);

  assert.ok(
    result.content[0].text.includes("already in flight"),
    "should reject while compaction in flight"
  );
});

test("null tokens in context usage skips compaction", async () => {
  const api = loadExtension(ENABLED_SOURCE);
  const ctx = createFakeContext({
    contextUsage: { tokens: null, contextWindow: 200000, percent: null },
  });
  await api.fire("session_start", { reason: "startup" }, ctx);

  const tool = api.tools["kontora_phase_complete"];
  const result = await tool.execute("tc1", {
    completed_phase: "Phase 1",
    next_phase: "Phase 2",
  }, undefined, undefined, ctx);

  assert.ok(
    result.content[0].text.includes("unknown"),
    "null tokens should be treated as unknown"
  );
  assert.equal(api.entries[0].data.outcome, "skipped");
});

// ─── Tests: waiting marker ──────────────────────────────────────────────────
//
// These render their own source against a real temp path and assert on the file
// the extension writes, which is what the daemon's poller reads.

function withMarker(t, body) {
  const dir = mkdtempSync(path.join(tmpdir(), "kontora-wait-"));
  const marker = path.join(dir, "implement.waiting.json");
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const api = loadExtension(renderLocally(0, false, marker));
  return body(api, marker);
}

function readMarker(marker) {
  return JSON.parse(readFileSync(marker, "utf8"));
}

function start(toolName, toolCallId, args) {
  return { toolName, toolCallId, args };
}

function end(toolName, toolCallId) {
  return { toolName, toolCallId };
}

test("no marker path leaves the question handlers unregistered", () => {
  const api = loadExtension(DISABLED_SOURCE);
  assert.equal(api.handlers["tool_execution_start"], undefined);
  assert.equal(api.handlers["tool_execution_end"], undefined);
});

test("ask_user_question writes a marker describing the call", async (t) => {
  await withMarker(t, async (api, marker) => {
    await api.fire(
      "tool_execution_start",
      start("ask_user_question", "call-1", {
        questions: [{ question: "Which database?", header: "DB" }],
      })
    );

    const m = readMarker(marker);
    assert.equal(m.tool, "ask_user_question");
    assert.equal(m.tool_call_id, "call-1");
    assert.equal(m.question, "Which database?");
    assert.match(m.started_at, /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}/);
  });
});

test("the example question tool writes a marker too", async (t) => {
  await withMarker(t, async (api, marker) => {
    await api.fire(
      "tool_execution_start",
      start("question", "call-q", { question: "Ship it?", options: [] })
    );

    const m = readMarker(marker);
    assert.equal(m.tool, "question");
    assert.equal(m.tool_call_id, "call-q");
    assert.equal(m.question, "Ship it?");
  });
});

test("an unrelated tool writes no marker", async (t) => {
  await withMarker(t, async (api, marker) => {
    await api.fire("tool_execution_start", start("bash", "call-b", { cmd: "ls" }));
    assert.equal(existsSync(marker), false);
  });
});

test("an unrelated tool leaves an open question's marker alone", async (t) => {
  await withMarker(t, async (api, marker) => {
    await api.fire(
      "tool_execution_start",
      start("ask_user_question", "call-1", { questions: [{ question: "Q1" }] })
    );
    await api.fire("tool_execution_start", start("bash", "call-b", {}));
    await api.fire("tool_execution_end", end("bash", "call-b"));

    assert.equal(readMarker(marker).tool_call_id, "call-1");
  });
});

test("the marker is gone once the question returns", async (t) => {
  await withMarker(t, async (api, marker) => {
    await api.fire(
      "tool_execution_start",
      start("ask_user_question", "call-1", { questions: [{ question: "Q1" }] })
    );
    assert.equal(existsSync(marker), true);

    await api.fire("tool_execution_end", end("ask_user_question", "call-1"));
    assert.equal(existsSync(marker), false);
  });
});

test("overlapping questions: the marker follows the newest, then the one left open", async (t) => {
  await withMarker(t, async (api, marker) => {
    await api.fire(
      "tool_execution_start",
      start("ask_user_question", "call-1", { questions: [{ question: "Q1" }] })
    );
    await api.fire(
      "tool_execution_start",
      start("ask_user_question", "call-2", { questions: [{ question: "Q2" }] })
    );
    assert.equal(readMarker(marker).tool_call_id, "call-2");
    assert.equal(readMarker(marker).question, "Q2");

    await api.fire("tool_execution_end", end("ask_user_question", "call-2"));
    assert.equal(existsSync(marker), true, "one call is still open");
    assert.equal(
      readMarker(marker).tool_call_id,
      "call-1",
      "the marker must describe the question still blocking, not the answered one"
    );
    assert.equal(readMarker(marker).question, "Q1");

    await api.fire("tool_execution_end", end("ask_user_question", "call-1"));
    assert.equal(existsSync(marker), false);
  });
});

test("answering the oldest question first leaves the newest on the marker", async (t) => {
  await withMarker(t, async (api, marker) => {
    await api.fire(
      "tool_execution_start",
      start("ask_user_question", "call-1", { questions: [{ question: "Q1" }] })
    );
    await api.fire(
      "tool_execution_start",
      start("ask_user_question", "call-2", { questions: [{ question: "Q2" }] })
    );
    await api.fire("tool_execution_end", end("ask_user_question", "call-1"));

    assert.equal(readMarker(marker).tool_call_id, "call-2");
    assert.equal(readMarker(marker).question, "Q2");
  });
});

test("timing counts overlapping questions once and keeps completed waits between polls", async (t) => {
  await withMarker(t, async (api, marker) => {
    let now = Date.parse("2026-01-01T10:00:00Z");
    t.mock.method(Date, "now", () => now);
    await api.fire("tool_execution_start", start("question", "a", {}));
    now += 100;
    await api.fire("tool_execution_start", start("ask_user_question", "b", {}));
    await api.fire("tool_execution_end", end("question", "a"));
    assert.equal(readMarker(marker).waiting_since, "2026-01-01T10:00:00.000Z");
    now += 200;
    await api.fire("tool_execution_end", end("ask_user_question", "b"));
    now += 500;
    await api.fire("tool_execution_start", start("question", "c", {}));
    assert.equal(readMarker(marker).waiting_ms, 300);
    assert.equal(readMarker(marker).waiting_since, "2026-01-01T10:00:00.800Z");
    now += 100;
    await api.fire("tool_execution_end", end("question", "c"));
    assert.equal(existsSync(marker), false);
    assert.deepEqual(readMarker(marker + ".timing"), { waiting_ms: 400 });
  });
});

test("session_shutdown leaves an open question for the daemon to read", async (t) => {
  await withMarker(t, async (api, marker) => {
    await api.fire(
      "tool_execution_start",
      start("ask_user_question", "call-1", { questions: [{ question: "Q1" }] })
    );
    await api.fire("session_shutdown", {});
    assert.equal(readMarker(marker).question, "Q1");
  });
});

test("question text is collapsed to one line and cut to 200 bytes", async (t) => {
  await withMarker(t, async (api, marker) => {
    await api.fire(
      "tool_execution_start",
      start("ask_user_question", "call-1", {
        questions: [{ question: "  first line\n\n  second   line  " }],
      })
    );
    assert.equal(readMarker(marker).question, "first line second line");

    // A 4-byte character straddling the limit must not be split: 198 ASCII
    // bytes then an emoji leaves the cut mid-character.
    await api.fire(
      "tool_execution_start",
      start("ask_user_question", "call-2", {
        questions: [{ question: "a".repeat(198) + "\u{1F600}" + "tail" }],
      })
    );
    const q = readMarker(marker).question;
    assert.equal(Buffer.byteLength(q, "utf8"), 198);
    assert.equal(q, "a".repeat(198));
  });
});

test("an unreadable question shape falls back to the tool name alone", async (t) => {
  await withMarker(t, async (api, marker) => {
    await api.fire(
      "tool_execution_start",
      start("ask_user_question", "call-1", { unexpected: true })
    );
    const m = readMarker(marker);
    assert.equal(m.tool, "ask_user_question");
    assert.equal(m.question, "");
  });
});

test("the rename leaves no temp file behind", async (t) => {
  await withMarker(t, async (api, marker) => {
    await api.fire(
      "tool_execution_start",
      start("ask_user_question", "call-1", { questions: [{ question: "Q1" }] })
    );
    assert.deepEqual(readdirSync(path.dirname(marker)), [path.basename(marker)]);
  });
});
