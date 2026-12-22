// This source stays import-free so Node can run its state-machine tests without
// pi's loader aliases. Go replaces the three placeholders before writing it.
// Node builtins are reached through process.getBuiltinModule for the same
// reason: it needs no import and works under the tests' Function wrapper.

export default function (pi) {
  const THRESHOLD = __CHECKPOINT_THRESHOLD__;
  const ENABLED = __CHECKPOINT_ENABLED__;
  const TICKET_ID = process.env.KONTORA_TICKET_ID;
  const UNATTENDED = process.env.KONTORA_UNATTENDED === "1";
  const PLUGIN_TOOL_TOKEN = process.env.KONTORA_PLUGIN_TOOL_TOKEN;
  // Shell tools and nested agents must not inherit the invocation credential.
  delete process.env.KONTORA_PLUGIN_TOOL_TOKEN;
  // Capture the daemon's invocation, never identities supplied by the model.
  const RESULT_CONTEXT = {
    KONTORA_RESULT_VERSION: process.env.KONTORA_RESULT_VERSION,
    KONTORA_INVOCATION_ID: process.env.KONTORA_INVOCATION_ID,
    KONTORA_RESULT_TICKET: process.env.KONTORA_RESULT_TICKET,
    KONTORA_RESULT_STAGE: process.env.KONTORA_RESULT_STAGE,
    KONTORA_RESULT_FILE: process.env.KONTORA_RESULT_FILE,
    KONTORA_RESULT_AUTOMATION: process.env.KONTORA_RESULT_AUTOMATION,
    KONTORA_RESULT_RUN_NUMBER: process.env.KONTORA_RESULT_RUN_NUMBER,
    KONTORA_RESULT_VERDICTS: process.env.KONTORA_RESULT_VERDICTS,
    KONTORA_ALLOW_STAGE_FAILURE: process.env.KONTORA_ALLOW_STAGE_FAILURE,
    KONTORA_RESULT_ALLOW_OUTPUTS: process.env.KONTORA_RESULT_ALLOW_OUTPUTS,
    KONTORA_ARTIFACT_DIR: process.env.KONTORA_ARTIFACT_DIR,
    KONTORA_ARTIFACT_TITLE: process.env.KONTORA_ARTIFACT_TITLE,
    KONTORA_EXIT_CODE_COMPLETION: process.env.KONTORA_EXIT_CODE_COMPLETION,
    KONTORA_WORKFLOW_EXECUTION_ID: process.env.KONTORA_WORKFLOW_EXECUTION_ID,
    KONTORA_NODE_VISIT_ID: process.env.KONTORA_NODE_VISIT_ID,
    KONTORA_DEFINITION_FINGERPRINT: process.env.KONTORA_DEFINITION_FINGERPRINT,
    KONTORA_WAKE_MAX: process.env.KONTORA_WAKE_MAX,
    KONTORA_CHECK_TIMEOUT: process.env.KONTORA_CHECK_TIMEOUT,
  };
  const RESULT_ENABLED = Object.values(RESULT_CONTEXT).some((v) => v !== undefined && v !== "");
  const WAIT_RESULT = RESULT_CONTEXT.KONTORA_RESULT_VERSION === "3";
  const GRAPH_RESULT = RESULT_CONTEXT.KONTORA_RESULT_VERSION === "2" || WAIT_RESULT;
  const GRAPH_AGENT = GRAPH_RESULT && !RESULT_CONTEXT.KONTORA_RESULT_AUTOMATION &&
    RESULT_CONTEXT.KONTORA_RESULT_ALLOW_OUTPUTS === "1";
  const ARTIFACT = GRAPH_AGENT && !WAIT_RESULT && !!RESULT_CONTEXT.KONTORA_ARTIFACT_DIR;
  const pageInstructions = " A complete result requires exactly one outputs.documents entry from kontora artifact build (title, kind, path and sha256). Do not edit the checkout or publish externally.";
  const SUPERVISOR_RESULT = RESULT_CONTEXT.KONTORA_RESULT_VERSION === "4";
  const ALLOW_STAGE_FAILURE = RESULT_CONTEXT.KONTORA_ALLOW_STAGE_FAILURE === "1";
  const EXIT_CODE_COMPLETION = RESULT_CONTEXT.KONTORA_EXIT_CODE_COMPLETION === "1";
  let declaredVerdicts = [];
  if (RESULT_ENABLED) {
    var automationContext = !!(RESULT_CONTEXT.KONTORA_RESULT_AUTOMATION || RESULT_CONTEXT.KONTORA_RESULT_RUN_NUMBER);
    var required = ["KONTORA_RESULT_VERSION", "KONTORA_INVOCATION_ID", "KONTORA_RESULT_FILE"];
    if (automationContext) {
      if (RESULT_CONTEXT.KONTORA_RESULT_TICKET || RESULT_CONTEXT.KONTORA_RESULT_STAGE) {
        throw new Error("Result execution context cannot mix ticket and automation subjects.");
      }
      required.push("KONTORA_RESULT_AUTOMATION", "KONTORA_RESULT_RUN_NUMBER");
    } else {
      required.push("KONTORA_RESULT_TICKET", "KONTORA_RESULT_STAGE");
    }
    for (var key of required) {
      if (!RESULT_CONTEXT[key] || !RESULT_CONTEXT[key].trim()) {
        throw new Error("Missing result execution context: " + key);
      }
    }
    if (RESULT_CONTEXT.KONTORA_RESULT_VERSION !== "1" && !GRAPH_RESULT && !SUPERVISOR_RESULT) {
      throw new Error("Unsupported KONTORA_RESULT_VERSION.");
    }
    if (RESULT_CONTEXT.KONTORA_ARTIFACT_DIR && !ARTIFACT) throw new Error("Artifacts require a version 2 graph agent.");
    if (ARTIFACT !== !!RESULT_CONTEXT.KONTORA_ARTIFACT_TITLE) throw new Error("KONTORA_ARTIFACT_DIR and KONTORA_ARTIFACT_TITLE must be supplied together.");
    if (SUPERVISOR_RESULT && automationContext) {
      throw new Error("Supervisor results require an epic ticket invocation.");
    }
    if (WAIT_RESULT) {
      if (automationContext) throw new Error("Wait results require a graph ticket invocation.");
      required = ["KONTORA_WORKFLOW_EXECUTION_ID", "KONTORA_NODE_VISIT_ID", "KONTORA_DEFINITION_FINGERPRINT", "KONTORA_WAKE_MAX", "KONTORA_CHECK_TIMEOUT"];
      for (var key of required) {
        if (!RESULT_CONTEXT[key] || !RESULT_CONTEXT[key].trim()) throw new Error("Missing wait execution context: " + key);
      }
      if (!/^[1-9][0-9]*$/.test(RESULT_CONTEXT.KONTORA_WAKE_MAX)) throw new Error("Invalid KONTORA_WAKE_MAX.");
    } else if (RESULT_CONTEXT.KONTORA_WAKE_MAX || RESULT_CONTEXT.KONTORA_CHECK_TIMEOUT) {
      throw new Error("Wait capabilities require result version 3.");
    }
    if (GRAPH_RESULT) {
      try {
        declaredVerdicts = JSON.parse(RESULT_CONTEXT.KONTORA_RESULT_VERDICTS);
      } catch (_error) {
        throw new Error("KONTORA_RESULT_VERDICTS must be a JSON array of verdict strings.");
      }
      if (!Array.isArray(declaredVerdicts) || declaredVerdicts.some((verdict) =>
          typeof verdict !== "string" || !verdict.trim() || verdict.includes("\0") || !verdict.isWellFormed()) ||
          new Set(declaredVerdicts).size !== declaredVerdicts.length) {
        throw new Error("KONTORA_RESULT_VERDICTS must contain distinct nonblank verdict strings without NUL.");
      }
    }
    if (RESULT_CONTEXT.KONTORA_ALLOW_STAGE_FAILURE && (!ALLOW_STAGE_FAILURE || automationContext || SUPERVISOR_RESULT)) {
      throw new Error("KONTORA_ALLOW_STAGE_FAILURE requires 1 and a pipeline ticket invocation.");
    }
    if (RESULT_CONTEXT.KONTORA_EXIT_CODE_COMPLETION &&
        (!EXIT_CODE_COMPLETION || !GRAPH_RESULT || WAIT_RESULT || automationContext || declaredVerdicts.length)) {
      throw new Error("KONTORA_EXIT_CODE_COMPLETION requires a version 2 graph ticket invocation without verdicts.");
    }
    if (automationContext) {
      var runNumber = RESULT_CONTEXT.KONTORA_RESULT_RUN_NUMBER;
      if (!/^[1-9][0-9]*$/.test(runNumber) || BigInt(runNumber) > 18446744073709551615n) {
        throw new Error("Invalid automation result run number.");
      }
      var automationID = RESULT_CONTEXT.KONTORA_RESULT_AUTOMATION;
      if (automationID === "." || automationID === ".." || /[\s\x00-\x1f\x7f/\\*?\[\]]/u.test(automationID)) {
        throw new Error("Invalid automation result subject.");
      }
    }
  }
  const RESULT_SUBJECT = RESULT_CONTEXT.KONTORA_RESULT_AUTOMATION || RESULT_CONTEXT.KONTORA_RESULT_TICKET;
  const RESULT_KIND = RESULT_CONTEXT.KONTORA_RESULT_AUTOMATION ? "automation run" : "stage";
  // Where to publish the "blocked on a question" marker the daemon polls.
  // Empty for a run the daemon does not watch.
  const WAIT_MARKER = __WAIT_MARKER_PATH__;
  // The question only has to fit a board badge and one line of last_error.
  // Bytes, not characters, so Go and this file cut identically.
  const QUESTION_BYTES = 200;

  // Tool call id -> the marker entry for that question, for the calls still in
  // flight. A null prototype so a tool call id of "constructor" cannot read a
  // function where an entry is meant.
  let openQuestions = Object.create(null);
  let waitingSince = null;
  let waitingMs = 0;
  let shutdownRequested = false;
  let checkpointPending = false;
  let compactionInFlight = false;
  let continuationPending = false;
  let deferredContinuation = null;
  let generation = 0;
  let consumedCheckpoints = {};
  let pendingCheckpoint = null;
  let terminalReported = false;
  let terminalPublishing = false;
  let terminalAtTurnStart = false;

  function terminalResultPresent() {
    if (!terminalReported && RESULT_ENABLED) {
      var fs = nodeModule("node:fs");
      terminalReported = !!(fs && fs.existsSync(RESULT_CONTEXT.KONTORA_RESULT_FILE));
    }
    if (terminalReported) {
      checkpointPending = false;
      pendingCheckpoint = null;
      continuationPending = false;
      deferredContinuation = null;
    }
    return terminalReported;
  }

  // The final-turn abort cancels queued work. Filtering also removes stale
  // checkpoint text from the ordinary response after result publication.
  pi.on("context", function (event, _ctx) {
    if (!terminalResultPresent()) return;
    return {
      messages: event.messages.filter((m) => m.customType !== "kontora-continuation"),
    };
  });

  let unattendedInstructions =
    "Unattended run. Do not ask live questions or wait for replies. " +
    "Use recorded decisions and safe, reversible defaults within scope. Never assume approval or waive required checks. " +
    "Continue independent work and run all feasible checks. Record any limitations. ";
  if (SUPERVISOR_RESULT) {
    unattendedInstructions += "For a required decision, yield with a question and next_step.";
  } else {
    if (TICKET_ID && !RESULT_CONTEXT.KONTORA_RESULT_AUTOMATION) {
      unattendedInstructions += "If required work cannot continue, save the exact question and recommendation in a ticket note. ";
    }
    unattendedInstructions += RESULT_ENABLED
      ? "If required work remains blocked, use kontora_result with outcome blocked and the exact operator action in next_step."
      : "If required work remains blocked, follow the stage's failure instructions.";
  }

  if (UNATTENDED && !GRAPH_RESULT) {
    pi.on("before_agent_start", function (event) {
      return { systemPrompt: event.systemPrompt + "\n\n" + unattendedInstructions };
    });
  }

  pi.on("tool_call", function (event, _ctx) {
    if (terminalResultPresent()) {
      return { block: true, reason: "A terminal Kontora result was published; further tools are blocked.", terminate: true };
    }
    if (UNATTENDED && isQuestionTool(event.toolName)) {
      return { block: true, reason: unattendedInstructions };
    }
  });

  pi.on("turn_start", function () {
    terminalAtTurnStart = terminalResultPresent();
  });

  pi.on("turn_end", function (event, ctx) {
    if (ctx.mode !== "tui") return;
    var message = event.message;
    if (!message || message.role !== "assistant" || !terminalResultPresent()) return;
    if (!terminalAtTurnStart && message.content.some((part) => part.type === "toolCall")) return;
    // Keep the response after the publishing tool, then clear TUI queues even
    // when that response is truncated or attempts another tool call.
    // Awaiting idleness here would deadlock the active run.
    ctx.abort();
  });

  function continueWhenIdle(text, ctx) {
    if (terminalResultPresent()) {
      tryShutdown(ctx);
      return;
    }
    // ExtensionAPI has no queue-cancellation method. Do not put supervised
    // follow-ups in Pi's queue while the ordinary response can still report.
    if (RESULT_ENABLED && !ctx.isIdle()) {
      deferredContinuation = text;
      continuationPending = true;
      return;
    }
    deferredContinuation = null;
    continuationPending = true;
    pi.sendMessage(
      { customType: "kontora-continuation", content: text, display: false },
      { triggerTurn: true, deliverAs: "followUp" }
    );
  }

  // A call to one of these does not return until the human answers, and no pi
  // event says "a question is open", so the tool call is the only signal.
  function isQuestionTool(name) {
    return name === "ask_user_question" || name === "question";
  }

  function nodeModule(name) {
    try {
      return process.getBuiltinModule(name);
    } catch (e) {
      return null;
    }
  }

  // Cut to at most limit bytes without splitting a UTF-8 character: step back
  // off any continuation byte the cut landed on.
  function truncateBytes(s, limit) {
    var buf = Buffer.from(s, "utf8");
    if (buf.length <= limit) return s;
    var end = limit;
    while (end > 0 && (buf[end] & 0xc0) === 0x80) end--;
    return buf.toString("utf8", 0, end);
  }

  // ask_user_question takes {questions: [{question, ...}]}, pi's example
  // question tool takes {question, options}. An unknown shape leaves the badge
  // with the tool name alone.
  function questionText(args) {
    if (!args || typeof args !== "object") return "";
    var raw = "";
    if (Array.isArray(args.questions) && args.questions.length > 0) {
      var first = args.questions[0];
      if (first && typeof first.question === "string") raw = first.question;
      else if (typeof first === "string") raw = first;
    } else if (typeof args.question === "string") {
      raw = args.question;
    }
    return truncateBytes(raw.replace(/\s+/g, " ").trim(), QUESTION_BYTES);
  }

  // The daemon polls the marker path with no coordination, so the write goes to
  // a temp file in the same directory and is renamed in: a rename is atomic
  // within one directory, a partial write is not.
  function writeMarker(entry, path = WAIT_MARKER) {
    var fs = nodeModule("node:fs");
    if (!fs || !WAIT_MARKER) return;
    var tmp = path + ".tmp." + process.pid;
    try {
      fs.mkdirSync(path.replace(/[/\\][^/\\]*$/, ""), { recursive: true });
      fs.writeFileSync(tmp, JSON.stringify(entry));
      fs.renameSync(tmp, path);
    } catch (e) {
      try {
        fs.rmSync(tmp, { force: true });
      } catch (e2) {
        /* the temp file is the daemon's to ignore either way */
      }
    }
  }

  function removeMarker() {
    var fs = nodeModule("node:fs");
    if (!fs || !WAIT_MARKER) return;
    try {
      fs.rmSync(WAIT_MARKER, { force: true });
    } catch (e) {
      /* a marker left behind is cleared by the daemon when the run ends */
    }
  }

  // The oldest open question is the one that has blocked the longest, so it is
  // what the marker falls back to. ISO-8601 UTC strings sort chronologically.
  function oldestOpenQuestion() {
    var oldest = null;
    for (var id in openQuestions) {
      var e = openQuestions[id];
      if (!oldest || e.started_at < oldest.started_at) oldest = e;
    }
    return oldest;
  }

  function tryShutdown(ctx) {
    if (!shutdownRequested) return;
    if (!terminalResultPresent() &&
        (checkpointPending || compactionInFlight || continuationPending)) return;
    ctx.shutdown();
  }

  pi.on("agent_settled", function (_event, ctx) {
    shutdownRequested = true;
    if (!terminalResultPresent() && deferredContinuation !== null) {
      continueWhenIdle(deferredContinuation, ctx);
    }
    tryShutdown(ctx);
  });

  pi.on("agent_start", function (_event, _ctx) {
    shutdownRequested = false;
    continuationPending = false;
  });

  if (WAIT_MARKER && !UNATTENDED) {
    pi.on("tool_execution_start", function (event, _ctx) {
      if (!event || !isQuestionTool(event.toolName)) return;
      // Count overlapping questions once, from the first open to the last close.
      var now = Date.now();
      if (waitingSince === null) waitingSince = now;
      var entry = {
        tool: event.toolName,
        tool_call_id: event.toolCallId,
        started_at: new Date(now).toISOString(),
        waiting_since: new Date(waitingSince).toISOString(),
        waiting_ms: waitingMs,
        question: questionText(event.args),
      };
      openQuestions[event.toolCallId] = entry;
      // Rewritten on every question that opens, so the marker describes the
      // most recent one rather than one the human may already have answered.
      writeMarker(entry);
    });

    pi.on("tool_execution_end", function (event, _ctx) {
      if (!event || !isQuestionTool(event.toolName) || !openQuestions[event.toolCallId]) return;
      delete openQuestions[event.toolCallId];
      // Questions can be answered out of order, so the marker falls back to the
      // one still blocking rather than keeping the answered call's text.
      var next = oldestOpenQuestion();
      if (next) {
        writeMarker(next);
      } else {
        waitingMs += Math.max(0, Date.now() - waitingSince);
        waitingSince = null;
        // The last answer removes the live marker, even between daemon polls.
        writeMarker({ waiting_ms: waitingMs }, WAIT_MARKER + ".timing");
        removeMarker();
      }
    });
  }

  pi.on("session_start", function (_event, ctx) {
    // Rebuild consumed checkpoints from the branch so we reject duplicates
    // after a daemon restart that re-delivers the same session.
    var branch = ctx.sessionManager.getBranch();
    for (var i = 0; i < branch.length; i++) {
      var entry = branch[i];
      if (
        entry.type === "custom" &&
        entry.customType === "kontora-phase-checkpoint"
      ) {
        var d = entry.data;
        if (d && d.completed_phase) {
          consumedCheckpoints[d.completed_phase] = true;
        }
      }
    }
  });

  pi.on("session_shutdown", function (_event, _ctx) {
    // A callback from the previous generation must not enqueue a message.
    generation++;
    deferredContinuation = null;
    // The daemon needs to distinguish an open question at shutdown from a returned tool.
    openQuestions = Object.create(null);
  });

  async function pluginToolText(endpoint, body, signal) {
    // Pi can route fetch through an HTTP proxy. Send the credential directly
    // to the loopback listener and never follow redirects.
    const response = await new Promise((resolve, reject) => {
      const request = nodeModule("node:http").request(endpoint, {
        method: "POST", agent: false, signal,
        headers: { "Content-Type": "application/json", Authorization: "Bearer " + PLUGIN_TOOL_TOKEN },
      }, resolve);
      request.on("error", reject);
      request.end(body);
    });
    if (response.statusCode !== 200) {
      response.destroy();
      throw new Error("Plugin tool request failed.");
    }
    // JSON escaping can expand an 8 KiB result to six times its size.
    let size = 0;
    const chunks = [];
    for await (const chunk of response) {
      size += chunk.length;
      if (size > 64 * 1024) throw new Error("Plugin tool response is too large.");
      chunks.push(chunk);
    }
    const { text } = JSON.parse(Buffer.concat(chunks).toString("utf8"));
    if (typeof text !== "string" || !text.trim() || Buffer.byteLength(text) > 8192) {
      throw new Error("Invalid plugin tool result.");
    }
    return text;
  }

  function registerPluginTools() {
    const visit = RESULT_CONTEXT.KONTORA_NODE_VISIT_ID;
    if (!GRAPH_AGENT || !visit?.trim() || !PLUGIN_TOOL_TOKEN?.trim()) return;

    let tools, endpoint;
    try {
      tools = JSON.parse(process.env.KONTORA_PLUGIN_TOOLS);
      endpoint = new URL(process.env.KONTORA_PLUGIN_TOOL_URL);
    } catch {
      return;
    }
    if (endpoint.protocol !== "http:" || endpoint.href !== endpoint.origin + "/api/plugin-tools" ||
        !(endpoint.hostname === "[::1]" || /^127(?:\.\d+){3}$/.test(endpoint.hostname))) return;
    if (!Array.isArray(tools) || !tools.length || tools.length > 8) return;
    const names = new Set();
    for (const tool of tools) {
      if (typeof tool?.name !== "string" || !/^[a-z][a-z0-9_]{0,39}$/.test(tool.name) || names.has(tool.name) ||
          typeof tool.label !== "string" || typeof tool.description !== "string" ||
          tool.parameters?.type !== "object" || !tool.parameters.properties || tool.parameters.additionalProperties !== false) return;
      names.add(tool.name);
    }

    const shutdown = new AbortController();
    pi.on("session_shutdown", () => shutdown.abort());
    for (const { name, label, description, parameters } of tools) {
      // Pi coerces scalars and drops optional nulls before execute runs.
      function checkArgs(args) {
        if (!args || typeof args !== "object" || Array.isArray(args)) throw new Error("Plugin tool arguments must be an object.");
        for (const [key, value] of Object.entries(args)) {
          if (!Object.hasOwn(parameters.properties, key)) throw new Error("Plugin tool arguments contain an unknown field.");
          const type = parameters.properties[key].type;
          if (type === "integer" ? !Number.isSafeInteger(value) : typeof value !== type) {
            throw new Error("Plugin tool arguments must match the declared types.");
          }
        }
        if (Buffer.byteLength(JSON.stringify(args)) > 8192) throw new Error("Plugin tool arguments exceed 8 KiB.");
        return args;
      }
      pi.registerTool({
        name: "kontora_plugin_" + name, label, description, parameters,
        executionMode: "sequential",
        prepareArguments: checkArgs,
        async execute(_id, args, signal) {
          if (terminalResultPresent() || terminalPublishing || shutdown.signal.aborted || signal?.aborted) {
            throw new Error("The plugin tool is no longer available for this invocation.");
          }
          const body = JSON.stringify({
            ticket_id: RESULT_CONTEXT.KONTORA_RESULT_TICKET, invocation_id: RESULT_CONTEXT.KONTORA_INVOCATION_ID,
            visit_id: visit, tool: name, args: checkArgs(args),
          });
          const active = AbortSignal.any([signal, shutdown.signal, AbortSignal.timeout(3000)].filter(Boolean));
          let text;
          try {
            text = await pluginToolText(endpoint, body, active);
          } catch {
            // Neither HTTP errors nor JSON parser messages belong in the transcript.
            throw new Error("Kontora could not return a plugin tool result.");
          }
          if (active.aborted || terminalResultPresent() || terminalPublishing) {
            throw new Error("The plugin tool is no longer available for this invocation.");
          }
          return { content: [{ type: "text", text }], details: undefined };
        },
      });
    }
  }
  registerPluginTools();

  function registerHandoff(verb, acknowledgement) {
    pi.registerTool({
      name: "kontora_" + verb,
      label: verb === "note" ? "Ticket Note" : "Ticket Summary",
      description:
        (verb === "note" ? "Append a note to" : "Set the summary of") +
        " the current Kontora ticket. Text is submitted literally without a shell. " +
        "Text must be nonblank, contain no NUL, and fit 32,768 UTF-8 bytes. " +
        "Text appears in process arguments; use file-to-stdin submission for sensitive or larger text. " +
        "If submission fails, read the ticket before resubmitting.",
      parameters: {
        type: "object",
        properties: { text: { type: "string", description: "The text to submit." } },
        required: ["text"],
      },
      executionMode: "sequential",
      execute: async function (_toolCallId, params, signal, _onUpdate, ctx) {
        var text = params && params.text;
        if (typeof text !== "string" || text.trim() === "") {
          throw new Error("Text must be a nonblank string.");
        }
        if (text.includes("\0")) {
          throw new Error("Text must not contain NUL.");
        }
        if (Buffer.byteLength(text, "utf8") > 32768) {
          throw new Error("Text must not exceed 32,768 UTF-8 bytes.");
        }
        if (signal && signal.aborted) {
          throw new Error("Submission cancelled; text was not submitted.");
        }

        var uncertain = "The write outcome may be unknown. Read the ticket before resubmitting. Do not retry automatically.";
        var result;
        try {
          result = await pi.exec("kontora", [verb, "--", TICKET_ID, text], {
            cwd: ctx.cwd,
            signal: signal,
            timeout: 30_000,
          });
        } catch (_error) {
          throw new Error("Kontora execution failed. " + uncertain);
        }
        if (result.code !== 0 || result.killed) {
          throw new Error("Kontora execution did not succeed. " + uncertain);
        }
        // A signal-killed process can report code 0, so require confirm's line too.
        var lines = result.stdout.replace(/\x1b\[[0-9;:]*m/g, "").split(/\r?\n/);
        if (!lines.includes(TICKET_ID + " " + acknowledgement)) {
          throw new Error("Kontora acknowledgement is missing. " + uncertain);
        }
        return {
          content: [{ type: "text", text: TICKET_ID + " " + acknowledgement + "." }],
          details: undefined,
        };
      },
    });
  }

  if (TICKET_ID && !RESULT_CONTEXT.KONTORA_RESULT_AUTOMATION) {
    registerHandoff("note", "note added");
    registerHandoff("summary", "summary set");
  }

  if (RESULT_ENABLED) {
    const outcomes = SUPERVISOR_RESULT ? ["yield", "complete", "blocked"] : ["complete", "blocked"];
    if (ALLOW_STAGE_FAILURE) outcomes.push("failed");
    const failureInstructions = ALLOW_STAGE_FAILURE
      ? "Use failed to apply the stage's failure policy even on exit 0. Include only outcome and a nonblank summary explaining the failure. "
      : "";
    function checkFailureFields(args) {
      if (args?.outcome === "failed" && Object.keys(args).some(key => key !== "outcome" && key !== "summary")) {
        throw new Error("Failed results accept only outcome and summary.");
      }
    }
    const blockedInstructions = UNATTENDED ? unattendedInstructions :
      "If a live reply could unblock required work, ask one concrete question before reporting blocked. " +
      "Say what decision, access, or evidence you need. " +
      "Wait for the reply in the same invocation, within the stage deadline. Continue if the reply resolves the obstacle. " +
      "If no live reply is possible or the obstacle remains, report blocked with next_step set to what would let you resume.";
    const resultProperties = {
      outcome: { type: "string", enum: outcomes },
      summary: { type: "string", minLength: 1 },
      next_step: { type: "string" },
    };
    if (SUPERVISOR_RESULT) {
      resultProperties.question = {
        type: "object",
        properties: { text: { type: "string" }, recommendation: { type: "string" } },
        required: ["text"],
        additionalProperties: false,
      };
      resultProperties.children = { type: "array", items: { type: "string" } };
      resultProperties.evidence = {
        type: "object",
        properties: {
          head: { type: "string" },
          verification: { type: "string" },
          children: {
            type: "array",
            items: {
              type: "object",
              properties: { id: { type: "string" }, commit: { type: "string" }, disposition: { type: "string" } },
              required: ["id"],
              additionalProperties: false,
            },
          },
        },
        required: ["head", "verification", "children"],
        additionalProperties: false,
      };
    }
    if (GRAPH_RESULT && declaredVerdicts.length) {
      resultProperties.verdict = { type: "string", enum: declaredVerdicts };
    }
    if (GRAPH_AGENT) {
      const text = { type: "string", minLength: 1 };
      const sha = { type: "string", pattern: "^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$" };
      const url = { ...text, description: "Absolute HTTPS URL without credentials or a query string." };
      const path = { ...text, description: "Clean worktree-relative path without traversal." };
      const timestamp = { ...text, description: "RFC 3339 timestamp with uppercase T and either uppercase Z or a numeric offset. No leap seconds." };
      const outputObject = (properties, required) => ({ type: "object", properties, required, additionalProperties: false });
      const outputList = (properties, required) => ({ type: "array", items: outputObject(properties, required), minItems: 1 });
      const referenceList = (properties, required) => {
        const list = outputList({ ...properties, url, path }, required);
        list.items.oneOf = [{ required: ["url"] }, { required: ["path"] }];
        return list;
      };
      const status = { type: "string", enum: ["queued", "running", "passed", "failed", "cancelled", "skipped", "other"] };
      const sha256 = { type: "string", pattern: "^[0-9a-fA-F]{64}$" };
      resultProperties.outputs = {
        type: "object",
        minProperties: 1,
        properties: {
          commit: outputObject({ sha, subject: text }, ["sha", "subject"]),
          pull_request: outputObject({ url, base_branch: text, head_branch: text, head_sha: sha }, ["url", "base_branch", "head_branch", "head_sha"]),
          ci: outputList({ name: text, url, sha, status }, ["name", "url", "sha", "status"]),
          artifacts: referenceList({ name: text, media_type: text, sha256 }, ["name"]),
          documents: referenceList({ title: text, kind: text }, ["title"]),
          issues: outputList({ title: text, url }, ["title", "url"]),
          pushes: outputList({ repository: url, branch: text, sha }, ["repository", "branch", "sha"]),
          previews: outputList({ url, sha, environment: text, expires_at: timestamp }, ["url", "sha"]),
          deployments: outputList({ environment: text, sha, url, deployed_at: timestamp }, ["environment", "sha", "url"]),
          releases: outputList({ tag: text, sha, url, version: text }, ["tag", "sha", "url"]),
        },
        additionalProperties: false,
      };
    }
    if (ARTIFACT) {
      resultProperties.outputs = {
        type: "object", additionalProperties: false, required: ["documents"],
        properties: { documents: {
          type: "array", minItems: 1, maxItems: 1,
          items: {
            type: "object", additionalProperties: false, required: ["title", "kind", "path", "sha256"],
            properties: {
              title: { type: "string", enum: [RESULT_CONTEXT.KONTORA_ARTIFACT_TITLE] }, kind: { type: "string", enum: ["kontora-page-v1"] },
              path: { type: "string", enum: ["page.html"] }, sha256: { type: "string", pattern: "^[0-9a-fA-F]{64}$" },
            },
          },
        } },
      };
    }
    if (GRAPH_RESULT) {
      pi.on("before_agent_start", function (event) {
        var contract = EXIT_CODE_COMPLETION
          ? "If you publish no result, a normal runner exit with status 0 can complete this node. End normally only when the assigned work is done. Use kontora_result for an explicit result. "
          : "Report this graph node with kontora_result before ending. ";
        contract += "Graph reporting grants no additional Git permissions. " +
          "Node: " + JSON.stringify(RESULT_CONTEXT.KONTORA_RESULT_STAGE) + ". ";
        if (RESULT_CONTEXT.KONTORA_WORKFLOW_EXECUTION_ID) {
          contract += "Workflow execution: " + JSON.stringify(RESULT_CONTEXT.KONTORA_WORKFLOW_EXECUTION_ID) + ". ";
        }
        if (RESULT_CONTEXT.KONTORA_NODE_VISIT_ID) {
          contract += "Node visit: " + JSON.stringify(RESULT_CONTEXT.KONTORA_NODE_VISIT_ID) + ". ";
        }
        if (declaredVerdicts.length) {
          contract += "For a complete result, supply exactly one declared verdict: " + JSON.stringify(declaredVerdicts) + ". ";
        } else {
          contract += "This node declares no verdicts; omit verdict. ";
        }
        contract += failureInstructions + blockedInstructions;
        if (ARTIFACT) contract += pageInstructions;
        if (WAIT_RESULT) contract += " Use kontora_wait to request a timer or condition wait with continuation instructions. Publication does not confirm daemon suspension.";
        return { systemPrompt: event.systemPrompt + "\n\n" + contract };
      });
    }
    // Pi can discard nulls and coerce scalars before execute receives them.
    function checkOutputTypes(value, schema, field) {
      if (schema.type === "string") {
        if (typeof value !== "string") throw new Error(field + " must be a string.");
        if (schema.enum && !schema.enum.includes(value)) throw new Error(field + " must match " + JSON.stringify(schema.enum) + ".");
        return;
      }
      if (schema.type === "array") {
        if (!Array.isArray(value)) throw new Error(field + " must be an array.");
        for (const [i, child] of value.entries()) checkOutputTypes(child, schema.items, field + "[" + i + "]");
        return;
      }
      if (value === null || typeof value !== "object" || Array.isArray(value)) {
        throw new Error(field + " must be a JSON object.");
      }
      for (const [key, child] of Object.entries(value)) {
        if (!Object.hasOwn(schema.properties, key)) throw new Error("Unknown " + field + " field: " + key);
        checkOutputTypes(child, schema.properties[key], field + "." + key);
      }
    }

    pi.registerTool({
      name: "kontora_result",
      label: RESULT_CONTEXT.KONTORA_RESULT_AUTOMATION ? "Automation Result" : "Stage Result",
      description: SUPERVISOR_RESULT
        ? "End this epic supervisor turn. yield parks the epic until the operator answers your question or a watched child changes; " +
          "it requires next_step and a question {text, recommendation}, children (watched child IDs), or both. " +
          "complete requires evidence {head, verification, children: [{id, commit} or {id, disposition}]}; head is the full commit ID of the epic branch. " +
          "blocked requires next_step and is a last resort. Summary must be nonblank. Submits literal JSON without a shell. " +
          "Reporting does not kill the agent. Do not retry automatically on uncertain submission."
        : "Report the current Kontora " + RESULT_KIND + ". " + failureInstructions + "Use blocked only as a last resort. " +
        "Try permitted fixes. " + blockedInstructions + " " +
        "Summary must be nonblank. A blocked result requires a nonblank next_step. " +
        "Submits literal JSON without a shell. " +
        "The payload must fit 32,768 UTF-8 bytes and contain no NUL. " +
        "Reporting does not kill the agent. Do not retry automatically on uncertain submission." +
        (ARTIFACT ? pageInstructions : GRAPH_AGENT ? " Complete results may include verified delivery outputs: commit, GitHub pull request, and lists of CI runs, artifacts, documents, issues, pushes, previews, deployments, and releases. Recheck existing deliveries before retrying. Reporting grants no write permission and cannot release a workflow wait." : "") +
        (GRAPH_RESULT && declaredVerdicts.length
          ? " Complete results require one declared verdict: " + JSON.stringify(declaredVerdicts) + ". Blocked results may omit verdict."
          : ""),
      parameters: {
        type: "object",
        properties: resultProperties,
        required: ["outcome", "summary"],
        additionalProperties: false,
      },
      executionMode: "sequential",
      prepareArguments: function (args) {
        checkFailureFields(args);
        if (ARTIFACT && args?.outcome === "complete" && !args.outputs) throw new Error(pageInstructions.trim());
        if (args && Object.hasOwn(args, "outputs")) {
          if (!GRAPH_AGENT || args.outcome !== "complete") throw new Error("Outputs require a complete graph agent result.");
          checkOutputTypes(args.outputs, resultProperties.outputs, "outputs");
        }
        return args;
      },
      execute: async function (_toolCallId, params, signal, _onUpdate, ctx) {
        var outcome = params && params.outcome;
        if (!outcomes.includes(outcome)) {
          throw new Error("Outcome must be " + outcomes.slice(0, -1).join(", ") + " or " + outcomes.at(-1) + ".");
        }
        checkFailureFields(params);
        var payload = { outcome: outcome, summary: params.summary };
        if (params.outputs !== undefined) {
          if (!GRAPH_AGENT || outcome !== "complete") throw new Error("Outputs require a complete graph agent result.");
          payload.outputs = params.outputs;
        }
        for (var field of ["question", "children", "evidence"]) {
          if (params[field] === undefined) continue;
          // The daemon validates the shape; this only keeps other versions clean.
          if (!SUPERVISOR_RESULT) throw new Error(field + " is only valid in an epic supervisor turn.");
          payload[field] = params[field];
        }
        if (outcome === "yield" &&
            (typeof params.next_step !== "string" || !params.next_step.trim())) {
          throw new Error("Yield results require a nonblank next_step.");
        }
        if (params.verdict !== undefined) {
          if (!GRAPH_RESULT) throw new Error("Version 1 results cannot contain a verdict.");
          if (typeof params.verdict !== "string" || !declaredVerdicts.includes(params.verdict)) {
            throw new Error("Verdict must match a declared verdict.");
          }
          payload.verdict = params.verdict;
        }
        if (GRAPH_RESULT && outcome === "complete" && declaredVerdicts.length && payload.verdict === undefined) {
          throw new Error("Complete graph results require a declared verdict.");
        }
        if (typeof payload.summary !== "string" || !payload.summary.trim()) {
          throw new Error("Summary must be a nonblank string.");
        }
        if (params.next_step !== undefined) payload.next_step = params.next_step;
        if (outcome === "blocked" &&
            (typeof payload.next_step !== "string" || !payload.next_step.trim())) {
          throw new Error("Blocked results require a nonblank next_step.");
        }
        if (payload.next_step !== undefined && typeof payload.next_step !== "string") {
          throw new Error("next_step must be a string.");
        }
        if (payload.summary.includes("\0") ||
            (payload.next_step !== undefined && payload.next_step.includes("\0"))) {
          throw new Error("Result text must not contain NUL.");
        }
        return publishTerminal(payload, signal, ctx);
      },
    });

    async function publishTerminal(payload, signal, ctx, waitArgs) {
        var outcome = payload.outcome;
        var json = JSON.stringify(payload);
        if (Buffer.byteLength(json, "utf8") > 32768) {
          throw new Error("Result payload must not exceed 32,768 UTF-8 bytes.");
        }
        if (signal && signal.aborted) {
          throw new Error("Submission cancelled; result was not submitted.");
        }
        if (terminalResultPresent() || terminalPublishing) {
          throw new Error("A terminal Kontora result was published or is being submitted; further submissions are blocked.");
        }
        var fs = nodeModule("node:fs");
        var os = nodeModule("node:os");
        var path = nodeModule("node:path");
        if (!fs || !os || !path) throw new Error("Result submission requires Node filesystem support.");
        var dir = waitArgs ? null : fs.mkdtempSync(path.join(os.tmpdir(), "kontora-result-"));
        var inputFile = dir && path.join(dir, "payload.json");
        var uncertain = "The result outcome may be unknown. Inspect " +
          JSON.stringify(RESULT_CONTEXT.KONTORA_RESULT_FILE) + " before resubmitting. Do not retry automatically.";
        terminalPublishing = true;
        try {
          if (!waitArgs) fs.writeFileSync(inputFile, json, { mode: 0o600, flag: "wx" });
          var result;
          try {
            result = await pi.exec("kontora", waitArgs || [
              "result", "--input-file", inputFile, RESULT_SUBJECT,
            ], { cwd: ctx.cwd, signal: signal, timeout: 30_000, maxBuffer: 32768 });
          } catch (error) {
            throw new Error("Kontora execution failed: " +
              (error && error.message ? error.message : String(error)) + ". " + uncertain);
          }
          var execution = "Exit status=" + result.code + ", killed=" + !!result.killed +
            ", truncated=" + !!result.truncated + ". stderr: " + (result.stderr || "(empty)");
          if (result.code !== 0 || result.killed || result.truncated) {
            throw new Error("Kontora execution did not succeed. " + execution + "\n" + uncertain);
          }
          var ack;
          try {
            ack = JSON.parse(result.stdout);
          } catch (_error) {
            throw new Error("Invalid Kontora result acknowledgement. " + execution + "\n" + uncertain);
          }
          if (!ack || ack.accepted !== true ||
              ack.invocation_id !== RESULT_CONTEXT.KONTORA_INVOCATION_ID ||
              ack.outcome !== outcome ||
              (GRAPH_RESULT && ack.verdict !== payload.verdict)) {
            throw new Error("Kontora result acknowledgement does not match. " + execution + "\n" + uncertain);
          }
          terminalReported = true;
          terminalResultPresent();
          return {
            content: [{ type: "text", text: "Kontora " + RESULT_KIND + " result accepted: " + outcome + "." }],
            details: ack,
          };
        } finally {
          terminalPublishing = false;
          if (dir) fs.rmSync(dir, { recursive: true, force: true });
        }
    }

    if (WAIT_RESULT) {
      pi.registerTool({
        name: "kontora_wait",
        label: "Workflow Wait",
        description: "Request durable suspension of this graph invocation. Supply exactly one of check or until, and next continuation instructions. " +
          "Checks require a positive Go poll duration and an absolute RFC 3339 deadline; timers require an absolute RFC 3339 until. " +
          "Summary defaults to a concise timer/check summary. The CLI validates and publishes a strict version-3 result without a shell. " +
          "Text appears in process arguments. Acceptance confirms publication, not daemon commitment. Further tools are blocked after publication. " +
          "Do not retry automatically on uncertain submission.",
        parameters: {
          type: "object",
          properties: {
            check: { type: "string", description: "Trusted repeatable shell condition command." },
            poll: { type: "string", description: "Positive Go duration, e.g. 10m." },
            deadline: { type: "string", description: "Absolute RFC 3339 check deadline." },
            until: { type: "string", description: "Absolute RFC 3339 timer time." },
            next: { type: "string", minLength: 1, description: "Instructions for the resumed agent." },
            summary: { type: "string", minLength: 1 },
          },
          required: ["next"],
          additionalProperties: false,
        },
        executionMode: "sequential",
        execute: async function (_toolCallId, params, signal, _onUpdate, ctx) {
          if (!params || typeof params !== "object" || Array.isArray(params)) throw new Error("Wait parameters must be an object.");
          var allowed = ["check", "poll", "deadline", "until", "next", "summary"];
          for (var key of Object.keys(params)) {
            if (!allowed.includes(key)) throw new Error("Unknown wait field: " + key);
            var value = params[key];
            if (typeof value !== "string" || !value.trim() || value.includes("\0") || !value.isWellFormed()) {
              throw new Error("Wait " + key + " must be nonblank Unicode text without NUL.");
            }
          }
          if (params.next === undefined) throw new Error("Wait requires next continuation instructions.");
          if ((params.check === undefined) === (params.until === undefined)) throw new Error("Exactly one of check and until is required.");
          if (params.check !== undefined) {
            if (params.poll === undefined || params.deadline === undefined) throw new Error("Check waits require poll and deadline.");
          } else if (params.poll !== undefined || params.deadline !== undefined) {
            throw new Error("poll and deadline are only valid with check.");
          }
          if (Buffer.byteLength(JSON.stringify(params), "utf8") > 32768) throw new Error("Wait payload must not exceed 32,768 UTF-8 bytes.");
          var args = ["wait"];
          for (var key of allowed) {
            if (params[key] !== undefined) args.push("--" + key, params[key]);
          }
          return publishTerminal({ outcome: "waiting" }, signal, ctx, args);
        },
      });
    }
  }

  if (ENABLED && THRESHOLD > 0) {
    pi.registerTool({
      name: "kontora_phase_complete",
      label: "Phase Complete",
      description:
        "Signal that a top-level ticket phase is complete and the next phase " +
        "should begin. Call this only at boundaries between top-level ticket " +
        "phases, after all phase-specific tests pass and a phase note has been " +
        "written. Do not call after the final phase.",
      parameters: {
        type: "object",
        properties: {
          completed_phase: {
            type: "string",
            description:
              "The phase that just completed, e.g. 'Phase 2: Expose the estimator as a local command'",
          },
          next_phase: {
            type: "string",
            description:
              "The phase to begin next, e.g. 'Phase 3: Add the agent option and the embedded extension'",
          },
        },
        required: ["completed_phase", "next_phase"],
      },
      execute: function (_toolCallId, params, _signal, _onUpdate, ctx) {
        if (terminalResultPresent()) {
          return {
            content: [{ type: "text", text: "A terminal result was reported; checkpoint continuation is suppressed." }],
            details: undefined,
          };
        }
        var completed = params && params.completed_phase;
        var next = params && params.next_phase;

        if (
          typeof completed !== "string" ||
          completed.trim() === "" ||
          typeof next !== "string" ||
          next.trim() === ""
        ) {
          return {
            content: [
              {
                type: "text",
                text: "Both completed_phase and next_phase must be non-empty strings.",
              },
            ],
            isError: true,
          };
        }

        if (consumedCheckpoints[completed]) {
          return {
            content: [
              {
                type: "text",
                text:
                  "Phase '" +
                  completed +
                  "' was already checkpointed. Continue with " +
                  next +
                  ".",
              },
            ],
          };
        }

        if (checkpointPending) {
          return {
            content: [
              {
                type: "text",
                text:
                  "A checkpoint is already pending. Continue with " +
                  next +
                  " without calling this tool again.",
              },
            ],
          };
        }

        if (compactionInFlight) {
          return {
            content: [
              {
                type: "text",
                text:
                  "A compaction is already in flight. Continue with " +
                  next +
                  " without calling this tool again.",
              },
            ],
          };
        }

        var usage = ctx.getContextUsage();
        var tokens =
          usage && typeof usage.tokens === "number" ? usage.tokens : null;

        var outcome;
        if (tokens === null) {
          outcome = "skipped";
        } else if (tokens <= THRESHOLD) {
          outcome = "skipped";
        } else {
          outcome = "requested";
        }

        pi.appendEntry("kontora-phase-checkpoint", {
          completed_phase: completed,
          next_phase: next,
          context_tokens: tokens,
          threshold: THRESHOLD,
          outcome: outcome,
        });

        consumedCheckpoints[completed] = true;

        if (outcome === "requested") {
          checkpointPending = true;
          pendingCheckpoint = {
            completed_phase: completed,
            next_phase: next,
            context_tokens: tokens,
          };
          return {
            content: [
              {
                type: "text",
                text:
                  "Checkpoint recorded for '" +
                  completed +
                  "'. Context (" +
                  tokens +
                  " tokens) exceeds threshold (" +
                  THRESHOLD +
                  "). Compaction will start after this turn. Continue with " +
                  next +
                  ".",
              },
            ],
          };
        }

        return {
          content: [
            {
              type: "text",
              text:
                "Checkpoint recorded for '" +
                completed +
                "'. Context " +
                (tokens === null
                  ? "is unknown"
                  : "(" + tokens + " tokens) is within threshold (" + THRESHOLD + ")") +
                ", no compaction needed. Continue with " +
                next +
                ".",
            },
          ],
        };
      },
    });

    pi.on("turn_end", function (_event, ctx) {
      if (terminalResultPresent()) return;
      if (!checkpointPending || !pendingCheckpoint) return;

      var cp = pendingCheckpoint;
      checkpointPending = false;
      pendingCheckpoint = null;

      if (compactionInFlight) return;

      var capturedGen = generation;
      var callbackHandled = false;
      compactionInFlight = true;

      var continuationText =
        "Continue with " +
        cp.next_phase +
        ". Re-read the ticket note, then inspect git status and the " +
        "current diff before editing. Do not redo completed phases and " +
        "do not rely on the compaction summary as the only source of truth.";

      ctx.compact({
        customInstructions:
          "Preserve the ticket goal, requirements, cross-phase invariants, " +
          "modified files, test results, decisions, unresolved failures, " +
          "and the named next phase: " +
          cp.next_phase +
          ".",
        onComplete: function (result) {
          if (callbackHandled) return;
          callbackHandled = true;
          compactionInFlight = false;

          if (capturedGen !== generation) return;
          if (terminalResultPresent()) {
            tryShutdown(ctx);
            return;
          }

          pi.appendEntry("kontora-phase-checkpoint", {
            completed_phase: cp.completed_phase,
            next_phase: cp.next_phase,
            context_tokens: cp.context_tokens,
            threshold: THRESHOLD,
            outcome: "compacted",
            compaction_usage: result && result.usage,
            estimated_post_compaction_tokens:
              result && result.estimatedTokensAfter,
          });

          if (!continuationPending) continueWhenIdle(continuationText, ctx);
        },
        onError: function (error) {
          if (callbackHandled) return;
          callbackHandled = true;
          compactionInFlight = false;

          if (capturedGen !== generation) return;
          if (terminalResultPresent()) {
            tryShutdown(ctx);
            return;
          }

          var msg = error && error.message ? error.message : "";
          var outcome = msg.toLowerCase().indexOf("already compacted") !== -1
            ? "compacted"
            : "failed";

          pi.appendEntry("kontora-phase-checkpoint", {
            completed_phase: cp.completed_phase,
            next_phase: cp.next_phase,
            context_tokens: cp.context_tokens,
            threshold: THRESHOLD,
            outcome: outcome,
            error: msg,
          });

          if (!continuationPending) continueWhenIdle(continuationText, ctx);
        },
      });
    });
  }
}
