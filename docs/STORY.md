# The end-to-end story

AI made code cheap. It didn't make *shipping* cheap. Large studies of AI coding tools find
the same thing: commits and pull requests go up a lot, but delivered work barely moves. The
work moves into review, CI, security and production risk, and that is where platform teams
live.

This repository and its two companions are one argument, built as working software:
**you can let agents ship more, safely, if autonomy is earned from evidence and every
change passes the same gates whoever wrote it.**

| Project | Question it answers | Role in the factory |
|---|---|---|
| [first-day](https://github.com/sushant-kadadi/first-day) | Can a newcomer, human or agent, get this repo building from its docs? | Inner loop: environment readiness, onboarding gate |
| **tenure** (this repo) | How much should we trust an agent to change *this part* of the codebase? | Outer loop: plan → code → review → gates → risk → autonomy |
| [agent-delivery-index](https://github.com/sushant-kadadi/agent-delivery-index) | Across real open-source repos, what happens after an agent's PR merges? | Measurement: industry baseline for agent vs human outcomes |
| [pqc-inventory](https://github.com/sushant-kadadi/pqc-inventory) | Where does this code depend on quantum-vulnerable crypto? | Security gate: crypto inventory in CI |

## The map

```mermaid
flowchart LR
  subgraph inner["Inner loop"]
    T[Ticket] --> P[Plan agent]
    P --> C[Code agent]
    C <--> B[Build + test<br/>Bazel, sandboxed]
  end
  subgraph outer["Outer loop: gates nobody skips"]
    C --> R[Review agent<br/>follows exemplars]
    R --> G[Gates<br/>build-test · secrets · PQC crypto · Bazel graph · onboarding]
    G --> K[Risk<br/>size · sensitive paths · Bazel blast radius · warnings]
    K --> D{Autonomy decision<br/>scope level × risk}
  end
  D -->|low risk, L2+| M[Auto-merge]
  D -->|anything else| H[Human approves]
  M --> PROD[Deploy]
  H --> PROD
  PROD -->|deploy / incident / restore| E[(Event log)]
  T -.-> E
  E --> X[DORA Core 4 + trust metrics<br/>agent vs human]
  X --> L[Trust ladder<br/>promote / demote per scope]
  L -.-> D
  ADI[agent-delivery-index<br/>public baseline] -.-> X
  FD[first-day<br/>onboarding agent] -.-> G
```

## See it in five minutes

```bash
go build -o tenure ./cmd/tenure
./tenure demo
```

No API key needed: scripted agents stand in for the model, and everything else is real (git
worktrees, `go test`, the gates, risk scoring, the event log and the ladder). What to say at
each act:

1. **A ticket goes down the line.** The first code attempt doesn't compile; the repair loop
   feeds the compiler error back and the second attempt passes. The review agent cites a
   team exemplar ("table tests cover boundaries"), and the fix round addresses it. The scope
   is at L1, so a human approves. *Point: agents get the same feedback loops engineers do,
   and judgment is written down as exemplars mined from review history.*
2. **Trust is earned from evidence.** History is backfilled: 20 agent changes in the scope
   with 0% change failure and 76% review acceptance, next to a human baseline. The ladder
   promotes the scope to L2. *Point: autonomy is per scope and per evidence window, not a
   global switch. Ceilings keep `policy/`, auth and deploy config supervised forever.*
3. **Earned autonomy.** A low-risk change in that scope merges with no human. *Point: this is
   where the throughput comes from: humans stop rubber-stamping the boring 70%.*
4. **Risk can only add humans.** Same scope, same L2, but the change adds RSA/ECDSA. The PQC
   gate warns, risk goes to medium, and the change goes to a human. *Point: the ladder only
   ever grants autonomy for low-risk work. Gates and risk can't be argued with.*
5. **Production says no.** The auto-merged change causes an incident; the next ladder run
   demotes the scope to L1. *Point: trust is a control loop, not a one-time decision. Agents
   can't promote themselves, because policy files are high-risk paths.*
6. **Measured.** DORA Core 4 plus trust metrics (review acceptance, rework, abandon rate,
   tokens and dollars per merged change), agent vs human, from one event log.

## Design decisions I'd defend in a review

| Decision | Why | Cost |
|---|---|---|
| Autonomy per scope, earned from a rolling window | Matches how orgs actually extend trust; limits blast radius of a bad promotion | Needs enough changes per scope to say anything |
| Risk can only add humans | Keeps the failure mode boring: worst case is a human review we didn't need | Some low-value reviews remain |
| Exemplars mined from review threads | The team's judgment already exists in review history; docs don't capture it | Mined rules need human curation before they bind agents |
| Bazel `rdeps` as the risk oracle | Exact blast radius instead of guessing from file paths; hermetic builds make agent test results reproducible | Needs a Bazel monorepo (falls back to +10 "unknown") |
| One append-only event log | One source of truth for metrics *and* the ladder; trivially auditable | Swap JSONL for ClickHouse/Postgres at volume |
| Same gates for agents and humans | Agents aren't a special class of contributor; gates measure changes, not authors | Gate quality limits everything |
| No third-party Go deps, one binary | Air-gapped and on-prem installs; small supply-chain surface | More hand-written code (e.g. YAML subset parser) |
| first-day as a gate, only on docs/build changes | Onboarding breaks silently; checking it on every change would be slow and expensive | Doesn't catch environment drift outside the repo |

## Questions I expect, with short answers

**Why not let agents merge everything that passes CI?** CI says the code does what the tests
say. It doesn't say the tests are right, the change is wise, or the blast radius is small.
Autonomy has to track *outcomes in production*, which is what the ladder does.

**Can the agent game the metrics?** It can't write the policy, exemplars, CI or build files
without that change being high-risk and human-reviewed. The ladder reads production signals
(deploys, incidents, reverts), which the agent doesn't control. Review acceptance is the
softest signal, so it has the lowest weight in promotion.

**What does this cost?** Every stage records tokens and dollars, and `tenure report` shows
cost per merged change next to the human baseline. The next lever is model routing per
stage: a small model for review triage, a strong model for code.

**What breaks at scale?** The JSONL log (move to ClickHouse), single-repo scope (needs a
multi-repo control plane), and exemplar quality (needs evaluation: replay held-out PRs and
measure acceptance before and after a rule change).

**Where would you start in a real org?** Read-only first: run `tenure report` on existing
Git/CD history to baseline human DORA, then turn on agents at L0/L1 in two or three
low-risk scopes with owners who want it, and let the ladder do the rest.

## Where this comes from

I led developer platform and developer experience at Splunk for an engineering org of about
2,500–3,000 engineers: CI/CD running 1M+ tests a day, migrations from Perforce to Git and
from Jenkins to GitLab, Bazel adoption, cloud development environments that cut onboarding
from days to hours, DORA/SPACE measurement, and software supply-chain security work for
Executive Order 14028. We also rolled out AI coding tools to a few hundred engineers, and
couldn't answer the question every executive asked: *did delivery get better?* These
projects are my answer to that question, built from the parts I know best.

## Status: what's real and what's next

| Area | Status |
|---|---|
| Factory line, gates, risk, ladder, metrics, event log | Working; end-to-end tests with scripted agents (`go test ./...`) and `tenure demo` |
| Live runs on the Claude API | Supported (`tenure run`); published results on the demo tickets are next |
| Exemplar mining from GitHub review history | Working (`tenure mine`) |
| first-day onboarding gate | Working (`--onboarding-cmd`), runs only on docs/build changes |
| Kubernetes / on-prem | Helm chart; model gateway URL configurable |
| GitHub/GitLab PRs and deploy/incident webhooks | Roadmap |
| Exemplar evals (replay held-out PRs) | Roadmap |
| Remote dev environment takeover (Coder) | Roadmap |
