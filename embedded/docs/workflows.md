---
id: workflows
title: Core Knowledge Workflows
summary: Daily capture, inbox triage, project boards, version snapshots, and safe proof loops.
keywords:
  - workflows
  - inbox
  - journal
  - project
  - snapshot
  - backup
  - 工作流
  - 收件箱
  - 快照
category: workflows
related_commands:
  - pinax inbox capture
  - pinax note add
  - pinax project list
  - pinax version snapshot
  - pinax backup create
error_codes:
  - approval_required
  - restore_plan_stale
---

# Core Knowledge Workflows

## Capture and Triage

1. Capture raw items into the inbox:
   ```bash
   pinax inbox capture "Architecture note" --stdin --json < draft.md
   ```
2. Review and promote inbox items into structured notes or projects:
   ```bash
   pinax inbox list --vault ./my-notes
   pinax note list --recent 10 --vault ./my-notes
   ```

## Local Version Evidence and Reversible Restore

Pinax maintains local content-addressed snapshots under `.pinax/version/` without requiring external Git commands:

```bash
pinax version status --vault ./my-notes
pinax version snapshot --vault ./my-notes --message "Before reorganization"
pinax version history --vault ./my-notes --json
pinax version restore notes/plan.md --revision <rev> --plan --vault ./my-notes --json
pinax version restore apply --plan <plan-id> --yes --vault ./my-notes
```

## Vault Maintenance and Backups

```bash
pinax doctor --vault ./my-notes
pinax index status --vault ./my-notes
pinax backup create --vault ./my-notes
```

Never hand-edit `.pinax/*.yaml`, `.pinax/*.json`, or `.pinax/events/*.jsonl` — always use `pinax` CLI commands so schema, index, and audit invariants remain valid.
