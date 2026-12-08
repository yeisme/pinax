---
id: mcp-guide
title: Pinax MCP Integration Guide
summary: Connect Pinax to Claude, Codex, Cursor, or Antigravity over stdio or Streamable HTTP with secret-free configs.
keywords:
  - mcp
  - stdio
  - http
  - claude
  - codex
  - cursor
  - antigravity
  - install
  - 集成
  - 客户端配置
category: integrations
related_commands:
  - pinax mcp serve
  - pinax mcp doctor
  - pinax mcp capabilities
  - pinax mcp install
  - pinax api serve
error_codes:
  - mcp_interop_failed
  - mcp_install_failed
---

# Pinax MCP Integration Guide

Pinax exposes read-only local-vault tools and `pinax://` resources (including `pinax://docs/index` and `pinax://docs/<topic>`) over MCP.

## 1. Inspect MCP Readiness

```bash
pinax mcp doctor
pinax mcp capabilities --json
```

`pinax mcp doctor` validates every advertised tool against strict cross-host interoperability rules (`^[a-z][a-z0-9_]{0,63}$`, no `$ref`/`$defs`/`anyOf`/`oneOf`/type arrays), verifies `pinax://docs/*` resources, and checks for conflicting PATH shadows.

## 2. Generate Client Configuration (Secret-Free)

Preview (default `--dry-run`, writes nothing):

```bash
pinax mcp install --client claude --mode stdio --dry-run
pinax mcp install --client codex --mode stdio --dry-run
pinax mcp install --client cursor --mode stdio --dry-run
pinax mcp install --client antigravity --mode stdio --dry-run
```

Apply atomically with backup:

```bash
pinax mcp install --client codex --mode stdio --write
```

For HTTP or Gateway modes, reference credentials only via `--token-env <ENV_VAR>` or a `0600` `--token-file <path>`; plaintext tokens are rejected.

## 3. Serve Modes

- **Stdio (default, read-only)**: `pinax mcp serve --vault ./my-notes`
- **Collaboration opt-in**: `pinax mcp serve --vault ./my-notes --collaboration --allow-note-body`
- **Local HTTP API + `/mcp`**: `pinax api serve --vault ./my-notes --port 8787`
