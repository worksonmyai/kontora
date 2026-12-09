// The per-turn gate for a pi assistant thread. Every tool call is checked with
// the daemon before it runs, so a read-only thread is read-only at the tool
// boundary rather than by asking the agent nicely.
//
// Go puts the nonce in the extension rather than exporting it to tool
// subprocesses. It authenticates gate questions; human approvals use web auth.

export default function (pi) {
  const BASE = "__KONTORA_URL__";
  const TOKEN = "__KONTORA_TOKEN__";
  const THREAD = "__KONTORA_THREAD__";
  const NONCE = "__KONTORA_NONCE__";

  pi.on("tool_call", async function (event) {
    if (!BASE || !THREAD || !NONCE) {
      return {
        block: true,
        reason:
          "The Kontora assistant gate is not reachable, so no tool call can be approved. Tell the user and stop.",
      };
    }

    const headers = { "content-type": "application/json" };
    if (TOKEN) headers.authorization = "Bearer " + TOKEN;

    let verdict;
    try {
      const res = await fetch(BASE + "/api/assistant/gate/ask", {
        method: "POST",
        redirect: "error",
        headers: headers,
        body: JSON.stringify({
          thread: THREAD,
          nonce: NONCE,
          tool: event.toolName,
          input: event.input,
        }),
      });
      if (!res.ok) throw new Error("the gate answered " + res.status);
      verdict = await res.json();
    } catch (err) {
      return {
        block: true,
        reason:
          "The Kontora assistant gate could not be reached: " +
          ((err && err.message) || String(err)),
      };
    }

    if (verdict && verdict.allow) return;
    return {
      block: true,
      reason: (verdict && verdict.reason) || "The user did not approve this.",
    };
  });
}

// --- bot adapter ---
import { readFileSync } from "node:fs";

// Bot actions are authorized at the scoped endpoint, not by the Assistant hook.
function registerBotAdapter(pi) {
  const base = process.env.KONTORA_BOT_URL;
  const token = process.env.KONTORA_BOT_TOKEN;
  const contextPath = process.env.KONTORA_BOT_CONTEXT_FILE;
  const context = contextPath ? readFileSync(contextPath, "utf8") : "";
  const name = "kontora_action";

  pi.registerTool({
    name,
    label: "Kontora action",
    description: "Perform a scoped Kontora operation. The daemon enforces chat approval.",
    parameters: {
      type: "object",
      additionalProperties: false,
      properties: {
        name: { type: "string", description: "Operation name" },
        request_id: { type: "string", description: "Unique ID for this request; reuse only for identical retries" },
        arguments: { type: "string", description: "Arguments as a serialized JSON object (use {} if none)" },
      },
      required: ["name", "request_id", "arguments"],
    },
    defaultActive: false,
    executionMode: "sequential",
    async execute(_id, args, signal) {
      if (!base || !token) throw new Error("The Kontora bot action endpoint is not configured.");
      let res;
      try {
        res = await fetch(base + "/api/bot-tool", {
          method: "POST",
          redirect: "error",
          headers: { "content-type": "application/json", authorization: "Bearer " + token },
          body: JSON.stringify({ name: args.name, request_id: args.request_id, arguments: args.arguments }),
          signal,
        });
      } catch {
        throw new Error("The Kontora bot action endpoint did not return a result.");
      }
      const text = await res.text();
      return {
        content: [{ type: "text", text: text || (res.ok ? "Action completed." : `Action failed (HTTP ${res.status}).`) }],
        details: undefined,
        isError: !res.ok,
      };
    },
  });
  // The CLI allowlists just this tool; enforce the same active set on resume.
  pi.on("session_start", () => pi.setActiveTools([name]));

  // --system-prompt text is written to the session. Inject the current private
  // setup into a copy of the outbound context instead of into those entries.
  pi.on("context_with_system", ({ messages }) => {
    if (!context || messages[0]?.role !== "system") return;
    const [head, ...rest] = messages;
    return { messages: [{ ...head, sections: { ...head.sections, kontora_bot_context: context } }, ...rest] };
  });
}
