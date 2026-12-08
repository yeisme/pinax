---
id: auth-and-keys
title: Authentication and Credential Boundaries
summary: Manage local API tokens, hashed token stores, remote profiles, and secret-free client configurations.
keywords:
  - auth
  - token
  - keys
  - secret
  - profile
  - security
  - 凭据
  - 令牌
  - 安全
category: security
related_commands:
  - pinax token
  - pinax api serve
  - pinax profile list
  - pinax mcp install
error_codes:
  - auth_mode_conflict
  - profile_secret_failed
---

# Authentication and Credential Boundaries

## Local API Server (`pinax api serve`)

- **Default (`temp-token`)**: generates an ephemeral bearer token printed once to stderr.
- **Hashed token store (`--token-store <path>`)**: loads a hashed long-lived token registry without storing plaintext secrets in config files.
- **Loopback no-auth (`--no-auth`)**: strictly restricted to `127.0.0.1`.
- **Supervised reader session (`--session-stdin`)**: receives a private bootstrap frame on stdin for readonly local reading hosts.

## Client Credentials

Prefer environment variables (`PINAX_API_TOKEN`) or owner-only (`0600`) token files (`--api-token-file`):

```bash
export PINAX_API_TOKEN="<your-token>"
pinax note list --api-url http://127.0.0.1:8787 --json
```

## Security Rules

- Never commit tokens, cookies, or webhook URLs into vault notes, `.pinax/` metadata, docs, or MCP client config files.
- `pinax mcp install` only accepts environment variable names (`--token-env`) or `0600` file paths (`--token-file`) and never echoes unrelated host credentials.
