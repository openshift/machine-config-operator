# Test Plan — MCP Updated Status with Manual Node Actions

**Jira Feature (RFE):** [RFE-3249](https://redhat.atlassian.net/browse/RFE-3249) — When cordoning a node, MCO should not show as UPDATING True

**Jira Epic/Story (implementation tickets):** 
- [MCO-2571](https://redhat.atlassian.net/browse/MCO-2571) — Feature epic
- [MCO-2572](https://redhat.atlassian.net/browse/MCO-2572) — Update calculateStatus (PR [#6536](https://github.com/openshift/machine-config-operator/commit/5a89b3316ce79a07aab874e5b49f5cb7766c3e86), merged)
- [MCO-2573](https://redhat.atlassian.net/browse/MCO-2573) — Update MCN functionality (PR [#6682](https://github.com/openshift/machine-config-operator/commit/d7cef366b8a6ebdb2d45adf651a117f678e1c410), merged)

**Related items:**
- [OCPBUGS-132697](https://redhat.atlassian.net/browse/OCPBUGS-132697) — Extended E2E tests scale-down wait logic update required by MCO-2573

**Feature status:** All dev work complete

---

## 1. Test Plan Identifier

| Field | Value |
|---|---|
| **Identifier** | TP-RFE-3249-mcp-updated-status |
| **Revision** | 2 |
| **Date** | 2026-12-16 |

---

## 2. Introduction

### 2.1 Purpose

Validate that MCPs report Updated=True when all nodes have applied their target configuration, even if nodes are not ready due to manual administrative actions (cordon, drain), and that MCN conditions properly reflect manual node actions. Business driver: RFE-3249 — prevent confusion when manual node maintenance causes MCO to appear stuck in updating state despite configuration rollout being complete.

### 2.2 Scope

Per the Jira acceptance criteria, the feature is expected to deliver:

1. **MCPs stay "Updated" when nodes are updated but not ready (MUST)** — MCP Updated=True condition when all nodes have applied their target MachineConfig, regardless of node Ready status
2. **MCN conditions properly reflect manual node actions (MUST)** — MCN conditions surface node conditions: Cordoned, Drained, Uncordoned, RebootedNode, Resumed
3. **Relevant tests created (MUST)** — Automated e2e tests validating new MCP/MCN condition behavior

### 2.3 Background — Current Behavior Relevant to Testing

**Pre-feature behavior:**
- **MCP status:** Pool Updated=False when ANY node is not ready, even if all nodes have the correct config applied
- **MCN status:** No visibility into manual administrative actions (cordon, drain, reboot) performed outside MCO updates

**Post-feature changes (UPDATE work, not new functionality):**

**MCO-2572 (PR #6536):**
- **Change:** Pool status calculation now correctly marks pools as Updated=True when all machines are at desired config, even if nodes are manually cordoned/unavailable and no MOSB is updating.
- **Rationale:** Previously, pools incorrectly showed Updated=False when nodes were manually made unready despite all machines having correct config.

**MCO-2573 (PR #6682):**
- **Change:** MCNs now track and report external node actions (cordon, drain, uncordon, reboot) via conditions.
- **Rationale:** MCN already has the ability to track node actions, so it should be populated in the situations highlighted by the RFE (manual node actions by customers).
- **Test framework impact:** The new MCN condition behavior changed how automated tests must wait for scale up/down MachineSet operations (tracked via OCPBUGS-132697).

**Existing test coverage this builds on:** MCP status calculation unit tests; MCN e2e tests for automated cordon/drain during MC roll-outs (since 4.19).

**New tests added:**
- 4 new unit test cases (PR #6536)
- New E2E test cases (PR #6682)

---

## 3. Test Items

- MCP status controller — calculateStatus logic update
- MCN status controller — External node action tracking
- Node reconciliation logic — Detecting manual actions and propagating to MCN status

---

## 4. Features to Be Tested

| ID | Requirement / Scenario | Priority | Status | Test location / evidence |
|---|---|---|---|---|
| F1 | MCP Updated=True when all nodes have target config applied, even if nodes cordoned (MCO-2572) | High | Implemented | Unit tests (PR #6536) |
| F2 | MCP Updated=True when all nodes have target config applied, even if nodes drained (MCO-2572) | High | Implemented | Unit tests (PR #6536) |
| F3 | MCP READYMACHINECOUNT decreases when nodes cordoned/drained, but UPDATEDMACHINECOUNT and Updated=True remain (MCO-2572) | High | Implemented | Unit tests (PR #6536) |
| F3a | MCP Updated=True when node has target config applied but Ready=False | High | Proposed | Extend unit tests (PR #6536 patterns) |
| F4 | MCN Cordoned condition and CORDONEDNODE=True when node manually cordoned (MCO-2573) | High | Implemented | E2E tests (PR #6682) |
| F5 | MCN Drained condition and DRAINEDNODE=True when node manually drained (MCO-2573) | High | Implemented | E2E tests (PR #6682) |
| F6 | MCN Uncordoned condition and UNCORDONEDNODE=True when node uncordoned (MCO-2573) | High | Implemented | E2E tests (PR #6682) |
| F7 | MCN RebootedNode condition and REBOOTEDNODE=True when node manually rebooted (boot ID change) (MCO-2573) | High | Implemented | E2E tests (PR #6682) |
| F8 | MCN Resumed condition when node resumes normal operations (MCO-2573) | High | Implemented | E2E tests (PR #6682) |
| F9 | MCN conditions transition correctly: cordon -> uncordon (Cordoned True->False, Uncordoned True) | High | Implemented | E2E tests (PR #6682) |
| F10 | MCN conditions transition correctly: cordon -> drain -> uncordon | High | Implemented | E2E tests (PR #6682) |
| F11 | No regression: MCP continues Updated=False or Updating=True when config rollout in progress | High | Implemented | Unit tests (PR #6536) |
| F12 | Backward compatibility: existing MCP/MCN behavior unchanged for normal (non-manual-action) scenarios | High | Implemented | E2E tests (PR #6682) |
| F13 | Multiple nodes in different states (some cordoned, some ready) correctly reflected in MCP/MCNs | Medium | Proposed | Automated E2E test (Jira TBD) |
| F14 | Edge case: RESUMED/REBOOTEDNODE conditions do NOT unset after uncordon (observed behavior) | Medium | Implemented | E2E tests (PR #6682) |
| F15 | Interaction: MCP status with paused pools | Medium | Implemented | Unit tests (PR #6536) |
| F16 | Interaction: MachineOSBuild (MOSB) status checks in layered pools | Medium | Implemented | Unit tests (PR #6536) |
| F17 | Interaction: Image mode reporting feature (AppliedFilesAndOS vs AppliedFiles conditions) | Medium | Implemented | Unit tests (PR #6536) |
| F18 | Interaction: Custom MachineConfigPools (non-default pools) | Medium | Implemented | E2E tests (PR #6682) |
| F19 | Interaction: PinnedImageSets degraded status | Medium | Implemented | E2E tests (PR #6682) |
| F20 | Interaction: MCN sync when nodes created/deleted | Medium | Implemented | E2E tests (PR #6682) |
| F21 | Interaction: MCN scoped access (MCD can only access its own MCN) | Medium | Implemented | E2E tests (PR #6682) |
| F22 | Interaction: MOSC (MachineOSConfig) applied to existing nodes, MCN image status | Medium | Implemented | E2E tests (PR #6682) |
| F23 | Upgrade: 5.0 -> 5.1, verify new MCP/MCN behavior post-upgrade | Medium | Proposed | Automated E2E test (Jira TBD) |

---

## 5. Features Not to Be Tested

| Excluded | Rationale |
|---|---|
| Automatic node drain/cordon by MCO during MC roll-outs | Out of scope; already tested in MCN e2es since 4.19. Feature only tracks manual actions performed by administrators |
| Node auto-recovery mechanisms | Separate feature; only status visibility is in scope |
| Performance impact of condition updates | Not a functional requirement; observable via existing metrics |
| Non-Kubernetes node actions (e.g., manual SSH reboot without drain) during MCO update or when boot IDs are not recorded | Narrowly scoped: SSH reboots ARE detectable via boot-ID when no MCO update is in progress and boot IDs are recorded (see F7). Only excluded when detection is not possible |

---

## 6. Approach

### 6.1 Strategy

MCO owns the controller/daemon behavior tested here: MCP status calculation and MCN external action detection. Cross-repo dependencies include the MachineConfigNode API in `openshift/api` (owned by API approvers) and CI job definitions in `openshift/release` (owned by TRT).

This is UPDATE work extending existing MCN functionality, not net-new greenfield development. The test plan focuses on the delta: pool status semantics when nodes are manually made unready, and MCN condition additions for external actions. We deliberately do NOT re-test the full MCN lifecycle or pool update orchestration — those are covered by existing suites (see Section 2.3 existing coverage).

Vendored/upstream logic (Kubernetes node conditions, kubelet Ready status) is not MCO's to test; MCO only orchestrates based on those signals.

### 6.2 Test Levels

**Unit Tests:**
- **Covers:** F1, F2, F3, F3a, F11, F15, F16, F17
- **Implemented in:** PR #6536 (F3a proposed)
- **Execution:** Pre-submit CI (runs on every PR)

**E2E Tests:**
- **Covers:** F4-F10, F12, F14, F18-F22
- **Implemented in:** PR #6682
- **Includes:** E2E assertion that a current pool remains Updated=True during a manual cordon or drain (F1-F3 E2E coverage)

**Proposed Automation:**
- **Covers:** F13 (mixed node states), F23 (upgrade testing)
- Upgrade path validation (5.0 -> 5.1)

### 6.3 Regression

Existing test suites to re-run to confirm no regression (tied to interaction F# rows in Section 4):

- Extended-priv MCN suite — covers F12, F18-F22
- Unit test suite — covers F11, F15-F17
- MCP update e2e tests — verify normal rollouts unchanged

---

## 7. Item Pass/Fail Criteria

- **Per case:** passes only when actual matches expected; else fails and a defect is filed.
- **Unit tests:** all unit tests must pass; both new unit tests (4 added for MCO-2572) and old unit tests. No regression should happen at unit test level.
- **Feature acceptance:** every High-priority F# item (F1-F12) has >=1 passing case with zero Blocker/Critical defects.

---

## 8. Test Deliverables

- This test plan
- Automated test code (PRs #6536 and #6682, both merged)
- Execution logs / evidence (tracked in Jira evidence task - see Section 9)

---

## 9. Testing Tasks

Populate in Jira; track via MCO-2571 epic child task:

**MCO-XXXX: Gather QE test evidence (implemented features, ~2 SP)**
- Provide PROW links for pre-submit unit test execution
- Provide PROW links for disruptive suite execution (e2e tests)
- Document pass/fail status and verify any failures are unrelated to this feature
- Covers evidence for implemented features (F1-F12, F14-F22)

**MCO-XXXX: Automate proposed test coverage (~3 SP)**
- F13: Automated E2E test for mixed node states (some cordoned, some ready)
- F23: Automated upgrade path validation (5.0 -> 5.1)
- Owner: TBD

**Total effort:** ~5 SP (implemented tests in merged PRs #6536 and #6682; remaining work is evidence gathering and proposed automation for F13/F23)

---

## 10. Environmental Needs

- **Platforms:** AWS, GCP (primary); feature is platform-agnostic, no additional platform-specific testing needed
- **Architectures:** x86_64 (primary); feature is architecture-agnostic, no additional arch-specific testing needed
- **Topology:** Multi-node, HA (3 control plane). Skip tests on SNO/compact via SkipIfCompactOrSNO.
- **OCP versions in scope:** 5.1 (feature introduced)
- **Build / image source:** 5.1 nightly builds (PRs #6536 and #6682 merged)
- **Tooling:** oc CLI (cordon/uncordon/drain commands), `oc get mcp/mcn`, `oc describe mcn`, cluster-admin access

---

## 11. Responsibilities

Tracked in the Jira feature: [MCO-2571](https://redhat.atlassian.net/browse/MCO-2571)

---

## 12. Schedule

Tracked in the Jira feature: [MCO-2571](https://redhat.atlassian.net/browse/MCO-2571)

---

## 13. Risks and Contingencies

| ID | Risk | Impact | Mitigation |
|---|---|---|---|
| R-1 | RESUMED/REBOOTEDNODE conditions do NOT unset after uncordon (observed in verification) — unclear if expected behavior | Test assertions may be ambiguous or feature incomplete | Clarify with Dev (MCO-2573 owner) if this is intentional design or requires follow-up fix. Document in test expectations. |
| R-2 | Existing e2e tests may assume Updated=True => nodes ready; could break after MCO-2572 | Test failures, delayed CI signal | Audit existing MCP status checks in the extended-priv MCO e2e suite; update assertions to match new semantics. |
| R-3 | Interaction with upgrade-monitor logic (significant changes in MCO-2573) | Upgrade disruption or status reporting issues | Explicit upgrade test (F23) validates this; regression suite re-runs upgrade scenarios. |

---

## 14. Approvals

Tracked in the Jira feature: [MCO-2571](https://redhat.atlassian.net/browse/MCO-2571)
