# Test Plan — MCP Updated Status with Manual Node Actions

**Jira Feature (RFE):** [RFE-3249](https://redhat.atlassian.net/browse/RFE-3249) — When cordoning a node, MCO should not show as UPDATING True

**Jira Epic/Story (implementation tickets):** 
- [MCO-2571](https://redhat.atlassian.net/browse/MCO-2571) — Feature epic
- [MCO-2572](https://redhat.atlassian.net/browse/MCO-2572) — Update calculateStatus (PR #6536, merged Sep 25, 2026)
- [MCO-2573](https://redhat.atlassian.net/browse/MCO-2573) — Update MCN functionality (PR #6682, merged Nov 8, 2026)

**Related items:**
- [OCPBUGS-132697](https://redhat.atlassian.net/browse/OCPBUGS-132697) — Extended E2E tests scale-down wait logic update required by MCO-2573

**Feature status at time of writing:** UPDATE work extending existing MCN functionality, targeted OCP 5.1

**Snapshot pin:** This plan reflects `openshift/machine-config-operator` at PR #6536 (commit `d82238013554f63fad98fc5c570e39af66018284`) and PR #6682 (commit `1fb0ab23cc569ee9a526f968e52bf7c29e1f6a30`); re-verify after the referenced PRs merge.

---

## 1. Test Plan Identifier

| Field | Value |
|---|---|
| **Identifier** | TP-RFE-3249-mcp-updated-status |
| **Revision** | 1 |
| **Date** | 2026-12-01 |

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

Grounded in the codebase at PR #6536 and PR #6682:

**Pre-feature behavior:**
- **MCP status:** Pool Updated=False when ANY node is not ready, even if all nodes have the correct config applied
- **MCN status:** No visibility into manual administrative actions (cordon, drain, reboot) performed outside MCO updates

**Post-feature changes (UPDATE work, not new functionality):**

**MCO-2572 (PR #6536):**
- **Change:** Pool status calculation now correctly marks pools as Updated=True when all machines are at desired config, even if nodes are manually cordoned/unavailable and no MOSB is updating.
- **Rationale:** Previously, pools incorrectly showed Updated=False when nodes were manually made unready despite all machines having correct config.

**MCO-2573 (PR #6682):**
- **Change:** MCNs now track and report external node actions (cordon, drain, uncordon, reboot) via new conditions and preserve reboot reporting across pinned-image condition refreshes.
- **Rationale:** Manual administrative actions were not reflected in MCN status, causing confusion.
- **Test framework impact:** The new MCN condition behavior changed how automated tests must wait for scale up/down MachineSet operations (tracked via OCPBUGS-132697).

**Existing test coverage this builds on:** MCP status calculation unit tests.

**New tests added:**
- 8 new Polarion test cases (PolarionID: 69187, 69197, 69205, 81831, 69755, 74644, 80333, 85901)
- 4 new unit test cases

---

## 3. Test Items

- MCP status controller — calculateStatus logic update
- MCN status controller — External node action tracking
- MCN conditions — New condition types: Cordoned, Drained, Uncordoned, RebootedNode, Resumed
- MCN status columns — CORDONEDNODE, DRAINEDNODE, REBOOTEDNODE, UNCORDONEDNODE, RESUMED
- MachineConfigNode API — New condition definitions
- Node reconciliation logic — Detecting manual actions and propagating to MCN status

---

## 4. Features to Be Tested

| ID | Requirement / Scenario | Priority | Status | Test location / evidence |
|---|---|---|---|---|
| F1 | MCP Updated=True when all nodes have target config applied, even if nodes cordoned (MCO-2572) | High | Implemented | Unit tests (PR #6536) |
| F2 | MCP Updated=True when all nodes have target config applied, even if nodes drained (MCO-2572) | High | Implemented | Unit tests (PR #6536) |
| F3 | MCP READYMACHINECOUNT decreases when nodes cordoned/drained, but UPDATEDMACHINECOUNT and Updated=True remain (MCO-2572) | High | Implemented | Unit tests (PR #6536) |
| F4 | MCN Cordoned condition and CORDONEDNODE=True when node manually cordoned (MCO-2573) | High | Implemented | E2E tests (PR #6682, Polarion:69187, 69197) |
| F5 | MCN Drained condition and DRAINEDNODE=True when node manually drained (MCO-2573) | High | Implemented | E2E tests (PR #6682, Polarion:69187, 69197) |
| F6 | MCN Uncordoned condition and UNCORDONEDNODE=True when node uncordoned (MCO-2573) | High | Implemented | E2E tests (PR #6682, Polarion:69197) |
| F7 | MCN RebootedNode condition and REBOOTEDNODE=True when node manually rebooted (boot ID change) (MCO-2573) | High | Implemented | E2E tests (PR #6682, Polarion:69187, 69197) |
| F8 | MCN Resumed condition when node resumes normal operations (MCO-2573) | High | Implemented | E2E tests (PR #6682, Polarion:69197) |
| F9 | MCN conditions transition correctly: cordon → uncordon (Cordoned True→False, Uncordoned True) | High | Implemented | E2E tests (PR #6682, Polarion:69197) |
| F10 | MCN conditions transition correctly: cordon → drain → uncordon | High | Implemented | E2E tests (PR #6682, Polarion:69197) |
| F11 | No regression: MCP continues Updated=False or Updating=True when config rollout in progress | High | Implemented | Unit tests (PR #6536) |
| F12 | Backward compatibility: existing MCP/MCN behavior unchanged for normal (non-manual-action) scenarios | High | Implemented | E2E tests (PR #6682, Polarion:69187, 69205) |
| F13 | Multiple nodes in different states (some cordoned, some ready) correctly reflected in MCP/MCNs | Medium | Proposed | QE evidence task (Jira TBD) |
| F14 | Edge case: RESUMED/REBOOTEDNODE conditions do NOT unset after uncordon (observed behavior) | Medium | Implemented | E2E tests (PR #6682, Polarion:69197) |
| F15 | Interaction: MCP status with paused pools | Medium | Implemented | Unit tests (PR #6536) |
| F16 | Interaction: MachineOSBuild (MOSB) status checks in layered pools | Medium | Implemented | Unit tests (PR #6536) |
| F17 | Interaction: Image mode reporting feature (AppliedFilesAndOS vs AppliedFiles conditions) | Medium | Implemented | Unit tests (PR #6536) |
| F18 | Interaction: Custom MachineConfigPools (non-default pools) | Medium | Implemented | E2E tests (PR #6682, Polarion:80333) |
| F19 | Interaction: PinnedImageSets degraded status | Medium | Implemented | E2E tests (PR #6682, Polarion:81831) |
| F20 | Interaction: MCN sync when nodes created/deleted | Medium | Implemented | E2E tests (PR #6682, Polarion:69755) |
| F21 | Interaction: MCN scoped access (MCD can only access its own MCN) | Medium | Implemented | E2E tests (PR #6682, Polarion:74644) |
| F22 | Interaction: MOSC (MachineOSConfig) applied to existing nodes, MCN image status | Medium | Implemented | E2E tests (PR #6682, Polarion:85901) |
| F23 | Upgrade: 5.0 → 5.1, verify new MCP/MCN behavior post-upgrade | Medium | Proposed | QE evidence task (Jira TBD) |

---

## 5. Features Not to Be Tested

| Excluded | Rationale |
|---|---|
| Automatic node drain/cordon by MCO | Out of scope; feature only tracks manual actions performed by administrators |
| Node auto-recovery mechanisms | Separate feature; only status visibility is in scope |
| Performance impact of condition updates | Not a functional requirement; observable via existing metrics |
| Non-Kubernetes node actions (e.g., manual SSH reboot without drain) | Undetectable by MCO; out of scope |

---

## 6. Approach

### 6.1 Strategy

MCO owns the controller/daemon behavior tested here: MCP status calculation and MCN external action detection. Cross-repo dependencies include the MachineConfigNode API in `openshift/api` (owned by API approvers) and CI job definitions in `openshift/release` (owned by TRT). Documentation is owned by OSDOCS (no epic for this feature per earlier discussion).

This is UPDATE work extending existing MCN functionality, not net-new greenfield development. The test plan focuses on the delta: pool status semantics when nodes are manually made unready, and MCN condition additions for external actions. We deliberately do NOT re-test the full MCN lifecycle or pool update orchestration — those are covered by existing suites (see Section 2.3 existing coverage).

Vendored/upstream logic (Kubernetes node conditions, kubelet Ready status) is not MCO's to test; MCO only orchestrates based on those signals.

### 6.2 Test Levels

**Unit/Integration Tests:**
- **Covers:** F1, F2, F3, F11, F15, F16, F17
- **Implemented in:** PR #6536 and PR #6682

**E2E Tests:**
- **Covers:** F4-F10, F12, F14, F18-F22
- **Implemented in:** PR #6682 (Polarion test cases listed in Section 4)

**Proposed Automation (QE tasks):**
- **Covers:** F13 (mixed node states), F23 (upgrade testing)
- Multi-node scenarios with varied conditions (cordon node1, drain node2, ready node3)
- Upgrade path validation (5.0 → 5.1)

### 6.3 Security / ProdSec Review

N/A — This feature does not involve credential handling, permission changes, or new API exposure. It only enhances status reporting of existing node conditions.

### 6.4 Regression

Existing test suites to re-run to confirm no regression (tied to interaction F# rows in Section 4):

- Extended-priv MCN suite — covers F12, F18-F22
- Unit test suite — covers F11, F15-F17
- MCP update e2e tests — verify normal rollouts unchanged

---

## 7. Item Pass/Fail Criteria

- **Per case:** passes only when actual matches expected; else fails and a defect is filed.
- **Unit tests:** all unit tests must pass; both new unit tests (4 added for MCO-2572) and old unit tests. No regression should happen at unit test level.
- **Feature acceptance:** every High-priority F# item (F1-F12) has ≥1 passing case with zero Blocker/Critical defects.
- **GA graduation:** N/A — this feature is not behind a feature gate.

---

## 8. Suspension/Resumption Criteria

N/A

---

## 9. Test Deliverables

- This test plan
- Test case specifications (Polarion cases: 69187, 69197, 69205, 81831, 69755, 74644, 80333, 85901)
- Automated test code (PRs #6536 and #6682)
- Execution logs / evidence (tracked in Jira evidence task - see Section 10)
- Quality stories filed in Jira for evidence gathering

---

## 10. Testing Tasks

Populate in Jira; track via MCO-2571 epic child task:

**MCO-XXXX: Gather QE test evidence (all features, 3 SP)**
- Provide PROW links for unit test execution (recent nightly build)
- Provide PROW links for disruptive suite execution (e2e tests)
- Provide analyzed PROW links for long-duration suite (regression validation)
- Document pass/fail status and verify any failures are unrelated to this feature
- Covers evidence for F1-F23

**Total effort:** ~3 SP (all tests implemented in PRs #6536 and #6682; task focuses on evidence gathering and documentation)

---

## 11. Environmental Needs

- **Platforms:** AWS, GCP (primary); others via CI job matrix (vSphere, Azure, bare metal)
- **Architectures:** x86_64 (primary), arm64/s390x/ppc64le via CI
- **Topology:** Multi-node (minimum 3 workers for F13 mixed-state testing), HA (3 control plane). Skip tests on SNO/compact via SkipIfCompactOrSNO.
- **FIPS / disconnected:** N/A
- **OCP versions in scope:** 5.1 (feature introduced)
- **Build / image source:** 5.1 nightly builds with MCO-2572/MCO-2573 merged (post Nov 8, 2026)
- **Tooling:** oc CLI (cordon/uncordon/drain commands), `oc get mcp/mcn`, `oc describe mcn`, cluster-admin access
- **Test data / fixtures:** MachineConfig samples (file additions, kernel args), sample workloads for drain validation

---

## 12. Responsibilities

Tracked in the Jira feature: [MCO-2571](https://redhat.atlassian.net/browse/MCO-2571)

---

## 13. Staffing and Training Needs

- Familiarity with MCO architecture: MCP, MCN, MachineConfig, node update lifecycle
- Kubernetes node lifecycle: cordon, drain, Unschedulable field, Ready condition
- MCO CI jobs: e2e-aws-mco-disruptive, Prow job analysis
- Ginkgo test framework patterns for extended-priv suites
- Polarion test case management (note: Polarion is scheduled for deprecation)

---

## 14. Schedule

Tracked in the Jira feature: [MCO-2571](https://redhat.atlassian.net/browse/MCO-2571)

---

## 15. Risks and Contingencies

| ID | Risk | Impact | Mitigation |
|---|---|---|---|
| R-1 | RESUMED/REBOOTEDNODE conditions do NOT unset after uncordon (observed in verification) — unclear if expected behavior | Test assertions may be ambiguous or feature incomplete | Clarify with Dev (MCO-2573 owner) if this is intentional design or requires follow-up fix. Document in test expectations. |
| R-2 | Existing e2e tests may assume Updated=True ⇒ nodes ready; could break after MCO-2572 | Test failures, delayed CI signal | Audit existing MCP status checks in the extended-priv MCO e2e suite; update assertions to match new semantics. |
| R-3 | External node action polling (every minute) may have performance impact at scale (1000+ node clusters) | Increased controller load | Monitor controller metrics in scale environments; consider tuning poll interval if needed (defer to perf team). |
| R-4 | Interaction with upgrade-monitor logic (significant changes in MCO-2573) | Upgrade disruption or status reporting issues | Explicit upgrade test (F23) validates this; regression suite re-runs upgrade scenarios. |
| R-5 | Snapshot pin references PRs/commits from Sep-Nov 2026; code may have changed since | Test plan scope drift | Re-verify MCP status calculation and external node action logic match snapshot before executing plan. |

---

## 16. Approvals

Tracked in the Jira feature: [MCO-2571](https://redhat.atlassian.net/browse/MCO-2571)

---

*Generated to accompany MCO-2571/MCO-2572/MCO-2573. Commit references correspond to PR #6536 (commit d82238013554f63fad98fc5c570e39af66018284) and PR #6682 (commit 1fb0ab23cc569ee9a526f968e52bf7c29e1f6a30); re-verify after the referenced PRs merge.*
