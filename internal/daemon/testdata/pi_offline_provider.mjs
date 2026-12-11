// Load only in an isolated test process. No provider or Kontora server is used.
import assert from "node:assert/strict";
import { createAssistantMessageEventStream, getCurrentSystemPrompt, getCurrentTools } from "@earendil-works/pi-ai";

const usage = {
  input: 20, output: 10, cacheRead: 2, cacheWrite: 3, totalTokens: 35,
  cost: { input: 0.002, output: 0.008, cacheRead: 0, cacheWrite: 0, total: 0.01 },
};

export default function (pi) {
  const scenario = process.env.KONTORA_PI_TEST_CASE;
  globalThis.fetch = async (url, options) => {
    const request = JSON.parse(options.body);
    if (scenario === "assistant" && url === "https://kontora.invalid/api/assistant/gate/ask") {
      assert.deepEqual(request, { thread: "offline-thread", nonce: "offline-nonce", tool: "read", input: { path: "fixture.txt" } });
      return Response.json({ allow: true });
    }
    if (scenario === "bot" && url === "https://kontora.invalid/api/bot-tool") {
      assert.equal(options.headers.authorization, "Bearer offline-token");
      assert.deepEqual(request, { name: "ticket.read", request_id: "offline-1", arguments: "{}" });
      return new Response("Offline bot result.");
    }
    throw new Error("Unexpected fetch in offline Pi fixture");
  };

  // Use the entry shape Pi writes for cache warming without scheduling a refresh.
  if (scenario === "assistant" && typeof pi.appendUsage === "function") {
    pi.on("agent_settled", () => pi.appendUsage({ kind: "cache_warm", provider: "kontora-fixture", model: "offline",
      usage: { ...usage, input: 0, output: 0, cacheRead: 17, cacheWrite: 0, totalTokens: 17 } }));
  }

  pi.registerProvider("kontora-fixture", {
    baseUrl: "https://provider.invalid", apiKey: "offline", api: "kontora-fixture",
    models: [{ id: "offline", name: "Offline", reasoning: false, input: ["text"],
      contextWindow: 200000, maxTokens: 4096, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 } }],
    streamSimple(model, context) {
      const previous = context.messages.at(-1);
      let text = "Offline reply with Unicode: 雪\u2028next line.";
      let call;
      if (scenario === "assistant") {
        if (previous?.role !== "toolResult") {
          call = { type: "toolCall", id: "offline-read", name: "read", arguments: { path: "fixture.txt" } };
        } else {
          assert.equal(previous.isError, false);
          assert.match(previous.content[0].text, /offline input/);
        }
      } else if (scenario === "resume") {
        assert.ok(context.messages.some((m) => m.role === "assistant" && m.content.some((part) => part.text === text)));
        text = "Resumed offline reply.";
      } else if (scenario === "bot") {
        assert.deepEqual(getCurrentTools(context.messages).map((tool) => tool.name), ["kontora_action"]);
        assert.match(getCurrentSystemPrompt(context.messages), /offline private bot context/);
        if (previous?.role !== "toolResult") {
          call = { type: "toolCall", id: "offline-bot", name: "kontora_action",
            arguments: { name: "ticket.read", request_id: "offline-1", arguments: "{}" } };
        } else {
          assert.equal(previous.isError, false);
          assert.equal(previous.content[0].text, "Offline bot result.");
        }
      } else if (scenario === "planner" || scenario === "today") {
        const tools = typeof getCurrentTools === "function" ? getCurrentTools(context.messages) : context.tools ?? [];
        assert.deepEqual(tools, []);
        text = scenario === "planner"
          ? '{"version":1,"turn_id":"turn-1","snapshot_id":"snapshot-1","actions":[]}'
          : '{"headline":"Offline briefing","lede":"No activity.","sections":["None.","None.","None.","None.","None."]}';
      } else if (scenario === "tmux") {
        text = Array.from({ length: 40 }, (_, i) => `Offline transcript line ${i + 1}`).join("\n");
      }

      const message = { role: "assistant", content: [], api: model.api, provider: model.provider, model: model.id,
        usage, stopReason: call ? "toolUse" : scenario === "length" ? "length" : "stop", timestamp: Date.now() };
      const stream = createAssistantMessageEventStream();
      queueMicrotask(() => {
        stream.push({ type: "start", partial: { ...message, content: [], stopReason: "pending" } });
        if (call) {
          message.content.push(call);
          stream.push({ type: "toolcall_start", contentIndex: 0, partial: message });
          stream.push({ type: "toolcall_end", contentIndex: 0, toolCall: call, partial: message });
        } else {
          message.content.push({ type: "text", text });
          stream.push({ type: "text_start", contentIndex: 0, partial: message });
          stream.push({ type: "text_delta", contentIndex: 0, delta: text, partial: message });
          stream.push({ type: "text_end", contentIndex: 0, content: text, partial: message });
        }
        stream.push({ type: "done", reason: message.stopReason, message });
        stream.end();
      });
      return stream;
    },
  });
}
