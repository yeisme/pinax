---
id: hot-reload
title: Hot Reload, Updates, and Zero-Downtime Operations
summary: Self-update via authoritative release slots, roll back atomically, override local docs, and drain HTTP API listeners gracefully.
keywords:
  - hot-reload
  - update
  - rollback
  - slot
  - graceful
  - docs-override
  - 热加载
  - 升级
  - 回滚
category: operations
related_commands:
  - pinax update --check
  - pinax update status
  - pinax update --yes
  - pinax update rollback
  - pinax api serve
error_codes:
  - update_check_failed
  - update_rollback_failed
---

# Hot Reload, Updates, and Zero-Downtime Operations

## Authoritative Release Slot Updates

Pinax uses the Yeisme single-slot release layout (`~/.local/share/yeisme/releases/pinax/<version>/pinax` -> `~/.local/share/yeisme/bin/pinax`):

```bash
pinax update --check            # Query catalog.json without modifying disk
pinax update status             # Inspect cached state, active slot, and PATH shadows
pinax update --dry-run          # Preview update plan
pinax update --yes              # Download, verify SHA-256, smoke-test, and switch slot
pinax update rollback           # Atomically switch back to previous release
```

## Local Documentation Hot Override

Place Markdown files with valid YAML frontmatter in `~/.pinax/docs/<id>.md` to override or extend embedded documentation topics for both `pinax docs` and `pinax://docs/*` MCP resources. Malformed overrides fall back safely to the embedded baseline.

## Graceful HTTP API Listener (`pinax api serve`)

`pinax api serve` binds through `agentkit/hotreload.GracefulListener` (supporting `LISTEN_FDS` socket activation and `SIGUSR2` fd handoff on Unix) and drains in-flight requests cleanly on `SIGINT`/`SIGTERM`.
