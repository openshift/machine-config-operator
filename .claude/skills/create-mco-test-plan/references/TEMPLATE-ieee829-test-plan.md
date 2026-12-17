# Test Plan: [FEATURE NAME]

## 1. Test Plan Identifier

| Field | Value |
|---|---|
| **Identifier** | TP-[OCPSTRAT-KEY]-[short-slug] |
| **Revision** | Draft [N], [one-line description of what changed in this revision] |
| **Date** | [YYYY-MM-DD] |

---

## 2. Introduction

### 2.1 Purpose

[1 very short paragraph: business/user driver, quoting MUST/SHOULD acceptance criteria from Jira verbatim where they exist.]

### 2.2 Scope

[One sentence introducing the mapping, e.g. "[JIRA-KEY] delivers the work in N dev stories plus M. This plan maps each to test items:"]

- [requirement/story (Jira link)]: F# [through F#].
- [requirement/story (Jira link)]: F# [through F#].
- [State explicitly what is out of scope for this release and where the remainder is tracked, e.g. "Only AWS is in scope for 5.1. GA across the remaining platforms is tracked under [JIRA-KEY]."]

### 2.3 Background

[Prose describing current behavior at a functional level. Cover: what happens today that the feature changes; whether this is new work or an update, citing PR numbers/links either way; the existing coverage this plan builds on. Explain the mechanics a tester must understand, e.g. why a resource is cloned rather than patched. Avoid source file names and line numbers unless absolutely necessary.]

### 2.4 References

Each reference gets its own row — never combine multiple links in a single row. Add R# rows as needed.

| Ref | Document |
|---|---|
| R1 | [OCPSTRAT feature link] |
| R2 | [implementation epic/story link] |
| R3 | [one related epic, PR, design doc, or ProdSec review per row] |
| R4 | [relevant design or enhancement document] |
| R5 | [relevant product/API documentation] |

---

## 3. Test Items

[List the functional components, APIs, or objects under test at a system level. Name API fields, feature gates, and user-visible resources where relevant. Avoid source file names and line numbers unless absolutely necessary. Include version/build identifiers where applicable.]

- [Component — e.g. controller or daemon behavior]
- [Component — e.g. new API field, schema, parsing, validation]
- [Component — e.g. rendered configuration, admission policy, feature gate wiring]
- [Component — e.g. documentation deliverable]
- [State explicit exclusions that are referenced again in Section 5.]

---

## 4. Features to Be Tested

Each scenario is defined once here. Later sections reference these IDs. "Implemented" means automated coverage exists today (name the test case in Notes). "Partial" means some of the scenario is covered. "Proposed" identifies new coverage to be written. "Blocked" identifies an unmet prerequisite.

