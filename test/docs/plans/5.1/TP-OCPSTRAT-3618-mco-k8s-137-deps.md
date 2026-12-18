# Test Plan — Update MCO Dependencies to Kubernetes 1.37

## 1. Test Plan Identifier

| Field | Value |
|---|---|
| **Identifier** | TP-OCPSTRAT-3618-mco-k8s-137-deps |
| **Revision** | 2 — clean-up after initial review |
| **Date** | 2026-12-14 |

---

## 2. Introduction

### 2.1 Purpose

MCO-2538 keeps MCO's Go and Kubernetes/OpenShift dependency stack on par with the rest of OpenShift 5.1, which is built on Kubernetes 1.37. The epic's stated goals are to "uncover any possible issues with the openshift/kubernetes rebase before it merges"
and to ensure "MCO continues using the latest kubernetes/OpenShift libraries and the kubelet, kube-proxy components" with "MCO e2e CI jobs pass[ing] on each of the supported platform with the updated components."

Acceptance criteria (quoted): "Go version is upgraded for MCO components" and "CI is running successfully with the upgraded components against the 5.1/main branch." This is a dependency-only rebase with no new user-facing behavior, so this plan is regression-focused and covers only MCO-2538 — not the wider OCPSTRAT-3618 program.

### 2.2 Scope

Per the Jira acceptance criteria, the feature is expected to deliver:

- "All stories in this epic must be completed." (MCO-2622, closed — "All the dependencies will happen in one PR")
- "Go version is upgraded for MCO components." (MUST — go.mod now declares `go 1.26.0`)
- "CI is running successfully with the upgraded components against the 5.1/main branch." (MUST)
- Done checklist: Kubernetes client and controller-runtime dependencies upgraded; OpenShift client and API dependencies upgraded; OCP 5.1 builder/base images

### 2.3 Background — current behavior relevant to testing

