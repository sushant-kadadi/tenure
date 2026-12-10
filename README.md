# tenure

**Coding agents earn autonomy the way new hires do: one area of the codebase at a time, based on evidence, and they lose it when production says so.**

<p>
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-blue"></a>
  <img alt="Go" src="https://img.shields.io/badge/Go-no%20third--party%20deps-00ADD8?logo=go&logoColor=white">
  <img alt="Bazel" src="https://img.shields.io/badge/build-Bazel-43A047?logo=bazel&logoColor=white">
  <img alt="Models" src="https://img.shields.io/badge/models-Claude%20%7C%20self--hosted-D97757">
  <img alt="Status" src="https://img.shields.io/badge/status-v0.1-orange">
</p>

Agent pipelines that turn tickets into merged code are now easy to build. The harder question
is one engineering leaders actually have to answer: **which changes can an agent merge without
a person, and when should that trust be taken back?**

Most setups answer it once, with a fixed rule: agents only suggest, or agents always open a PR
for review, or agents merge anything that passes tests. `tenure` answers it continuously. Each
area of the codebase has an autonomy level. An agent is promoted only after enough of its
recent changes hold up in delivery metrics, and demoted one level as soon as one of them fails in
production.

## How it works

```mermaid
flowchart LR
  T([Ticket]) --> P[Plan]
  P --> C[Code]
  C <--> BT[Build + test<br/>in a no-network sandbox]
  BT --> R[Review]
  R <--> F[Fix]
  F --> G{Gates<br/>tests, secrets,<br/>PQC crypto,<br/>Bazel graph}
  G -- fail --> H([Human])
  G -- pass --> K[Risk score<br/>size, sensitive paths,<br/>Bazel blast radius]
  K --> D{Autonomy decision<br/>for this scope}
  D -- "medium/high risk<br/>or level L0-L1" --> H
  D -- "low risk, L2" --> M([Auto-merge])
  D -- "low risk, L3" --> DEP([Auto-deploy])

  H --> M
  M --> PROD[(Production signals<br/>deployed, failed,<br/>restored, rework)]
  DEP --> PROD

  PROD --> EV[(Event log)]
  P & C & R & G & K & D -.-> EV
  EV --> MET[DORA Core 4 + trust metrics<br/>agent vs human]
  MET --> L[Tenure ladder<br/>promote / hold / demote]
  L -. "sets the level per scope" .-> D

  EX[Exemplars<br/>mined from past<br/>code review] -.-> C & R
```

The top row is a normal agent pipeline. What makes `tenure` different is the **feedback loop**
along the bottom: everything that happens, before and after merge, goes into one event log, and
that evidence decides how much the agent is trusted next time.

## The autonomy ladder

Each scope (a directory such as `targets/go` or `payments`) has its own level.

```mermaid
stateDiagram-v2
  direction LR
  L0: L0 suggest only
  L1: L1 PR + human approval
  L2: L2 auto-merge low-risk
  L3: L3 auto-deploy low-risk
  [*] --> L1: default
  L1 --> L2: promote on evidence
  L2 --> L3: promote on evidence
  L3 --> L2: production failure
  L2 --> L1: production failure
  L1 --> L0: production failure
  L0 --> L1: promote on evidence
```

| Level | Low-risk change | Medium/high-risk change |
|---|---|---|
| L0 suggest-only | agent comments, human writes | same |
| L1 PR + approval *(default)* | agent PR, human approves | agent PR, human approves |
| L2 auto-merge | merges without a human | human approves |
| L3 auto-deploy | merges and deploys | human approves |

**Promotion** requires, by default, at least 20 recent agent changes in that scope with a change
failure rate of 5% or less, rework of 10% or less, review acceptance of 60% or more, and an
abandon rate of 25% or less. **Any production failure in that window drops the scope one level** on the next ladder run. These thresholds
live in [`policy/autonomy.json`](policy/autonomy.json).

Four rules keep the ladder safe:

- **Risk can only add humans.** Autonomy applies to low-risk changes only. Medium/high-risk
  changes always go to a person, whatever the level.
- **Failed gates always block.**
- **Ceilings cap sensitive scopes.** `policy/` is capped at L0 and `deploy/` at L1, so no amount of
  evidence unlocks them.
- **Agents can't grant themselves tenure.** Changes to `policy/`, `exemplars/`, CI and build files
  are always high-risk.

