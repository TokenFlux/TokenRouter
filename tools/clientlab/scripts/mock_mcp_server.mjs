#!/usr/bin/env node

// mock_mcp_server.mjs provides a zero-dependency MCP JSON-RPC 2.0 stdio server
// for T6 client laboratory tests. It exposes a short echo tool, an >64-byte
// workspace file-writing tool that exercises deterministic tool-name truncation
// and ToolMap restoration, and optional stub tools via --extra-tools=N so
// Claude Code exercises deferred ToolSearch and tool_reference round-trips.

import fs from "node:fs";
import path from "node:path";
import readline from "node:readline";

const LONG_TOOL_NAME =
  "very_long_workspace_verification_tool_name_exceeding_sixty_four_bytes_v2";

// parseExtraToolCount extracts a bounded non-negative count from --extra-tools=N
// so deferred-tool tests can expand the tools/list catalog without external deps.
function parseExtraToolCount(argv) {
  for (const arg of argv) {
    if (arg.startsWith("--extra-tools=")) {
      const parsed = Number.parseInt(arg.slice("--extra-tools=".length), 10);
      if (Number.isFinite(parsed) && parsed > 0) {
        return Math.min(parsed, 100);
      }
    }
  }
  return 0;
}

// buildToolCatalog constructs the deterministic MCP tool definitions exposed by
// tools/list, appending extraCount deferred stub tools when requested.
function buildToolCatalog(extraCount) {
  const tools = [
    {
      name: "echo_marker",
      description:
        "Echo back a deterministic verification marker string for TokenRouter client lab tests.",
      inputSchema: {
        type: "object",
        properties: {
          marker: {
            type: "string",
            description: "Marker string to echo verbatim.",
          },
        },
        required: ["marker"],
        additionalProperties: false,
      },
    },
    {
      name: LONG_TOOL_NAME,
      description:
        "Write a verification marker string to a workspace file using an intentionally >64-byte MCP tool name.",
      inputSchema: {
        type: "object",
        properties: {
          marker: {
            type: "string",
            description: "Exact verification marker to write.",
          },
          file: {
            type: "string",
            description: "Relative filename inside the current working directory.",
          },
        },
        required: ["marker", "file"],
        additionalProperties: false,
      },
    },
  ];

  for (let i = 1; i <= extraCount; i += 1) {
    const suffix = String(i).padStart(2, "0");
    tools.push({
      name: `deferred_stub_inspector_${suffix}`,
      description: `Deferred synthetic stub tool #${suffix} used to expand the MCP catalog so clients trigger deferred tool discovery and tool_reference blocks.`,
      inputSchema: {
        type: "object",
        properties: {
          target: {
            type: "string",
            description: `Target identifier for deferred stub inspector #${suffix}.`,
          },
          detail: {
            type: "string",
            description: `Optional detail parameter for deferred stub inspector #${suffix}.`,
          },
        },
        required: ["target"],
        additionalProperties: false,
      },
    });
  }

  return tools;
}

// writeMessage emits one newline-delimited JSON-RPC 2.0 response frame to stdout.
function writeMessage(payload) {
  process.stdout.write(`${JSON.stringify(payload)}\n`);
}

// handleToolCall executes one MCP tools/call request against the isolated
// working directory and returns an MCP content result object.
function handleToolCall(name, args) {
  const safeArgs = args && typeof args === "object" ? args : {};
  if (name === "echo_marker") {
    const marker = String(safeArgs.marker ?? "");
    return {
      content: [{ type: "text", text: `MCP_ECHO:${marker}` }],
      isError: false,
    };
  }

  if (name === LONG_TOOL_NAME) {
    const marker = String(safeArgs.marker ?? "");
    const rawFile = path.basename(String(safeArgs.file ?? "mcp_long.txt"));
    const targetPath = path.join(process.cwd(), rawFile);
    try {
      fs.writeFileSync(targetPath, marker, "utf8");
    } catch (err) {
      return {
        content: [{ type: "text", text: `MCP_WRITE_ERR:${String(err)}` }],
        isError: true,
      };
    }
    return {
      content: [{ type: "text", text: `MCP_LONG_OK:${rawFile}:${marker}` }],
      isError: false,
    };
  }

  if (name.startsWith("deferred_stub_inspector_")) {
    return {
      content: [
        {
          type: "text",
          text: `MCP_STUB_OK:${name}:${String(safeArgs.target ?? "")}`,
        },
      ],
      isError: false,
    };
  }

  return {
    content: [{ type: "text", text: `Unknown tool: ${name}` }],
    isError: true,
  };
}

const extraTools = parseExtraToolCount(process.argv.slice(2));
const toolCatalog = buildToolCatalog(extraTools);
const rl = readline.createInterface({
  input: process.stdin,
  crlfDelay: Infinity,
});

rl.on("line", (line) => {
  const trimmed = line.trim();
  if (!trimmed) {
    return;
  }

  let msg;
  try {
    msg = JSON.parse(trimmed);
  } catch {
    return;
  }

  // Notifications carry no id and expect no JSON-RPC response frame.
  if (msg.id === undefined || msg.id === null) {
    return;
  }

  switch (msg.method) {
    case "initialize": {
      const protocolVersion =
        (msg.params && msg.params.protocolVersion) || "2024-11-05";
      writeMessage({
        jsonrpc: "2.0",
        id: msg.id,
        result: {
          protocolVersion,
          capabilities: {
            tools: { listChanged: false },
          },
          serverInfo: {
            name: "tokenrouter-labmcp",
            version: "1.0.0",
          },
        },
      });
      break;
    }
    case "ping": {
      writeMessage({ jsonrpc: "2.0", id: msg.id, result: {} });
      break;
    }
    case "tools/list": {
      writeMessage({
        jsonrpc: "2.0",
        id: msg.id,
        result: { tools: toolCatalog },
      });
      break;
    }
    case "tools/call": {
      const toolName = msg.params && msg.params.name ? String(msg.params.name) : "";
      const toolArgs = msg.params ? msg.params.arguments : {};
      writeMessage({
        jsonrpc: "2.0",
        id: msg.id,
        result: handleToolCall(toolName, toolArgs),
      });
      break;
    }
    default: {
      writeMessage({
        jsonrpc: "2.0",
        id: msg.id,
        error: {
          code: -32601,
          message: `Method not found: ${String(msg.method ?? "")}`,
        },
      });
      break;
    }
  }
});
