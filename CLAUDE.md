# Chronicle MCP — Developer Guide

## Project overview

Chronicle MCP is a persistent knowledge graph for Claude Code. Go binary, SQLite storage, embedded admin dashboard. Published to npm as `@alexdx/chronicle-mcp`.

Two repos:
- **chronicle-core** (this repo) — single-repo graph engine, CLI, MCP server, dashboard
- **chronicle-pro** (`../chronicle-pro`) — multi-repo federation, extends core

## OSS vs Pro — what goes where

This repo is the open-source core. Chronicle Pro is a separate private repo that imports core as a dependency.

**Rule of thumb:** if it works with one `.depbot/` database, it belongs in core. If it needs multiple databases or cross-repo awareness, it belongs in pro.

### Core (this repo) — OSS

| Feature | Why it's here |
|---------|---------------|
| Graph engine (`graph/`) | Single-repo BFS, impact, path queries |
| Store (`store/`) | SQLite schema, node/edge/evidence/alias CRUD |
| Registry (`registry/`) | Type system — layers, node types, edge types, derivation kinds |
| Validation (`validate/`) | Key normalization, input validation |
| CLI (`internal/cli/`) | `chronicle scan`, `import`, `query`, `alias`, etc. |
| MCP server (`internal/mcp/`) | 25+ tools for Claude (import, query, evidence, diagrams) |
| Admin dashboard (`admin/`) | Overview, graph explorer, language, settings, diagrams |
| `external` node status | Boundary marker — node exists but is defined elsewhere |
| `node_aliases` table | Name/DNS/topic aliases for resolution |
| `GraphQuerier` interface | Abstraction that pro implements for federation |
| `GraphDiscoverer` interface | Abstraction for finding `.depbot/` dirs |
| `manual_resolution` source kind | General evidence kind, not enterprise-specific |

### Pro (`../chronicle-pro`) — private

| Feature | Why it's there |
|---------|----------------|
| `FederatedGraph` | Cross-repo BFS — resolves external nodes, continues traversal into other repos |
| `MultiRepoDiscoverer` | Scans a workspace directory for multiple `.depbot/` dirs |
| Federated MCP server | Same tools as core but backed by FederatedGraph |
| Federated admin dashboard | Core dashboard + federation bar, federation tab, repo selector, resolve UI |
| Manual resolution flow | Writes alias on target node (target repo) + evidence on external (source repo) |
| Cross-repo impact analysis | Impact traversal that crosses repo boundaries via external node resolution |

### Boundary decisions

- **Interfaces in core, implementations split.** `GraphQuerier` is in core (both `Graph` and `FederatedGraph` implement it). `GraphDiscoverer` is in core (`SingleRepoDiscoverer` in core, `MultiRepoDiscoverer` in pro).
- **External nodes in core.** The `external` status and `node_aliases` table are core features. A single repo can have external nodes without federation — they just won't resolve until pro connects the dots.
- **Resolution logic in pro.** The `ResolveExternal()` method that matches external nodes against aliases across repos is pro-only. Core stores the data, pro does the matching.
- **Dashboard: one template, slots.** Pro renders core's `index.html` through `admin.RenderDashboard(DashboardSlots)` and injects federation UI at the `SLOT:*` markers (tabs, state, routes, methods, view bar). Add a slot in core rather than forking the file.

## Architecture

```
cmd/chronicle/          CLI entry point
graph/                  Graph engine (public — imported by pro)
store/                  SQLite storage (public)
registry/               Type registry + defaults.yaml (public)
validate/               Key normalization + validation (public)
internal/cli/           CLI commands (internal — not importable by pro)
admin/                  Dashboard server + static/ (public — importable by pro)
live/                   Agent ↔ dashboard channel (live_events, screen state, diagram tail) (public)
snapshot/                Canonical graph.jsonl — encode/decode/export/load/freshness/merge (public)
review/                  Compare two graph versions — diff, classify, impact, findings, renderers (public)
internal/mcp/           MCP server + tools (internal)
internal/manifest/      Domain manifest parsing (internal)
```

Public packages (`graph/`, `store/`, `registry/`, `validate/`) are importable by chronicle-pro. Internal packages are only used by this binary. This is enforced by Go's `internal/` convention.

**CRITICAL: MCP tool registration has TWO places.**
When adding a new MCP tool, you MUST register it in BOTH:
1. `internal/mcp/server.go` → `NewServer()` — used by tests
2. `internal/mcp/middleware.go` → `NewServerWithLogging()` — used by CLI (`chronicle mcp serve`)

If you only add to `server.go`, tests pass but the tool won't appear in production.
If you only add to `middleware.go`, tests won't cover it.

## Certification and answerability

`chronicle_certify` writes one evidence row with `source_kind=certified` (`graph.CertifyTarget`; `AddNodeEvidence`/`AddEdgeEvidence` and `chronicle_evidence_add` refuse that kind). Certification is a label, never proof: `graph.ExistenceEvidence` drops these rows (like `declared`) from trust, the confidence cap and status, `ProofClass`/`viewmodel.ProofOf` do not count them, so a certification neither raises a trust score nor changes the fact-quality (unconfirmed-share) gate, and a `rejected` decision does not deactivate the edge or remove it from impact. `graph.ComputeCertificationStatus` reads the evidence rows of the target: the latest live `certified` decision row (one decision stands per target, whatever its polarity; `CertifyTarget` supersedes the previous one) and the live observation rows beside it. `certified` needs a live non-certified observation beside the decision, otherwise `certified_stale`, and `CertifyTarget` refuses a `certified` decision on a target with no live observation (a `rejected` decision on an unobserved target is allowed). Every reader that asks "is there evidence" skips `certified` rows (`store.IsObservationRow`, SQL `notCertifiedSQL`): retirement of unbacked edges/nodes, evidence coverage and summaries, flow claims, endpoint-ownership, `RetiredNodeIDs`. `certified` is always a valid source kind, also under a project `chronicle.types.yaml`. Snapshots carry the decision, reviewer and `decided_at` of a certified row but never its free-text reason; `rejected` comes only from a negative `certified` row (not from `manual`, `user_feedback` or `manual_resolution`, which agent-callable tools write).

`chronicle_check_answerable` (`mcpserver.EvaluateAnswerability`) takes no directory argument; git is asked in the server's repo dir like `FreshnessReportForDomain`. `answerable` is true only when status is `answerable`; `partial` means a reason was found, `unanswerable` a missing/inactive/rejected target, a failed `require_certified`, or no live nodes in scope. Scope limits the reasons: with `target`, only the target (found, active, has live observation evidence unless it is a manifest infra node, not rejected), the files behind it and its direct edges (stale evidence, failed/unread structural extraction, rules backlog, changed between the scanned commit and HEAD without a recorded read of the current blob), and the scan state of its domain; with `domain`, that domain; with neither, every domain with live nodes. Retired nodes (`RetiredNodeIDs`) and inactive edges are in no reason and no denominator. `freshnessVerdicts` (mcpserver/check_answerable.go) decides each freshness status explicitly: `empty`, `stale`, `diverged` are reasons for a domain question, `fresh`, `structured`, `verified` are not. A tracked file that backs the scope and differs from HEAD in the working tree (`git diff --name-only --relative HEAD`) is a reason unless the graph recorded reading its current blob (file_coverage/evidence blob); a git failure is a reason. `completeness_score` is the share of the domain's live nodes that are neither stale nor without observation evidence. The score is null when there are no live nodes or evidence coverage cannot be read. An unreadable coverage report adds a reason. Malformed metadata on a scan-owned observation counts as incomplete evidence.

## Event journal

Every graph mutation is recorded as a semantic event in `.depbot/events/<domain>.jsonl` (append-only, git-tracked, `merge=union`). The journal is the source of truth; `chronicle.db` is a derived, reproducible cache.

CLI (`internal/cli/journal.go`):
- `chronicle journal init` — bootstrap from an existing db (genesis events)
- `chronicle journal flush` — flush pending outbox events to the jsonl files (`journal status` shows totals)
- `chronicle journal rebuild` — replay journal → fresh db (carry-over of local state + atomic swap)
- `chronicle journal verify` — shadow validator: replay into a temp db, diff against the live db

Sync on open: every command applies journal events the db hasn't seen yet, so events merged in via `git pull` materialize automatically.

**Contributor rules:**
- NEVER mutate `graph_*` tables with raw SQL. Every mutation goes through the instrumented store methods so it journals. Scan-lab runs `journal verify` as a shadow validator — raw-SQL mutations make replay diverge and fail it.
- Trust/confidence are derived from evidence (asserter-tier caps, verification promotion) and recomputed on read — never journaled. If a choke point forces a status, it must adjust the evidence in the same write so the derived state stays coherent.

## Graph snapshot + review

`.depbot/graph.jsonl` is the committed, canonical state of the graph — one current record per
node/edge/term/coverage entry, evidence with file/blob/line-range. `chronicle graph update` writes
it from the local database; `chronicle graph status`/`show` report freshness and the nearest graph
version in a revision's git history; `chronicle graph migrate` backfills blobs from an
already-committed event journal. Conflicts on the file regenerate the disputed records instead of
a text merge (`.gitattributes` registers a `chronicle-graph` merge driver via `chronicle graph merge`).
Snapshot export and load discard recomputable signal and derived-flow evidence, including signal
rows in older snapshots. Load rebuilds flow evidence and initializes evidence metadata to an empty JSON object.
Profile glob validation caps a pattern at 4096 bytes and 128 segments. The segment-wise matcher
collapses consecutive `**` and backtracks only to the most recent globstar.

`chronicle review <base>...<head>` compares two committed graph versions (no LLM). The JSON report
holds everything: what changed (added/removed/changed/touched facts), what it means (`ChangeClassifier`: integration/producer/
consumer/contract changes, direction-aware), who it may affect (`ImpactAnalyzer`, collapsed to
services/domains), and what the graph does not know (files changed after their last scan). See
`docs/superpowers/specs/2026-09-25-graph-snapshot-contract-design.md` and
`2026-09-25-review-engine-design.md` (outer repo).

**The merge request comment is `ReviewResult.Points` and nothing else** (`review/points.go`, `render_markdown.go`,
24.12.2026; before it the comment on a small merge request had 500 to 5000 words of imports, tables and
diagrams nobody read). A point is a change at the border of the code: an endpoint, an event, a stored model or
field, an exported name other repositories import, a call to another repository, an outside system. Rules:
- *The diff's own lines state it.* A fact counts only when its cited line is inside a hunk, or, for a row without
  a line, when its file was created or deleted by the diff or its name stands on an added or removed line
  (`diffLines`, `gitdiff.FileHunks.Added/Removed`). A graph also differs because a model answered differently:
  that is never a point. Stale rows still stand for the side they are on.
- *Users come with it.* `ActionRemoved` with users and `ActionBehind` (the endpoint stays, the code that answers
  it changed and somebody else uses it) are "Check before merging"; the rest is "What else changes", one line per kind,
  8 names and a count. Uses between repositories come from `CrossingQuerier.Crossings()` (Pro: the rows of
  `chronicle_repo_calls`, plus the repositories that share an event channel).
- *Two sides are compared by what a caller sees*: domain, method and path shape (a parameter's name, its spelling and a
  trailing slash do not count, `ANY` answers every method); a renamed route file moves its route; an edited schema line is
  no new field; tests are never users, senders or callers. `Crossings()` is not cut at the 400 rows of the tool.
- *What it could not see is one line each*: changed files nobody read, `Unseen` repositories, `CrossingsError`.
- A comment must begin with `### Chronicle review`: pipelines find their own note by it. `MarkdownOptions.FileURL`
  links names to lines (`FileURLFromEnv` in CI); `Plain` is for a caller that escapes HTML.