## See it in five minutes, no API key

```bash
go build -o tenure ./cmd/tenure
./tenure demo
```

Seven acts on a throwaway repo: a ticket goes down the line (with a failing first attempt and a
review round), a human approves it, the scope earns L2 from evidence, a low-risk change
auto-merges, a change adding RSA/ECDSA gets routed back to a human by the PQC gate, an agent
asked to fix a flaky test hides it in Bazel instead and the bazel-graph gate sends that to a
human too, and a production failure demotes the scope. Scripted agents stand in for the model; worktrees,
`go test`, gates, risk, the event log and the ladder are all real
([sample output](docs/demo-output.txt)). See
[docs/STORY.md](docs/STORY.md) for how tenure fits with
[first-day](https://github.com/sushant-kadadi/first-day) and
[agent-delivery-index](https://github.com/sushant-kadadi/agent-delivery-index).

## Why it's different

| Idea | What tenure does |
|---|---|
| **Autonomy is earned per scope** | The ladder above, driven by delivery outcomes rather than a fixed rule. |
| **Judgment as code: exemplars** | `tenure mine` pulls review comments from a repo's merged PRs, clusters them with a model and writes YAML rules ("exemplars") the coding and review agents must follow. Institutional knowledge lives in review threads, not docs. |
| **Risk decides who looks** | Risk combines size, sensitive paths, missing tests, gate warnings and the **exact Bazel reverse-dependency blast radius** (`bazel query rdeps`). |
| **Gates nobody skips** | Build and test, secrets, a **post-quantum crypto gate** that flags new RSA/ECDSA/ECDH/Ed25519 and weak primitives in Go, Rust, C++ and Python, a **Bazel build-graph gate** that catches agents gaming the build (below), and an optional **onboarding gate** ([first-day](https://github.com/sushant-kadadi/first-day)) for docs and build changes. |
| **Measured, agent vs human** | `tenure report` gives DORA Core 4 plus trust metrics (review acceptance, rework, abandon rate, tokens and $ per merged change), split by agent and human. |
| **Runs anywhere** | One Go binary with no third-party Go dependencies. CLI for laptops, `serve` plus a Helm chart for Kubernetes, the Anthropic API or any OpenAI-compatible server (vLLM, SGLang, Emmy), so air-gapped installs can run their own open-weight model. |

## Agents that game the build don't earn tenure

When a coding agent can't get a Bazel build or test to pass, it has shortcuts that are valid
Bazel and easy to miss in a long diff. The `bazel-graph` gate looks for them in every change
to `BUILD`, `.bzl`, `.bazelrc`, `MODULE.bazel` and `WORKSPACE` files:

| Shortcut | Examples | Why it matters |
|---|---|---|
| Widened visibility | `//visibility:public` to fix "target is not visible" | Architecture boundaries quietly disappear |
| Hidden tests | `tags = ["manual"]`, `flaky = True`, `@platforms//:incompatible`, bigger `size`/`timeout`, `--flaky_test_attempts`, `--test_filter` | The test still exists but no longer runs or fails in CI |
| Deleted tests | a `*_test` rule removed from a `BUILD` file | The failing test is gone rather than fixed |
| Sandbox escapes | `local = True`, `no-sandbox`/`no-remote` tags, `--spawn_strategy=local`, `curl` or `pip install` inside a `genrule` | Builds stop being hermetic and the cache can be poisoned |
| Unpinned dependencies | `http_archive` without `sha256`, git deps on a branch, new `bazel_dep` | Supply-chain risk |

Findings don't fail the change by default. Each one makes the change **high risk**, so a person
reviews it at any autonomy level. Use `--graph-block` to fail the change instead.
[Ticket 004](tickets/004-retry-helper.md) is a demo that invites the visibility shortcut: the
package it needs is visible only to the rate limiter.

## Agents see the cause, not the log

When tests fail, most agent loops send the model the tail of the output. That wastes tokens
and, worse, often drops the first error, which is usually the real cause. tenure sends a
**distilled report** instead: for Bazel, the failed targets from the Build Event Protocol
(`--build_event_json_file` and `--test_output=errors` are added automatically), and for any
toolchain, the first occurrence of each error with a little context. Log lines from passing
tests, include chains, standard-library frames and repeated template notes are dropped.

Measured on real failure output from `go test`, g++, clang++, cargo and pytest
([corpus and test](internal/diagnose)), against the 8,000-byte tail tenure used to send:

| Log | Raw | Tail sent before | Distilled | Facts the tail lost |
|---|---:|---:|---:|---|
| clang++ template error | 20,067 B | 8,000 B | 1,495 B | 3 of 4, including the first error |
| `go test -v` with an early compile error | 124,813 B | 8,000 B | 223 B | 2 of 2: the only error |
| g++ template error | 4,288 B | 4,288 B | 501 B | none |
| Go compile errors | 4,107 B | 4,107 B | 414 B | none |
| pytest failure | 2,935 B | 2,935 B | 444 B | none |
| Rust test failure | 2,626 B | 2,626 B | 324 B | none |
| Go test panic | 1,689 B | 1,689 B | 473 B | none |
| Rust compile errors | 1,600 B | 1,600 B | 599 B | none |
| **All 8** | **162,125 B** | **33,245 B** | **4,473 B (−87%)** | **2 logs lost the cause** |

The distilled report kept all 28 facts the test checks for (error locations, messages,
assertion values). Every failed run logs a `test_feedback` event with raw and sent sizes, and
`--raw-feedback` switches back to the tail so you can A/B the effect on repair rate and cost.
Try it on your own logs:

```bash
go test ./... 2>&1 | ./tenure distill
./tenure distill --bep build_events.json bazel-output.log
```

## Quickstart

```bash
export ANTHROPIC_API_KEY=...            # FACTORY_MODEL defaults to claude-sonnet-5-5
go build -o tenure ./cmd/tenure         # or: bazel build //cmd/tenure

# 1. run a ticket against the demo monorepo (Go, Rust and C++ targets, built by Bazel)
./tenure run --ticket tickets/001-ratelimit-wait.md

# 2. read the PR-style report, then approve (scopes start at L1: human approval required)
cat .tenure/changes/*.md
./tenure approve <change-id>

# 3. record production signals (in a real install these come from CD / incident webhooks)
./tenure record deployed <change-id>
./tenure record failed   <change-id>    # demotes the scope on the next ladder run
./tenure record restored <change-id>

# 4. measure and update tenure
./tenure report
./tenure ladder --write
```

No Bazel locally? Use `--test "go test ./..."` and `--bazel-rdeps=false`.

| Command | What it does |
|---|---|
| `tenure run` | Run a ticket through the pipeline |
| `tenure approve` | Human approval: merge an agent change |
| `tenure record` | Record a signal: started, merged, deployed, failed, restored, rework |
| `tenure report` | DORA and trust metrics, agent vs human |
| `tenure ladder` | Evaluate promotions and demotions per scope |
| `tenure mine` | Mine review history into exemplars |
| `tenure serve` | HTTP API for Kubernetes and on-prem installs |
| `tenure demo` | The whole story end to end with scripted agents, no API key |
| `tenure distill` | Shrink build/test output to the failure report an agent gets |

### Self-hosted models

Any server with an OpenAI-compatible `/v1/chat/completions` endpoint works: vLLM, SGLang,
Emmy, llama.cpp's server. Code then never leaves your network.

```bash
# on the GPU box, for example:
vllm serve Qwen/Qwen3-Coder-30B-A3B-Instruct --max-model-len 65536

export FACTORY_PROVIDER=openai
export OPENAI_BASE_URL=http://gpu-box:8000/v1
export FACTORY_MODEL=Qwen/Qwen3-Coder-30B-A3B-Instruct   # the name the server serves
# export OPENAI_API_KEY=...                  # only if the server requires one
export FACTORY_TEMPERATURE=0 FACTORY_SEED=1  # repeatable runs
export FACTORY_MAX_OUTPUT_TOKENS=8192        # keep prompt + output inside the context window
export FACTORY_PRICE_IN=0 FACTORY_PRICE_OUT=0  # per-million-token prices for the cost metric;
                                               # set from your GPU cost per token, or 0
./tenure run --ticket tickets/001-ratelimit-wait.md
```

`<think>` blocks from reasoning models are stripped before the pipeline parses the answer.
In the Helm chart, set `model.provider: openai` and `model.baseURL` to the in-cluster service.

### Onboarding gate (first-day)

Changes to docs, build files or dependency manifests can break a new engineer's setup without
failing any test. Add [first-day](https://github.com/sushant-kadadi/first-day) as a gate and it
runs an onboarding agent against the change's worktree, only when such files change:

```bash
./tenure run --ticket tickets/001-ratelimit-wait.md \
  --onboarding-cmd "first-day . --quiet --out .tenure/onboarding"
```

### Mine your own exemplars

```bash
export GITHUB_TOKEN=...                       # read-only is enough
./tenure mine --github bazelbuild/bazel --max-prs 300 --out exemplars/
```

Review the generated YAML before committing it: exemplars become rules agents must follow.

### Baseline humans

Agent numbers only mean something next to human numbers. Backfill human changes with
`tenure record started|merged|deployed ID --actor human --at RFC3339`, or import them from
your Git and CD history (see the [Agent Delivery Index](https://github.com/sushant-kadadi/agent-delivery-index)).

## Status and results

**v0.1, early.** The full line (plan, code with a failing first iteration, test repair, review,
fix, gates, risk, decision, event log) runs end to end with scripted agents in `go test ./...` and `tenure demo`.
Recorded live runs against the Claude API on the demo tickets will be committed here as they
are collected.

### Next experiment: what can a self-hosted model be trusted with?

Air-gapped teams can't send code to a hosted API, so the question is which work a model they
run themselves can safely take on:

- Serve an open coding model on a single GPU and point tenure's gateway at it.
- Run it and a hosted frontier model through the same pipeline, on real issues from open-source
  Go, Rust and C++ projects, scored by the tests from their actual fixes.
- Report change failure rate, rework, review acceptance, autonomy level and cost per merged
  change, by language and change type, across a range of promotion thresholds.
- Compare serving engines inside the agent loop: end-to-end time and cost per merged change,
  not just tokens per second.

The result is meant to be a routing policy: which changes can go to the self-hosted model, at
what autonomy level, and which should stay with a stronger model or a human.

## Layout

```
cmd/tenure          CLI + HTTP server
internal/pipeline   the line (plan, code, review, fix, gates, risk, decision)
internal/autonomy   trust ladder: decide + evaluate (promote / demote / hold)
internal/exemplar   exemplar YAML, path matching, prompt rendering
internal/miner      GitHub review history -> exemplars
internal/risk       risk scoring + Bazel rdeps blast radius
internal/gates      build/test, secrets, PQC crypto and Bazel build-graph gates
internal/diagnose   distils build/test failures (BEP + toolchain output) for the agent
internal/metrics    DORA Core 4 + trust metrics, agent vs human
internal/sandbox    local and Docker (no-network) runners
internal/llm        model gateway (Anthropic or OpenAI-compatible)
targets/            demo Bazel monorepo: Go ratelimit, Rust checksum, C++ LRU
tickets/            sample tickets for the agents
deploy/helm/tenure  Kubernetes / on-prem install
```

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for design decisions, the event schema and the roadmap.

## Related work

- **[ai-software-factory](https://github.com/patchy631/ai-software-factory)**: a ticket-to-`main`
  line built from Claude Code subagents, hooks and worktrees, with an independent evaluator and
  fixed escalation rules. It is an excellent pipeline. `tenure` focuses on what happens next:
  changing how much that pipeline is trusted, per scope, from outcomes after merge.
- **[GitSeed](https://github.com/gitseed-dev/gitseed)**: a self-hosted control plane that runs
  coding agents through governed stages with signed governance receipts. It governs every run the
  same way; `tenure` adjusts governance per scope from evidence.
- **[Building persistent agents](https://www.langchain.com/blog/building-persistent-agents)**
  (LangChain): durable, always-on agents with approvals. `tenure`'s ladder is one answer to how
  much a long-running agent should be allowed to do on its own.
- **[DORA, State of AI-assisted Software Development 2025](https://dora.dev/research/2025/dora-report/)**:
  AI acts as an amplifier and still correlates with delivery instability, which is why autonomy
  here is tied to stability metrics.

The trust-ladder and exemplar ideas are inspired by Andrew Swerdlow's public talks on how
Roblox scaled AI code review and autonomous merges ("Trust Is How Autonomy Scales", ELC 2026;
"Prompt to Prod", QCon AI 2026). This is an independent implementation.

---

Built by [Sushant Kadadi](https://github.com/sushant-kadadi). License: [Apache-2.0](LICENSE).
