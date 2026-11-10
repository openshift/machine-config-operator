# Test Plan: Boot image updates for Cluster API resources on AWS (Tech Preview)

## 1. Test Plan Identifier

| Field | Value |
|---|---|
| **Identifier** | TP-OCPSTRAT-3277-capi-bootimage-aws |
| **Revision** | Draft 2, restructured after initial review |
| **Date** | 2026-12-01 |

---

## 2. Introduction

### 2.1 Purpose

Validate the MCO delta that lets the boot image controller reconcile Cluster API (CAPI) resources on AWS, delivered as Tech Preview in OCP 5.1 behind the `ManagedBootImagesAWSCAPI` feature gate.

The feature requires that "CAPI MachineSets and MachineDeployments on AWS have their boot images kept current by the MCO, using the same opt-in surface (`MachineConfiguration.spec.managedBootImages`) as MAPI MachineSets", and that "clusters that have not opted in, or that are not on AWS, or that do not have the feature gate enabled, behave exactly as they do today".

### 2.2 Scope

[MCO-2251](https://redhat.atlassian.net/browse/MCO-2251) delivers the work in six dev stories plus one bug fix. This plan maps each to test items:

- Feature gate ([MCO-2332](https://redhat.atlassian.net/browse/MCO-2332)): F1, F2.
- `ManagedBootImages` API accepts the `cluster.x-k8s.io` API group and the `machinedeployments` resource ([MCO-2333](https://redhat.atlassian.net/browse/MCO-2333)): F3 through F7.
- CAPI reconciliation on AWS ([MCO-2334](https://redhat.atlassian.net/browse/MCO-2334)): F8 through F12, F23 through F26.
- CEL validation of CAPI managers against skew enforcement ([MCO-2535](https://redhat.atlassian.net/browse/MCO-2535)): F14, and the VAP platform guard in F17.
- Operator status population for CAPI managers ([MCO-2536](https://redhat.atlassian.net/browse/MCO-2536)): F7, F18, F19.
- Skew enforcement across MAPI and CAPI ([OCPBUGS-127707](https://redhat.atlassian.net/browse/OCPBUGS-127707)): F13, F15, F16.
- MAPI-to-CAPI migration interaction (no dedicated story; emergent behavior of `MachineAPIMigration` plus this feature): F20, F21.

Only AWS is in scope for 5.1. GA across the remaining CAPI platforms is tracked under [MCO-2521](https://redhat.atlassian.net/browse/MCO-2521).

### 2.3 Background

The boot image controller was built for the Machine API. It merge-patches `providerSpec` on a MAPI MachineSet in place.
CAPI uses an immutable infrastructure template model: an `AWSMachineTemplate` cannot be mutated, so an update means cloning
the template under a new name and patching `spec.template.spec.infrastructureRef.name` on the owning MachineSet or
MachineDeployment. The new template name is deterministic — `<resource-name>-<8-hex-FNV-1a-hash-of-spec>` — which makes
repeated reconciliation idempotent and makes name collisions a normal, expected path rather than an error.

[PR #6447](https://github.com/openshift/machine-config-operator/pull/6447) (merged) adds `syncCAPIMachineSets`/`syncCAPIMachineDeployments`, the AWS reconcile callback, AWS-gated dynamic informers set up in `Run()`, and cross-resource error aggregation.
[PR #6469](https://github.com/openshift/machine-config-operator/pull/6469) (merged) makes the operator populate CAPI managers in `status.managedBootImagesStatus`.
[PR #6589](https://github.com/openshift/machine-config-operator/pull/6589) (merged) makes the default skew enforcement status take CAPI manager opinions into account.

### 2.4 References

| Ref | Document |
|---|---|
| R1 | [OCPSTRAT-3277: Updated boot images Phase 6 (parent feature)](https://redhat.atlassian.net/browse/OCPSTRAT-3277) |
| R2 | [OCPSTRAT-764: ClusterAPIMachineManagement (platform direction)](https://redhat.atlassian.net/browse/OCPSTRAT-764) |
| R3 | [MCO-2251: epic, CAPI boot images on AWS (Tech Preview)](https://redhat.atlassian.net/browse/MCO-2251) |
| R4 | [MCO-2332: feature gate](https://redhat.atlassian.net/browse/MCO-2332) |
| R5 | [MCO-2333: `ManagedBootImages` API update](https://redhat.atlassian.net/browse/MCO-2333) |
| R6 | [MCO-2334: CAPI reconciliation implementation](https://redhat.atlassian.net/browse/MCO-2334) |
| R7 | [MCO-2535: API validation against `BootImageSkewEnforcement`](https://redhat.atlassian.net/browse/MCO-2535) |
| R8 | [MCO-2536: operator populates `managedBootImagesStatus` for CAPI](https://redhat.atlassian.net/browse/MCO-2536) |
| R9 | [OCPBUGS-127707: skew status must account for CAPI manager modes](https://redhat.atlassian.net/browse/OCPBUGS-127707) |
| R10 | [MCO-2666: test-plan tracking (this document)](https://redhat.atlassian.net/browse/MCO-2666) |
| R11 | [MCO-2322: pre-merge verification](https://redhat.atlassian.net/browse/MCO-2322) |
| R12 | [MCO-2323: e2e automation](https://redhat.atlassian.net/browse/MCO-2323) |
| R13 | [MCO-2324: CI implementation](https://redhat.atlassian.net/browse/MCO-2324) |
| R14 | [MCO-2619: CAPI user-data Secret rotation (not implemented)](https://redhat.atlassian.net/browse/MCO-2619) |
| R15 | [MCO-2521: GA epic for the remaining platforms](https://redhat.atlassian.net/browse/MCO-2521) |
| R16 | [MCO-2686: make the e2e test code CAPI compatible](https://redhat.atlassian.net/browse/MCO-2686) |
| R17 | [MCO-2522: feature promotion tests in the disruptive suite](https://redhat.atlassian.net/browse/MCO-2522) |
| R18 | [MCO PR #6447: CAPI reconciliation (merged)](https://github.com/openshift/machine-config-operator/pull/6447) |
| R19 | [MCO PR #6469: operator status population (merged)](https://github.com/openshift/machine-config-operator/pull/6469) |
| R20 | [MCO PR #6589: CAPI-aware default skew status (merged)](https://github.com/openshift/machine-config-operator/pull/6589) |

---

## 3. Test Items

- Boot image controller CAPI sync paths: `syncCAPIMachineSets`, `syncCAPIMachineDeployments`, and the per-resource `syncCAPIMachineSet`/`syncCAPIMachineDeployment` in `pkg/controller/bootimage/capi_helpers.go`.
- AWS reconcile callback and AMI resolution for CAPI: `reconcileAWSCAPIMachineInfraTemplate` in `pkg/controller/bootimage/capi_platform_helpers.go`, sharing `resolveAWSTargetAMI` with the MAPI path.
- Controller start-up and informer wiring: `Run`, `initCAPISetup`, `initCAPIInformers`, `wireCAPITemplateInformer` in `pkg/controller/bootimage/boot_image_controller.go`.
- `AWSMachineTemplate` lifecycle: deterministic naming, create-or-reuse, owner reference handling, and the `infrastructureRef` merge patch.
- `MachineConfiguration` API surface: `spec.managedBootImages.machineManagers` entries in the `cluster.x-k8s.io` API group, the `machinedeployments` resource type, and the feature-gated CEL rules in `vendor/github.com/openshift/api/operator/v1/types_machineconfiguration.go`.
- Operator status population and skew enforcement: `syncMachineConfigurationStatus` CAPI branch and `syncBootImageSkewEnforcementStatus` in `pkg/operator/sync.go`.
- `ValidatingAdmissionPolicy` `managed-bootimages-platform-check` in `manifests/machineconfigcontroller/update-bootimages-validatingadmissionpolicy.yaml`.
- Interaction with `MachineAPIMigration`: the `authoritativeAPI` hand-off between the MAPI and CAPI sync paths.
- Existing MAPI, CPMS, and skew-enforcement behavior, as a regression surface.
- CAPI user-data Secret rotation ([MCO-2619](https://redhat.atlassian.net/browse/MCO-2619)) is excluded; see Section 5 and R-3.

---

## 4. Features to Be Tested

Each scenario is defined once here. Later sections reference these IDs. "Implemented" means test code exists today. "Partial" means some of the scenario is covered. "Proposed" identifies new coverage to be written. "Blocked" identifies an unmet prerequisite.

| ID | Requirement / Scenario | Priority | Status | Notes |
|---|---|---|---|---|
| F1 | Gate off: on an AWS cluster without `ManagedBootImagesAWSCAPI`, `initCAPISetup` returns before creating informers, no CAPI managers appear in `status.managedBootImagesStatus`, and MAPI/CPMS reconciliation is unchanged. | High | Partial | Unit: `TestSyncMachineConfiguration`, "CAPI gate disabled" case. Cluster check **Proposed**; needs a non-TechPreview cluster. |
| F2 | Gate on: on an AWS TechPreview cluster the MachineSet, MachineDeployment, and `AWSMachineTemplate` informers start and sync; `machine-config-controller` logs show CAPI sync activity. | High | **Proposed** | Disruptive e2e. Phase B has a 30s bounded sync; Phase A does not — see F22 and R-2. |
| F3 | `All` mode for CAPI MachineSets: `apiGroup: cluster.x-k8s.io`, `resource: machinesets`, `selection.mode: All` enrolls every CAPI MachineSet and is mirrored into `status.managedBootImagesStatus`. | High | Partial | Status mirroring: `test/extended-priv/mco_capi_bootimages.go`. Enrollment effect **Proposed**. |
| F4 | `Partial` mode for CAPI MachineSets: enrollment is driven by `selection.partial.machineResourceSelector`; only MachineSets whose labels match are reconciled. The API takes a label selector, not resource names. | High | Partial | Status mirroring: `test/extended-priv/mco_capi_bootimages.go`. Enrollment effect **Proposed**. Prerequisite: skew status must not be `Automatic` (see F14). |
| F5 | `None` mode for CAPI MachineSets: no CAPI MachineSet is reconciled. The MachineDeployment manager is independent and stays enrolled unless it is also set to `None`. | High | Partial | Status mirroring: `test/extended-priv/mco_capi_bootimages.go`. Enrollment effect **Proposed**. Same `Automatic` prerequisite as F4. |
| F6 | `All` mode for CAPI MachineDeployments enrolls every MachineDeployment; MachineSets owned by a MachineDeployment are reconciled through the parent, not directly. | High | Partial | Status mirroring: `test/extended-priv/mco_capi_bootimages.go`. Enrollment effect **Proposed**. Pairs with F11 and F12. |
| F7 | Default opt-in: with the gate enabled on a supported platform and no admin opinion, the operator auto-populates CAPI MachineSet and MachineDeployment managers with mode `All`, mirroring MAPI MachineSet opt-in, and fires the default-opt-in event once. | High | Implemented | Unit: `TestSyncMachineConfiguration` CAPI cases in `pkg/operator/sync_test.go`. |
| F8 | Stale AMI on a CAPI MachineSet: the controller clones the `AWSMachineTemplate` with the golden AMI under the deterministic name `<ms-name>-<8-hex-hash>` and merge-patches the MachineSet's `infrastructureRef.name`. Log: `Successfully patched CAPI MachineSet ...`. | High | **Proposed** | Disruptive e2e. Core of [MCO-2334](https://redhat.atlassian.net/browse/MCO-2334). |
| F9 | Boot image already current: no template is created and no patch is issued. Log: `No patching required for CAPI MachineSet ...`. | High | **Proposed** | Disruptive e2e. The no-op is what keeps steady state out of the hot loop in F24. |
| F10 | Several CAPI MachineSets across availability zones: each is reconciled against the AMI for the cluster's **region** and architecture (`resolveAWSTargetAMI` keys on arch and `infrastructure.status.platformStatus.aws.region`, not AZ), and each cloned template preserves its own AZ-specific fields such as subnet and placement. | High | **Proposed** | Disruptive e2e. |
| F11 | A CAPI MachineSet owned by a MachineDeployment is skipped before any reconcile work. `syncCAPIMachineSet` returns `patchSkipped=false`, so the skip is **not** counted toward `skippedCount` for skew enforcement, and the child is never patched directly. | High | **Proposed** | Disruptive e2e plus unit. Log: `... is owned by MachineDeployment ..., boot image managed via parent`. |
| F12 | Stale AMI on a CAPI MachineDeployment: `syncCAPIMachineDeployment` clones the template and patches the MachineDeployment's own `infrastructureRef`; the child MachineSet is not patched directly. Log: `Successfully patched CAPI MachineDeployment ...`. | High | **Proposed** | Disruptive e2e. Distinct code path from F8; F6 only checks enrollment. |
| F13 | With MAPI MachineSets, CAPI MachineSets, and CAPI MachineDeployments all in `All` mode and no `spec.bootImageSkewEnforcement` override, the operator computes `status.bootImageSkewEnforcementStatus.mode: Automatic`. `Automatic` is status-only; `spec` accepts only `Manual` and `None`. | High | Implemented | Unit: `TestSyncMachineConfiguration` in `pkg/operator/sync_test.go`. |
| F14 | While skew status is `Automatic`, the feature-gated CEL rules reject setting a CAPI MachineSet or MachineDeployment manager to `Partial` or `None`, with the message "when skew enforcement is in Automatic mode, any CAPI ... MachineManager must use selection mode 'All'". | High | **Proposed** | Disruptive e2e, negative. This rule is why F4, F5, and F16 need a skew prerequisite step. |
| F15 | Skew aggregation: `updateClusterBootImage` combines skipped and errored counts from MAPI MachineSets, CPMS, CAPI MachineSets, and CAPI MachineDeployments, and the `Upgradeable` condition reflects the combined state. | High | Partial | Unit: `TestUpdateConditionsDegradedCrossResource` covers cross-resource error retention. Count aggregation and `Upgradeable` **Proposed**. |
| F16 | An explicit CAPI `None` opinion moves the computed skew status to `Manual`, not `Automatic`, once the temporary `spec.bootImageSkewEnforcement` override used to get past F14 is removed. | High | Implemented | Unit: `TestSyncMachineConfiguration` case "CAPI MD disabled in spec ...". Guards [OCPBUGS-127707](https://redhat.atlassian.net/browse/OCPBUGS-127707). |
| F17 | VAP `managed-bootimages-platform-check` rejects `cluster.x-k8s.io` MachineSet or MachineDeployment managers when `infrastructure.status.platformStatus.type` is not `AWS`, with the message "The CAPI ... boot image update feature is only supported on AWS". | High | **Proposed** | Disruptive e2e, negative. Requires a GCP or Azure cluster (see Section 11). |
| F18 | `MachineConfiguration` status reflects CAPI managers alongside MAPI: all three of `All`, `Partial`, and `None` round-trip from spec to `status.managedBootImagesStatus` for both `machinesets` and `machinedeployments` in the `cluster.x-k8s.io` group. | High | Implemented | `test/extended-priv/mco_capi_bootimages.go`: "CAPI MachineConfiguration status correctly reflects spec changes". |
| F19 | A CAPI reconcile error (for example a missing or malformed `AWSMachineTemplate`) sets `BootImageUpdateDegraded` with a message naming the CAPI resource, and does not erase a concurrent MAPI or CPMS error. | Medium | Partial | Unit: `TestUpdateConditionsDegradedCrossResource`. Cluster-level `Degraded` message check **Proposed**. |
| F20 | MAPI-to-CAPI migration: while a MAPI counterpart has `status.authoritativeAPI != ClusterAPI`, the CAPI path defers (log: `deferring to MAPI path`). After `spec.authoritativeAPI: ClusterAPI` is set, the MAPI path drops it (log: `removing from MAPI boot image tracking`) and the CAPI path reconciles a stale AMI. | High | **Proposed** | Disruptive e2e. Needs `MachineAPIMigration`. |
| F21 | Mixed state during migration: with one MachineSet on `authoritativeAPI: ClusterAPI` and another on `MachineAPI`, each is reconciled by exactly one path, and both are represented in status. | Medium | **Proposed** | Disruptive e2e. |
| F22 | CAPI CRDs unavailable: with the gate enabled but the CAPI MachineSet/MachineDeployment CRDs absent, MAPI and CPMS reconciliation must still start. | Medium | **Blocked** | `initCAPISetup` Phase A calls `WaitForCacheSync` on `ctx.Done()` with no timeout, so a missing CRD blocks `Run()` before the worker starts. Phase B is bounded at 30s. Needs a product fix; see R-2. |
| F23 | AWS marketplace AMI on a CAPI resource: the marketplace AMI is resolved and its RHCOS version is returned so it feeds the oldest-version calculation used by skew enforcement. | Medium | Partial | Unit on the shared resolver: `TestDetectAMIKind`, `TestFindMarketplaceAMI`, `TestMarketplaceVersionToken`. CAPI-path e2e **Proposed**. |
| F24 | Hot loop: restore the stale `infrastructureRef` after each successful patch so the same template spec is produced more than `HotLoopLimit` (3) times. `checkCAPIHotLoop` then refuses to reconcile with "hot loop detected". Without restoring it, later syncs are no-ops and the limit is never reached. | Medium | Partial | Unit on the MAPI equivalent: `TestHotLoop`. CAPI path **Proposed**. |
| F25 | Template name reuse: when a template with the computed deterministic name already exists, `Create` returns `AlreadyExists`, the controller reuses it rather than failing, and still patches `infrastructureRef`. Log: `Infrastructure template ... already exists, reusing for CAPI ...`. | Medium | **Proposed** | Unit plus disruptive e2e. Expected steady-state path, not an error path. |
| F26 | Unsupported OS stream: a CAPI MachineSet or MachineDeployment labelled `machineconfiguration.openshift.io/osstream` with a value other than `rhel-9` is skipped without error and without counting as a skew violation. Log: `... has unsupported stream: ..., skipping boot image update`. | Medium | **Proposed** | Disruptive e2e. Interacts with R-1. |

---

## 5. Features Not to Be Tested

| Excluded | Rationale |
|---|---|
| CAPI boot image updates on GCP, Azure, vSphere, and the remaining CAPI platforms | Out of scope for the 5.1 Tech Preview. Tracked under [MCO-2521](https://redhat.atlassian.net/browse/MCO-2521). F17 covers only the negative guard that these platforms are rejected. |
| CAPI user-data Secret (certificate) rotation | [MCO-2619](https://redhat.atlassian.net/browse/MCO-2619) is To Do; the code does not exist. See R-3. |
| ClusterClass and topology-managed clusters | Not supported by the implementation; a topology controller would revert the MCO's `infrastructureRef` patch. Documented as a known limitation in [PR #6447](https://github.com/openshift/machine-config-operator/pull/6447). |
| Garbage collection of superseded `AWSMachineTemplate` objects | Deliberate follow-up work. Orphaned templates are harmless but accumulate; cleaned up manually during test runs. See R-4. |
| Feature-gate graduation and product downgrade | N/A for a Tech Preview feature with no upgrade path. |
| Non-AWS infrastructure template kinds | Only `AWSMachineTemplate` is wired up (`awsMachineTemplateGVR`); other providers return early. |

---

## 6. Approach

### 6.1 Strategy

Use existing tests first. The operator-side status and skew logic (F7, F13, F16) is already well covered by table-driven
unit tests in `pkg/operator/sync_test.go`; extend those tables rather than adding cluster tests for the same behavior.
The controller-side reconcile path (F8 through F12, F20, F21) can only be validated against a real AWS cluster with CAPI
resources and is the bulk of the new work.

Component source tests belong in `openshift/machine-config-operator`. Proposed cluster additions extend
`test/extended-priv/mco_capi_bootimages.go`, reusing the MAPI patterns in `test/extended-priv/mco_bootimages.go` and the
CAPI helpers added by [MCO-2686](https://redhat.atlassian.net/browse/MCO-2686) and
[MCO-2522](https://redhat.atlassian.net/browse/MCO-2522). The boot image controller runs in the `machine-config-controller`
pod, not `machine-config-operator`; log assertions must target that pod.

Run cluster tests on disposable environments. These tests are `[Serial][Disruptive]`: they mutate the cluster-singleton
`MachineConfiguration/cluster` and patch shared CAPI resources, so they must not run concurrently with each other or with
the MAPI boot image suites. Restore the original `MachineConfiguration` spec, the original `infrastructureRef`, and any
test-created templates before releasing the cluster. Also restore the `machineconfiguration.openshift.io/osstream` label
on every shared MachineSet the test relabelled: record whether the label was present and what its value was before
changing it, and on teardown either set it back or delete it, since an absent label is not equivalent to `rhel-10`. A
leftover `rhel-9` label silently changes the premise of a later scenario, F26 in particular. Relabel back through the
same path used to set it (MAPI side while `authoritativeAPI=MachineAPI`, per the VAP constraint below).

Two ordering constraints follow from the CEL rules and the VAP and must be encoded in test setup rather than discovered at runtime:

- Any scenario that sets a CAPI manager to `Partial` or `None` (F4, F5, F16) must first move `status.bootImageSkewEnforcementStatus.mode` off `Automatic`, by setting `spec.bootImageSkewEnforcement.mode: None`. For F16 the override is then removed so the computed `Manual` status is what is actually asserted.
- When `authoritativeAPI=MachineAPI`, the VAP blocks direct label changes on CAPI MachineSets. Relabel the MAPI MachineSet and let the migration controller propagate the change to its CAPI counterpart.

### 6.2 Test Levels

- `unit`: F1, F7, F11, F13, F15, F16, F19, F23, F24, F25.
- `disruptive` (cluster, Serial, AWS TechPreview): F2, F3, F4, F5, F6, F8, F9, F10, F11, F12, F14, F18, F20, F21, F23, F24, F25, F26.
- `disruptive` (cluster, Serial, non-AWS): F17.
- `disruptive` (cluster, Serial, AWS non-TechPreview): F1.
- Blocked on a product fix: F22.

### 6.3 Security / ProdSec Review

No ProdSec review was supplied, and none is expected: the feature adds no new external interface. Two notes for execution:

- The AWS reconcile path reads cluster cloud credentials through `getAWSEC2Client` to resolve AMIs. Test evidence (controller logs, `oc describe` output) must not include credential Secret contents.
- `patchCAPIMachineSet`/`patchCAPIMachineDeployment` deliberately clear `BlockOwnerDeletion` on copied owner references so the MCO does not need `update` on `clusters/finalizers`. Confirm during review that the cloned template carries the same owner reference as its source minus that field, so RBAC is not widened.

### 6.4 Regression

Execute the existing MAPI suites on a cluster with the CAPI gate enabled and confirm no new failures:

- `test/extended-priv/mco_bootimages.go` — MAPI MachineSet opt-in, restore, error, ignition stub, and marketplace cases.
- `test/extended-priv/mco_bootimages_skew.go` — `Manual`, `Automatic`, and `None` skew modes and the `Upgradeable` condition.
- `test/extended-priv/mco_bootimages_aws_marketplace.go` — AWS marketplace boot images.
- `pkg/controller/bootimage/...` and `pkg/operator/...` unit suites, which cover MAPI and CPMS reconciliation alongside the CAPI cases.

F1 is the dedicated no-regression check for the gate-off path. F15 and F19 are the dedicated checks that adding CAPI resources has not changed MAPI aggregation or condition reporting.

---

## 7. Item Pass/Fail Criteria

- Per scenario: if observed state matches the stated expectation, the scenario passes. Any other behavior is recorded as a defect, including behavior that is arguably better than expected.
- Automated tests: all unit suites under `pkg/controller/bootimage` and `pkg/operator` pass, and the `[OCPFeatureGate:ManagedBootImagesAWSCAPI]` cluster tests pass in the disruptive suite.
- Feature acceptance: every High-priority item (F1 through F18, F20) passes in its applicable environment. A scenario only counts as passing in an environment it can actually run in — F1 on a non-TechPreview AWS cluster, F17 on GCP or Azure, everything else on the AWS TechPreview cluster. A scenario that was not executed is not a pass.
- Defects and blockers: no unresolved Blocker or Critical defect is acceptable for Tech Preview sign-off. F22 is Blocked and is reported separately rather than counted as a failure; it must not be marked passing until R-2 is resolved.
- Medium-priority items (F19, F21, F23 through F26) that remain Proposed at sign-off are carried as tracked gaps on [MCO-2323](https://redhat.atlassian.net/browse/MCO-2323), not as silent omissions.

---

## 8. Suspension/Resumption Criteria

Suspend execution when:

- Cluster installation with CAPI resources on AWS is unavailable or unstable, so no environment meeting Section 11 can be obtained. Resume when a TechPreview AWS cluster with healthy CAPI infrastructure is available.
- F22's unbounded cache-sync blocks the boot image controller worker on the candidate build, since this stops MAPI, CPMS, and CAPI reconciliation alike and makes every other scenario untestable. Resume once a build carrying the fix is available.

Ordinary test failures are not suspension criteria; record and investigate them.

---

## 9. Test Deliverables

1. This plan.
2. Automated test changes for the Proposed items, in `test/extended-priv/mco_capi_bootimages.go` and the `pkg/controller/bootimage` / `pkg/operator` unit suites.
3. Execution logs and job URLs, candidate build identifiers, `machine-config-controller` log excerpts for the asserted messages, and before/after `AWSMachineTemplate` and `infrastructureRef` evidence.
4. Quality stories for Proposed and Blocked rows not already covered by [MCO-2323](https://redhat.atlassian.net/browse/MCO-2323) and [MCO-2324](https://redhat.atlassian.net/browse/MCO-2324).
5. A result summary that separates Tech Preview acceptance for AWS from the deferred items in Section 5.

---

## 10. Testing Tasks

- Reconcile existing coverage against F1 through F26 and implement the gaps. Tracked under [MCO-2323](https://redhat.atlassian.net/browse/MCO-2323) (e2e automation) and [MCO-2324](https://redhat.atlassian.net/browse/MCO-2324) (CI implementation).
- File a bug for R-2 (unbounded Phase A cache sync in `initCAPISetup`) and link it to F22. The existing code comment claiming MAPI and CPMS workers always start needs to be corrected along with the fix.
- Confirm the CAPI e2e helper work in [MCO-2686](https://redhat.atlassian.net/browse/MCO-2686) and [MCO-2522](https://redhat.atlassian.net/browse/MCO-2522) lands before the Proposed cluster tests are written, so they build on the shared machine-resource abstraction instead of duplicating it.
- Stand up or identify a CI job that provisions an AWS TechPreview cluster with CAPI MachineSets and runs the `[OCPFeatureGate:ManagedBootImagesAWSCAPI]` disruptive tests ([MCO-2324](https://redhat.atlassian.net/browse/MCO-2324)).
- Obtain a non-TechPreview AWS cluster run for F1 and a GCP or Azure run for F17; neither can execute on the primary environment.
- Execute and archive evidence per Section 9, distinguishing infrastructure flakes from functional defects.
- Re-confirm Section 5 exclusions at GA planning time against [MCO-2521](https://redhat.atlassian.net/browse/MCO-2521).

---

## 11. Environmental Needs

- **Primary environment:** disposable AWS cluster installed with `featureSet: TechPreviewNoUpgrade`, multi-node (not SNO — SNO forces skew enforcement to `None`), with CAPI resources present. Required gates: `ClusterAPIMachineManagement` (CAPI CRDs and controllers) and `ManagedBootImagesAWSCAPI`. `MachineAPIMigration` is additionally required for F20 and F21.
- **Secondary environments:** an AWS cluster *without* TechPreview for F1, and a GCP or Azure cluster for F17.
- **OCP version:** target `openshift-5.1`. The build must contain [PR #6447](https://github.com/openshift/machine-config-operator/pull/6447), [PR #6469](https://github.com/openshift/machine-config-operator/pull/6469), and [PR #6589](https://github.com/openshift/machine-config-operator/pull/6589). Record the MCO image identifier with the results.
- **OS stream prerequisite:** OCP 5.x defaults to the `rhel-10` stream, but the boot image controller's `SupportedOSStream`
  is `rhel-9`. Resources labelled `machineconfiguration.openshift.io/osstream: rhel-10` are skipped with "unsupported
  stream". For every scenario other than F26, relabel the targets to `rhel-9` (or remove the label, which is treated as
  the default stream) before expecting reconciliation. See R-1.
- **Label propagation:** while `authoritativeAPI=MachineAPI`, the VAP blocks direct label edits on CAPI MachineSets. Relabel the MAPI MachineSet and let the migration controller sync it across.
- **Observation point:** the boot image controller runs in the `machine-config-controller` deployment in the `openshift-machine-config-operator` namespace. All log assertions target that pod, not `machine-config-operator`.
- **Tools and access:** `oc` with cluster-admin, the `aws` CLI for independent AMI lookups, and cluster-bot or an equivalent provisioner for disposable clusters.
- **Fixtures:** a known-stale AMI ID for the cluster's region and architecture, a hand-built `AWSMachineTemplate` copy pointing at it, label sets for the `Partial` selector in F4, and a marketplace-AMI MachineSet for F23.

---

## 12. Responsibilities

Tracked in Jira under [MCO-2251](https://redhat.atlassian.net/browse/MCO-2251):

- Implementation and architecture: [MCO-2332](https://redhat.atlassian.net/browse/MCO-2332), [MCO-2333](https://redhat.atlassian.net/browse/MCO-2333), [MCO-2334](https://redhat.atlassian.net/browse/MCO-2334), [MCO-2535](https://redhat.atlassian.net/browse/MCO-2535), [MCO-2536](https://redhat.atlassian.net/browse/MCO-2536) — David Joshy.
- Test plan and QE: [MCO-2666](https://redhat.atlassian.net/browse/MCO-2666), [MCO-2322](https://redhat.atlassian.net/browse/MCO-2322) — Urvashi Mohnani (QA contact on the epic).
- Test automation and CI: [MCO-2323](https://redhat.atlassian.net/browse/MCO-2323), [MCO-2324](https://redhat.atlassian.net/browse/MCO-2324) — unassigned at time of writing.
- Shared CAPI e2e framework: [MCO-2686](https://redhat.atlassian.net/browse/MCO-2686), [MCO-2522](https://redhat.atlassian.net/browse/MCO-2522).
- Documentation: the epic carries the `mco_doc_required` label; the docs item is not yet filed.

---

## 13. Staffing and Training Needs

Execution requires familiarity with:

- The Cluster API object model on OpenShift — `Cluster`, `MachineSet`, `MachineDeployment`, and provider infrastructure templates — and specifically why templates are immutable and are replaced rather than patched.
- The MAPI-to-CAPI migration mechanics: `authoritativeAPI` on spec versus status, and which controller owns a resource at each stage.
- The `MachineConfiguration` boot image surface: `managedBootImages` spec versus `managedBootImagesStatus`, and the distinction between `bootImageSkewEnforcement` (spec: `Manual`/`None`) and `bootImageSkewEnforcementStatus` (computed, adds `Automatic`).
- Reading CEL validation and ValidatingAdmissionPolicy rejection messages, since several negative scenarios assert on them.
- AWS AMI lookup by region and architecture, including marketplace AMIs.

---

## 14. Schedule

Tracked in Jira: [MCO-2251](https://redhat.atlassian.net/browse/MCO-2251), targeted at the 5.1 Tech Preview. The epic is Dev Complete; all dev stories except [MCO-2619](https://redhat.atlassian.net/browse/MCO-2619) are Closed. Execution depends on candidate build availability, on a usable AWS TechPreview CAPI environment, and on the external prerequisites in Section 15.

---

## 15. Risks and Contingencies

| ID | Risk | Impact | Mitigation |
|---|---|---|---|
| R-1 | `SupportedOSStream` is `rhel-9` while OCP 5.x defaults to `rhel-10`. | Resources are silently skipped, which looks identical to the controller not reconciling at all, so scenarios can be wrongly reported as failures. | Relabel targets to `rhel-9` as a documented prerequisite (Section 11), and assert the skip log in F26 so the behavior is covered deliberately. |
| R-2 | `initCAPISetup` Phase A waits for the CAPI caches with no timeout, unlike Phase B's 30s bound. | If the CAPI CRDs are missing, `Run()` never reaches the worker goroutine and all boot image reconciliation (MAPI, CPMS, and CAPI) stalls. F22 cannot pass. | Bug needed to bound Phase A and disable incomplete CAPI setup; the "workers always start" comment needs correcting. Keep F22 Blocked. |
| R-3 | [MCO-2619](https://redhat.atlassian.net/browse/MCO-2619) (CAPI user-data Secret rotation) is not implemented. | Certificate rotation for CAPI-provisioned nodes is untested, and a reader could take "CAPI boot images are covered" to include it. | Excluded in Section 5 and called out in the result summary. Reconcile before GA under [MCO-2521](https://redhat.atlassian.net/browse/MCO-2521). |
| R-4 | Superseded `AWSMachineTemplate` objects are never garbage collected. | Templates accumulate across repeated reconciliations, which is noisy during testing and makes F25's collision path harder to set up cleanly. | Clean up test-created templates in each test's teardown; record the follow-up as a known limitation. |
| R-5 | CAPI installation on AWS is itself Tech Preview in 5.1. | Environment setup may be unstable, and a CAPI-infrastructure failure can be misread as an MCO defect. | Use known-good TechPreview configurations; before filing a defect, confirm the CAPI controllers are healthy and the resource is actually enrolled. |
| R-6 | ClusterClass or topology-managed clusters would revert the MCO's `infrastructureRef` patch. | A user in that configuration sees boot image updates silently undone. | Out of scope (Section 5); confirm it is captured as a documented limitation before Tech Preview ships. |

---

## 16. Approvals

Tracked in Jira: [MCO-2666](https://redhat.atlassian.net/browse/MCO-2666), under epic [MCO-2251](https://redhat.atlassian.net/browse/MCO-2251). Review of this document is recorded on the MCO pull request that introduces it.

---
