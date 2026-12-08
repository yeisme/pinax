---
id: troubleshooting
title: Troubleshooting Pinax
summary: Diagnose PATH shadows, vault index drift, MCP tool errors, and remote connection failures.
keywords:
  - troubleshooting
  - doctor
  - error
  - shadow
  - index
  - repair
  - 故障排查
  - 诊断
category: troubleshooting
related_commands:
  - pinax doctor
  - pinax mcp doctor
  - pinax config doctor
  - pinax index rebuild
  - pinax update status
error_codes:
  - config_load_failed
  - connection_blocked
  - invalid_stale_after
---

# Troubleshooting Pinax

## 1. Conflicting `pinax` Binaries in PATH

If an older binary shadows the authoritative slot (`~/.local/share/yeisme/bin/pinax`), run:

```bash
pinax version --json
pinax update status
pinax doctor --vault ./my-notes
```

Remove stale copies in Homebrew or `~/go/bin` so CLI and MCP clients invoke the same release.

## 2. Vault Health and Index Issues

```bash
pinax doctor --vault ./my-notes
pinax vault validate --vault ./my-notes
pinax index status --vault ./my-notes
```

## 3. MCP Client Connection Issues

- Verify `pinax mcp doctor` reports `interop_ok=true` and zero violations.
- Ensure `--vault` points to an initialized vault when launching `pinax mcp serve`.
- Confirm stdout is never polluted by shell profile banners in stdio mode.

## 4. Local Config and Remote Profiles

```bash
pinax config doctor --vault ./my-notes
pinax connection doctor --json
```
