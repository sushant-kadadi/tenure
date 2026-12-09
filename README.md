# tenure

**An agentic software factory where AI agents earn autonomy through rules, gates and production signals.**

Code is cheap now; judgment isn't. Most "AI coding" setups give an agent either no autonomy
(autocomplete) or all of it (YOLO merges). `tenure` treats autonomy the way engineering orgs
treat a new hire: start supervised, earn trust from evidence, lose it when production says so.

```
ticket ─▶ plan ─▶ code ⇄ build/test ─▶ review ⇄ fix ─▶ gates ─▶ risk ─▶ autonomy decision
            agents follow exemplars        (secrets, PQC   (Bazel      (suggest │ needs human │
            mined from past code review     crypto, tests)  blast        auto-merge │ auto-deploy)
                                                            radius)
                    every stage ─▶ event log ─▶ DORA + trust metrics ─▶ tenure ladder (promote/demote)
```

## Why it's different

| Idea | What tenure does |
|---|---|
| **Autonomy is earned per scope** | An L0–L3 ladder per area of the codebase (`targets/go`, `payments`, ...). Promotion needs N recent agent changes that meet thresholds on change-failure rate, rework, review acceptance and abandon rate. Any production failure demotes immediately. Ceilings keep sensitive scopes (policy, auth) supervised forever. |
| **Judgment as code: exemplars** | `tenure mine` pulls review comments from a repo's merged PRs, clusters them with a model and writes YAML rules ("exemplars") that the coding and review agents must follow. The institutional knowledge lives in review threads, not docs. |
| **Risk decides who looks** | Medium/high-risk changes always get a human, whatever the level. Risk combines size, sensitive paths, missing tests, gate warnings and the **exact Bazel reverse-dependency blast radius** (`bazel query rdeps`). |
| **Gates nobody skips** | Build+test, secrets, a **post-quantum crypto gate** that flags new RSA/ECDSA/ECDH/Ed25519 and weak primitives in Go, Rust, C++ and Python (warn or block), and an optional **onboarding gate** ([first-day](https://github.com/sushant-kadadi/first-day)) for docs and build changes. |
| **Measured, agent vs human** | Every stage writes to one event log. `tenure report` gives DORA Core 4 plus trust metrics (review acceptance, rework, abandon rate, tokens and $ per merged change), split by agent and human. |
| **Runs anywhere** | One Go binary, no third-party Go dependencies. CLI for laptops, `serve` + Helm chart for Kubernetes, Anthropic API or any OpenAI-compatible server (vLLM, SGLang, Emmy), so on-prem / air-gapped installs can run their own open-weight model, Docker sandbox with no network by default. |

The trust-ladder and exemplar ideas are inspired by Andrew Swerdlow's public talks on how
Roblox scaled AI code review and autonomous merges ("Trust Is How Autonomy Scales", ELC 2026;
"Prompt to Prod", QCon AI 2026). This is an independent implementation.

## See it in five minutes, no API key

```bash
go build -o tenure ./cmd/tenure
./tenure demo
```

Six acts on a throwaway repo: a ticket goes down the line (with a failing first attempt and a
review round), a human approves it, the scope earns L2 from evidence, a low-risk change
auto-merges, a change adding RSA/ECDSA gets routed back to a human by the PQC gate, and a
production failure demotes the scope. Scripted agents stand in for the model; worktrees,
`go test`, gates, risk, the event log and the ladder are all real. See
[docs/STORY.md](docs/STORY.md) for the end-to-end narrative across tenure,
[first-day](https://github.com/sushant-kadadi/first-day) and
[agent-delivery-index](https://github.com/sushant-kadadi/agent-delivery-index).

## Quickstart

```bash
export ANTHROPIC_API_KEY=...            # from platform.claude.com/settings/keys; FACTORY_MODEL defaults to claude-sonnet-5-5
# export ANTHROPIC_WORKSPACE_ID=...     # only if your key isn't scoped to a single workspace
go build -o tenure ./cmd/tenure         # or: bazel build //cmd/tenure

# 1. run a ticket against the demo monorepo (Go, Rust and C++ targets, built by Bazel)
./tenure run --ticket tickets/001-ratelimit-wait.md

# 2. read the PR-style report, then approve (scope starts at L1: human approval required)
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
your Git/CD history (see the Agent Delivery Index project).

## Autonomy ladder

| Level | Low-risk change | Medium/high-risk change |
|---|---|---|
| L0 suggest-only | agent comments, human writes | same |
| L1 PR + approval *(default)* | agent PR, human approves | agent PR, human approves |
| L2 auto-merge | merges without a human | human approves |
| L3 auto-deploy | merges and deploys | human approves |

Policy lives in [`policy/autonomy.json`](policy/autonomy.json). Changes to `policy/`,
`exemplars/`, CI and build files are themselves high-risk, so agents can't grant themselves tenure.

## Layout

```
cmd/tenure          CLI + HTTP server + `tenure demo`
internal/pipeline   the factory line (plan, code, review, fix, gates, risk, decision)
internal/autonomy   trust ladder: Decide + Evaluate (promote / demote / hold)
internal/exemplar   exemplar YAML, path matching, prompt rendering
internal/miner      GitHub review history -> exemplars
internal/risk       risk scoring + Bazel rdeps blast radius
internal/gates      build/test, secrets, PQC crypto gates
internal/metrics    DORA Core 4 + trust metrics, agent vs human
internal/sandbox    local and Docker (no-network) runners
internal/llm        model gateway (Anthropic Messages API or OpenAI-compatible, configurable base URL)
targets/            demo Bazel monorepo: Go ratelimit, Rust checksum, C++ LRU
tickets/            sample tickets for the agents
deploy/helm/tenure  Kubernetes / on-prem install
```

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for design decisions and the roadmap.

## Status

v0.1, early. The full line (plan, code with a failing first iteration, test repair, review,
fix, gates, risk, decision, event log) runs end to end with scripted agents in
`go test ./...` and `tenure demo`. Live runs against the Claude API on the demo tickets, and results on real
tickets, will be published here as they're collected. Built by [Sushant Kadadi](https://github.com/sushant-kadadi).

### Next experiment: what can a self-hosted model be trusted with?

Air-gapped teams can't send code to a hosted API, so the question is which work a model they
run themselves can safely take on. The plan:

- Serve an open coding model on a single GPU and point tenure's gateway at it (see
  [Self-hosted models](#self-hosted-models)).
- Run it and a hosted frontier model through the same pipeline, on real issues from open-source
  Go, Rust and C++ projects, scored by the tests from their actual fixes.
- Report change-fail rate, rework, review acceptance, autonomy level and cost per merged change,
  broken down by language and change type, across a range of promotion thresholds.
- Compare serving engines inside the agent loop (end-to-end time and cost per merged change,
  not just tokens per second).

The result is meant to be a routing policy: which changes can go to the self-hosted model, at
what autonomy level, and which should stay with a stronger model or a human.

License: [Apache-2.0](LICENSE)
