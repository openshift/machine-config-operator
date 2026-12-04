# Test Plan: TLS group preferences support in the Machine Config Operator

**Plan Status:** Draft
**Feature:** [MCO-2553](https://redhat.atlassian.net/browse/MCO-2553) — Support TLS group preferences in Machine Config Operator
**Testing Epic:** none — no dedicated testing story exists under the epic (see Section 12)
**Component:** Machine Config Operator (MCO)

## 1. Test Plan Identifier

| Field | Value |
|---|---|
| **Identifier** | TP-MCO-2553-tls-group-preferences |
| **Revision** | Draft 1, generated from Jira and merged PRs |
| **Date** | 2026-12-04 |

---

## 2. Introduction

### 2.1 Purpose

Validate that the MCO propagates the `groups` field of the cluster-wide `TLSSecurityProfile` ([NE-2751](https://redhat.atlassian.net/browse/NE-2751), API since 5.0) into node-level TLS configurations, covering the same surfaces that already receive TLS min version and cipher suites: the kubelet, the Machine Config Server (MCS), the MCC and MCD kube-rbac-proxy sidecars, and the criometricsproxy static pod. The feature requires that (epic ACs):

- AC1: MCO correctly propagates the `groups` field to node TLS configurations.
- AC2: MachineConfig resources include the configured groups when set.
- AC3: No regression in existing TLS behavior when `groups` is not set.

All three ACs are observable (rendered manifests, on-disk files, container args, negotiated TLS groups) and therefore testable; no untestable criteria were found.

### 2.2 Scope

This plan maps the epic ACs and the child-story ACs to test items:

- AC1: F1 through F6, F8 through F10.
- AC2: F1, F5, F6 (rendered `MachineConfig` content).
- AC3: F2, F11.
- [MCO-2642](https://redhat.atlassian.net/browse/MCO-2642) (MCS advertises groups via `--tls-curve-preferences`): F7, F8.
- [MCO-2643](https://redhat.atlassian.net/browse/MCO-2643) (MCC/MCD kube-rbac-proxy on port 9001 advertises groups): F7, F8, F9.
- [MCO-2663](https://redhat.atlassian.net/browse/MCO-2663) (criometricsproxy manifest includes `--tls-curve-preferences`): F6, F10.
- Kubelet-side behavior ([OCPNODE-4842](https://redhat.atlassian.net/browse/OCPNODE-4842), delivered with the epic): F4, F5.

The bootstrap MCS is deferred (F13, [MCO-2664](https://redhat.atlassian.net/browse/MCO-2664)).

### 2.3 Background

[MCO-2553](https://redhat.atlassian.net/browse/MCO-2553) is the MCO epic under [OCPSTRAT-3145](https://redhat.atlassian.net/browse/OCPSTRAT-3145) ("Add TLSGroupPreferences field to support TLS 1.3 curve configuration"). The epic discussion scoped the work to the same propagation surfaces used by TLS min version and ciphers; node OS-level crypto policy translation was explicitly ruled out (see Section 5).

Implementation landed in two merged PRs on `main`:

- [PR #6695](https://github.com/openshift/machine-config-operator/pull/6695) (merged 2026-11-09, OCPNODE-4842): kubelet `tlsCurvePreferences` — template rendering of `kubelet.conf`, KubeletConfig-level group override and validation, bootstrap pruning when the gate is off, FIPS filtering, and the e2e suite in `test/e2e-techpreview/kubeletcfg_tlscurves_test.go`.
- [PR #6730](https://github.com/openshift/machine-config-operator/pull/6730) (merged 2026-11-17, MCO-2642/MCO-2643/MCO-2663): propagation to the MCS, MCC/MCD kube-rbac-proxy sidecars, and criometricsproxy — operator manifest wiring, `--tls-curve-preferences` flags on all MCO processes, and unit tests.

The spike [MCO-2644](https://redhat.atlassian.net/browse/MCO-2644) established that the Go-side metrics listeners (`StartMetricsListener`) serve plain HTTP (`ListenAndServe`), so the process-level TLS flags on MCC/MCD are not enforced by those processes; TLS termination happens in the kube-rbac-proxy sidecars. Follow-up: [OCPBUGS-141912](https://redhat.atlassian.net/browse/OCPBUGS-141912) (dead-code removal).

### 2.4 References

| Ref | Document |
|---|---|
| R1 | [MCO-2553: epic](https://redhat.atlassian.net/browse/MCO-2553) |
| R2 | [MCO-2642: propagate groups to the MCS](https://redhat.atlassian.net/browse/MCO-2642) |
| R3 | [MCO-2643: propagate groups to MCC/MCD kube-rbac-proxy](https://redhat.atlassian.net/browse/MCO-2643) |
| R4 | [MCO-2663: propagate groups to criometricsproxy](https://redhat.atlassian.net/browse/MCO-2663) |
| R5 | [MCO-2644: spike — TLS plumbing through StartMetricsListener](https://redhat.atlassian.net/browse/MCO-2644) |
| R6 | [MCO PR #6695: kubelet tlsCurvePreferences (merged)](https://github.com/openshift/machine-config-operator/pull/6695) |
| R7 | [MCO PR #6730: MCS/sidecars/criometricsproxy (merged)](https://github.com/openshift/machine-config-operator/pull/6730) |
| R8 | [OCPSTRAT-3145: parent feature](https://redhat.atlassian.net/browse/OCPSTRAT-3145) |
| R9 | [NE-2751: `groups` field in TLSSecurityProfile](https://redhat.atlassian.net/browse/NE-2751) |
| R10 | [OCPNODE-4842: kubelet tlsCurvePreferences](https://redhat.atlassian.net/browse/OCPNODE-4842) |
| R11 | [MCO-2664: bootstrap MCS groups post-GA](https://redhat.atlassian.net/browse/MCO-2664) |
| R12 | [OCPBUGS-141912: remove dead StartMetricsListener TLS plumbing](https://redhat.atlassian.net/browse/OCPBUGS-141912) |
| R13 | [OCPBUGS-76990: blocks extended-priv TLS profile tests](https://redhat.atlassian.net/browse/OCPBUGS-76990) |

### 2.5 Pre-existing Verification Evidence

*(Added by skill — not in team template.)* Author-provided evidence from the merged PR bodies:

- PR #6695: manual check that a `KubeletConfig` with `groups: [X25519MLKEM768, X25519]` renders `tlsCurvePreferences: [4588, 29]` in `/etc/kubernetes/kubelet.conf` on the node.
- PR #6730: manual verification on disposable 5.1 TechPreview GCP clusters, non-FIPS and FIPS:
  - Default `Intermediate`: `--tls-curve-preferences=4588,29,23,24` (non-FIPS) / `23,24` (FIPS) in rendered MCs, MCC/MCD/MCS pod args (including kube-rbac-proxy sidecars), and on-node criometricsproxy manifests; negotiated group `X25519MLKEM768` (non-FIPS) / `prime256v1` (FIPS) via `openssl s_client` on the node's port 9001.
  - `Custom` with `groups: [secp384r1]`: `--tls-curve-preferences=24` everywhere; negotiated `ECDH, secp384r1`.
  - `Modern`: restored `4588,29,23,24` (non-FIPS) / `23,24` (FIPS).
  - FIPS target with non-approved groups (`X25519`): MCD log `Dropping non-FIPS-approved TLS groups for a FIPS target: configured [X25519 secp384r1], approved [secp384r1]` (`helpers.go`); rendered `24`.
  - `Custom` with `groups: null`: no `--tls-curve-preferences` arg on any process; negotiated group falls back to Go/kube-rbac-proxy defaults.

### 2.6 Abbreviations

*(Added by skill — not in team template.)*

| Abbreviation | Full Form |
|---|---|
| AC | Acceptance Criterion |
| CI | Continuous Integration |
| FIPS | Federal Information Processing Standards |
| MCC | Machine Config Controller |
| MCD | Machine Config Daemon |
| MCO | Machine Config Operator |
| MCS | Machine Config Server |
| PQC | Post-Quantum Cryptography |
| TC | Test Case |
| TLS | Transport Layer Security |

---

## 3. Test Items

- Translation of `TLSSecurityProfile.groups` (named and `Custom` profiles) into IANA group codepoints.
- Feature-gate (`TLSGroupPreferences`) conditional behavior in render, kubelet-config, and bootstrap paths.
- FIPS filtering of non-approved groups for FIPS targets.
- KubeletConfig-level group override and conflict validation.
- Rendering of `kubelet.conf` (`tlsCurvePreferences`) and `criometricsproxy.yaml` (`--tls-curve-preferences`) into `01-*-kubelet` MachineConfigs for master/worker/arbiter roles.
- Operator wiring of `--tls-curve-preferences` into the MCC deployment, MCD daemonset, and MCS daemonset (process and kube-rbac-proxy sidecar args).
- Cluster-level enforcement: pod container args, on-node static manifests, and negotiated TLS groups on the sidecar TLS listeners.
- Regression of TLS min version / cipher suite propagation when groups are unset.

---

## 4. Features to Be Tested

Each scenario is defined once here; later sections reference these IDs. "Implemented" means test code exists in the merged PRs (R6, R7). "Proposed" identifies new or extended coverage. "Blocked" identifies an external prerequisite. TC IDs cross-reference the detailed scenarios in Section 4.1.

| ID | TC ID(s) | Requirement / Scenario | Priority | Status | Tier | Target | Notes |
|---|---|---|---|---|---|---|---|
| F1 | TC-FUNC-001 | AC1/AC2: Translate the APIServer `TLSSecurityProfile` (nil, Old, Intermediate, Modern, Custom) into group codepoints; default to the `Intermediate` group set. | High | Implemented | unit | `pkg/controller/common/helpers_test.go` | `TestGetSecurityProfileGroups`, `TestGetSecurityProfileGroupsFromAPIServer`, `TestGetSecurityProfileGroupsFromAPIServerDefaultProfile`, `TestGetSecurityProfileGroupsIndependentOfRenderer`, `TestGetSecurityProfileCiphersUnchanged` |
| F2 | TC-FUNC-002 | AC3: When `TLSGroupPreferences` is disabled, groups are pruned from bootstrap TLS args and kubelet config; existing min-version/cipher propagation is unaffected. | High | Implemented | unit | `pkg/controller/common/helpers_test.go`, `pkg/controller/bootstrap/bootstrap_test.go` | `TestGetSecurityProfileGroupsFeatureGate`, `TestBootstrapTLSGroupsFeatureGate`, `TestPruneGatedTLSGroups`, `TestPruneGatedKubeletConfigTLSGroups` |
| F3 | TC-FUNC-003 | AC1: FIPS targets drop non-approved groups (e.g. X25519MLKEM768, X25519) and keep approved ones (secp256r1, secp384r1); Go config filters out-of-range values. | High | Implemented | unit | `pkg/controller/common/helpers_test.go`, `pkg/controller/template/render_test.go`, `pkg/controller/kubelet-config/kubelet_config_controller_test.go` | `TestFilterFIPSApprovedCurvePreferences`, `TestIsFIPSEnabledForMachineConfigs`, `TestGetGoTLSConfig`, `TestTLSCurvePreferencesFollowTargetFIPS`, `TestKubeletConfigTLSGroupsFollowTargetFIPS` |
| F4 | TC-FUNC-004, TC-NEG-001 | AC1: A KubeletConfig with a TLS profile containing groups overrides the cluster profile; a raw `tlsCurvePreferences` in the kubelet config is rejected when custom groups are also configured. | High | Implemented | unit | `pkg/controller/kubelet-config/kubelet_config_controller_test.go` | `TestKubeletConfigTLSGroupsOverride`, `TestKubeletConfigTLSOverride`, `TestKubeletConfigTLSRender`, `TestValidateUserKubeletConfigTLSCurvePreferences` |
| F5 | TC-FUNC-005 | AC1/AC2: On a cluster with the gate enabled, `kubelet.conf` on master and worker nodes carries the named-profile (Intermediate) baseline groups, a Custom KubeletConfig override renders ordered codepoints, kubelet stays active, and deleting the KubeletConfig restores the baseline (empty baseline omits the key). FIPS targets expect only approved groups. | High | Implemented | e2e (techpreview suite) | `test/e2e-techpreview/kubeletcfg_tlscurves_test.go` | `TestKubeletConfigTLSCurvePreferencesNamedProfile`, `TestKubeletConfigTLSCurvePreferences`; skips via `requireTLSGroupPreferencesEnabled` when the gate is off |
| F6 | TC-FUNC-006 | AC2/MCO-2663: `criometricsproxy.yaml` rendered into `01-{master,worker,arbiter}-kubelet` MachineConfigs carries cipher suites, min version, and `--tls-curve-preferences` when groups are set; the curve arg is omitted when no groups are configured. | High | Implemented | unit | `pkg/controller/template/render_test.go` | `TestCrioMetricsProxyTLSPropagation` |
| F7 | TC-FUNC-007 | MCO-2642/MCO-2643: The operator renders `--tls-curve-preferences` into the MCC deployment, MCD daemonset, and MCS daemonset for both the main process and the kube-rbac-proxy sidecar when groups are configured, and omits it when they are not. | High | **Proposed** | unit | `pkg/operator/render_test.go` | No operator-level test asserts the manifest wiring today; see 4.1 |
| F8 | TC-FUNC-008 | AC1/MCO-2642/MCO-2643: On a TechPreview cluster, switching the APIServer profile (Intermediate → Custom → unset) rolls the rendered groups into the MCS, MCC, and MCD pod args (process and kube-rbac-proxy containers). | High | **Proposed** | e2e (techpreview suite) | `test/e2e-techpreview/` | Manual steps exist in the PR #6730 body; no automated cluster test; see 4.1 |
| F9 | TC-FUNC-009 | MCO-2643: The TLS group negotiated by the MCD kube-rbac-proxy on node port 9001 (and the criometricsproxy listener on 9637) honors the configured groups (default `X25519MLKEM768`/`prime256v1`, Custom `secp384r1`). | High | **Proposed** | e2e (techpreview suite) | `test/e2e-techpreview/` | Asserts enforcement, not just rendered args; see 4.1 |
| F10 | TC-FUNC-010 | MCO-2663: After a profile switch, the on-node static manifest `/etc/kubernetes/manifests/criometricsproxy.yaml` carries `--tls-curve-preferences` on master and worker nodes. | Medium | **Proposed** | e2e (techpreview suite) | `test/e2e-techpreview/` | Render covered by F6; this validates landing on real nodes; see 4.1 |
| F11 | TC-REG-001 | AC3: With groups unset, existing TLS behavior is unchanged — min version and ciphers still propagate, no `--tls-curve-preferences` appears anywhere, and existing suites stay green. | High | Partial | unit + e2e | existing suites | `TestGetSecurityProfileCiphersUnchanged`, e2e baseline-restore subtest in F5; extended-priv `PolarionID:75222`/`75543` (profile switch propagation) are labeled `Exclude: excluded until OCPBUGS-76990 is fixed` |
| F12 | TC-DEPLOY-001 | AC1: Execute the techpreview curve tests on a FIPS cluster; assertions must adapt to approved-groups-only expectations. | Medium | **Proposed** | e2e (FIPS cluster) | execution of `test/e2e-techpreview/` | Tests adapt via `mc.Spec.FIPS`; requires a FIPS+TechPreview job; see 4.1 |
| F13 | TC-DEFER-001 | AC1 (bootstrap): The bootstrap MCS applies groups on fresh installs with a custom TLS profile. | Medium | **Blocked** | e2e | `test/e2e-bootstrap/` | Deferred to [MCO-2664](https://redhat.atlassian.net/browse/MCO-2664) (post-GA); see Appendix A |

### 4.1 Detailed scenarios — Proposed items

*(Added by skill — not in team template. Steps for Implemented items are the cited existing tests.)*

#### TC-FUNC-007 (F7) — Operator manifest wiring

1. In `pkg/operator/render_test.go`, build a render config from an APIServer object with a Custom profile (`groups: [secp256r1, secp384r1]`) and the `TLSGroupPreferences` gate enabled.
2. Render the MCC deployment and MCD/MCS daemonsets.
3. Expect every machine-config process container and every `kube-rbac-proxy` container to include `--tls-curve-preferences=23,24`.
4. Repeat with a profile without groups (or the gate disabled). Expect no `--tls-curve-preferences` arg, while `--tls-cipher-suites` and `--tls-min-version` remain.
5. Repeat with FIPS enabled and non-approved groups. Expect only approved groups in the args.

#### TC-FUNC-008 (F8) — Sidecar args after profile switch

1. On a 5.1 cluster with `TechPreviewNoUpgrade` (see 11.2), verify the default Intermediate baseline: `oc get pod -n openshift-machine-config-operator -l k8s-app=<machine-config-controller|machine-config-daemon|machine-config-server> -o json | jq '.items[0].spec.containers[] | {name, args}'` shows `--tls-curve-preferences=4588,29,23,24` (non-FIPS) or `23,24` (FIPS) on the main and kube-rbac-proxy containers.
2. Patch a Custom profile with `groups: [secp384r1]` (`oc patch apiserver cluster --type=merge -p '{"spec":{"tlsSecurityProfile":{"type":"Custom","custom":{...,"groups":["secp384r1"]}}}}'`).
3. Wait for both MCPs to return to `UPDATED=true` (`oc get mcp -w`).
4. Expect `--tls-curve-preferences=24` on all six containers (MCC, MCD, MCS × process + sidecar).
5. Patch a Custom profile with `groups: null`. Expect no `--tls-curve-preferences` arg anywhere after the pools settle.
6. Restore the original profile spec and wait for the pools to settle.

#### TC-FUNC-009 (F9) — Negotiated group enforcement

1. On the same cluster, from a master node: `oc debug node/<master> -- chroot /host bash -c 'echo Q | openssl s_client -connect 127.0.0.1:9001 2>&1 | grep "Negotiated TLS1.3 group\|Server Temp Key\|Peer Temp Key"'`.
2. Expect the negotiated group to be `X25519MLKEM768` for the Intermediate default (non-FIPS), `prime256v1` on FIPS, and `ECDH, secp384r1, 384 bits` under the Custom `secp384r1` profile.
3. Optionally repeat against the criometricsproxy listener on `127.0.0.1:9637`.

#### TC-FUNC-010 (F10) — On-node criometricsproxy manifest

1. After each profile switch in TC-FUNC-008, from master and worker nodes: `oc debug node/<node> -- chroot /host cat /etc/kubernetes/manifests/criometricsproxy.yaml | grep curve`.
2. Expect the rendered `--tls-curve-preferences` to match the configured groups, and to be absent when groups are unset.

#### TC-DEPLOY-001 (F12) — FIPS execution

1. Run the `test/e2e-techpreview` suite (`make test-e2e-techpreview`) against a FIPS cluster with `TechPreviewNoUpgrade`.
2. Expect `TestKubeletConfigTLSCurvePreferencesNamedProfile` to assert `[23, 24]` on all nodes (the test derives expectations from `mc.Spec.FIPS`).
3. Record job URL and results as FIPS evidence; no new test code required unless a job does not exist.

---

## 5. Features Not to Be Tested

| Excluded | Rationale |
|---|---|
| Bootstrap MCS group propagation on fresh installs with a custom profile | Deferred to [MCO-2664](https://redhat.atlassian.net/browse/MCO-2664), gated on `TLSGroupPreferences` GA. Upgrades are unaffected (in-cluster MCS respects the profile). Tracked as F13. |
| Go-side enforcement of TLS flags on MCC/MCD metrics listeners | Dead code: `StartMetricsListener` uses `ListenAndServe` (plain HTTP); TLS terminates at kube-rbac-proxy. Removal tracked in [OCPBUGS-141912](https://redhat.atlassian.net/browse/OCPBUGS-141912). Do not assert Go-side TLS enforcement. |
| Node OS-level crypto-policy translation (Fedora/RHCOS policy, sshd, pcsd, chronyd) | Explicitly ruled out in the epic discussion: userspace TLS config and node crypto policies are independent control layers; MCO does not translate between them. |
| kubelet/CRI-O consumption of curve preferences beyond MCO-rendered configuration | kubelet behavior is [OCPNODE-4842](https://redhat.atlassian.net/browse/OCPNODE-4842); MCO only renders `kubelet.conf` and the criometricsproxy manifest. |
| `openshift/api` types and feature-gate definition | Upstream, delivered in 5.0 ([NE-2751](https://redhat.atlassian.net/browse/NE-2751)); vendored here. |
| Feature-gate graduation / downgrade | Not part of this epic. |

---

## 6. Approach

### 6.1 Strategy

Use existing tests first. All scenarios live in `openshift/machine-config-operator`; no new contributions go to `openshift-tests-private` (locked). Add focused coverage only for the gaps in Section 4 (F7–F10, F12 execution, F11 reconciliation with the excluded extended-priv tests). Cluster tests run on disposable environments; tests that switch the APIServer TLS profile must serialize (cluster-scoped mutation) and restore the original profile spec in cleanup. The e2e curve tests already carry a gate guard (`requireTLSGroupPreferencesEnabled`) and skip safely on clusters without the gate.

### 6.2 Test Levels and CI placement

All work is in the single downstream repository `openshift/machine-config-operator`:

| Trigger | Tests | Mechanism |
|---|---|---|
| Pre-merge (PR CI) | F1–F4, F6, F7 (unit) | `make test-unit` |
| Pre-merge (PR CI) | e2e compile validation for new files | `make verify-e2e` |
| Pre-merge / post-merge e2e job | F5, F8, F9, F10 (techpreview suite) | `make test-e2e-techpreview` on a `TechPreviewNoUpgrade` cluster; skips when the gate is off |
| Periodic / on-demand | F12 | same suite on a FIPS cluster |
| Periodic (disruptive) | F11 (extended variant) | `test/extended-priv/mco_security.go` — `PolarionID:75222`/`75543` currently excluded until [OCPBUGS-76990](https://redhat.atlassian.net/browse/OCPBUGS-76990) is fixed |

Cost placement: every F# defaults to the cheapest tier that validates it — pure translation/filtering/wiring logic is unit (F1–F4, F6, F7); only behaviors observable on a live cluster (rolling propagation, negotiated TLS) are e2e (F5, F8–F10); F12 is an execution of existing e2e code on an additional topology, not new code.

### 6.3 Security

No ProdSec review was supplied. Scenarios use inert TLS group names and inspect only public configuration (pod args, rendered manifests, TLS handshake metadata). Evidence must not expose tokens or sensitive node content.

### 6.4 Regression

Retain F1–F6 unit results as the baseline. F11 executes the existing TLS propagation suites (min version, ciphers) plus the groups-absent assertions; reconcile with the excluded extended-priv tests once [OCPBUGS-76990](https://redhat.atlassian.net/browse/OCPBUGS-76990) is fixed. Component Readiness upgrade jobs cover the upgrade path (F5's baseline assertions run post-upgrade).

---

## 7. Item Pass/Fail Criteria

- If observed state matches the expected outcome, pass. Record failures as defects.
- All applicable unit tests pass.
- Every propagation surface introduced by the epic (kubelet, MCS, MCC/MCD sidecars, criometricsproxy) has at least one passing automated test — currently true for kubelet and rendering (F5, F6); MCS/sidecar cluster coverage requires F8–F10.
- The negotiated-group check (F9) passes for the Intermediate default and a Custom restriction, on at least one non-FIPS and one FIPS cluster.
- F13 is deferred from sign-off.
- No unresolved Blocker/Critical defect is acceptable.

---

## 8. Suspension/Resumption Criteria

N/A. Use existing test framework safety controls. Suspend profile-switch scenarios if the cluster becomes unstable after a `tlsSecurityProfile` change (as observed in [OCPBUGS-76990](https://redhat.atlassian.net/browse/OCPBUGS-76990)).

---

## 9. Test Deliverables

1. This plan.
2. Automated test changes for Proposed items (F7–F10); execution records for F12.
3. Execution logs, job URLs, candidate identifiers, and rendered-configuration/negotiated-group evidence.
4. A quality story for the Proposed rows if one is not tracked under the epic (none exists today).
5. A result summary distinguishing MCO-delivered behavior from the deferred bootstrap work (F13).

---

## 10. Testing Tasks

- Implement F7 (operator manifest wiring unit test).
- Implement F8–F10 (cluster-side sidecar/manifest/negotiated-group coverage in the techpreview suite).
- Schedule F12 execution on a FIPS cluster.
- Reconcile F11 with the excluded extended-priv tests ([OCPBUGS-76990](https://redhat.atlassian.net/browse/OCPBUGS-76990)).
- Execute and archive evidence; distinguish infrastructure failures from functional defects.

---

## 11. Environmental Needs

### 11.1 Needs

- Topologies: disposable standard multi-node clusters; one non-FIPS and one FIPS.
- OCP versions: target `openshift-5.1` candidate containing R6 and R7; TechPreviewNoUpgrade enabled for group scenarios.
- Access: cluster administration and node inspection (`oc debug node/...`).
- Tools: `oc`, `jq`, `openssl` (on nodes via `oc debug`).

### 11.2 Feature Gates

*(Added by skill — not in team template.)*

| Field | Value |
|---|---|
| Gate name | `TLSGroupPreferences` |
| Lifecycle phase | alpha / Tech Preview |
| Default state | disabled in 5.1 |
| Minimum version | OCP 5.1 for MCO propagation (API field since 5.0, [NE-2751](https://redhat.atlassian.net/browse/NE-2751)) |
| Enable command | `oc patch featuregate cluster --type merge -p '{"spec":{"featureSet":"TechPreviewNoUpgrade"}}'` |

The gate is defined in `openshift/api` (`vendor/github.com/openshift/api/features.md`). GA of the gate is a prerequisite for the deferred bootstrap work (F13, [MCO-2664](https://redhat.atlassian.net/browse/MCO-2664)).

### 11.3 OCP Version Applicability Matrix

*(Added by skill — not in team template.)*

| OCP version | Feature available | Tests that run | Tests that skip |
|---|---|---|---|
| 5.0 | API field exists; MCO does not propagate; gate absent | — | All group scenarios (gate guard) |
| 5.1 (Default feature set) | Gate disabled by default | Gate-off unit tests (F2), regression (F11) | Cluster group scenarios skip via `requireTLSGroupPreferencesEnabled` |
| 5.1 (TechPreviewNoUpgrade) | Full propagation | F1–F12 | — |
| Post-GA (gate on) | Full, incl. bootstrap MCS (once [MCO-2664](https://redhat.atlassian.net/browse/MCO-2664) lands) | F1–F13 | — |

Tests must skip (not fail) where the feature is unavailable; this is already implemented by the gate guard in the techpreview suite.

---

## 12. Responsibilities

Tracked in Jira under [MCO-2553](https://redhat.atlassian.net/browse/MCO-2553):

- Implementation (merged): [PR #6695](https://github.com/openshift/machine-config-operator/pull/6695), [PR #6730](https://github.com/openshift/machine-config-operator/pull/6730) (Isabella Janssen).
- Stories: [MCO-2642](https://redhat.atlassian.net/browse/MCO-2642), [MCO-2643](https://redhat.atlassian.net/browse/MCO-2643), [MCO-2663](https://redhat.atlassian.net/browse/MCO-2663).
- Bootstrap follow-up: [MCO-2664](https://redhat.atlassian.net/browse/MCO-2664).
- Testing: no dedicated testing story exists under the epic — ⚠️ **ACTION REQUIRED**: create one to track the Proposed items in Section 4 (see Section 10).

---

## 13. Staffing and Training Needs

Execution requires familiarity with MCO manifest rendering, the APIServer `tlsSecurityProfile`, IANA TLS group codepoints, FIPS filtering, and TLS handshake inspection with `openssl s_client`.

---

## 14. Schedule

Tracked in Jira under [MCO-2553](https://redhat.atlassian.net/browse/MCO-2553) (status: Dev Complete as of 2026-11-17). The epic carries the `5.1-candidate` label; the feature is Tech Preview, so post-feature-freeze merge was permitted.

---

## 15. Risks and Contingencies

| ID | Risk | Impact | Mitigation |
|---|---|---|---|
| R-1 | Feature is Tech Preview only; cluster tests silently skip on GA clusters. | Scenarios reported as passing without executing. | Gate guard logs a skip; run F5/F8–F10 only on TechPreviewNoUpgrade clusters and record the feature set in evidence. |
| R-2 | The extended-priv profile-switch tests are excluded ([OCPBUGS-76990](https://redhat.atlassian.net/browse/OCPBUGS-76990)). | F11 lacks its strongest cluster-level regression vehicle. | Implement F8–F10 in the techpreview suite now; reconcile with extended-priv when un-excluded. |
| R-3 | MCC/MCD process-level `--tls-curve-preferences` flags are dead code ([OCPBUGS-141912](https://redhat.atlassian.net/browse/OCPBUGS-141912)). | Arg-presence assertions alone do not prove enforcement. | F9 asserts the negotiated group through the kube-rbac-proxy listener, not process args. |
| R-4 | Bootstrap MCS does not apply groups on fresh installs with a custom profile ([MCO-2664](https://redhat.atlassian.net/browse/MCO-2664)). | Install-time coverage gap until gate GA. | F13 stays Blocked; upgrades unaffected (in-cluster MCS respects the profile). |
| R-5 | No FIPS+TechPreview e2e job may exist for F12. | FIPS filtering validated only at unit tier. | Add/locate a periodic job; unit tests (F3) hold the logic coverage meanwhile. |

---

## 16. Approvals

Tracked in Jira under [MCO-2553](https://redhat.atlassian.net/browse/MCO-2553).

---

## Appendix A: Deferred Scenarios

| ID | Scenario | Estimated Effort | Value | Why Deferred | Status |
|---|---|---|---|---|---|
| TC-DEFER-001 (F13) | Bootstrap MCS applies groups on fresh installs with a custom profile | Small | Medium | Blocked on `TLSGroupPreferences` GA; FeatureGate object is not available in the bootstrap phase ([MCO-2664](https://redhat.atlassian.net/browse/MCO-2664)) | Not started |

## Appendix B: Template Conformance Report (vs IEEE 829)

*(Added by skill — not in team template.)* The local team template (`test/docs/plans/5.1/TP-OCPSTRAT-*.md`) is itself an IEEE 829 adaptation; this plan mirrors it.

| IEEE 829 Section | Team Template Section | Status |
|---|---|---|
| Test Plan Identifier | §1 | ✅ Covered |
| Introduction | §2 | ✅ Covered |
| References | §2.4 | ✅ Covered |
| Test Items | §3 | ✅ Covered |
| Features to Be Tested | §4 | ✅ Covered |
| Features Not to Be Tested | §5 | ✅ Covered |
| Approach | §6 | ✅ Covered |
| Pass/Fail Criteria | §7 | ✅ Covered |
| Suspension Criteria | §8 | ✅ Covered |
| Test Deliverables | §9 | ✅ Covered |
| Testing Tasks | §10 | ✅ Covered |
| Environmental Needs | §11 | ✅ Covered |
| Responsibilities | §12 | ✅ Covered |
| Staffing and Training | §13 | ✅ Covered |
| Schedule | §14 | ✅ Covered |
| Risks | §15 | ✅ Covered |
| Approvals | §16 | ✅ Covered |
| Detailed Test Cases | §4 table cites test names; detailed steps only for Proposed items (§4.1) | ⚠️ Partial — steps for Implemented scenarios are deferred to the cited test code |

Skill-added sections beyond the team template: Plan Status header, §2.5 Pre-existing Verification Evidence, §2.6 Abbreviations, §4.1 detailed Proposed scenarios, §11.2 Feature Gates, §11.3 Version Applicability Matrix, Appendix A, Appendix B, Conformance Metadata.

## Conformance Metadata

```yaml
plan_version: 1
generated_at: 2026-12-04T00:00:00Z
jira_key: MCO-2553
jira_status: Dev Complete
prs_analyzed:
  - url: https://github.com/openshift/machine-config-operator/pull/6695
    state: merged
    base_branch: main
  - url: https://github.com/openshift/machine-config-operator/pull/6730
    state: merged
    base_branch: main
scenario_count: 13
coverage:
  covered: 6      # F1-F6 (Implemented)
  partial: 1      # F11
  gap: 5          # F7-F10, F12 (Proposed)
  blocked: 1      # F13 / TC-DEFER-001
  preliminary: 0
```
