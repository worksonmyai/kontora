import { once } from "node:events";
import { createServer } from "node:http";

export const explainCI = {
  name: "explain_ci", label: "Explain CI", description: "Explain the accepted CI checks.",
  parameters: {
    type: "object", additionalProperties: false, required: ["format"],
    properties: {
      format: { type: "string", enum: ["short", "full"] },
      passed: { type: "boolean" }, limit: { type: "integer", minimum: 1 },
    },
  },
};

export async function pluginToolServer(t, reply) {
  const requests = [];
  const server = createServer(async (req, res) => {
    let body = "";
    req.setEncoding("utf8");
    for await (const chunk of req) body += chunk;
    requests.push({ method: req.method, url: req.url, headers: req.headers, body: JSON.parse(body) });
    res.setHeader("Content-Type", "application/json");
    if (reply) reply(res);
    else res.end(JSON.stringify({ text: "CI passed. 雪" }));
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  t.after(() => {
    server.close();
    server.closeAllConnections();
  });
  const env = {
    KONTORA_PLUGIN_TOOL_TOKEN: "ktool_offline",
    KONTORA_PLUGIN_TOOL_URL: `http://127.0.0.1:${server.address().port}/api/plugin-tools`,
    KONTORA_PLUGIN_TOOLS: JSON.stringify([explainCI]),
  };
  return { env, requests };
}
