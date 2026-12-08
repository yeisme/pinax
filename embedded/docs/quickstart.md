---
id: quickstart
title: Pinax Quickstart
summary: Initialize a local Markdown vault, capture notes, search, and run health checks in under 60 seconds.
keywords:
  - quickstart
  - init
  - vault
  - note
  - search
  - 快速开始
  - 初始化
  - 笔记
category: getting-started
related_commands:
  - pinax init
  - pinax note add
  - pinax search
  - pinax doctor
  - pinax version
error_codes:
  - vault_not_found
  - vault_not_initialized
---

# Pinax Quickstart

Pinax is a local-first Markdown knowledge CLI with SQLite/GORM indexing and deterministic agent projections.

## 1. Initialize a Vault

```bash
pinax init ./my-notes --title "My Knowledge Base"
pinax vault register ./my-notes --name personal --default
```

## 2. Capture and Organize Notes

```bash
pinax note add "Weekly Plan" --dir notes --body "Outline top priorities." --vault ./my-notes
pinax inbox capture "Quick Idea" --body "Follow up on MCP integration." --vault ./my-notes
pinax daily --vault ./my-notes
```

## 3. Search and Inspect

```bash
pinax search "priorities" --vault ./my-notes
pinax search "priorities" --vault ./my-notes --json
pinax doctor --vault ./my-notes
```

## 4. Machine-Readable Output Modes

- Human TTY: default styled output (`--theme`, `--output-style`, `--markdown-style`)
- JSON envelope: `--json`
- Agent key=value: `--agent`
- NDJSON events: `--events`

Run `pinax docs workflows` for daily capture-to-review workflows or `pinax docs mcp-guide` to connect Claude, Codex, Cursor, or Antigravity.
