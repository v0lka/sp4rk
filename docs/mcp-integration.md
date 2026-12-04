# MCP Integration in the Framework

> **Moved to fl1nt.** The gateway, transports, tool discovery, reconnect behaviour and schema sanitization are documented in the fl1nt documentation set: [fl1nt/docs/mcp-integration.md](https://github.com/v0lka/fl1nt/blob/main/docs/mcp-integration.md). The `tools/mcp` package is part of `github.com/v0lka/fl1nt`.

What stays here is how the framework wires MCP into the agent lifecycle.

## Integration with the Framework

The framework (`sp4rk.Config.MCP`) wires MCP integration into the agent lifecycle so you do not have to call `StartGateway` manually:

- **`MCPConfig.Servers`** — a `map[string]mcp.ServerEntry`, identical to `GatewayConfig.Servers`.
- **`MCPConfig.DefaultWorkDir`** — fallback working directory for stdio servers.
- During `sp4rk.New`, the framework calls `StartGateway` with the configured servers, the shared `ToolRegistry`, an env-expansion function, and a logger. Discovered MCP tools are auto-registered alongside any built-in tools you register afterwards.
- On `fw.Shutdown()`, the gateway is stopped and all server connections are closed.

Because MCP tools are registered into the same `ToolRegistry` as built-in tools, they are immediately available to the executor, planner, and any custom tool selection logic. Their `Source` tag (the bare server name, e.g. `"filesystem"`) lets you filter or exclude them with `ListFiltered` and remove them wholesale with `UnregisterBySource`.