| ID | Requirement / Scenario | Priority | Status | Notes |
|---|---|---|---|---|
| F1 | [requirement/scenario, stated as observable behavior] | High/Medium/Low | Implemented/Partial/Proposed/Blocked | [Evidence (test case name, Polarion ID, or job/suite name) or "none yet"; plus prerequisites and ordering constraints, referencing other F# IDs, e.g. "Prerequisite: skew status must not be `Automatic` (see F14)."] |

Include interaction / non-interference checks as regular F# rows here — anything this change could break in adjacent, already-shipped functionality (e.g. user-supplied config, existing upgrade paths, other feature gates). The associated risks belong in Section 15 (Risks and Contingencies).

---

## 5. Features Not to Be Tested

Every exclusion must have a rationale — prefer quoting the Jira ticket's own words over paraphrasing. Link the follow-up ticket that owns the excluded work.

| Excluded | Rationale |
|---|---|
| [item] | [Jira-quoted reason it's out of scope/deferred, or "vendored/upstream — not MCO's to test"; link the follow-up ticket] |

---

## 6. Approach

### 6.1 Strategy

[Prose, not just a table. Explain the ownership boundary: MCO owns controller/API/daemon behavior
tested here; cross-repo dependencies are named explicitly with who owns them. State why anything is
deliberately not re-tested (e.g. vendored/upstream logic). Describe using existing test suites first.
For cluster tests: disposable environments, `[Serial]`/disruptive constraints, and exactly what must
be restored on teardown. Encode ordering constraints (admission rules, platform guards, labels) in
test setup rather than discovering them at runtime, and reference the relevant F# IDs.]

### 6.2 Test Levels

- `unit`: F# [list].
- `disruptive` (cluster, Serial, [environment qualifier, e.g. AWS TechPreview]): F# [list].
- `disruptive` (cluster, Serial, [second environment qualifier, e.g. non-AWS or AWS non-TechPreview]): F# [list].
- [`upgrade` / `manual` / `e2e-periodic`, as applicable]: F# [list].
- Blocked on [prerequisite]: F# [list].

### 6.3 Security / ProdSec Review

[Prose plus bullets: whether a ProdSec review was supplied (if none, say so and why none is expected); what this plan verifies against those recommendations; what evidence must never contain (credentials, Secret contents, keys); any RBAC/permission check the implementation relies on and how the test confirms it is not widened. Use "N/A" if there is nothing important to mention.]

### 6.4 Regression

[Prose and/or bullets: the existing suites or jobs to re-run to confirm no regression, named by suite or job; include a file name only if absolutely necessary. Note which F# rows are the dedicated regression checks, and whether regressions are covered by upgrade periodics instead of dedicated runs.]

---

## 7. Item Pass/Fail Criteria

- Per scenario: if observed state matches the stated expectation, the scenario passes. Any other behavior is recorded as a defect, including behavior that is arguably better than expected.
- Automated tests: [name the unit suites and the cluster suite/job that must pass].
- Feature acceptance: every High-priority F# item passes in its applicable environment. A scenario only counts as passing in an environment it can actually run in — [name environment-specific items, e.g. F1 on a non-TechPreview cluster, F17 on GCP/Azure]. A scenario that was not executed is not a pass.
- Defects and blockers: no unresolved Blocker or Critical defect is acceptable for sign-off. [Name any Blocked F# row and state that it is reported separately rather than counted as a failure, and what must be resolved before it can pass.]
- [Medium/Low-priority items still Proposed at sign-off are carried as tracked gaps on [JIRA-KEY], not as silent omissions.]
- **GA graduation (only if this ticket or a sibling under the same OCPSTRAT feature graduates the gate to default):** The criteria defined in https://github.com/openshift/api#defining-featuregate-e2e-tests must be met before the gate can flip.

---

## 8. Suspension/Resumption Criteria

[If none: N/A. Otherwise: "Suspend execution when:" followed by bullets, each with its "Resume when:" condition. State whether ordinary test failures are suspension criteria.]

- [Condition that makes execution impossible or meaningless] — resume when [condition].
- [e.g. a blocked prerequisite that makes every other scenario untestable] — resume when [a build with the fix is available].

---

## 9. Test Deliverables

1. This plan.
2. Automated test changes for the Proposed items.
3. Execution logs and job URLs, candidate build identifiers, [specific log excerpts/evidence the plan asserts on], and [before/after resource evidence].
4. Quality stories for Proposed and Blocked rows not already covered by [JIRA-KEY] and [JIRA-KEY], filed as real tickets.
5. A result summary that separates [release acceptance] from the deferred items in Section 5.

---

## 10. Testing Tasks

List the QE/testing tasks that exist in Jira to fulfill this plan — each with its key, summary, status, and the F# rows it covers. If none exist, propose the minimal set (three or four tasks) to file under the epic, each with its F# scope and prerequisite. Do not list generic process steps, execution reminders, or non-QE prerequisites.

---

## 11. Environmental Needs

- Platforms: [confirmed with requester — e.g. AWS/GCP primary, others via CI job matrix]
- Architectures: [x86_64/arm64/s390x/ppc64le]
- Topology: [SNO/compact/multi-node/HyperShift-HCP]
- FIPS / disconnected: [yes/no/N/A]
- OCP versions in scope: [...]
- Build / image source: [e.g. feature-branch image, custom payload, standard pipeline]
- Tooling: [e.g. oc/kubectl, openssl, must-gather, specialized CLI]
- Test data / fixtures: [e.g. sample workloads, custom certificates, pre-configured resources]

---

## 12. Responsibilities

Tracked in the Jira feature: [link to the Jira feature]

---

## 13. Staffing and Training Needs

[Prose intro if useful, then bullets of the specific knowledge execution requires — subsystems, object models, tools, validation mechanisms, cloud concepts.]

- [required skill/knowledge].
- [required skill/knowledge].

---

## 14. Schedule

[Prose: tracked in Jira under [links]; target release; current feature status (e.g. Dev Complete); what execution depends on (candidate build availability, environment, external prerequisites in Section 15). Do not invent dates that Jira does not carry.]

---

## 15. Risks and Contingencies

Each risk should tie to a specific, named uncertainty in the feature spec — not generic risk language.

| ID | Risk | Impact | Mitigation |
|---|---|---|---|
| R-1 | [specific uncertainty, e.g. "requirement is only SHOULD, not MUST"] | [concrete consequence] | [concrete mitigation, and which F# row covers or depends on it] |

Include external dependencies and unresolved items here — real blockers waiting on another team's decision, an upstream fix, or an undefined CI signal contract. Not for questions to the requester; those must be resolved in chat before this file is written.

---

## 16. Approvals

Tracked in Jira: [JIRA-KEY], under epic [JIRA-KEY]. [How review of this document is recorded, e.g. "Review of this document is recorded on the MCO pull request that introduces it."]

---
