# Packwright — Claude Code / Codex Coordination

This is the **shared, Git-tracked handoff ledger** for Claude Code, Codex and other contributors working on Packwright in `KRDucky/xdcc-core`. Read it at the start of every task and update it before handing work to another contributor. It is not a substitute for the current code, PR diff, CI, owner instructions, or [project memory](docs/PROJECT_MEMORY.md).

## Authority and boundaries

- Ian is the project owner. Current explicit owner decisions override older plans and agent notes.
- Packwright is the standalone application; XDCC Core is its reusable Go protocol engine. Repository and module remain `KRDucky/xdcc-core` and `github.com/KRDucky/xdcc-core`. Do not rename them without authorization.
- Curator is an external API consumer, not an in-process host of the engine. Curator PR [#101](https://github.com/KRDucky/curator/pull/101) recorded this boundary and branding. Curator-side integration belongs in its own repository.
- Read [CONTRIBUTING.md](CONTRIBUTING.md), [project memory](docs/PROJECT_MEMORY.md), [development plan](docs/DEVELOPMENT_PLAN.md), relevant ADRs and the current branch/PR before changing code. Local `AGENTS.md`, `CLAUDE.md` and `.claude/` remain local under the existing ignore policy. Add a pointer to this file to both agents' local instructions.
- Completed library milestones are historical evidence. Do not restart them, replace the validated engine, or change public API baselines without a reviewed reason.
- Preserve focus: IRC/XDCC download management, standalone WebUI and API. No media-manager features, unrelated download protocols or unnecessary infrastructure.

## Coordination protocol

1. At session start, fetch current GitHub state and inspect the relevant branch, PR and exact head SHA. Read the latest ledger entry and check whether it still matches that SHA. Local checkouts and old summaries can be stale.
2. Declare the assigned task, owning contributor, branch, dependency and acceptance criteria. Do not make concurrent changes to the same files/branch without coordinating. Keep new work in its own branch; do not overwrite another contributor's existing PR. If a task is unassigned, do not assume ownership of another agent's work.
3. Implement a bounded change, with tests and documentation. Update the handoff as part of the task's PR when practical. If changing only the ledger after a review, avoid modifying the reviewed implementation branch merely to record a finding; use a PR comment with the exact reviewed SHA, and synchronize the ledger on the next coordinated update.
4. Review the exact implementation SHA, not just a PR description. Report specific findings with file/line, defect, impact, reproduction/evidence, severity and acceptance criteria. Findings concerning an older SHA must be rechecked if the relevant code changed. Distinguish bugs from suggestions and accepted trade-offs.
5. The implementing agent addresses actionable findings or records a reasoned disagreement. The reviewer verifies the actual fix SHA. Do not reopen resolved decisions without new evidence or create circular approvals. Escalate unresolved architecture/risk questions to Ian.
6. Record results in the format below. Never claim a check, test, compatibility result, merge or deployment unless supported by actual evidence. PR reports and historical results are not fresh independent validation.
7. Only merge, release, publish or deploy when authorized for the relevant work. Respect required checks and owner decisions. Public IRC tests still require the documented permissions; routine tests use simulated servers and disposable paths. Never use production credentials or user download/media folders.

### Review responsibilities

Claude and Codex may alternate implementation/review roles as assigned by Ian. A handoff is not permission to implement an unassigned milestone, claim a gate complete, or merge a PR. The owner decides unresolved scope, risk and release matters.

### Status terminology

- **Planned:** proposal, not implementation.
- **In progress:** owner/branch identified, work not yet reviewable.
- **Ready for review:** exact head SHA and test report supplied.
- **Changes requested:** concrete findings awaiting response.
- **Verified:** reviewer verified the stated SHA and evidence.
- **Merged:** GitHub confirms merge commit; not equivalent to release or production readiness.
- **Blocked:** record the reason and next owner action.

## Active work and initial synchronization snapshot

**Snapshot date:** 2027-01-01. Refresh against GitHub before taking action.

| Item | Verified repository state |
|---|---|
| Main at inspection | `7d26300ea1cbb3c728f7154c355fbdb3373ff53a` — merge of #40 (Packwright) |
| Library phase | Existing documentation reports M0–M12, G0 and E1 complete; `v0.1.0` is tagged at `cb95ec9` according to `docs/PROJECT_MEMORY.md`. |
| Application | [#40 — Add Packwright](https://github.com/KRDucky/xdcc-core/pull/40), branch `app`, head `e815a727adf201c2559d0ff8562ae3189c455905`, **merged**. Not released. |
| Contributor | Claude Code implemented #40. |
| Branding | Done in #40: program, image, database, web UI and `PACKWRIGHT_` settings. Repository, module and library stay XDCC Core. |
| Curator adapter | Not implemented. `docs/CURATOR_INTEGRATION.md` maps Curator's download-client interface to the API. |
| Next coordinated action | Unassigned. Candidates: an independent review of the merged code at `7d26300`, and a test against a bot that Ian runs or has permission for. Ian assigns. |

### PR #40 reported validation (not independently rerun)

The PR author reports Go tests, vet, Staticcheck, govulncheck, license checks, ARM64 cross-compilation, 15 repeated race-detector runs for downloads, manual browser checks and a non-root container restart test. The Docker build used a proxy-adapted copy of the Dockerfile. Recheck against the latest diff, CI and reproducible evidence; the browser script was not committed according to the PR description.

Reported gaps: no live bot/public-network testing; app-level TLS/SASL/passive DCC not tested; NickServ, per-transfer speed limits, schedules, directory browser, UI backup, scoped keys, metrics, UI logs, automated browser tests and base-image digest pins not complete. The app currently uses IRC client log messages for connection state; an API callback would need owner review. Classify each gap against approved acceptance criteria rather than automatically treating every follow-on feature as a release blocker.

## Handoff entry template

Append a new entry when implementation is ready for review, review has concluded, a blocker changes, or the owner assigns new work. Keep only the active/recent entries here; archive lengthy evidence in PR comments, milestone reports and project memory. Record each agent's own actions truthfully.

```markdown
### YYYY-MM-DD HH:MM UTC — Agent / task
- Role: implementation | review | coordination
- Status: planned | in progress | ready for review | changes requested | verified | merged | blocked
- Milestone / owner:
- Branch / PR:
- Base SHA:
- Implementation head SHA:
- Reviewed SHA (if reviewing):
- Scope and explicit exclusions:
- Changes / affected files:
- Acceptance criteria:
- Commands and outcomes (pass/fail/skip, exact environment):
- Evidence links (CI, PR comments, reports):
- Findings (severity, file:line, evidence, expected fix):
- Outstanding gaps / risks / decisions needed:
- Next action and assigned owner:
- Merge/release authorization and verified state:
```

## Initial ledger entry

### 2027-01-01 — ChatGPT / establish shared coordination
- Role: coordination
- Status: ready for review
- Scope: create this tracked handoff file; do not change application code, existing local agent files, or PR #40.
- Base SHA: `cb95ec9b8abb3d61ede77834fcf663cef3fb28f3`
- Evidence: GitHub main, open PR list, PR #40 metadata and its comparison with main; read CONTRIBUTING.md and docs/PROJECT_MEMORY.md.
- Tests: documentation-only; no Go, browser or runtime tests executed for this ledger.
- Next action: both agents use this ledger; implementation owner/reviewer coordinate the live application PR at its latest SHA.
- Authorization: owner requested the coordination file; no application release or production deployment authorized by this request.

### 2027-01-01 18:17 UTC — Claude Code / Packwright application, PR #40
- Role: implementation
- Status: merged
- Branch / PR: `app`, [#40](https://github.com/KRDucky/xdcc-core/pull/40)
- Base SHA: `cb95ec9b8abb3d61ede77834fcf663cef3fb28f3`
- Implementation head SHA: `e815a727adf201c2559d0ff8562ae3189c455905`; merge commit `7d26300ea1cbb3c728f7154c355fbdb3373ff53a`
- Scope: queue, HTTP API, web UI, container. Excluded: Curator's side, releases, published images, public IRC.
- Changes since the snapshot of `6f77be6`: the Packwright names, default group 1500 and umask 022 (`bb8780b`); orderly shutdown when serving fails, clearer lock errors (`e815a72`).
- Owner decisions: the first account takes a one-time setup code from the log; the Packwright name; "merge when ready".
- Commands and outcomes: CI passed on `e815a72` (Go tests with the race detector, fuzz smoke, web UI and image build, API compatibility, dependency policy, specification checks). The long acceptance and large-file jobs don't run on pull requests; they were started on `main` by the merge, and their result isn't recorded here. Locally after the last change: race tests, vet and staticcheck of `cmd/` only, and a start, second-instance and stop check by hand.
- Reviews: Bugbot, Cursor's security reviewer and Graphify, all automatic. Graphify last reviewed `bb8780b`, not `e815a72`. No independent review by Codex or a person took place.
- Findings declined, with reasons on the PR: a duplicate-add race that can't be reached, `PUT` defaults that are documented, and publishing the web port on all addresses.
- Outstanding gaps: no real bot or public network tested; TLS, SASL and passive DCC not tested through the app; some library tests subscribe to events after sending a request and could fail on a slow machine (fixed in `passive_test.go` only); the features and digest pins listed under #40 above.
- Next action and assigned owner: none assigned; Ian decides.
- Merge/release authorization: Ian approved the merge in the project chat at 17:59 UTC. No release or deployment authorized.

**Packwright handles downloading. Curator handles media management. Keep that boundary intact.**
