# Test Plan — Update MCO Dependencies to Kubernetes 1.37

**Jira Feature (OCPSTRAT):** [OCPSTRAT-3618](https://redhat.atlassian.net/browse/OCPSTRAT-3618) — Upgrade to Kubernetes 1.37

**Jira Epic/Story (implementation ticket):** [MCO-2538](https://redhat.atlassian.net/browse/MCO-2538) — Update MCO dependencies to Kubernetes 1.37 (epic; single child story [MCO-2622](https://redhat.atlassian.net/browse/MCO-2622), closed)

**Related items:**
- [MCO-2244](https://redhat.atlassian.net/browse/MCO-2244) — predecessor epic: Update MCO dependencies to Kubernetes 1.36 (implemented by [PR #6321](https://github.com/openshift/machine-config-operator/pull/6321))
- [openshift/kubernetes#2738](https://github.com/openshift/kubernetes/pull/2738) — downstream Kubernetes 1.37 rebase that MCO's replace directives pin to
- [PR #6549](https://github.com/openshift/machine-config-operator/pull/6549) — superseded Chai-bot draft CI-plan PR (documents long-duration shards only; not an IEEE 829 plan)

**Feature status at time of writing:** Dev Complete; implementation merged to `main` and `release-5.1`; targeted OCP 5.1

**Snapshot pin:** This plan reflects `openshift/machine-config-operator` at commit `19d25ab56` (merge of [PR #6661](https://github.com/openshift/machine-config-operator/pull/6661), merged 2026-10-22; present on both `main` and `upstream/release-5.1`) as of 2026-11-26. Re-verify scope if the referenced code has since changed (see Risks).

---

## 1. Test Plan Identifier

| Field | Value |
|---|---|
| **Identifier** | TP-OCPSTRAT-3618-mco-k8s-137-deps |

`[short-slug]`: 2–5 lowercase hyphenated words, max 40 characters.
| **Revision** | 1 |
| **Date** | 2026-11-26 |

---

## 2. Introduction

### 2.1 Purpose

MCO-2538 keeps MCO's Go and Kubernetes/OpenShift dependency stack on par with the rest of OpenShift 5.1, which is built on Kubernetes 1.37. The epic's stated goals are to "uncover any possible issues with the openshift/kubernetes rebase before it merges" and to ensure "MCO continues using the latest kubernetes/OpenShift libraries and the kubelet, kube-proxy components" with "MCO e2e CI jobs pass[ing] on each of the supported platform with the updated components." Acceptance criteria (quoted): "Go version is upgraded for MCO components" and "CI is running successfully with the upgraded components against the 5.1/main branch." This is a dependency-only rebase with no new user-facing behavior, so this plan is regression-focused and covers only MCO-2538 — not the wider OCPSTRAT-3618 program.

### 2.2 Scope

Per the Jira acceptance criteria, the feature is expected to deliver:

- "All stories in this epic must be completed." (MCO-2622, closed — "All the dependencies will happen in one PR")
- "Go version is upgraded for MCO components." (MUST — go.mod now declares `go 1.26.0`)
- "CI is running successfully with the upgraded components against the 5.1/main branch." (MUST)
- Done checklist: Kubernetes client and controller-runtime dependencies upgraded; OpenShift client and API dependencies upgraded; OCP 5.1 builder/base images

### 2.3 Background — current behavior relevant to testing

Grounded in the codebase at commit `19d25ab56` (`main`, also in `release-5.1`):

- **This is an update, not new work** — the same rebase pattern as the previous cycle ([MCO-2244](https://redhat.atlassian.net/browse/MCO-2244) / [PR #6321](https://github.com/openshift/machine-config-operator/pull/6321), Kubernetes 1.36). The delta under test is 1.36 → 1.37. A first attempt ([PR #6655](https://github.com/openshift/machine-config-operator/pull/6655), OPNET-811) was closed unmerged and superseded by PR #6661.
- [PR #6661](https://github.com/openshift/machine-config-operator/pull/6661) ("Update MCO dependencies to Kubernetes 1.37", merged 2026-10-22) is the entire implementation:
  - `go.mod:70` — `k8s.io/kubernetes v1.37.1`
  - All 33 `openshift/kubernetes` staging replace directives pinned to the openshift/kubernetes#2738 merge commit `20261001225056-adecb44d9f88`
  - `go.mod:74` — `sigs.k8s.io/controller-runtime v0.25.2` (k8s 1.37 aligned)
  - `go.mod:44` — `github.com/openshift/api` bumped (Oct 2026 snapshot)
  - `go.mod:3` — Go toolchain 1.26
  - `Dockerfile:2` — builder image `registry.ci.openshift.org/ocp/builder:rhel-9-golang-1.26-openshift-5.1`; `Dockerfile:8` — base image `ocp/5.1:base-rhel9` (same for `Dockerfile.rhel7`)
  - Key transitive bumps: `go.etcd.io/etcd` v3.6.8 → v3.7.0, `cel-go` v0.26.0 → v0.29.2, `prometheus/common` v0.67.5 → v0.70.0, `konnectivity-client` v0.34.0 → v0.36.0, `kube-openapi`/`gengo/v2` to latest
  - Fixed non-constant format string errors in 14 `test/extended-priv/*` files caused by stricter vet checks in the Go 1.26 toolchain
- Per the requester, no new test development is tracked by this plan: validation relies on the existing automated corpus (295 PolarionID-tagged Ginkgo cases in `test/extended-priv/`, the non-Polarion `test/extended/` suite, and the long-duration shards in `test/e2e-*`), all of which now build and run against the upgraded dependency set.
- Indirect upgrade-path evidence: 5.1 nightly payloads have included the rebased MCO since late October 2026 (release-controller reported "Feature partially included in release 5.1.0-0.nightly-2026-10-26-164535" on OCPSTRAT-3618).

### 2.4 References

Each reference gets its own row — never combine multiple links in a single row. Add R# rows as needed.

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
| R9 | `go.mod`, `Dockerfile`, `Dockerfile.rhel7` — dependency and image definitions at `19d25ab56` |
| R10 | `test/extended-priv/`, `test/extended/`, `test/e2e-*` — existing test corpus |
| R11 | `test/README.md` — how MCO disruptive/long-duration tests are executed (periodic job naming) |

---

## 3. Test Items

- **Go module dependency set** — `go.mod` at `19d25ab56`: `k8s.io/kubernetes v1.37.1`, 33 `openshift/kubernetes` staging replace directives pinned to `adecb44d9f88`, `sigs.k8s.io/controller-runtime v0.25.2`, `openshift/api`, `openshift/client-go`, and k8s staging libraries (client-go, apimachinery, api, apiextensions-apiserver, cli-runtime, kube-scheduler, kubelet, kube-proxy, resource, etc.)
- **Go toolchain** — Go 1.26 build of the MCO operator, controller, and daemon binaries
- **Container images** — `Dockerfile`/`Dockerfile.rhel7` on OCP 5.1 builder (`rhel-9-golang-1.26-openshift-5.1`) and base (`5.1:base-rhel9`) images
- **Transitive dependencies** — etcd client v3.7.0, cel-go v0.29.2, prometheus/common v0.70.0, konnectivity-client v0.36.0, kube-openapi/gengo v2
- **Test harness** — the 14 `test/extended-priv/*` files adjusted for Go 1.26 vet strictness in PR #6661
- **CI signal** — PR CI on `main`/`release-5.1`, periodic extended-priv/extended e2e jobs, long-duration `test/e2e-*` shards, and 5.1 nightly payloads containing the rebased MCO

---

## 4. Features to Be Tested

One row per scenario. Every scenario gets a permanent ID (F1, F2, ...) referenced everywhere else in this document — never re-describe a scenario, reference its ID.

| ID | Requirement / Scenario | Priority | Status | Test location / evidence |
|---|---|---|---|---|
| F1 | MCO builds with the Go 1.26 toolchain and OCP 5.1 builder/base images; operator comes up healthy (ClusterOperator Available, not Degraded) | High | Implemented | `test/extended-priv/mco.go:149` PolarionID:42347 (operator health check); image build via PR #6661 CI |
| F2 | Repo unit/integration tests pass on the Go 1.26 toolchain with the upgraded dependency set (incl. stricter vet) | High | Implemented | `pkg/**/*_test.go`, `test/e2e-*` unit harnesses; PR CI on #6661 (all checks green at merge) |
| F3 | MCC render/reconcile and MachineConfigPool rollouts work on k8s 1.37 client libraries: custom pool create/delete, canary rollout inheritance, paused-pool update, node update frequencies | High | Implemented | `test/extended-priv/mco_machineconfigpool.go:23` PolarionID:43048/43064; `:418` PolarionID:76108; `:234` PolarionID:70125; `:300` PolarionID:72007; `:324` PolarionID:75149 |
| F4 | KubeletConfig and ContainerRuntimeConfig controllers operate correctly against the 1.37 API surface (max pods, container runtime config, per-cluster limits, custom pool priority, kubelet start after reboot) | High | Implemented | `test/extended-priv/mco_kubelet_and_containerruntime.go:22` PolarionID:42368; `:53` PolarionID:42369; `:95` PolarionID:45239; `:169` PolarionID:48468; `:246` PolarionID:68797; `:319` PolarionID:80771; `:362` PolarionID:74540 |
| F5 | MCD node-side flows on new client-go/apimachinery: config apply/update/reboot, SIGTERM shutdown, crash-loop reporting, kubeconfig permissions, bootstrap pivot skip, drain ordering | High | Implemented | `test/extended-priv/mco_daemon.go:26` PolarionID:43084; `:79` PolarionID:42704; `:127` PolarionID:43085; `:148` PolarionID:68687; `:184` PolarionID:68688; `:202` PolarionID:69091; `test/extended-priv/mco_drain.go:122` PolarionID:51381; `:180` PolarionID:49568; `:247` PolarionID:49672 |
| F6 | On-cluster builds and layering work on controller-runtime v0.25.2: MachineOSConfig/Build lifecycle, rebuild, failure degradation, layered osImage updates and error paths | High | Implemented | `test/extended-priv/mco_ocb.go:25` PolarionID:83141; `:53` PolarionID:83138; `:106` PolarionID:83140; `:143` PolarionID:77781; `:162` PolarionID:77782; `test/extended-priv/mco_layering.go:41` PolarionID:54085; `:196` PolarionID:54052; `:208` PolarionID:54054; `:410` PolarionID:54159 |
| F7 | Boot image management and node scale-up on new client libs: BootImages MachineSet update, scale-up from cloud images, MCS CA rotation | High | Implemented | `test/extended-priv/mco_bootimages.go:79` PolarionID:81403; `test/extended-priv/mco_scale.go:85` PolarionID:89097; `:103` PolarionID:90923; `:172` PolarionID:64623 |
| F8 | Config drift detection and irreconcilable-change handling unchanged after the bump | Medium | Implemented | `test/extended-priv/mco_configdrift.go:20` PolarionID:46943; `:60` PolarionID:46999; `:100` PolarionID:47045; `:140` PolarionID:47008 |
| F9 | Observability unaffected: MCO metrics, alerts (incl. MCDPivotError), telemetry counters still present and firing correctly | Medium | Implemented | `test/extended-priv/mco_alerts.go:113` PolarionID:63866; `test/extended-priv/mco_observability.go`; `test/extended-priv/mco_metrics.go`; `test/extended-priv/mco_layering.go:932` PolarionID:55002 |
| F10 | Full `test/extended-priv` and `test/extended` suites (295 PolarionID-tagged cases) pass in periodic CI on `main` and `release-5.1` with the upgraded components | High | Implemented | Periodic MCO e2e jobs (openshift-release); suite sources in `test/extended-priv/`, `test/extended/` |
| F11 | Long-duration shards (disruptive, tech-preview, SNO, OCL, bootstrap, IRI) pass on their periodic jobs | Medium | Implemented | `test/e2e-1of2`, `test/e2e-2of2`, `test/e2e-bootstrap`, `test/e2e-iri`, `test/e2e-ocl-1of2`/`2of2`, `test/e2e-single-node`, `test/e2e-techpreview` via `periodic-ci-openshift-machine-config-operator-*` jobs (see `test/README.md`) |
| F12 | Upgrade-in-use: clusters upgrade to 5.1 payloads containing the rebased MCO without MCO degradation; blocking payload tests pass | High | Implemented | 5.1 nightly payloads since 2026-10-26 (e.g. `5.1.0-0.nightly-2026-10-26-164535` include the MCO rebase; release-controller signal on OCPSTRAT-3618) |
| F13 | Test-harness vet compliance: the 14 `test/extended-priv/*` files adjusted in PR #6661 compile and pass under Go 1.26 vet | Medium | Implemented | PR #6661 diff (`test/extended-priv/{inside_node_containers,mco,mco_bootimages_skew,mco_capi_bootimages,mco_controlplanemachineset,mco_layering,mco_observability,mco_prune,mco_security,mco_units,node,remote_images,remotefile_gomegamatchers,util}.go`); PR CI |

Include interaction / non-interference checks as regular F# rows here — anything this change could break in adjacent, already-shipped functionality (e.g. user-supplied config, existing upgrade paths, other feature gates). The associated risks belong in Section 15 (Risks and Contingencies).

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

MCO owns the Go dependency set declared in `go.mod` and the behavior of its controllers and daemons built on it — that is what this plan validates. This is an update (delta 1.36 → 1.37, predecessor MCO-2244/PR #6321), so validation is regression over the existing corpus, not new feature paths: the same 295 PolarionID-tagged extended-priv cases, the extended suite, the long-duration `test/e2e-*` shards, and unit tests now compile and execute against k8s 1.37 libraries, controller-runtime v0.25.2, and the Go 1.26 toolchain. Cross-repo dependencies and their owners:

- **openshift/kubernetes rebase** — owned by the payload/rebase team (openshift/kubernetes#2738). MCO validates against the pinned merge commit; the rebase content itself is not re-tested here.
- **Kubernetes 1.37 component behavior in the cluster** — owned by the sibling OCPSTRAT-3618 epics; out of scope per requester.
- **Release payload / nightly signal** — owned by TRT/release-controller; used here as indirect evidence for F12, not as a primary MCO gate.
- **Vendored upstream code** (`vendor/`) — upstream logic, not MCO's to test; MCO only pins and consumes it.

The Go 1.26 vet strictness already surfaced one real interaction (non-constant format strings in 14 extended-priv files, fixed in PR #6661 — F13), demonstrating that the corpus genuinely exercises the new toolchain.

### 6.2 Test Levels

**Unit/integration** — repo `*_test.go` packages built and run on Go 1.26 in PR CI. Covers F2, F13.

**Extended E2E (Ginkgo)** — `test/extended-priv` and `test/extended` suites in periodic MCO CI jobs on `main` and `release-5.1`. Covers F1, F3, F4, F5, F6, F7, F8, F9, F10.

**Long-duration periodic shards** — `test/e2e-*` disruptive/tech-preview/SNO/OCL/bootstrap/IRI shards via `periodic-ci-openshift-machine-config-operator-*` jobs. Covers F11.

**Payload/nightly (indirect)** — 5.1 nightly payloads containing the rebased MCO and blocking payload tests. Covers F12.

### 6.3 Security / ProdSec Review

N/A — no new key material, credentials, or security-sensitive data paths are introduced; this is a dependency-only change. Existing security-relevant tests re-run as regression: kubeconfig 600 permissions (PolarionID:68688, `test/extended-priv/mco_daemon.go:184`) and `test/extended-priv/mco_security.go`.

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

- Per case: passes only when actual matches expected; else fails and a defect is filed.
- Unit tests: all unit tests must pass; both new unit tests and old unit tests. No regression should happen at unit test level.
- Feature acceptance: every High-priority F# item has ≥1 passing case with zero Blocker/Critical defects.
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
- OCP versions in scope: 5.1 (`main` and `release-5.1` at/after `19d25ab56`)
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
| R-1 | controller-runtime v0.25.2 behavioral changes (informers, leader election, webhook plumbing) may only surface under long-duration or scaled workloads, not in short PR CI runs | Latent degradation of MCC/MCO/MCS controllers or OCB in production-like conditions | Long-duration shards (F11) and scale-up tests (PolarionID:89097/90923) are the regression net; monitor periodic job history on `main` and `release-5.1` through the 5.1 cycle |
| R-2 | Nightly payload signal is only "partially included" for OCPSTRAT-3618 — MCO-2538 is done but sibling components are still in flight, so payload-level failures may be caused by other teams' work | F12 evidence is noisy; MCO regressions could be masked or falsely attributed | Treat MCO-scoped periodic CI (F10) as the primary acceptance signal; attribute payload failures component-by-component before counting them against MCO |
| R-3 | Transitive dependency changes (etcd client v3.7.0, cel-go v0.29.2, konnectivity-client v0.36.0) have no dedicated MCO unit tests | Regressions in these libraries surface indirectly through controller/daemon tests, complicating root-cause analysis | Rely on the full corpus (F3–F10); if a failure traces to a transitive dep, file an OCPBUGS and pin or bump the dependency deliberately |
| R-4 | `release-5.1` continues to take merges after `19d25ab56`; future dependency-touching PRs may conflict with or partially revert the 1.37 pin | Silent version skew between `main` and `release-5.1` | Re-verify `go.mod` (k8s.io/kubernetes v1.37.1, 33 replace directives at `adecb44d9f88`) whenever a dependency PR lands on either branch; update this plan's Snapshot pin |
| R-5 | Go 1.26 vet/toolchain strictness will apply to all future PRs, not just the bump | Contributor friction and CI breakage unrelated to MCO-2538 | Pattern for fixes established in PR #6661 (F13); pre-commit/CI catches it at PR time |

---

## 16. Approvals

Tracked in the Jira feature: [MCO-2538](https://redhat.atlassian.net/browse/MCO-2538)

---

*Generated to accompany OCPSTRAT-3618/MCO-2538. File paths, line numbers, and commit references correspond to the revision named in the Snapshot pin above; re-verify after the referenced PRs merge.*