Grounded in the codebase after the 1.37 dependency bump ([PR #6661](https://github.com/openshift/machine-config-operator/pull/6661), on both `main` and `release-5.1`):

- **This is an update, not new work** — the same rebase pattern as the previous cycle
  ([MCO-2244](https://redhat.atlassian.net/browse/MCO-2244) / [PR #6321](https://github.com/openshift/machine-config-operator/pull/6321),
  Kubernetes 1.36). The delta under test is 1.36 → 1.37. A first attempt
  ([PR #6655](https://github.com/openshift/machine-config-operator/pull/6655), OPNET-811) was closed unmerged
  and superseded by PR #6661.
- [PR #6661](https://github.com/openshift/machine-config-operator/pull/6661) ("Update MCO dependencies to Kubernetes 1.37", merged 2026-10-22) is the entire implementation:
  - `k8s.io/kubernetes` bumped to v1.37.1
  - All 33 `openshift/kubernetes` staging replace directives pinned to the openshift/kubernetes#2738 rebase
  - `sigs.k8s.io/controller-runtime` bumped to v0.25.2 (k8s 1.37 aligned)
  - `github.com/openshift/api` bumped (Oct 2026 snapshot)
  - Go toolchain upgraded to 1.26
  - Builder and base images moved to OCP 5.1 (golang-1.26 builder, 5.1 base)
  - Key transitive bumps: `go.etcd.io/etcd` v3.6.8 → v3.7.0, `cel-go` v0.26.0 → v0.29.2, `prometheus/common` v0.67.5 → v0.70.0, `konnectivity-client` v0.34.0 → v0.36.0, `kube-openapi`/`gengo/v2` to latest
  - Fixed non-constant format string errors in 14 extended-priv test files caused by stricter vet checks in the Go 1.26 toolchain
- Per the requester, no new test development is tracked by this plan: validation relies on the existing automated corpus (295 PolarionID-tagged Ginkgo cases in the extended-priv suite, the extended suite, and the long-duration shards), all of which now build and run against the upgraded dependency set.
- Indirect upgrade-path evidence: 5.1 nightly payloads have included the rebased MCO since late October 2026 (release-controller reported "Feature partially included in release 5.1.0-0.nightly-2026-10-26-164535" on OCPSTRAT-3618).

### 2.4 References

| Ref | Document |
|---|---|
| R1 | [OCPSTRAT-3618](https://redhat.atlassian.net/browse/OCPSTRAT-3618) — Feature: Upgrade to Kubernetes 1.37 |
| R2 | [MCO-2538](https://redhat.atlassian.net/browse/MCO-2538) — Implementation epic (this plan's scope) |
| R3 | [MCO-2622](https://redhat.atlassian.net/browse/MCO-2622) — Child story: dependency update in one PR |
| R4 | [PR #6661](https://github.com/openshift/machine-config-operator/pull/6661) — MCO-2622: Update MCO dependencies to Kubernetes 1.37 (merged) |
| R5 | [openshift/kubernetes#2738](https://github.com/openshift/kubernetes/pull/2738) — OCPSTRAT-3618: Rebase 1.37 (source of the pinned replace-directive commit) |
| R6 | [MCO-2244](https://redhat.atlassian.net/browse/MCO-2244) / [PR #6321](https://github.com/openshift/machine-config-operator/pull/6321) — predecessor: Kubernetes 1.36 bump (regression baseline) |
| R7 | [PR #6655](https://github.com/openshift/machine-config-operator/pull/6655) — superseded first attempt (closed unmerged) |
| R8 | [PR #6549](https://github.com/openshift/machine-config-operator/pull/6549) — superseded Chai-bot draft CI-plan PR |

---

## 3. Test Items

- **Go module dependency set** — Kubernetes 1.37, OpenShift client/API, and controller-runtime libraries consumed by MCO (versions listed in Section 2.3)
- **Go toolchain** — Go 1.26 build of the MCO operator, controller, and daemon binaries
- **Container images** — OCP 5.1 builder and base images
- **Transitive dependencies** — etcd client, cel-go, prometheus/common, konnectivity-client, kube-openapi/gengo (versions listed in Section 2.3)
- **Test harness** — extended-priv test files adjusted for Go 1.26 vet strictness in PR #6661
- **CI signal** — PR CI on `main`/`release-5.1`, periodic extended e2e jobs, long-duration shards, and 5.1 nightly payloads containing the rebased MCO (details in Section 6)

---

## 4. Features to Be Tested

| ID | Requirement / Scenario | Priority | Status | Test location / evidence |
|---|---|---|---|---|
| F1 | MCO builds with the Go 1.26 toolchain and OCP 5.1 builder/base images; operator comes up healthy (ClusterOperator Available, not Degraded) | High | Implemented | [OCP-42347] health check for machine-config-operator; image build via PR #6661 CI |
| F2 | Repo unit/integration tests pass on the Go 1.26 toolchain with the upgraded dependency set (incl. stricter vet) | High | Implemented | Unit/integration suites in the PR CI run of PR #6661 (all checks green at merge) |
| F3 | MCC render/reconcile and MachineConfigPool rollouts work on k8s 1.37 client libraries: custom pool create/delete, canary rollout inheritance, paused-pool update, node update frequencies | High | Implemented | [OCP-43048], [OCP-43064], [OCP-76108], [OCP-70125], [OCP-72007], [OCP-75149] |
| F4 | KubeletConfig and ContainerRuntimeConfig controllers operate correctly against the 1.37 API surface (max pods, container runtime config, per-cluster limits, custom pool priority, kubelet start after reboot) | High | Implemented | [OCP-42368], [OCP-42369], [OCP-45239], [OCP-48468], [OCP-68797], [OCP-80771], [OCP-74540] |
| F5 | MCD node-side flows on new client-go/apimachinery: config apply/update/reboot, SIGTERM shutdown, crash-loop reporting, kubeconfig permissions, bootstrap pivot skip, drain ordering | High | Implemented | [OCP-43084], [OCP-42704], [OCP-43085], [OCP-68687], [OCP-68688], [OCP-69091]; drain ordering: [OCP-51381], [OCP-49568], [OCP-49672] |
| F6 | On-cluster builds and layering work on controller-runtime v0.25.2: MachineOSConfig/Build lifecycle, rebuild, failure degradation, layered osImage updates and error paths | High | Implemented | [OCP-83141], [OCP-83138], [OCP-83140], [OCP-77781], [OCP-77782]; layering: [OCP-54085], [OCP-54052], [OCP-54054], [OCP-54159] |
| F7 | Boot image management and node scale-up on new client libs: BootImages MachineSet update, scale-up from cloud images, MCS CA rotation | High | Implemented | [OCP-81403], [OCP-89097], [OCP-90923], [OCP-64623] |
| F8 | Config drift detection and irreconcilable-change handling unchanged after the bump | Medium | Implemented | [OCP-46943], [OCP-46999], [OCP-47045], [OCP-47008] |
| F9 | Observability unaffected: MCO metrics, alerts (incl. MCDPivotError), telemetry counters still present and firing correctly | Medium | Implemented | [OCP-63866] MCDPivotError alert; observability and metrics suites; [OCP-55002] OSImageURL override metric in telemetry |
| F10 | Full `test/extended-priv` and `test/extended` suites (295 PolarionID-tagged cases) pass in periodic CI on `main` and `release-5.1` with the upgraded components | High | Implemented | Periodic MCO e2e jobs (openshift-release) running the extended-priv and extended suites |
| F11 | Long-duration shards (disruptive, tech-preview, SNO, OCL, bootstrap, IRI) pass on their periodic jobs | Medium | Implemented | 5.1 periodic jobs (full list in Section 6.2): aws/azure/gcp/vsphere-mco-disruptive[-techpreview], aws-mco-single-node-disruptive, aws-ovn-ocl, fips-proxy/disconnected/vsphere-tp longduration shards; bootstrap and IRI targets run in presubmits |
| F12 | Upgrade-in-use: clusters upgrade to 5.1 payloads containing the rebased MCO without MCO degradation; blocking payload tests pass | High | Implemented (indirect) | Indirect payload signal: 5.1 nightly payloads since 2026-10-26 (e.g. `5.1.0-0.nightly-2026-10-26-164535`) include the rebased MCO; release-controller signal on OCPSTRAT-3618 |
| F13 | Test-harness vet compliance: the 14 `test/extended-priv/*` files adjusted in PR #6661 compile and pass under Go 1.26 vet | Medium | Implemented | Vet fixes in the PR #6661 diff; PR CI |

---

## 5. Features Not to Be Tested

Every exclusion must have a rationale — prefer quoting the Jira ticket's own words over paraphrasing.

| Excluded | Rationale |
|---|---|
| Kubernetes 1.37 upstream behavior (kube-apiserver, kube-controller-manager, kube-scheduler, kubelet, kube-proxy binaries) | Owned by sibling epics under OCPSTRAT-3618 (CNTRLPLANE-4583, CORENET-7450, OCPCLOUD-*, NE-2852); MCO consumes these as payload components. This plan covers only MCO-2538 per requester. |
| Content of the openshift/kubernetes 1.37 rebase | Upstream/downstream rebase validated by openshift/kubernetes#2738 CI; MCO only pins its replace directives to the merge commit. "Uncover any possible issues with the openshift/kubernetes rebase before it merges" is satisfied by MCO CI running against the pinned commit, not by re-testing the rebase itself. |
| Other repositories' dependency bumps (library-go, client-go, apiserver-library-go, openshift/api, origin, etcd, OLM v0/v1, Hive, CAPI/MAPI providers, cluster-kube-*-operators) | OCPSTRAT-3618 requirement lists name these repos; they are tracked by their own epics and web links (openshift/library-go#2408, openshift/client-go#392, etc.), not by MCO-2538. |
| CRI-O and cri-tools update | OCPNODE-4810 — separate epic, closed under OCPSTRAT-3618. |
| kubelet and kube-proxy submodule updates (epic Done Checklist step 4) | N/A — the MCO repository has no git submodules; kubelet/kube-proxy manifests are rendered from templates. No submodule change occurred in this cycle. |
| Feature-gate graduation to default/GA | No feature gate is introduced or changed by MCO-2538; it is a dependency rebase. |
| New test development (explicit upgrade-in-use assertion test, rendered-MachineConfig parity/golden-file check) | Per requester decision (2026-11-26): plan documents existing automated coverage only; existing CI and nightly-payload signals already exercise both paths. |

---

## 6. Approach

### 6.1 Strategy

MCO owns the Go dependency set declared in `go.mod` and the behavior of its controllers and daemons built on it — that is what this plan validates. This is an update (delta 1.36 → 1.37, predecessor MCO-2244/PR #6321), so validation is regression over the existing corpus, not new feature paths:
the same 295 PolarionID-tagged extended-priv cases, the extended suite, the long-duration `test/e2e-*` shards, and unit tests now compile and execute against k8s 1.37 libraries, controller-runtime v0.25.2, and the Go 1.26 toolchain.

Cross-repo dependencies and their owners:

- **openshift/kubernetes rebase** — owned by the payload/rebase team (openshift/kubernetes#2738). MCO validates against the pinned merge commit; the rebase content itself is not re-tested here.
- **Kubernetes 1.37 component behavior in the cluster** — owned by the sibling OCPSTRAT-3618 epics; out of scope per requester.
- **Release payload / nightly signal** — owned by TRT/release-controller; used here as indirect evidence for F12, not as a primary MCO gate.
- **Vendored upstream code** (`vendor/`) — upstream logic, not MCO's to test; MCO only pins and consumes it.

The Go 1.26 vet strictness already surfaced one real interaction (non-constant format strings in 14 extended-priv files, fixed in PR #6661 — F13), demonstrating that the corpus genuinely exercises the new toolchain.

### 6.2 Test Levels

**Unit/integration** — repo `*_test.go` packages built and run on Go 1.26 in PR CI. Covers F2, F13.

**Extended E2E (Ginkgo)** — `test/extended-priv` and `test/extended` suites in periodic MCO CI jobs on `main` and `release-5.1`. Covers F1, F3, F4, F5, F6, F7, F8, F9, F10.

**Long-duration periodic shards** — disruptive, tech-preview, SNO, and OCL shards run via the
`periodic-ci-openshift-machine-config-operator-release-5.1-periodics-*` jobs defined in
[openshift/release](https://github.com/openshift/release/blob/master/ci-operator/jobs/openshift/machine-config-operator/openshift-machine-config-operator-release-5.1-periodics.yaml):
`e2e-aws-mco-disruptive[-techpreview-*]`, `e2e-azure-mco-disruptive[-techpreview-*]`,
`e2e-gcp-mco-disruptive[-techpreview-*]`, `e2e-vsphere-mco-disruptive[-techpreview]`,
`e2e-aws-mco-single-node-disruptive[-techpreview-*]`, `e2e-aws-ovn[-day1|-upgrade]-ocl`,
`e2e-aws-mco-fips-proxy-longduration-*`, `e2e-aws-mco-disconnected-longduration-*`, and
`e2e-vsphere-mco-tp-longduration-*`. The bootstrap shard runs via the `bootstrap-unit` target
(`make bootstrap-e2e`) and the IRI shard via the `iri-e2e-step` (`make test-e2e-iri`) in the
agent compact presubmit jobs. Covers F11.

**Payload/nightly (indirect)** — 5.1 nightly payloads containing the rebased MCO and blocking payload tests. Covers F12.

### 6.3 Security / ProdSec Review

N/A — no new key material, credentials, or security-sensitive data paths are introduced; this is a dependency-only change. Existing security-relevant tests re-run as regression: kubeconfig 600 permissions ([OCP-68688] — kubeconfig must have 600 permissions in all nodes) and MCS ignition config CA handling ([OCP-85749] — MCS generates ignition configs with kubelet CA cert).

### 6.4 Regression

Existing suites to re-run to confirm no regression, tied to the interaction/non-interference rows in Section 4:

- Full `test/extended-priv` + `test/extended` periodic runs on `main` and `release-5.1` (F10)
- KubeletConfig/ContainerRuntimeConfig corpus (F4) — controllers hit the 1.37 API surface directly
- MCD daemon/drain corpus (F5) — node-side client-go code paths
- OCB/layering corpus (F6) — heaviest controller-runtime v0.25.2 consumers
- Observability corpus (F9) — metrics/alerts unaffected by prometheus/common v0.70.0 bump
- Long-duration shards (F11) and nightly payload upgrades (F12)

---

## 7. Item Pass/Fail Criteria

- Per case: passes only when actual matches expected; else fails, a defect is filed, and acceptance of the case's F# row is blocked until the defect is resolved — regardless of defect severity.
- Unit tests: all unit tests must pass; both new unit tests and old unit tests. No regression should happen at unit test level.
- Feature acceptance: every High-priority F# item is accepted only when **all** of its cases pass with zero open defects. A failing case with a non-critical defect still blocks the row — e.g. F4 lists seven cases; if the max-pods case passes but the kubelet-reboot case fails with a non-critical defect, F4 is not accepted.
- Epic acceptance: "CI is running successfully with the upgraded components against the 5.1/main branch" — F10 periodic suites green on both branches constitutes the acceptance signal.
- **GA graduation:** N/A — MCO-2538 introduces no feature gate; this is a dependency rebase. The criteria defined in https://github.com/openshift/api#defining-featuregate-e2e-tests do not apply to this ticket or any sibling under MCO-2538.

---

## 8. Suspension/Resumption Criteria

N/A

---

## 9. Test Deliverables

1. This test plan.
2. Test case specifications
3. Automated test code (paths from Section 4/6).
4. Execution logs / evidence (job URLs, Polarion results).
5. Quality stories filed in Jira, one per `Proposed`/`Blocked` row in Section 4 — filed as real tickets, not drafted inside this document.

---

## 10. Testing Tasks

Populate in Jira; track via MCO-2538 epic/story hierarchy. No new test development is planned (all Section 4 rows are Implemented); remaining tasks are evidence collection (periodic job results, nightly payload signal) and defect filing for any regression found.

---

## 11. Environmental Needs

- Platforms: standard MCO CI matrix as defined in openshift-release (AWS, GCP, Azure, vSphere); long-duration FIPS/proxy and vSphere tech-preview shards best-effort — confirmed with requester
- Architectures: x86_64, arm64 (per CI job matrix); s390x/ppc64le via the matrix where provisioned
- Topology: multi-node (standard jobs); SNO via `test/e2e-single-node` shard
- FIPS / disconnected: covered where existing shards include them (e.g. `[Skipped:Disconnected]`-gated layering cases); no dedicated new runs
- OCP versions in scope: 5.1 (`main` and `release-5.1` including the 1.37 dependency bump, [PR #6661](https://github.com/openshift/machine-config-operator/pull/6661))
- Build / image source: standard periodic pipeline images built from `Dockerfile` (OCP 5.1 builder/base); no custom payload needed
- Tooling: `oc`/`kubectl`, must-gather, standard Ginkgo e2e runners
- Test data / fixtures: none beyond existing suite fixtures

---

## 12. Responsibilities

Tracked in the Jira feature: [MCO-2538](https://redhat.atlassian.net/browse/MCO-2538)

---

## 13. Staffing and Training Needs

- Familiarity with MCO's controller/daemon architecture and the extended-priv Ginkgo suite
- Basic Go module/dependency mechanics (replace directives, vendoring) to interpret regressions caused by library bumps
- Ability to triage whether a CI failure is MCO-owned or caused by a sibling OCPSTRAT-3618 payload component

---

## 14. Schedule

Tracked in the Jira feature: [MCO-2538](https://redhat.atlassian.net/browse/MCO-2538)

---

## 15. Risks and Contingencies

| ID | Risk | Impact | Mitigation |
|---|---|---|---|
| R-1 | controller-runtime v0.25.2 behavioral changes (informers, leader election, webhook plumbing) may only surface under long-duration or scaled workloads, not in PR CI runs | Latent degradation of MCC/MCO/MCS controllers or OCB in production | Long-duration shards (F11) and scale-up tests (PolarionIDs 89097/90923) are the regression net; monitor periodic job history through the 5.1 cycle |
| R-2 | Nightly payload signal is only "partially included" for OCPSTRAT-3618 — MCO-2538 is done but sibling components are still in flight, so payload-level failures may be caused by other teams' work | F12 evidence is noisy; MCO regressions could be masked or falsely attributed | Treat MCO-scoped CI (F10) as the primary acceptance signal; attribute payload failures by component |
| R-3 | Transitive dependency changes (etcd client v3.7.0, cel-go v0.29.2, konnectivity-client v0.36.0) have no dedicated MCO unit tests | Regressions in these libraries surface indirectly through controller/daemon tests, complicating root-cause analysis | Rely on the full corpus (F3–F10); if a failure traces to a transitive dep, file an OCPBUGS and pin or bump the dependency deliberately |
| R-4 | `release-5.1` continues to take merges after the 1.37 bump (PR #6661); future dependency-touching PRs may conflict with or partially revert the 1.37 pin | Silent version skew between `main` and `release-5.1` | Re-verify `go.mod` (k8s.io/kubernetes v1.37.1 and the 33 `openshift/kubernetes` replace directives) whenever a dependency PR lands; update the references in Section 2.3 |
| R-5 | Go 1.26 vet/toolchain strictness will apply to all future PRs, not just the bump | Contributor friction and CI breakage unrelated to MCO-2538 | Pattern for fixes established in PR #6661 (F13); pre-commit/CI catches it at PR time |

---

## 16. Approvals

Tracked in the Jira feature: [MCO-2538](https://redhat.atlassian.net/browse/MCO-2538)

---

*Generated to accompany OCPSTRAT-3618/MCO-2538. Re-verify the referenced PRs and Jira tickets if they change (see Risks).*

<!-- Polarion test-case links (rendered as clickable OCP-XXXXXX references above) -->
[OCP-42347]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-42347
[OCP-42368]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-42368
[OCP-42369]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-42369
[OCP-42704]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-42704
[OCP-43048]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-43048
[OCP-43064]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-43064
[OCP-43084]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-43084
[OCP-43085]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-43085
[OCP-45239]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-45239
[OCP-46943]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-46943
[OCP-46999]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-46999
[OCP-47008]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-47008
[OCP-47045]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-47045
[OCP-48468]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-48468
[OCP-49568]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-49568
[OCP-49672]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-49672
[OCP-51381]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-51381
[OCP-54052]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-54052
[OCP-54054]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-54054
[OCP-54085]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-54085
[OCP-54159]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-54159
[OCP-55002]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-55002
[OCP-63866]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-63866
[OCP-64623]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-64623
[OCP-68687]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-68687
[OCP-68688]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-68688
[OCP-68797]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-68797
[OCP-69091]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-69091
[OCP-70125]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-70125
[OCP-72007]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-72007
[OCP-74540]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-74540
[OCP-75149]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-75149
[OCP-76108]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-76108
[OCP-77781]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-77781
[OCP-77782]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-77782
[OCP-80771]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-80771
[OCP-81403]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-81403
[OCP-83138]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-83138
[OCP-83140]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-83140
[OCP-83141]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-83141
[OCP-85749]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-85749
[OCP-89097]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-89097
[OCP-90923]: https://polarion.engineering.redhat.com/polarion/#/project/OSE/workitem?id=OCP-90923
