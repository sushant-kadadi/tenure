# Architecture

## Control plane and execution plane

| Plane | Responsibilities | Where it runs |
|---|---|---|
| Control | ticket intake, orchestration, model gateway, policy and ladder, event log, metrics | `tenure serve` (one Go binary) |
| Execution | git worktrees, build/test, gates, Bazel queries | host (dev) or Docker with `--network none` |

Deployment modes use the same binary:

1. **Laptop**: `tenure run` against a local clone.
2. **Kubernetes / on-prem**: Helm chart (`deploy/helm/tenure`). Point `model.baseURL` at an internal
   Anthropic-compatible gateway; egress is DNS + 443 only and should be narrowed by your proxy.
3. **Hybrid SaaS (roadmap)**: hosted control plane, customer-run execution plane that only dials out.

## Decisions

- **No third-party Go dependencies.** Air-gapped installs and supply-chain review are simpler. The
  exemplar format is a strict YAML subset parsed by hand for the same reason.
- **Append-only JSONL event log.** One source of truth for metrics and the ladder. Swap for
  Postgres/ClickHouse when volume needs it; the event schema stays.
- **Risk can only add humans.** The ladder grants autonomy for *low-risk* changes only. Medium/high
  risk always routes to a human; failed gates always block.
- **Agents can't promote themselves.** `policy/`, `exemplars/`, CI and build config are sensitive
  paths (high risk), and scope ceilings cap what evidence can unlock.
- **Bazel as the risk oracle.** `rdeps(//..., set(files))` gives exact blast radius; hermetic builds
  make agent test results reproducible; remote cache keeps agent iterations cheap.
- **Full-file edits, not diffs.** Simpler and more reliable for v1 at the cost of tokens on big files.

## Event schema

`change_started`, `stage_completed{stage,tokens_in,tokens_out,cost_usd,duration_ms}`,
`review_comment{accepted,severity,exemplar}`, `gate_result{gate,pass,findings}`,
`decision{risk_score,risk_level,autonomy_level,action}`, `merged{auto}`, `deployed`,
`change_failed`, `restored`, `reworked`, `change_abandoned{reason}`, `autonomy_changed{from,to,reason}`.

## Roadmap

- GitHub/GitLab integration: open PRs, ingest review outcomes and deploy/incident webhooks
- Remote dev environments (Coder) for human takeover of an agent's workspace
- Model routing per stage (cheap model for review triage, strong model for code) with cost/quality tracking
- OpenAI-compatible gateway client for self-hosted open models, and a hosted-vs-self-hosted
  trust experiment on real Go/Rust/C++ issues (see README, "Next experiment")
- Exemplar evaluation: replay held-out PRs and measure acceptance before/after
- `rules_oci` images and SBOM/CBOM generation as release gates
- Hybrid execution-plane agent; multi-repo, multi-tenant control plane
