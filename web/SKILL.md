---
name: frontier-math-treedb
description: Search 3.77M+ machine-checked Lean 4 theorems, 24k+ Google DeepMind formalized math papers, OpenAI math manuscripts, Anthropic formal-math & GRH proofs, Axiom CFSG, and Levent Alpöge's RH/GRH proof using the static TreeDB object-store index at https://math.treedb.dev.
---

# Frontier Math TreeDB Index (`https://math.treedb.dev`)

This index packages **3.77M+ Lean 4 declarations**, **24,000+ formalized mathematical papers** (with `formalization.yaml` authors, arXiv links, and Lean correction/discrepancy notes), and a **first-class Author & Co-Author Collaboration Graph** inside a single static TreeDB B+Tree + value-log object store (`manifest.json` + 128 KiB HTTP Range segments + TreeDB-native Potion-8M hybrid vectors).

## 1. Deep-Link & Explore in Browser
- Search anything (hybrid lexical + Potion-8M semantic): `https://math.treedb.dev/?q=<query>`
- Filter by source lab: `https://math.treedb.dev/?lab=Anthropic&q=GRH`
- Filter by specific repository: `https://math.treedb.dev/?repo=google-deepmind/formal-papers-2023`
- Browse papers with Lean-caught corrections/discrepancies: `https://math.treedb.dev/?corrections=1`
- Explore an author's papers & co-author graph: `https://math.treedb.dev/?author=ikuya+kaneko`

## 2. Run Locally as an Agent CLI / MCP Tool (Zero Server Required)
Download the rolling static TreeDB release pack or stream directly from `https://math.treedb.dev/release/manifest.json`:

```sh
# Fetch the latest TreeDB index pack (or stream via manifest.json)
curl -L https://github.com/snissn/frontier-math/releases/download/treedb-index-latest/formal-papers-treedb.tar.gz -o /tmp/frontier-math.tar.gz
mkdir -p /tmp/frontier-math-db && tar -xzf /tmp/frontier-math.tar.gz -C /tmp/frontier-math-db

# Query directly with treedb-index CLI
go run github.com/snissn/frontier-math/tools/treedb-index@latest query \
  --db /tmp/frontier-math-db \
  --q "Prime Geodesic Theorem" \
  --limit 10
```

## 3. Connect via `treedb-repo-mcp` (Hosted or Local MCP)
Add the TreeDB MCP server to Claude Code, Cursor, Codex, or Antigravity (`mcp_config.json`):

```json
{
  "mcpServers": {
    "frontier-math": {
      "command": "npx",
      "args": ["-y", "mcp-remote", "https://math.treedb.dev/release/manifest.json"]
    }
  }
}
```

Or inspect the static manifest and 128 KiB HTTP Range segments directly:
- Manifest: `https://math.treedb.dev/release/manifest.json`
- B+Tree Metadata Pack (~500 KiB): `https://math.treedb.dev/release/formal-papers-meta.tar.gz`
- Upstream Index Repo: `https://github.com/snissn/frontier-math`