`chronicle graph restore` materialises a committed snapshot into a fresh local database, the first
step of a CI job that has no scan history. It reads `.depbot/graph.jsonl` from the working tree, or
from a revision with `--at <rev>`; `--merge-base-with <rev>` resolves `--at` as the merge base of the
two (CI: `--at origin/main --merge-base-with HEAD`). It refuses to replace an existing database
unless `--force` is given. It also registers one structural "restore" scan revision per domain
(trigger `ci_pipeline`, metadata kind `restore`) pinned to the snapshot's commit, so `chronicle
refresh` diffs from that commit, and it marks the on-disk event journal as consumed. A restored
database numbers its revisions from 1 again, so a successful restore removes `.depbot/scan-outbox/`
and `.depbot/scan-work/`: left there, the checkouts of the database it replaced (or of one deleted
by hand) would be committed as the new revision 1's answers and satisfy obligations no wave of the
run claimed. `extract` reports every file whose obligation was open when it started: one no wave
read is `skipped` with the reason, never left out.

`chronicle extract` re-extracts with an LLM the files a range touched. It diffs from the merge base
of `--base` and `--head` (like `review A...B`), adds the graph neighbourhood of the changed files
within `--radius` (default 1), and caps the read set by `--max-files` (80) and `--max-bytes` (1 MiB).
`--plan` prints that plan as JSON and calls no model; `--files` and `--plan-file` override it.
`--model` takes `anthropic:<model>`, `gemini:<model>`, `openai:<model>` (any OpenAI-compatible
server via `OPENAI_BASE_URL`), `openrouter:<model>`, `ollama:<tag>`, `claude-code:<model>` or `fake:<dir>` (default
`$CHRONICLE_MODEL`, else the built-in Anthropic model); keys come from `ANTHROPIC_API_KEY`,
`GEMINI_API_KEY` (`GOOGLE_API_KEY` also works), `OPENAI_API_KEY`, `OPENROUTER_API_KEY`; Ollama needs
none (`OLLAMA_HOST`). `claude-code:<model>` (`llm/claudecode.go`; `haiku`, `sonnet` or a full id) runs on a Claude
subscription instead of a metered key: one `claude -p` process of the unmodified Claude Code binary per request
(`CLAUDE_CODE_BIN` picks it), signed in by a local login or by `CLAUDE_CODE_OAUTH_TOKEN` from `claude setup-token`
in CI. A request is one turn with no tools, MCP servers, settings or session, in an empty directory of its own, the
system prompt in a file. Of the calling shell's variables the process gets no `ANTHROPIC_*` (print mode would bill a
key, or send the request and the credential to another endpoint), no `CLAUDECODE` and no `CLAUDE_CODE_*` other than
the credential (`CLAUDE_CODE_OAUTH_*`) and the client certificate (`CLAUDE_CODE_CLIENT_*`): a request is a session of
its own, the same from an agent's shell, a terminal and CI (`claudeCodeDropsEnv`). A binary that is signed in to
nothing is `ErrNoKey` (exit 3, skipped), a missing binary is an error, and the token is cut out of any error text.
The cost of such a run is `unknown` whatever the model's name (`llm.Unmetered`, `llm.CostOf`): the subscription is
not billed per call. OpenRouter reports the cost of every call, which `usage.json` carries as is. Without a key it prints `{"error":...,"skipped":true}` and exits 3,
so a pipeline can tell "skipped" from "failed". `--usage-out <file>` writes the full run result
JSON (token usage included).

`chronicle review --head-snapshot <file>` reads the head graph from a snapshot file instead of the
head revision's committed one (freshness is still judged against the head revision's tree), which is
how CI reviews a graph it just rebuilt. `--bundle <zip>` also writes a review bundle: both graphs,
the JSON and Markdown reports, a manifest, and the `--usage` JSON if given. `chronicle review import
<zip>` unpacks a bundle into `<chronicle dir>/reviews/<base>..<head>/` and publishes its full
diagram, with the changed and affected marks, to the local dashboard. A review with no changed
relationships has nothing to diagram: the bundle is still unpacked, nothing is published, exit 0.

`chronicle review narrate --review <review.json> [--changed <file>] [--model ...] [--max-words 120] [--out <file>] [--usage-out <file>]`
asks a model to read the deterministic review and write one short paragraph: what the change means, what may be
affected, what to test. The comment of `chronicle review` does not include it; a pipeline that posts it must keep the note that a model wrote it (heading
"What this means (model's reading)" plus a footer naming the model); the tables stay the facts. Cost is about
1-5 cents per call. Same `--model` resolution and exit codes as `extract` (3 = no key, prints `skipped`); CI treats
a failure as optional. The `fake:` backend keys fixtures by `Review: <head commit>` (`Review__<commit>.json`).

CI shape on a merge request: `graph restore --at origin/main --merge-base-with HEAD` → `refresh` →
`extract` → `graph update` → `review --head-snapshot <fresh graph> --bundle`. On the default branch
the same update runs, followed by a bot commit of `.depbot/graph.jsonl`. Two properties to keep in
mind. A restored database carries no journal events, so `journal verify` on it diverges; that is
expected. And the contents of a merge request's files reach the model, so an MR can influence its
own review; the facts it can produce are bounded by the fact schema and by resolution against the
graph, and nothing from them is ever executed.

**Graph publications (team mode, spec 2026-10-10-team-chronicle-server-design.md).** Besides the
in-tree `.depbot/graph.jsonl`, a graph version can live as a *publication commit* on a branch
`chronicle/graphs/<code-branch>` (one commit per published snapshot, trailers `Chronicle-Code-Sha`,
`Chronicle-Snapshot-Id`, `Chronicle-Code-Ref`, `Chronicle-Base`, `Chronicle-Schema`, `Chronicle-Force`)
or `chronicle/heads/<code-sha>` (one MR head). Records with duplicated or multi-line trailers are
skipped with a warning.

`snapshot.ResolveVersion` / `ResolveVersionWith(repoRoot, rev, ResolveOptions{IncludeHeads, Verifier})`
is candidate-first. With no `chronicle/graphs/*` refs and no requested head refs it goes straight to
the in-tree history and never loads the trust list. Otherwise it collects candidates from the chain
refs (a local chain ref is ignored when its remote-tracking twin exists) without signature checks, orders them by position in
`git rev-list --topo-order <rev>`, then ref order, then distance from the tip (a requested head ranks
first at its own sha), and verifies signatures only for chain candidates, one at a time, until one is
trusted. Heads named in `IncludeHeads` are accepted without signature checks (CLI: `graph show` /
`graph status --include-head <sha>`). If no candidate is accepted, the in-tree history is the
fallback. `graph show` JSON carries `source`, `code_sha`, `snapshot_id`, `ref`, `signature`;
`chronicle doctor` prints a "graph publications" section.

Trust: `snapshot.LoadVerifier` is fail-closed. It reads `publishers` from the manifest at the origin
default branch (`snapshot.DefaultBranchRef`: origin/HEAD, then the branch the environment names, then
refs/remotes/origin/main; if an `origin` remote exists but none resolves, it errors (fail-closed); only without an
`origin` remote does it fall back to local `main`, then `HEAD`), never from the working tree. A CI clone has no
origin/HEAD, so the CI names the branch: `CHRONICLE_DEFAULT_BRANCH` (any CI), then `CI_DEFAULT_BRANCH` (GitLab sets
it in every job). A named branch that is not fetched is an error, and origin/main is not tried in its place. Refs are
checked with `git show-ref --verify` and the manifest is read from the resolved commit id: `rev-parse` would let a tag
that spells `refs/remotes/origin/<branch>` stand in for a branch that is not there. Only when the manifest is absent or has no publishers does it return TrustAll (with
a warning). With publishers, only chain commits with a good SSH signature from `allowed_signers`
count. Heads are never signed. `Verifier.GitArgs()` supplies `gpg.ssh.allowedSignersFile` /
`revocationFile`, and signatures are checked through `git log` with `%G?`.

`snapshot.ContentID` (`ContentIDFiles(Files{Graph, Domain, Types, Profile})`) is the content identity (sha256 over the re-encoded graph
with `Seq=0`, manifest, types and, for a version 2 snapshot, `profile.json`); it errors on input without a snapshot header or with an unrecognized format, and must be computed from
exported files, not from a store.

Profile, dependencies, packs, coverage version (layered headless scan; `chronicle scan --full --out <dir>`
builds it, `--profile-model <spec>` picks the profiling model, `--no-profile` takes the seed): a snapshot
build runs inventory -> deps (deterministic manifest parsing) -> profile (one model request, asked again with a doubled output budget when the
answer is cut off, `scan.RequestProfileRules`; on any failure the deterministic seed, with `seed_reason` and a
`profiling model failed` quality warning) -> packs catalog (project > fleet > builtin, one pack per id) ->
extraction by layers (contracts, structure, integrations, tests) -> layer checks. The coverage version of an
extracted file is `fact-schema@N+packs:<hash>` (hash over the applied packs' `id@version`), so changing a pack
makes only the files it covers stale. `.depbot/profile.json` is the fourth snapshot file (technologies, deps
publishes/depends, packs, checks, scope source, `seeded`, limitations); the snapshot format version is 2 (v1 is still read).
An incremental build inherits the previous profile (and its manifest) when the profile model fails or is off. With a model
window (Ollama and other local backends) the profile prompt shrinks to fit: inventory samples first, then repeated
dependencies, then dependency lines, and what was dropped is stated in `limitations`.
`scan.ProfileOptions.Fixed` supplies the profile without calling the profiling model.
`OnFixedPacks` can author explicitly requested `new` packs without changing the fixed choices.
`profile.description` (`scan.Profile.Description`) is the model's one-paragraph statement of what the repository does: the prompt asks for it, `ParseProfile` and `ParseProfileFile` pass it through `scan.SanitizeDescription` (control characters become spaces, one paragraph, 400 characters), the seed leaves it empty and a fixed profile keeps it verbatim. `profile.json` also carries `pack_files` / `core_only_files` (in-scope files per applied pack and files that get only the core guide, measured by `scan.CountPackFiles` when the snapshot is built and in `ProfileObservation` when a proposal is made; absent = unknown). Progress hooks: `Plan.Layers` (files to send per `scan.LayerNames` layer) and `BuildInput.OnFacts(path, groups)` (the model's facts of a committed file by `scan.FactGroup`, from `FileUsage.Kinds`, which come from `OutboxCommitResult.ModelFactKinds`); the graph is resolved after the last wave, so these are facts, not nodes.
Model profile citations are checked against tracked source files. A snapshot writes
`model_coverage`, `fact_quality`, `evidence_coverage` and versioned `pack_matchers` in
`profile.json` when measured. Pro exposes the measurements at `GET /api/repos/{repo}/quality`,
attributes reference facts using those selectors, and aggregates the current version at
`GET /api/packs/{id}/quality`. Reference extraction can run directly on the source
tree with `truth/extract.ExtractContext` before graph extraction.
A committed domain manifest still owns scope. The fixed profile selects the pack IDs.
`OnProfile` may return `scan.ErrProfilePending` to end the build before extraction.
A profile answer with no technologies is valid only when the repository shows nothing to cite: no dependency in the
deps report and no technology in the seed (`scan.ProfileRules.NothingToCite`); otherwise it is asked again. The seed's
include globs cover every extension the engine reads as source (`lexicon.SourceExtFile`: an extension a syntax family
lists or one the fallback syntax reads, never a `non_code_exts` one; `scan/seed_exts.go`), so the seed and the scope
guard see a language the `seed_source_exts` list does not name.


Snapshot format version 2 is written by every exporter from this change on, so a repository with a committed v1
`graph.jsonl` sees one spurious `chronicle graph update --check` mismatch: after upgrading core run
`chronicle graph update` once and commit the result; `graph update --check` fails until then.

## Signal pipeline (scan finalize)

Every `FinalizeIncrementalScan` runs a best-effort post-pass chain
(`graph/invalidation.go`), each signal stored as verifiable evidence:

| Pass | Signal | Evidence row | Confidence |
|------|--------|--------------|------------|
| `ComputeASTComplexity` | cyclomatic / loop_count / loop_depth (TS AST, exact) + cognitive/smells (heuristic) | `complexity-ast`, `complexity-smells` | 1.0 exact / 0.6 heuristic, verified-at-creation by recompute |
| `ComputeGraphComplexity` | recursive, transitive_loop_depth over CALLS_SYMBOL ∪ INJECTS (Tarjan SCC) | `complexity-graph` | binding-path |
| `ComputeGitSignals` | per-node churn + `CHANGES_WITH` co-change edges (score = co/min(a,b), ≥3 co-changes) | `churn-git`, `coupling-git` | 1.0 exact / score |
| `ComputeTestSignals` | has_test_file by naming convention (.spec/.test/__tests__/_test.go) | `test-link` | 0.7 |
| `ComputeSimilarity` | `SIMILAR_TO` near-clones (MinHash 64-perm, jaccard ≥ 0.8; fp cached in Metadata) | `similarity-minhash` | jaccard |

Rules when touching this chain:
- `CHANGES_WITH`/`SIMILAR_TO` stay in `structural_edge_types` (registry) — analytical edges must never inflate impact blast radius.
- Incremental finalizes scope file passes via `revisionFileScope` (file obligations); no obligations = full scan = full pass.
- Evidence re-observation refreshes assertion + verification fields AND journals them — `journal verify` diverges otherwise.
- Insights consume the signals: hot_score = normComplexity × degree × staleness × churn(≤2×) × untested(1.5×); dashboard reads `/api/insights`.

## Scan configuration (`.depbot/scan.yaml`)

A declarative, per-project layer over the built-in scan: which files, where addresses and channel names live, how channels look in code and documents. Package `truth/scancfg` (types, loader, validation, layers, template engine, document rules); `scan/scancfg.go` applies it in the config pass (results land in `graph.ConfigHosts`: `RuleChannels`, `Aliases`, `Hints`, key entries); the resolver turns `RuleChannels` into produces/consumes/declares facts (`injectRuleChannels`) and rewrites aliased hosts. Layers, weakest first: `scan/builtin/*.yaml` (embedded), the fleet dir (`CHRONICLE_SCAN_CONFIG_DIR`, Pro uses `<data>/scan-config`), the project file. A rule with the same id replaces the weaker one.

- Call templates: `client.send({name}` (string literal or identifier resolved through same-file constants and config keys), `{any}` skips one argument, `{rest}` skips everything up to the next anchor inside one statement/block (never across `;` or a brace: ksql `WITH ({rest} KAFKA_TOPIC={name} {rest}) AS SELECT`, Terraform `resource "kafka_topic" {any} { {rest} name = {name}`), `ignore_case: true` on a rule, `side: define` with `{id} = app.topic({name}` binds an identifier repo-wide and `{ref}` looks it up (`@app.agent({ref})`). `when` gates: ext, glob, contains, imports (import-like lines only). A match inside a string literal is not a match.
- Document rules: `glob` takes `**`, `*`, `?`, `{a,b}`; `side_by_key` is a substring test on the full dotted key path; `{doc:path}` is absolute. A model-written layer cannot mark rules `reviewed` (Parse drops it).
- Provenance: `provenance: llm:<model>` marks a model-written layer; its rules are unreviewed. The independent reference (`truth/extract/scancfg.go`) executes only `reviewed: true` project rules, so the oracle never grades a rule with its own output. Builtin and fleet rules count as reviewed.
- Coverage version gets `+scan-config@<hash>`: changing the configuration re-extracts the files it touches.
- Tools: `chronicle scan-config get|validate|dry-run|explain|save|author` and the MCP tool `chronicle_scan_config` (action enum; engine injected by `internal/cli/scan_config.go` because `scan` imports `headless` imports `mcpserver`). `save` refuses a candidate that removes facts the current configuration finds unless `--accept-removed`; `dry-run` compares with `truth-expected.json` when the repo has one.
- Not in v1: `routes` only reach the model as hints; SQL documents are not decoded (code rules with `ext: [.sql, .ksql]` work).
- Spec: `docs/superpowers/specs/2026-10-20-project-scan-config-design.md` (outer repo). Builtin rules have Go twins in `truth/extract`; `scan/builtin_test.go` keeps them in agreement.

## Scan trust (2026-11-10)

A scan must say what the code says now, and say how much of it the model actually read (spec: outer repo `docs/superpowers/specs/2026-11-10-scan-trust-and-diagrams-review.md`, A1–A17; acceptance ledger `docs/superpowers/sdd-ledgers/2026-11-10-scan-trust.md`).

- **Producer precision, scope, lexicon and file identities (2026-12-19; rules PackVersion 1 -> 2).** Each topic below is stated once.
  - *Producers.* `extractProducerCandidates` reads the first argument of a producer call, a comment before it included. `producerGate` (`graph/channel_class.go`) judges the parser-only producer facts (`Graph.parserOnlyProducer`): the structural candidates (no origin yet, `producer_candidate`) and the flagless origin `ast` facts of the JS/TS family (readings stored before the flag existed). C# and the other parsers' origin `ast` facts are not judged by the channel gate; `ast+llm` and pure model facts are not judged either. The test-path half applies to EVERY produces fact of a resolve, whoever stated it (parser, model, both, the structural phase; rule-emitted `@InjectQueue` facts carry no origin): `W7-PRODUCER-TEST-PATH` (segment-aware, `isTestDoubleFile` shared with `isNonCallSiteFile`; `unittests/`, `e2etests/`, `integrationtests/`, `functests/` are test directories, `contests/` is not; a C# test file is `FooTest.cs`/`FooTests.cs`, a stem suffix with a case boundary, never `Contest.cs` or `Latest.cs`). Only a parser-only fact is stamped origin `ast` by a drop; a pure model producer dropped for its path keeps the ledger origin `model` (an `ast+llm` fact is `ast` by the ledger's own convention, `originOf`). Other drops have their own codes: `W7-PRODUCER-UNKNOWN-CHANNEL` (no broker or local evidence), `W7-PRODUCES-LOCAL-SKIPPED` and `W7-CONSUMES-LOCAL-SKIPPED` (a local channel gets no topic and no edge). **The push rule (websocket / SignalR), ONE file-level rule** (`judgeFactChannel` in `graph/channel_class.go`, `manifestkind.LocalTransport` / `BrokerTransport` / `BrokerTransportLabel` / `SignalRImport`; table test `TestSendAsyncPushRuleTable`; no per-call receiver parsing). The same function decides on the resolve path (`resolveOneFact`, `producerGate`, `channelEdgeMetadata`) and in the re-judge of standing rows (`rejudgeLocalPushProducers`, below). In order: (1) an explicit fact transport decides first: a broker transport (`BrokerTransport`: case, `-_. /` and a vendor prefix `azure`, `aws`, `gcp`, `google`, `amazon`, `apache`, `confluent` ignored, so `Apache Kafka`, `confluent-kafka`, `Azure Service Bus`, `apache-pulsar` are brokers) is a broker and the edge's `transport` label is the import-proven transport when the file imports a specific client, else the fact's normalized spelling (`kafka`, `servicebus`, `pulsar`; the generic `broker` and `queue` name none); a local word is a local push (`W7-PRODUCES-LOCAL-SKIPPED`, ledger detail `transport <value>`). The label is the fact's own specific transport when the file imports a client of that transport, else the first transport an import proves, else the fact's own specific transport (`importProvenTransports`; `bridge.ts` importing `kafkajs` and `amqplib` with a model transport `rabbitmq` is `rabbitmq`). A broker word anywhere in the string makes it a broker, token-wise (a word, or two adjacent words joined: `kafka`, `mqtt`, `amqp`, `rabbitmq`, `pulsar`, `nats`, `sqs`, `sns`, `service bus`, `event hubs`, `iot hub`, `pub/sub`; the generic `queue` and `broker` only as the whole string), so `Azure IoT Hub`, `MQTT over WebSockets`, `AMQP over WebSocket` and `Kafka (local)` are brokers and the label is the matched word. Local words are matched as tokens after normalization (`LocalTransport`), so `Azure SignalR Service`, `ASP.NET Core SignalR`, `SignalR hub`, `SignalR Core`, `signalr`, `azure-signalr`, `websocket(s)`, `socket.io`/`socketio`, `in-process`, `event-emitter` are local; the single words `hub` and `local` are local only as the whole string; a broker transport is never local. (2) Otherwise a file that imports a messaging client (`manifestkind.MessagingClient`: Kafka, RabbitMQ, NATS, `Microsoft.Azure.ServiceBus`, `Azure.Messaging.ServiceBus`, `Azure.Messaging.EventHubs`, `Microsoft.Azure.EventHubs`, `EasyNetQ`, `MassTransit`, `Wolverine`, `DotPulsar`, `org.apache.pulsar`, `org.springframework.pulsar`, ...) is a broker, labelled by the import; a `publish` on a redis/ioredis import is a broker; C# `ProduceAsync` is broker evidence (kafka) for every origin that contains `ast` (`hasASTOrigin`). (3) Otherwise, in a file of the C# family (`.cs`, `.razor`, `.cshtml`: lexicon `channels.csharp_exts`; a Razor file's imports are its `@using X` lines, outside `@* *@` comments, `channels.razor_exts`): a fact with the method `SendAsync`, or any produces fact in a file that imports `Microsoft.AspNetCore.SignalR` / `Microsoft.AspNet.SignalR` (or a namespace below, `.Client`), is a local push (detail `SignalR push`). Java and other languages' `sendAsync` is never a push by name. (4) JS/TS: a file importing an emitter or socket package (`events`, `ws`, `socket.io`, `@nestjs/websockets`, `@microsoft/signalr`, `@aspnet/signalr`, ...) is class `local` (a parser-only producer of such a file is dropped by the gate; a model fact stays a topic with class `local`). The C# parser's `SendAsync("literal")` candidate is a plain candidate (method `SendAsync`, no guessed transport); the merge copies `ProduceAsync` / `Subscribe` and the transport the parser stated, never `SendAsync`. **Deliberate limits, not handled:** a hub push in a file that ALSO imports a messaging client is kept as a topic (the import decides first); a SignalR `using` that exists only as a project-level global using (`<Using Include=...>`, `global using`) is not seen, so a methodless model fact there is kept (a parser candidate with the method `SendAsync` is still a push). A `.publish` in a file that imports redis/ioredis is a broker publish also when the file imports `events`, `socket.io`, `ws`, `@nestjs/websockets` or `eventemitter2` (the client import is read before the local-package fallback, below an explicit local transport on the fact); a file importing only the local packages is local.
  - *Decorator targets.* A rule's `TargetKinds` says where it applies (parameter, field, method, class); an empty list or an undetermined target applies it as at HEAD. `@InjectQueue` accepts parameter and field. `export default class` and class expressions are classes. The bump to PackVersion 2 re-reads every file the structural phase read under version 1.
  - *Skipped directories* are exact-case segments from `lexicon.yaml` `skip_dirs`, and one predicate (`lexicon.InSkippedDir`, a whole directory: `SkipDirectory`) decides "outside the scan" for discovery (`graph.InScope`, the extract plan, `inScopeFiles`, the inventory, the mount verifier's filesystem walk) and for every retirement (`retireDeleted`, `skippedDirPaths`, `splitSkippedDirs`, `sweepFiles`, `StructuralRefresh`, `BuildFileTree`): `.history`, `node_modules`, `.next`, `venv`, `.venv`, `site-packages` everywhere; `build`, `dist`, `vendor` as at HEAD's discovery; `bin` and `obj` for .NET extensions only; `target` in two rows, both skipped unless an ancestor segment is `src` (`keep_under`: `src/main/java/com/acme/target/` is a package): compiled-output extensions anywhere under `target/` (`module/target/Order.class`, `crate/target/debug/x.rs`), and the copied-resource and document extensions (`.properties .xml .yml .yaml .json .sql .html .txt`) only below a Maven/Gradle output subdirectory (`below`: `classes`, `test-classes`, `generated-sources`, `generated-test-sources`), so `module/target/classes/application.yml` is output while `packages/target/package.json`, `charts/target/values.yaml` and `apps/target/index.html` are source. Extension-limited rows never prune a whole directory. The deps pass, a plain `refresh` (`VerifyPhase`, `StructuralRefresh`) and the incremental snapshot build (`retireSkippedDirs`) treat their old facts as gone; a diff that edits such a file does not re-verify it and `PendingSemantic` leaves it out. A lower-case directory ending in `tests` is a test directory (`test_paths.dir_suffix`) except the names in `dir_suffix_not` (`contests`, `protests`, `attests`, `detests`, `latests`).
  - *Domain scope (out of scope is not deleted).* `Env.domainScopeFilter` is `graph.InScope(p, domainScanConfig)`, the discovery predicate. A path is out of domain D's scope only when D holds a coverage row of a CODE reader for it (`graph.CodeReaderExtractors`: `chronicle-structural`, `chronicle-scan`, `chronicle-ast`) on a tracked file outside a skipped directory and `graph.InScope` says no (`Env.outOfScopePaths`). A node's `file_path`, a `chronicle:resolve:*` creation row and the rows of the configuration and dependency readers (`chronicle-deploy-bindings`, `-own-bindings`, `-deploy-units`, `-config`, `-deps`, `chronicle:manifest`) never make a path out of scope: those readers read `.env`, `appsettings.json`, compose files and a root `package.json` whatever the include says. `Graph.RetireOutOfScopeFiles` is the one domain-scoped retirement: `refresh --sweep` runs it before the verify phase, and the structural phase's backlog and deleted targets that `StructuralInput.InScope` rejects use the same domain-scoped supersede (`SupersedeEvidenceOfDomainFile`) for their structural rows. D's code-reader evidence on the path (rows on D's nodes and on edges leaving D's nodes, valid, revalidated or stale: `SupersedeEvidenceOfDomainFile`) is superseded, except configuration-value rows (`ast_rule` `config_value`: the route-prefix and config-host citations that the reading of an IN-SCOPE file wrote at this path; the fact they describe is that file's, so `main.ts`'s `setGlobalPrefix` row stays when only `main.ts` leaves the scope; the structural `scopeGone` path uses the same store call and so the same rule). The resolver's own rows anchored at the path (`chronicle:resolve:*`, the `ensure_node` creation row of a node the model made for the file: `SupersedeResolverRowsOfDomainFile`) close too, or the node would stand on that row forever; a node a live row of an in-scope file still backs (an endpoint another file states, a model with a schema reading) stays. D's code-reader coverage rows, structural hash and standing reading go, facts nothing else backs are retired, and each path gets one `W7-STRUCTURAL-OUT-OF-SCOPE` ledger row (and one `kind: node` row for each node of the path that the retirement took). The same retirement runs in `scan --full` for each domain being scanned (`fullRun.retireDeleted` calls `RetireOutOfScopeFilesAt` with the paths `outOfScopeOfCoverage` finds, the rule `Env.outOfScopePaths` uses), so `scan --full --domain a` after narrowing a's include retires a's facts on the dropped files without a sweep; other domains are not touched. Such a path is NOT in `sweepFiles`' deleted list (that list, which feeds the domain-agnostic verify phase, holds only paths the commit does not carry and skipped-directory paths), so another domain's evidence on the same existing file is never marked stale, and it is not in `pending_semantic`. A second sweep finds no coverage row for the path: `deleted_files` 0, no journal events, obligations or verification runs for it. A backlog target `structural.Supported` says no to is not owed (`W7-STRUCTURAL-UNSUPPORTED`, checked before the read). Known limitation, unchanged: the structural READ path is not per domain. `SupersedeEvidenceNotIn` (`store/evidence.go`, called from `graph/structural_refresh.go` after a read) has no domain filter, so when two domains include one file the later read closes the earlier domain's structural rows (pre-existing since HEAD); only the out-of-scope retirement is domain-scoped.
  - *Config readers* skip lexicon `InSkippedDir` paths (`skipDeployPath`, `ReadConfigHostsWith`), so a full scan and a refresh agree (`TestOutsideTheScanIsOneRuleEverywhere`).
  - *Twin fold flows.* `RepairFileNodes` (`RepairFileIdentities`, the fold of twin nodes of one source file) runs on: CLI sweeps, plain `ResolveExtractions`, `headless.Run` with `RunInput.FullScan` (`fullRun.extract` takes `full`: true from `scanDomain`, false from the incremental snapshot build's `incrementalDomain`), and the resolve that closes an MCP full scan, which is decided from the scan itself: the domain's active scan run in `phase2_resolve` on that revision (`mcpserver` `resolveExtractionsHandler`). The documented phase-2 sequence resolves while the run is still in `phase2_extract` (the stage text sends the agent from that resolve to `snapshot_create`), so a resolve made in `phase2_extract` on that revision with no open `trace_flow` obligation moves the run to `phase2_resolve` first and is the closing resolve (one fold, `CompleteScanRun`; the next `scan_next_file` answers `done`); with a non-exhausted obligation still open the resolve fails with `scan incomplete` unless `allow_degraded` is set (it is not an ordinary resolve). The order is always resolve, then `scan_next_file`, then `snapshot_create`. The resolve's closing check and the obligation gate (`finalizeObligationsBeforeResolve`) run the same exhausted-obligation sweep as `PeekObligation` (`SkipExhaustedObligations`) before they count, so an obligation claimed five times does not hold the first resolve. A full scan that closes with no further resolve (no flow trigger files, `skip flows`) repairs the identities where it completes the run. The revision's mode decides nothing (`ClaimRevision` keeps the first writer's mode at equal rank), and the earlier resolves of the scan (`phase1_resolve`, `endpoint_reconcile`) do not fold. It does not run on `chronicle extract`, on an MCP update (no scan run) or on an incremental snapshot build. `W7-FILE-PATH-MISSING` / `W7-FILE-PATH-AMBIGUOUS` are logged once per node and stored path (marker in project_settings `w7:file-path-unresolved:<node>`). The marker is consumed only by a run that reaches the repair and whose ledger is written to a file (`Ledger.Persisted`): `scan --full --ledger-out` and the full snapshot build (`scan --out`) only. The flows that reach the repair with an in-memory ledger (a plain `scan --full`, `refresh --sweep`, the MCP closing resolve and fold) add the row to that ledger and leave the marker, so the first run that keeps its ledger states it and the next one does not; `chronicle extract` and `graph restore` never reach the repair. A graph narrowed by the out-of-scope retirement can carry superseded resolver rows that lower trust compared with a fresh scan of the same tree (e.g. a `declares_service` row on a `package.json` that left the include stays on the node as history, a fresh scan never wrote it). `FoldEdgeInto` restates a stale twin row stale, reopens a closed (superseded or non-refuted invalidated) one as stale, and leaves a live or refuted one alone.
  - *Orphans.* `retireOrphanReferencedEntities` (the end of every resolve, model, structural and dependency, in `ResolveExtractionsWithOptions`; every refresh that changed something (`RefreshFromDiff`); the structural phase when it superseded rows; `RetireOutOfScopeFiles`; `W7-ORPHAN-REFERENCED`) retires an endpoint or topic (a node with no file and no `declared_by`) that has no active edge with backing evidence and whose own rows are only creation rows, live or already closed (superseded, invalidated, refuted): a file-less `chronicle:resolve:ensure_node` row, or a `chronicle-structural` `referenced_entity` row whatever its file (the phase anchors it to the file that named the entity). Any live row of another kind (a declaration, an agent's reading, an importer's) keeps it. One "backed" predicate (`edgeBackingSQL`: a positive observation, valid, revalidated or stale, not synthetic, not a signal, not refuted by verification) serves the orphan check and the cascade of `cascadeRetireNodes`, so a node the cascade keeps never gets a drop row; `EdgeHasLiveEvidence` (current rows only) stays the revival test of `reconcileFactNodes`, which cannot flip-flop with it; the derived flow follows.
  - *Evidence paths (legacy twin leftovers).* A restored graph can hold live **`chronicle-structural`** rows (`config_value` rows never) whose `file_path` is the extension-less path of a source file (`src/webhooks/demo-client` for `demo-client.ts`), written before import binding resolved extensions. Only those rows were measured: legacy-path `chronicle-scan` and `chronicle-ast` rows are left alone (not repaired, not closed here). `Graph.RepairEvidencePathsAtHead` (`graph/evidence_path_repair.go`) never restates a row (`AddEvidence`'s dedup reopens the superseded rows at the real path and revived an excluded file's node, endpoint and flow). **It runs ONCE per domain per run, BEFORE that run's structural phase, with the domain's scope predicate passed explicitly:** `refresh --sweep` (`VerifyPhase`), `scan --full` (`scanDomain`, before `StructuralPhase`), the incremental snapshot build (`incrementalDomain`, before `VerifyPhase`). There is no other call site (not `repairFileNodes`, `RepairFileIdentities`, the MCP closing resolve, `retireDeleted` or `invalidateDropped`): **an MCP scan does not repair legacy evidence paths; the next sweep or `scan --full` does.** For each live structural row whose path is no file of the commit and that resolves by the node path repair's rule (`matchSourcePath`: the import suffixes name exactly one file) to ONE real file: **outside the domain's scope** (`graph.InScope` false or a skipped directory) -> the row is closed (superseded, `W7-EVIDENCE-PATH-OUT-OF-SCOPE`) and the facts nothing else backs are retired, no reading owed; **in scope** -> the row is closed (`W7-EVIDENCE-PATH-REPAIRED`, `path -> real path` in the detail) and the pair (legacy path, real file) is stored as pending in project_settings (`w7:evidence-path-pending:<domain>`), so a crash, a refresh without its structural phase or another process loses nothing; **no file or several** -> closed once (`W7-EVIDENCE-PATH-MISSING`) and what only it backed is retired. `Env.StructuralPhase` reads the pending real files in addition to its own targets whatever their hash says, whether or not a hash exists, and outside the batch bound (`StructuralInput.ForceRead`), and after the phase `Graph.FinishEvidencePathRepair` retires what only the closed rows backed (`RetireUnbackedByFiles` over the legacy paths and the real files: an edge or node no live row backs any more is deactivated, what the reading restated stays; one `W7-EVIDENCE-PATH-REPAIRED` row says how many) and clears the pending paths; a file the phase could not read (failed, unread) keeps its pending path for the next phase. A closed row is never reopened. A path that spells a source extension, lies in a skipped directory or outside the repository is left to the deletion and skipped-directory retirements.
  - *Rows of files deleted before the snapshot.* A restored graph can hold live code-reader rows (`chronicle-structural`, `chronicle-scan`, `chronicle-ast`) at a path the commit does not carry and that has NO coverage row (the file was deleted in a commit before the snapshot's: its coverage went, its rows did not), so no retirement that starts from coverage sees them. `Graph.UnlistedCodeReaderPaths` (`graph/unlisted_paths.go`, the one helper of the three flows) lists them: the paths of the domain's live code-reader evidence that the commit does not carry, that do not resolve to one real file (an extension-less legacy path of an existing file is never "deleted") and that are not in a skipped directory (those keep their own handling). They go the way every deleted file goes: `refresh --sweep` adds them to the deleted files of `VerifyPhase` (after the evidence path repair), `scan --full` to `retireDeleted`'s gone set, the incremental build retires them through `retireGoneFiles` right after `VerifyPhase`. The rows are live only once, so a second run reports no deleted file and writes no event for them.
  - *Out of scope, one rule in every path.* The route engine does not add a composed route (`W9-ADD-OUT-OF-SCOPE`) of a file the domain's manifest scope excludes (`graph.InScope` false); it still adds one for a file the profile dropped or whose extraction failed. Only a manifest exclude the repository states itself (a committed or user manifest, or the base's) withholds the route: in a snapshot build of a repository with no committed manifest the profile's scope is written as the manifest (`WriteProfiledManifest`), and that generated scope excludes nothing the route engine may add (`Graph.SetGeneratedScope`, set from `manifestGenerated`). The incremental snapshot build (`invalidateDropped`) retires through `outOfScopeOfCoverage` over the domain's own code-reader coverage and `RetireOutOfScopeFilesAt`, like a full build and a sweep (a file no domain maps to under the new manifest included); it adds a path to `droppedScope` (the snapshot omits the path's coverage records, which carry no domain) only when no domain of the current manifest includes it, so a file another domain now includes keeps its coverage and is not sent to the model again (`snapshot.Load` gives the coverage of a file shared by domains to the domain of an ACTIVE node first). `manifest.Load` keeps the YAML order of a mapping of domains, so `DomainForFile` is deterministic. One `W7-STRUCTURAL-OUT-OF-SCOPE` row per path per run (`noteStructuralGone` is once-only). The retirement leaves no active edge whose from-node it retired (`closeEdgesOfRetiredNodes`: a producer's configuration-value row at the config file is closed with the edge, with a ledger row).
  - *MCP phase 2.* `scan_next_file` in `phase2_extract` names the next unclaimed `trace_flow` file (`Store.PeekObligation`, which first closes the exhausted obligations, attempt_count >= 5, as `ClaimObligations` does: `Store.SkipExhaustedObligations`, so an exhausted one never holds the run in `wait`) and does not claim it; `chronicle_scan_checkout_batch(obligation_type="trace_flow")` claims (with the lease) up to `limit` unclaimed rows per wave and the stage repeats the wave until none remain, so the documented sequence is checkout, trace, commit, resolve, `scan_next_file` (-> done), then `snapshot_create` (the AfterAgents order is resolve, then `scan_next_file`, then `snapshot_create`). A single agent that traces the named file itself commits its artifact, which satisfies the obligation as always. (The claim in `scan_next_file` was the same at HEAD.) **Known pre-existing issue, not fixed here:** in phase 1 the scope-confirm answer points to `scan_next_file`, which claims up to 8 `scan_file` obligations that the wave contract's `checkout_batch` cannot hand out until the lease expires.
  - *What reaches existing graphs.* (11) The structural backlog counts files whose `chronicle-structural` coverage is on another pack and that have no hash record on the current one (`structuralBacklog`, oldest pack first), so a restored snapshot is freshness-stale until read. A backlog target the commit does not carry (`BlobOf` says absent) is gone: its readings, hash and coverage row are removed (`in.Deleted`), never retried. The `chronicle-structural` coverage row is written with the content hash after the resolve and the supersede succeeded (in one transaction with `SetStructuralHash`), because coverage is backlog evidence: a run that died after the parse leaves the file owed. (12) `structuralKeep` keeps a row only if it was created on the current pack (`EvidenceIDsCreatedInOnPack`), never by its revision. (13) Orphaned endpoints and topics: see *Orphans*. (14) Producer rows are re-judged by the structural phase in two places. Every structural refresh and sweep supersedes every live `chronicle-ast` or `chronicle-scan` `PUBLISHES_TOPIC` row of the domain whose file is a test or mock path (`rejudgeTestPathProducers`, domain-wide, `W7-PRODUCER-TEST-PATH`, the ledger origin taken from the row's extractor: `ast` for `chronicle-ast`, `model` for `chronicle-scan`), whether or not the phase read that file now (a C#, Java, Python or Go test file, or a TS test file whose parse fails, is never in the extracted set). When the phase reads file F under the current pack, `chronicle-ast` rows of F on non-test paths are re-judged (`rejudgeLegacyProducers`) and superseded with `W7-PRODUCER-NOT-RESTATED` when the structural resolve wrote or kept no `PUBLISHES_TOPIC` edge of that exact (canonical) channel name from F (only rows in `keep` count as restated) AND a stored scan reading of F at the blob of the evidence proves the fact was parser-only (origin `ast`). `chronicle-ast` is also stamped on model-corroborated `ast+llm` facts and the evidence row does not record the origin, so with no stored reading (a restored snapshot) or an `ast+llm` reading the row is left alone; `chronicle-scan` rows of a non-test path and other edge types are never touched. (15) A restored snapshot keeps the push rulings of the binary that built it: every structural refresh and sweep also re-judges the live `chronicle-scan` / `chronicle-ast` `PUBLISHES_TOPIC` rows of the domain on `.cs` and JS/TS files by the one channel rule (`rejudgeLocalPushProducers`, next to `rejudgeTestPathProducers`): it reads the file at the commit through the run's reader (imports) and the fact the row's stored reading states (transport, method; with no reading, the transport is the edge's own metadata `transport` and the method `SendAsync` is read off the evidence text; a broker producer in a `.cs` file that imports SignalR and no messaging client, whose edge says `rabbitmq`, is kept), and supersedes a row the rule makes a local push with `W7-PRODUCES-LOCAL-SKIPPED` (origin from the row's extractor). It never reopens a row and never touches a row the rule keeps, so a second run changes nothing.
- **Readings are stored per revision and blob.** Every scan write stores the git blob of the content it read. `store.SaveExtractionAt` dedups only inside the same revision and blob (a flow row refreshes in place, a vote row always inserts; a parser-only row is replaced by a model answer that holds a model fact, a row that already holds model facts keeps the first writer). Rows of other revisions are used only when their blob equals the file's blob in the tree being scanned (`ListResolvableExtractions(…, wantBlob)`, `CloseSupersededExtractions`); the unit of adoption is that revision's whole set for the file and blob. Revision numbers are never ancestry — a feature branch and `main` share one database. A resolve also resolves unresolved rows of earlier revisions of the same domain, so an interrupted run resumes to the same graph.
- **Re-read and deleted files retire what only the old content stated.** `Store.RetireUnbackedByFiles` (files re-read) and `RetireUnbackedByDeletedFiles` (files gone) deactivate the edges, then the nodes, that no live row backs. They run on every path: `headless.Run` (`extract`), `scan.fullRun` (`scan --full`, `retireDeleted`), `scan/build.go` `retireVanished` (incremental snapshot build), `graph.Refresh`. A rejected or missing-verification row, a signal row and a file-less `ensure_node` row are not backing. Coverage deletes take any number of files (chunked, one transaction). A refresh drops every coverage row of a file that is gone (`RefreshFromDiffAt`, as `scan.retireGoneFiles` does): left in place, each later sweep retired the file again and `graph status` named it `deleted`, a gap of the published graph, in every run. A file's node comes back when the file does, and the importers' stored readings resolve again in that run (the mechanism `retireStemImports` uses for importers). The view hides only a retired node (stale, no active edge, no live non-signal row), reason «no longer in the code».
- **A re-read under the same instructions keeps what the code still bears out** (`graph.StandingReadings`, `headless.Run`). A model reading is one sample: when a file is read again and its previous `chronicle-scan` coverage is a finished model reading (`store.IsModelReadingStatus`) with exactly the same extractor version (fact schema, packs, scan config), the earlier reading's live, positive model rows that a verifier confirmed at a line, and whose assertion the verifier finds again, unambiguously, at that same line of the file as it is now, are not marked stale (`Store.MarkEvidenceStaleByFilesKeeping`), so an answer that leaves them out (or is empty) retires nothing they back; the new answer's facts are added beside them. New instructions (another version), cited text that is gone, moved or ambiguous, rows without a line (a route-segment or word match anywhere in the file proves nothing), a text row whose cited line does not hold its text verbatim (the verifier's case and route-segment fallbacks can anchor `DELETE /orders/{id}` on the line of `GET /orders`; the one exception is a text that is a single identifier and is an identifier token of the code on that line in another case, `StepSetting` on `prisma.stepSetting.findMany`, never a word of a comment or a string literal, `lexis.ScanLex`) and rows no verifier confirmed still go with the re-read. `RunResult.Standing` (`standing_rows` in `usage.json`) counts the rows kept. Measured 13.12.2026 on the five OKeep graphs: a full haiku re-read at the same version flipped about 3–4 % of files between `model_facts` and `model_empty` in each direction and retired hundreds of verified facts per repository (queues, models, endpoints) that the unchanged code still held.
- **A sweep preserves earlier decisions on unchanged content** (`graph.verifyFileEvidence`, `Store.MarkEvidenceStaleByFilesTracked`). Refresh tracks which rows it just marked stale. If the file still has the recorded blob and verification cannot decide (no assertion or verifier, ambiguous text, `KeepAsserted`, unverified), a previously live row gets its original verdict back. An undecided check also leaves an earlier stale row stale and a refuted claim refuted. A conclusive check still applies. Unresolved stale rows stay in `PendingSemantic` even after an edit is reverted or a file is restored. On OKeep resto an unchanged sweep previously withdrew 11,610 rows, including 200 dependency packages.
- **A completed reading closes what it withdrew** (`graph.FinishReadings`, `Store.SupersedeStaleReadings`). After resolution, retire unbacked facts and supersede the remaining stale scan, AST and `chronicle:resolve:*` rows from the files read successfully in that domain (keeping importer-declared facts active when a live `declared` row remains). Another file may still back the same edge. An interrupted reading or a deletion alone does not close these rows. Superseded rows stay out of subsequent verification until a new reading states the fact again, and already-inactive non-missing edge rows stay out of `PendingSemantic`. A CI-only change in OKeep shared previously appeared to add a WS contract when a sweep revived its withdrawn exposure.
- **A refresh states the dependencies of a manifest it re-checks** (`scan.Env.DependencyPhase`, run beside phase 2, `dependencies` in the refresh output). Phase 1 marks every row of a changed file stale and no verifier decides a dependency row, and `extract` leaves the dependency pass's rows as they are, so a pipeline that runs `refresh` and `extract` but never `scan --full` lost every dependency of a changed manifest, gained none, and never got back a row an earlier pass withdrew. The pass runs when the refresh re-checked a file the report is read from (`deps.Affects`: manifests, workspace unit lists, Dockerfiles; a sweep always) and writes the whole report, as `scan --full` does (what a manifest asserts now is all it asserts). The report is read from the working tree, the refresh judges the commit: the pass runs only when no such file differs from the commit, and otherwise says which one (`dependencies.skipped`, a `dependencies not read` line). A source file that only adds a main function (Go, Maven application) is not a trigger; the next sweep sees it. Measured 14.12.2026: OKeep shared and analytics had lost 46 and 38 packages through CI sweeps; one `refresh --sweep` stated them again (shared 5 → 51 active, no edge lost).
- **One node per source file.** The type of a file's node is, in order, what the model's reading of the current blob states, what the structural reading derives, the node's current type, the class-name fallback; the plain key of two files that differ only in extension belongs to the file the import resolver tries first.
- **Legacy file identities are repaired before facts resolve** (`graph/file_node_repair.go`). A stored path is repaired only when it is not itself a real file and the import suffixes in the lexicon name exactly one file of the checked-out commit (the working tree on a full resolve), outside skipped directories; the scan's file list does not decide it. The repair probes the checkout for every file node, so it runs only where the whole domain is judged (`ResolveOptions.RepairFileNodes`; also `Graph.RepairFileIdentities` when every structural hash is current or the repository has no structural file): the flows are listed once, under *Twin fold flows*; it does not run on each resolve of a model scan or a refresh. Import binding never asks the checkout (`knownFile`: scan index, stored readings, the node of the file). Duplicate code nodes of that file fold into the key its current reading chooses, or the sole conventional active key. When those rules leave a choice, live model evidence from the file wins, then any live observation, then the exact path and lexical key order. The fold moves relationships and same-file evidence (an edge that would become a loop on the keeper is closed with its rows, `W7-FILE-EDGE-SELF-LOOP`; a stale row of a folded duplicate edge is restated stale on the surviving edge), tombstones the old node in the journal and exports its key as an alias on the keeper. A node that later moves to another key (`W7-FILE-NODE-REKEYED`) keeps its old key as an alias when the path part changed. A structural sweep runs this repair even when the parser hashes are current; `scan --full` of a repository with no structural file runs it without returning a structural result.
- **Model facts are cleaned before the merge** (`graph.CleanModelFacts`, used by `mcpserver.CommitScanOutbox` and the batch and single entry points alike). Output is always a flat array in the resolver's own shape: `origin` is stripped (only the merge sets it, so a model fact cannot claim the structural tier), only schema kinds (`modelFactKinds`, resolver aliases included) survive, one target per fact, canonical key case. What is dropped is counted: `dropped_facts` per file in the scan report. More than `MaxModelFactsPerFile` (400) fails that file with `too many facts` (`ErrTooManyFacts`). `unionFacts` tags a fact `ast+llm` only when `from` is absent or equal. The endpoint sanitizer (`headless/sanitize.go`) drops an endpoint as comment-only only when no segment of its path is a path token inside a live string literal.
- **Every decision about a fact is in the ledger** (`graph/ledger.go`, reason codes in `graph/ledger_codes.go`). `chronicle scan --full --out <dir>` writes `<dir>/ledger.jsonl` (`--ledger-out <file>` elsewhere, also without `--out`; `chronicle extract --usage-out F` writes `ledger.jsonl` beside it): one row per decision, `{file,line,kind,origin,stage,raw,outcome,code,detail,result}`, outcome `kept|rewritten|merged|dropped|added`, stage `sanitize|clean|merge|precision|inject|resolve|link`. `W7-SKIP-UNCODED` rows are resolver branches that return without a write and without a reason of their own (`detail` = `file:line` of the branch); give each its own code when you touch it. Recording changes nothing in the graph (`TestLedger_ChangesNothing`). `--model record:<dir>:<spec>` saves every request/answer of a run; `--model fake:<dir>` on that directory replays it exactly (by prompt hash, falling back to the per-file answer when a prompt changed; a request with no file key, the profile, falls back to the recorded keyless answers in recorded order), so a change to the resolver is measured on identical model answers.
- **Deterministic facts are kept whatever the model said** (including `no_runtime_architecture`, `config_only`, `type_only`). The gate is `Graph.coveredFiles`: any file with a coverage row (`model_*`, `config_only`, `skipped`, ...) except `failed`; a deterministic fact is refused only when the scan has no row for its file (`W7-ADD-FILE-NOT-SCANNED`).
- **Lexical layer** (`internal/lexis`, data in `scan/builtin/lexicon.yaml`, loader `internal/lexicon`): one lexer per comment/string syntax family; it gives the comment mask, string literals split into literal and interpolated parts, calls with arguments, annotations, scopes, assignments and imports. Comments never produce any of them. `internal/srccomment` is a thin wrapper. Language and framework words live only in `lexicon.yaml` (a row, never a Go file). `scan/` and `graph/` never import the oracle: `scan/independence_test.go` allows `truth/scancfg` (the scan-config engine) and, in `scancfg_tool.go`, the oracle the authoring tool compares against. A call anchor is chosen over comment-free text and prefers a live string; a cited line that is a comment is moved or cleared (`W7-ANCHOR-COMMENT`).
- **Generic mechanisms, vocabulary as data (W7 fix round).** The lexicon also holds `source_limits` (a file over `max_bytes`, or a bundle: a line over `max_line_bytes` or dense text, is not lexed and gets a `W7-SKIP-OVERSIZE` / `W7-SKIP-MINIFIED` ledger row; a read cut at the read limit is `W7-SKIP-TRUNCATED`), `imports.rules` (per extension group: which bare specifiers are repository paths, alias prefixes; `graph.CodeIndex.ResolveImport` is index-based and memoised, a package of an ecosystem never resolves to a repository file), `skip_dirs`, and concept rows for routes (`unit_prefix.config_docs`, `version_segment.neutral`, `resource_types.action_args`, `registered_funcs`, `table_attrs`, `operation_methods`, `class_base_suffixes`, `type_marker_annots`, `default_decls`, `router_ctors`) and syntax (`block_calls`, `block_non_calls`). `scan/sources.go` reads and lexes each source file once per config pass (bounded cache). A verb call with a function-value argument, a decorator line, or a call on a router variable is a registration, never a request (`graph/calls.go registersRoute`); client words match whole words of the receiver name. Callers of a pass-through wrapper are kept up to `graph.MaxCallersPerName`; past it each caller is a `W7-SUMMARY-TRUNCATED` row and the wrapper's own sink stays a call. Every map iteration that reaches the output is sorted (`TestEngineOutputIsDeterministic`); `scan/lexicon_words_test.go` fails when code spells a framework word of a lexicon row. A per-machine `.env` that is not in scope is never read for a deploy binding (`W7-BIND-UNTRACKED-ENV`).
- **Calls are request sinks** (`graph/calls.go`, `calls_base.go`, `calls_summary.go`, `calls_match.go`; declarative clients `scan/codeindex_calls.go`; spec W7 B3). The call line is the code that sends: a call whose last name is a row of `calls.request_sinks` / `calls.verbs` in the lexicon, or a verb call followed by a chained `uri`/`url`, whose address reads as an address through the value resolver. A client's base is followed from the receiver (assignment, bean or factory function, imported client, `@Value` parameter, the one base a file sets). An address that only flows into a `link_sinks` row (URL object, redirect, location, a callback property) or a `base_setters` row is no call. A pass-through wrapper (address made of its own parameters) is followed to its callers when they are outside its file, else its sink is the call; sinks in generated files are followed through `this.x()` calls (depth 3) to application code. Model `http_call`/`calls_endpoint` facts are claims: matched to the site whose address fits (`bestSite`), attached to the sink a string flows into (`consumer`), or dropped `W7-CALL-LINK` / `W7-CALL-BASE-ONLY` / `W7-CALL-NO-SINK`; a site no claim covers is added (origin `call-site`, `W7-ADD-CALL`). A sink the platform provides itself (`global_exts` of its row: `fetch` in the JS/TS family) stays a request in every file that neither declares nor imports the name (`graph/calls_global.go platformCall`): the handler of a worker, `export default { async fetch(request) {} }`, is not what a bare `fetch(...)` elsewhere calls (one such handler had hidden 32 of 39 calls of a repository). The evidence key includes the line. A declaration implemented in the repository is a server; one without an implementation and with request annotations (`calls.client_decl`) is a client. Config-use facts at a line a sink's client takes its base from are dropped `W7-CALL-BASE-ONLY`.
- **Routes are sites + scopes + mounts** (`scan/codeindex_routes.go`, `codeindex_routes_unit.go`, `graph/routes_model.go`, `graph/routes.go`; lexicon section `routes`; spec W7 B4). Applies to every code family (`routes.engine_exts`: JVM, Node, Python, Go, .NET, PHP, Ruby, Elixir, Rust); there is no per-framework collector left (`scan/route_gateway.go` reads gateway route tables, which are file formats). Axum, Phoenix and Rails are lexicon rows only. A site is a verb-word call with a path argument, a registrar that names the verb in an argument (`route('POST', '/x', h)`) or object (`route({method,url})`), a chained verb of a route head, a verb-opened block inside a mounting region (`get { }`), a verb/path annotation on a method, a verb-named method of a mounted type (`doGet`), or a filesystem route (`routes.filesystem_routes`), a registrar whose verb is in its path (`mux.HandleFunc("GET /x")`), in a wrapper around the handler (`route("/x", get(h))`), in a keyword (`methods=[..]`), a decorator on a function (`@bp.get("/x")`), the conventional routes of a named resource (`routes.resources`: `resources :repairs, only: [..]`, `apiResource`) or of a registered type (`routes.viewsets`: a DRF viewset), an implicit route a call registers (`routes.implicit_routes`: `health: '/up'`, GraphQL `forRoot`). A scope is a type (its own path annotation), a function, a router variable (constructor prefix option, `basePath`, a variable derived with `Group`), or the REGION a mounting call opens (its arguments and trailing block). A mount is a mounting call with a path (or none) and the routers it names, a call of a function that registers routes, a sub-resource locator (a method with a path and no verb that returns a type), a servlet-table row, a call that hands another module's route table to a path (`path("api/", include("app.urls"))`), a route file a config call names (`withRouting(api: ..)`, `group(base_path(..))`), a registration whose prefix replaces the router's own (`replace_mounts`: `register_blueprint(bp, url_prefix=..)`), a function that receives the router (the call mounts it under the variable passed, or the receiver of an extension method). A router declared inside a function is reached through the function. Imports are followed through the code index (`ResolveImport`, aliases, module paths under a manifest's `module` line). The scan reads them; `graph/routes.go` composes the full path once (unit prefixes of `routes.unit_prefix` around the mounts, then the scope's own prefix and the site's path; a scope mounted twice is served twice, a cycle serves nothing new) and treats the model's `endpoint` facts as claims: matched to a site of the same file (path tail and verb compatible, nearest line) they take the composed path and the site's verbs, unmatched ones are dropped `W7-EP-NO-SITE` (not for non-HTTP methods, gateway/config facts), and a sub-router (`routes.sub_router_ctors`: `Router()`, `APIRouter()`, `Blueprint()`) that nothing mounts serves nothing, its claims are dropped `W7-EP-UNMOUNTED`, a site with explicit verbs and a literal path that no claim covers is added (`W7-ADD-ROUTE`; not when the call-sink pass reads the line as a request sent). A declaration with no implementation in the repository is a client (no route); an implemented interface method is served at the implementing method's line (`Serve`). Adding a framework = rows in `lexicon.yaml`.
- **The report separates complete from coverage.** `scan.FullReport.Complete` means every planned file was processed and the structural pass finished. `ModelCoverage` (`sent, with_facts, empty, empty_with_candidates, failed`; a file counts as `empty_with_candidates` only when the parser facts include a kind other than `import`) and `QualityWarnings` say how much the model found; `scan`/`extract` print a `model_coverage:` line. The all-empty guard (`scan/full.go`, `allEmptyIncomplete` = 10) is judged per domain from the stored readings: no reading of a model-covered file holds a fact the model stated (origin not `ast`) while 10 or more source files were read by the model (a `non_code_exts` document does not count: a repository of deployment manifests answered `config_only` is not a silent model) → the run is incomplete (exit 4) and the empty files' model coverage is removed so the next run re-sends them. A domain with a covered file that has no stored reading at all is not refused (unknown is not zero).
- **Trust.** A verified `text_contains` row unlocks tier 0.70 (`tierTokenMatch`), not 0.85; other verified kinds keep 0.85. A token match never lowers a structural asserter's floor. A node that exists only because of rejected facts is inactive, and a rejected call never retires a declared node.
- **External systems and channels.** `graph/network_peer.go` (`networkPeer`, `parseCallAddress`, `envReadName`) is the one gate: a `calls_service` target that is a lower-case bare identifier and resolves to no service, alias or host mints no `external_system`; an `http_call` env-style name counts only as a whole host with an address suffix. `graph/channel_class.go` classifies a channel from its own file as `broker` (known transport in `manifestkind`, or a messaging-client module path in the file's imports; JS/TS from the tree-sitter parse), `local` (websocket, in-process, event-emitter) or `unknown`. A topic with any classless active edge keeps the old rendering. Only `local` is hidden on c1/c2/services (`applyLocalChannelRule`); `unknown` is drawn and says «transport unknown».
- **Long files.** Every part after the first carries the first 40 lines of the file as labelled context (`headless/budget.go` `partContextLines`, `partHeader`); the per-file time limit applies per part (`FileTimeout` × parts, grows when a part is halved).
- **Coverage and evidence name the model.** The `chronicle-scan` entry of a file's coverage carries the blob that extractor read; a skipped or failed entry is not coverage. A snapshot written before this field reports model coverage as `unknown` (`snapshot.ModelUnknown`), never fresh. Each `chronicle-scan` evidence row carries `metadata.model` (set on commit, replayed from the journal).
- **Exit codes.** `scan --full`: 0 complete, 1 error, 3 no API key, 4 finished but incomplete (failed files, unfinished structural pass, all-empty guard). `extract`: 4 when files failed. `truth compare --strict`: 5 when any class has missing facts (a class with no data is not missing).
- **Journal.** Status transitions made by resolve, verification fields and evidence staleness are journaled, so `chronicle journal verify` passes after `scan --full` on the fixture (`e2e/journal_after_scan_test.go`). Never mutate `graph_*` tables with raw SQL.
- **Upgrade.** A snapshot from before the per-extractor blob reports model coverage unknown until the files are read again.

## Address records (2026-12-11)

An endpoint is a record with fields, and the host is stored apart from the endpoint: a call keeps the NAME its address is read from, never a copy of the value. Values are bindings, written once; Pro joins names to bindings when it links, so a changed binding moves every call that reads the name. Nothing here links repositories: core writes the records, Pro compares them.

- **Where a record lives.** One JSON object under `addr` in the `assertion` of the evidence row that already stands on the file and line (`"v": 1`, `"role"`). A re-read of the file retracts the record with the row. A field whose value is unknown is ABSENT, never `""`, null or `unknown`; an empty string means "known, and empty". Paths start with `/`, one parameter segment is `{}` whatever the syntax, an undetermined run is `**`. A graph written before these records has no `addr` key and reads as before.
- **`call`** (`graph/call_addr.go`; on `CALLS_ENDPOINT` / `CALLS_SERVICE` rows at the call site): `method`, `code_path` (the path the code writes), and either what the code itself writes (`host`, `port`, `base_path`: a literal URL or a constant of the repository) or `via`: the names the base is read from, `{name, kind, part, symbol, callee}`, kind `env` | `config` | `symbol` | `key` (a word a wrapper's caller passes to a table). `callee` is the service the name itself names (`CLINICS_SERVICE_URL`: `clinics`). A name's value never becomes the call's host, and no node is named after a variable. Every kept call with a path that is not the repository's own gets a reference node `contract:endpoint:<domain>:<method>:<path>` (status `external`), one per addressee (`metadata.addressee`: the literal host, else the first `via` name), method and path.
- **The line of a call.** A claim matched to a site stands on the site's line. A claim that cites no line and that no site answers for (a language the call engine does not read, a call it did not see) stands on the first live line that holds both the name it reads its address from and the path it states (`graph/calls_match.go claimLine`; the fallback syntax reads a file no family lists): several calls of a file go through one name and several names request one path, only the two together say which call it is. The text verifier does not move a cited line that holds the row's text (`verify/text.go verifyTextAssertion`; the status is unchanged).
- **`endpoint`** (`graph/endpoint_addr.go`; on the `EXPOSES_ENDPOINT` row): `method`, `declared_path`, `base_path`, `base_complete`. The base fields are both absent when the route engine read NO layer in front of the site (no mount, no scope prefix, no unit prefix): no layer read is "nothing known", never "complete". `base_complete: true` = at least one layer was read and every piece on the chain resolved; the `W13-BASE-*-OPEN` ledger rows name the piece that was not.
- **`unit`** (`scan/codeindex_units.go`; on the row of a deployment unit's node): `names` (`unit`, `container`, `hostname`, `network_alias`, `service`, `ingress_host`), `image`, `build`, `ports`. A compose build context that resolves to a directory of deployment documents (`deploy_dirs`) names nothing: the unit goes by the service's key.
- **Bindings** (`BINDS_ADDRESS`, `metadata.bindings[{var, value, environment, file, line, origin, as}]`; `graph/bindings.go`, `bindings_own.go`, `bindings_defaults.go`, `scan/codeindex_bindings.go`, `scan/config_readers.go`). `var` is the name that is READ; `as` lists other names the code keeps the same value under (one value written once is one row). `origin`: `deploy` (a unit's environment, an env file, a config map, a values file), `config` (a configuration document the repository's code reads), `default` (a value the code writes beside the read, or with no read at all). The test of a value is the same for every origin (`addrname.BindingTarget`): an address of a service; a loopback or wildcard host is no binding. A bare host in a document under an address name is a row with the value as written; in a source file it is not.
  - *Who reads a document.* A read is a call the vocabulary tells, or a plain string literal that is nothing but a variable's name of two or more words (a spelled read). The source of a `config` row is the service whose code reads the value; for an env file above the services, the reading services nearest by directory. A document nothing reads gives no row (`W13-BIND-NOT-READ`). A repository with no service node hangs its `config` rows on the document's own file node; a `default` there has no owner (`W13-BIND-NO-OWNER`).
  - *Environment.* Of a `config` row: what the document's own name or path states (`addrname.EnvOfOwnFile`), else `base`; of a `default`: `base`; of a `deploy` row: the path, else the namespace's last word when it is an environment name (`addrname.EnvOfNamespace`, lexicon `namespace_keys`).
  - *A config map no workload references* whose name without trailing role words (lexicon `table_role_words`) is exactly one declared unit's name gives that unit's `deploy` rows (`W13-BIND-TABLE-NAMED`); otherwise the rows stay on the document's node.
  - *Defaults without a call* (`graph/bindings_defaults.go`): the value resolver reduces an assignment to one read with an address default (`W13-BIND-OWN-ADD`), or one statement holds one read and one literal (`W13-BIND-DEFAULT-BESIDE`). The default is the literal AFTER the first mention of the name; a literal with a scheme wins over a bare word, so a loopback or database address is never replaced by the word next to it. A statement with several reads is asked line by line. A spelled name counts here only when env-shaped (no lower-case letter). Test files are not read. Known limit: a default written before its read is missed.
  - An env file beside the code gives bindings and nothing else (`ConfigHosts.EnvDocs`): its entries never answer the lookup of a call's name, so one environment's file never turns a name into a host.
- **Views** (`graph/viewmodel/postrules.go`). An `external_system` whose every active edge is `BINDS_ADDRESS` is an address, not a system: hidden on every preset with reason `address only`, no class card on C1. A `BINDS_ADDRESS` arrow is not drawn where a call arrow joins the same two cards in the same direction.
- **Vocabulary.** `addrname/` (public, Pro imports it) holds the name and host rules both sides must agree on (`BindingTarget`, `HostUnitName`, `InternalHostName`, `EnvOfPath`, `NameWords`). Words (role words, deploy directories, environment names, namespace keys) are rows of `scan/builtin/lexicon.yaml`, never Go.
- **Not here.** Deciding who an undetermined call addresses: Pro lists candidates and links nothing (a model pass over candidates is a separate feature). Settings bound by field-name convention (a framework that binds a config class by its field names) are not seen as reads.

## Diagrams: identity, budget, gate (2026-11-05)

What a view draws depends on three contracts the review of 2026-11-05 found broken on real repositories (spec: outer repo `docs/superpowers/specs/2026-11-05-chronicle-system-verdict.md`, plan `plans/2026-11-05-identity-budget-gate.md`):

- **Identity.** A service node comes from a package manifest (`manifestkind.IsPackage`: package.json, go.mod, *.csproj, pyproject, pom, …). A deploy manifest (`manifestkind.IsDeploy`: fly*.toml, docker-compose, Dockerfile, k8s/helm/deploy yaml, Procfile) declares a *deployment*: its `declares_service` fact becomes an alias on the package service of its directory (single-app files: nearest ancestor), an infra node for an off-the-shelf image (`manifestkind.InfraTypeForName`: postgres → database, redis → cache, kafka → broker), or — only with no package service in scope — a service marked `metadata.declared_by: deploy`. Node types from facts are normalized against the registry (`graph.NormalizeNodeType`: a model's "service"/"entry point"/"class" → provider; unknown → the layer's fallback, `metadata.declared_type` keeps what was said). A name-only reference (an injected class) reuses the node that owns the file instead of minting a path-less twin; a produces/consumes target that names a class, markup or shell text is not a topic. `ownershipMap` ranks services sharing a directory (package manifest > other file > deploy-declared) and lets root-level services own `src/**`. Bootstrap and profiled manifests declare the brokers/caches/databases the dependencies name; `EnsureManifestInfra` creates those nodes in the structural pass too.
- **Budget.** `graph/viewmodel/postrules.go`: edge class `sync` = CALLS_SERVICE, CALLS_ENDPOINT (INJECTS is class `internal`, never an arrow between free cards on C2); a `collapsed_group` node with no frame is hidden (`dependency` for packages, `no frame` otherwise); on c2/services, code no service owns is hidden (`unowned`); `PresetBudget` (c1/c2/services 40, c3/api/data 60) demotes the least salient cards (`budget`) with a Note — frames, pinned, focus and path nodes never. A blank lens says what the graph lacks (`Nothing to draw: …`).
- **Provenance line.** `VNode.Signal`/`VEdge.Signal` is computed once (`nodeProvenanceText`/`edgeProvenanceText`, bar 0.5) and printed verbatim by text, mermaid and the dashboard: `declared` (manifest infra/externals without rows), `evidence rejected` (`EvidenceSummary.Rejected` > 0, Count 0), `derived`/`inferred`, `confidence N%` below 0.5, `no evidence` only for a hard fact with a file and no row. A component with no row of its own is proven by the CONTAINS/EXPOSES_ENDPOINT row that placed it (`existenceEvidence`).
- **Gate.** `graph/viewmodel/testdata/tom-and-jerry.db` is the graph the fixture-backed view tests pin (missing = fail, never skip); `e2e/diagram_golden_test.go` renders ten presets on the imported payload and on a structural scan by the current scanner against `e2e/testdata/diagram-golden/` (`go test ./e2e/ -run Golden -update` rewrites); `mcpserver/registration_test.go` keeps both MCP servers' tool sets equal; CI runs `go vet`; `chronicle view render --format summary` + `scripts/diagram-smoke.sh <project>...` fail on a view over budget (cards, or arrows > 2x budget) or with > 20 % unconfirmed facts counted before folding and budget (`--max-unconfirmed`); Pro's audit card «Диаграммы» gates on the same number (`View.Quality`, unconfirmed share > 20 %, `diagrams.MaxUnconfirmedShare`) per repository and preset and reports the signal-line ratio beside it, not as the gate. **Fact quality (2026-11-10)** (`graph/viewmodel/factquality.go`): the gate counts the covered relationship edges (`qualityEdgeKinds`: CALLS_SERVICE, CALLS_ENDPOINT, PUBLISHES_TOPIC, CONSUMES_TOPIC) with at least one end in scope, on the graph edges themselves, so folding, hiding and the budget cannot change it. `ProofOf` decides from the edge's evidence rows, never a trust number; precedence structural > token_match > rejected > asserted > derived. Confirmed = `ProofStructural`: a valid row whose extractor is in `graph.DeterministicExtractorIDs` (`graph.ProofClass`; any other extractor id is an assertion whatever its source kind) or a row verified by a kind other than `text_contains`. A verified `text_contains` is token_match, a stale row is asserted, a refuted row is rejected, signal rows are not counted. `edgeProofOf`: a covered edge with no row of its own, or only invalidated ones, is asserted (rejected when its own rows were refuted) unless its derivation kind is `inferred`/`derived`. Unconfirmed = token_match + asserted + rejected; `scripts/diagram-smoke.sh --max-unconfirmed R|c1=R,c2=R,…` takes one limit or one per preset (CI pins the fixture's measured values).
- **Folded arrows (2026-11-10).** A folded arrow has one part per call (a covered twin folds into its call's part, the stronger proof wins, so `Parts == Weight`) and carries `Parts/Confirmed/Unconfirmed/Derived` instead of the minimum trust; text and mermaid print `N confirmed, M unconfirmed` whenever a part is unconfirmed, prefixed `! ` (mermaid also dashed, dashboard warning style) when more than half are unconfirmed (`mostlyUnconfirmed`).
- **Budget order (2026-11-10).** `applyBudget` (`postrules.go`) demotes, in order: cards with a doubt signal (evidence rejected, derived, inferred, confidence N%, no evidence, N of M unconfirmed; `declared` is a label, never doubt), then tier (detail, secondary, primary), then external class (noise < unresolved < a card that is not an external < outside the fleet < vendor), then fewest arrows, then key. The arrow limit is 2 × the card budget. The hidden summary lists the demoted names in demotion order with `budget (N with a signal)`; demotion never changes the gate's count.
- **Transport and externals (2026-11-10).** `topicTransport`/`edgeTransport` print a transport only when the node or edge states one (no `kafka` default; arrows read `pub`/`sub`). Noise externals are hidden on c2 and services with the same reason as on C1 (`applyNoiseExternalRule`). C1's service count is the number of the box's own services that C2 draws. `VGroup.Signal` is the provenance line of a collapsed service card's own node, printed by text, mermaid and the dashboard.

**Products, actors, external classes (2026-11-06).** The manifest (`.depbot/chronicle.domain.yaml`) names the business level C1 draws: `product:` (repo-level, `domains.<key>.product:` overrides per domain; keys fold with `NormalizeProductKey` = `validate.NormalizeName`, so `Sales-Portal == sales_portal`), `actors: [{key, name, description}]` and `externals: {vendors, internal_suffixes}`. `graph.EnsureManifestProduct` writes `ui.product` / `ui.actor` nodes (`declared_by: manifest`; the externals block travels as `externals_json` on the product node; a surface import merges into the same nodes and never tombstones manifest-declared ones). On every preset except c1 those nodes are hidden (reason `declared`). C1 (`graph/viewmodel/c1_product.go`) draws the product box with its actors on the left, and every `external_system` folded into a class card by `manifestkind.ClassifyExternal` (vendor / outside the fleet / unresolved / noise; `LocalNames` beat everything, PascalCase vendor names such as `GitHub` stay vendors); arrows from the box carry the base label (`HTTP`, `events`) and `VEdge.Weight` — the renderers append ` ×N`, never write it into `Label`. The dashboard adapter lays C1 out in columns (`_column`: actors | product | classes) and marks expandable product cards (`_expandable`, `+` glyph); `admin/jstest/view-adapter.test.mjs` pins it.

## Build and test

```bash
go build ./...              # build
go test ./...               # all tests (~30s)
go test ./e2e/ -v           # e2e tests only (tom-and-jerry fixture)
go test ./graph/ -v         # graph engine tests
air                         # hot-reload dev server
```

## Release / publish to npm

CI handles everything — just tag and push:

```bash
# 1. Update version in internal/cli/root.go
#    fmt.Println("chronicle v0.X.0")

# 2. Commit, tag, push
git add internal/cli/root.go
git commit -m "release: v0.X.0 — description"
git tag v0.X.0
git push origin main v0.X.0
```

CI pipeline (`.github/workflows/ci.yml`):
1. **build** — cross-compile linux/mac/windows x64/arm64
2. **release** — create GitHub Release with binaries
3. **publish-npm** — syncs version from tag, publishes `@alexdx/chronicle-mcp`

npm package: `@alexdx/chronicle-mcp` (user: `alexdx`)
The npm wrapper (`npm/`) auto-downloads the Go binary on `postinstall`.

If CI npm publish fails (2FA), manually:
```bash
cd npm && npm version 0.X.0 --no-git-tag-version && npm publish --access public
```

## Fixtures / showcase

`fixtures/tom-and-jerry/` is the showcase project — 4 NestJS microservices with Prisma, HTTP, Kafka. Used by:
- e2e tests (`e2e/tomandjerry_e2e_test.go`) — 12 tests
- README demo instructions
- Dashboard demo (project switcher)

`fixtures/orders-domain/` is a simpler 2-service fixture.

Both have `expected-graph.json` — the golden payload for import. Keep these up to date when changing the graph schema.

**Important:** `fixtures/tom-and-jerry/.depbot/chronicle.db` is tracked in git (the pre-built DB for instant demo). If the schema changes, rebuild it:
```bash
cd fixtures/tom-and-jerry && rm -rf .depbot/chronicle.db
# then scan via Claude or import via CLI
```

## Testing levels

### L1: Unit tests (Go)
Standard `go test ./...`. Tests store CRUD, graph engine, resolve logic, workflow state machine.
No LLM involved.

### L2.1: Agent extraction — targeted files (haiku)
Give Claude specific hard files and verify correct facts + types.
Fixture: `test-l21-expected.json` — 7 files (modules, services, controllers, schemas, consumers, event handlers).
Tests: from_type detection, import/injects/endpoint/http_call/model/enum/produces/consumes extraction.
Pass criteria: 35/35 checks. Model: haiku.

### L2.1.2: Flow tracing — targeted triggers (sonnet)
Give Claude trigger files with enriched graph context (flow_context with reachable nodes + files_to_read).
Fixture: `test-l212-expected.json` — 3 trigger files (arena controller, tom controller, consumer).
Tests: flow node creation, TRIGGERS_FLOW edges, REQUIRES edges.
Pass criteria: 8/8 flows. Model: sonnet (haiku produces shallow/missing flows).

### L2.2.1: Full project scan — phase 1 (haiku x3)
3 parallel haiku agents scan all 41 tom-and-jerry files (phase 1 only — stop at extract_files).
Tests: 0 duplicates, 0 DEPENDS_ON, 4 modules, 4 controllers, 12+ endpoints, correct CONTAINS/INJECTS.

### L2.2.2: Full project scan — phase 2 (sonnet)
Sonnet agents trace flows on trigger files identified by phase 1.
Tests: flow nodes created with trigger-based keys (no duplicates), TRIGGERS_FLOW + REQUIRES edges.
Uses enriched flow_context (files_to_read, reachable graph neighborhood).

### L2.2: Full project scan — combined
L2.2.1 + L2.2.2 end-to-end. Haiku for breadth, sonnet for flows.
Target: 80+ nodes, 100+ edges, 12+ flows, 0 duplicates.

### L3: Graph queries on a built graph
Given a pre-built graph, test impact analysis, dependency queries, path finding.
Tests the graph engine, not extraction.

### L4: Incremental graph updates
New facts arrive that contradict or extend the current graph.
Tests: stale marking, evidence invalidation, re-resolution, contradiction detection.

### L5+: (future)
- Cross-repo federation (chronicle-pro)
- Flow tracing accuracy (phase 2)
- Evidence verification against source code

## Key conventions

- Module path: `github.com/alexdx2/chronicle-core`
- DB file: `.depbot/chronicle.db` (per project)
- Manifest: `.depbot/chronicle.domain.yaml`
- Registry: `.depbot/chronicle.types.yaml` (optional, defaults built in)
- Node key format: `layer:type:domain:qualified_name`
- Edge key format: `from_node_key->to_node_key:EDGE_TYPE`
- live_events is ephemeral: not journaled, not carried by journal rebuild, cleared by ResetDB
- .depbot/graph.jsonl is the committed canonical snapshot; chronicle.db/events/wiki.db are local and gitignored
- Evidence carries a git blob SHA per file; freshness is computed from it, never guessed

## Dashboard dev

The dashboard is `admin/static/index.html` (~5200 lines) plus ES modules in `admin/static/js/`. This is the ONLY source of truth — `internal/admin/static/` was removed. Uses Alpine.js + D3.js.

```bash
# Dev mode serves from disk (no rebuild needed for HTML/JS changes)
chronicle admin --dev

# Or via air which rebuilds on Go changes
air
```

**Open path (2026-11-10)** (spec C1–C6; ledger `docs/superpowers/sdd-ledgers/2026-11-10-dashboard-open.md`; JS tests `node --test admin/jstest/*.test.mjs`):

- A preset view (System, Services, Components, …) never lays out the whole graph: `ensureGraphReady` loads data with `render: false` (`ModeController.loadGraph`), and only Everything renders the explore canvas.
- Everything lays out in a Web Worker (`js/layout-client.js` `runLayout`, `js/layout-worker.js`): `LAYOUT_TIMEOUT_MS` = 30 s, `EVERYTHING_LAYOUT_LIMIT` = 1500 nodes (above it a message replaces the layout), no Worker support falls back to a layout on the page. `ModeController.cancel()` runs when a preset view, Tree or a new load takes over, so a late answer never lands on another view. Everything opens on Fit all.
- dagre is vendored at `admin/static/vendor/dagre.min.js`, not a CDN.
- The legend and the fit line are not children of the container the renderer empties, so they survive rendering. Service cards show their signal and the tooltip prints it.
- Fit modes (`graph-renderer.js` `fitTransform`, `MIN_TITLE_PX` = 9): Readable (default) never shrinks a title under 9 px, anchors a view bigger than the box on its first card, and a part-line says what share of the view is visible; Fit all shows the whole view at any size. The choice is remembered per browser (`localStorage`, `readFitMode`). A list or empty view clears the fit line and hides the card legend.
- The page asks for a domain key the database has: `/api/info` returns `domain_keys` (`internal/admin/server.go`), `view-adapter.js` picks from them (the manifest name is only a label; without `domain_keys` the first key stands in).

## Chronicle Pro relationship

Pro imports this repo's public packages. When changing `graph/`, `store/`, `registry/`, `validate/`:
- Don't break the public API (method signatures, types)
- Run pro tests too: `cd ../chronicle-pro && go test ./...`
- Pro uses a `replace` directive in go.mod pointing to `../depbot`

## What NOT to commit

See `.gitignore`. Specifically:
- `*.db` files (except fixture DBs)
- `oracle` / `oracle.*` (legacy binary name)
- `CLAUDE.md` (auto-generated per project, not the repo's dev guide)
- `.superpowers/` brainstorm artifacts
- `e2e/results/` test output
- `tmp/` build artifacts
