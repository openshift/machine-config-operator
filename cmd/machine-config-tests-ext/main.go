package main

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega/format"
	"github.com/openshift-eng/openshift-tests-extension/pkg/cmd"
	et "github.com/openshift-eng/openshift-tests-extension/pkg/extension/extensiontests"
	v "github.com/openshift-eng/openshift-tests-extension/pkg/version"
	"github.com/openshift/machine-config-operator/pkg/version"
	exutil "github.com/openshift/machine-config-operator/test/extended-priv/util"
	e2e "k8s.io/kubernetes/test/e2e/framework"

	"github.com/spf13/cobra"

	e "github.com/openshift-eng/openshift-tests-extension/pkg/extension"
	g "github.com/openshift-eng/openshift-tests-extension/pkg/ginkgo"
	_ "github.com/openshift/machine-config-operator/test/extended"
	_ "github.com/openshift/machine-config-operator/test/extended-priv"
	_ "github.com/openshift/machine-config-operator/test/integration"
)

// Known issue labels. There are two kinds, both declaring that the test is
// affected by an open bug and both adding the test to the
// "openshift/machine-config-operator/known-issues" suite:
//
//   - known-issue: OCPBUGS-12345 some description
//     The test is reported as skipped without executing (useful for tests that
//     fail deterministically), but it keeps its membership in the suite it
//     belongs to, so it is still listed there and visible in the results as
//     skipped.
//
//   - known-issue-no-skip: OCPBUGS-12345 some description
//     The test is NOT skipped and runs normally (useful for tests that fail
//     only in some environments, or intermittently, and whose results are still
//     wanted).
//
// The prefixes are deliberately different ("known-issue:" vs
// "known-issue-no-skip:") so a label can never match both.
const (
	knownIssueLabelPrefix       = "known-issue:"
	knownIssueNoSkipLabelPrefix = "known-issue-no-skip:"
)

// runKnownIssuesEnvVar, when set to "true", makes known issue tests run instead
// of being skipped, e.g. to reproduce a bug:
//
//	MCO_RUN_KNOWN_ISSUES=true ./machine-config-tests-ext run-test "<test name>"
const runKnownIssuesEnvVar = "MCO_RUN_KNOWN_ISSUES"

// knownIssueURLPrefix renders an issue link from a Jira key (like OCPBUGS-12345
// or MCO-2710). The full URL cannot be part of the label itself because Ginkgo
// forbids '/' in labels (see types.ValidateAndCleanupLabel), so labels carry the
// issue key and the link is rendered in the messages, e.g. in the skipped
// result output.
const knownIssueURLPrefix = "https://redhat.atlassian.net/browse/"

// knownIssueKeyRe matches Jira issue keys like OCPBUGS-12345 or MCO-2710.
var knownIssueKeyRe = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)

// knownIssueLink expands every issue key in the given known issue text into its
// URL. "OCPBUGS-12345 some description" becomes
// "https://redhat.atlassian.net/browse/OCPBUGS-12345 some description".
func knownIssueLink(text string) string {
	fields := strings.Fields(text)
	for i, field := range fields {
		if knownIssueKeyRe.MatchString(field) {
			fields[i] = knownIssueURLPrefix + field
		}
	}
	return strings.Join(fields, " ")
}

// isKnownIssueTest is the CEL expression matching specs labeled with any of the
// known issue labels.
func isKnownIssueTest() string {
	return fmt.Sprintf(`labels.exists(l, l.startsWith(%q) || l.startsWith(%q))`,
		knownIssueLabelPrefix, knownIssueNoSkipLabelPrefix)
}

// skipKnownIssueTests registers a top-level Ginkgo BeforeEach node that skips
// every spec labeled with "known-issue:" (but not the ones labeled with
// "known-issue-no-skip:"). Ginkgo composes BeforeEach nodes: this one is added
// at the top level (nesting level 0), so it runs before the
// BeforeEach/JustBeforeEach nodes declared in the test's Describe/Context
// nodes, and a skipped spec never executes its setup (e.g. PreChecks) or the
// test body itself.
//
// It must be called before the Ginkgo tree is built.
func skipKnownIssueTests() {
	ginkgo.BeforeEach(func() {
		if os.Getenv(runKnownIssuesEnvVar) == "true" {
			return
		}
		issues := []string{}
		for _, label := range ginkgo.CurrentSpecReport().Labels() {
			if strings.HasPrefix(label, knownIssueLabelPrefix) {
				issues = append(issues, knownIssueLink(strings.TrimSpace(strings.TrimPrefix(label, knownIssueLabelPrefix))))
			}
		}
		if len(issues) > 0 {
			ginkgo.Skip("known issues: " + strings.Join(issues, ", "))
		}
	})
}

// annotateKnownIssueTags adds a "known-issue-<KEY>" tag holding the bug URL to
// every spec carrying a known issue label, so the link is visible in any test
// listing (e.g. "machine-config-tests-ext list --suite ..."), including for
// tests labeled "known-issue-no-skip:" which never produce a skip message.
func annotateKnownIssueTags(specs et.ExtensionTestSpecs) {
	specs.Walk(func(spec *et.ExtensionTestSpec) {
		for label := range spec.Labels {
			var text string
			switch {
			case strings.HasPrefix(label, knownIssueLabelPrefix):
				text = strings.TrimPrefix(label, knownIssueLabelPrefix)
			case strings.HasPrefix(label, knownIssueNoSkipLabelPrefix):
				text = strings.TrimPrefix(label, knownIssueNoSkipLabelPrefix)
			default:
				continue
			}
			for _, key := range strings.Fields(text) {
				if !knownIssueKeyRe.MatchString(key) {
					continue
				}
				if spec.Tags == nil {
					spec.Tags = map[string]string{}
				}
				spec.Tags["known-issue-"+key] = knownIssueURLPrefix + key
			}
		}
	})
}

func applyLabelFilters(specs et.ExtensionTestSpecs) {
	// Apply Platform label filters: tests with Platform:platformname only run on that platform
	specs.Walk(func(spec *et.ExtensionTestSpec) {
		for label := range spec.Labels {
			if strings.HasPrefix(label, "Platform:") {
				platformName := strings.TrimPrefix(label, "Platform:")
				spec.Include(et.PlatformEquals(platformName))
			}
		}
	})

	// Apply NoPlatform label filters: tests with NoPlatform:platformname excluded from that platform
	specs.Walk(func(spec *et.ExtensionTestSpec) {
		for label := range spec.Labels {
			if strings.HasPrefix(label, "NoPlatform:") {
				platformName := strings.TrimPrefix(label, "NoPlatform:")
				spec.Exclude(et.PlatformEquals(platformName))
			}
		}
	})
}

func main() {
	// Extension registry
	registry := e.NewRegistry()
	setVersion()

	// You can declare multiple extensions, but most people will probably only need to create one.
	ext := e.NewExtension("openshift", "payload", "machine-config-operator")

	// all test cases
	defaultTimeout := 120 * time.Minute
	ext.AddGlobalSuite(e.Suite{
		Name: "openshift/machine-config-operator/disruptive",
		Parents: []string{
			"openshift/disruptive",
		},
		Qualifiers: []string{
			`name.contains("[Suite:openshift/machine-config-operator/disruptive")`,
		},
		ClusterStability: e.ClusterStabilityDisruptive,
		TestTimeout:      &defaultTimeout,
		Description:      "Suite that daily sends signals to component readiness",
	})

	// This suite will include all tests not included in the previous suite inheriting from openshift/disruptive
	ext.AddGlobalSuite(e.Suite{
		Name: "openshift/machine-config-operator/longduration",
		Qualifiers: []string{
			`name.contains("[Suite:openshift/machine-config-operator/longduration]")`,
		},
		ClusterStability: e.ClusterStabilityDisruptive,
		TestTimeout:      &defaultTimeout,
		Description:      "A long-running, resource-intensive test suite executed on a scheduled basis to provide deep validation beyond the standard executions",
	})

	ext.AddGlobalSuite(e.Suite{
		Name: "openshift/machine-config-operator/parallel",
		Parents: []string{
			"openshift/conformance/parallel",
		},
		Qualifiers: []string{
			`name.contains("[Suite:openshift/machine-config-operator/parallel]")`,
		},
		ClusterStability: e.ClusterStabilityStable,
		TestTimeout:      &defaultTimeout,
		Description:      "Non-disruptive suite that runs as part of the parallel conformance suite",
	})

	ext.AddGlobalSuite(e.Suite{
		Name: "openshift/machine-config-operator/upgrade",
		Qualifiers: []string{
			`name.contains("[Suite:openshift/machine-config-operator/upgrade]")`,
		},
		ClusterStability: e.ClusterStabilityDisruptive,
		TestTimeout:      &defaultTimeout,
		Description:      "MCO tests explicitly selected before and after a cluster upgrade",
	})

	// Tests labeled with any known issue label are also grouped in this suite,
	// so they can be seen in one place. Tests labeled "known-issue:" are
	// reported as skipped (unless MCO_RUN_KNOWN_ISSUES=true); tests labeled
	// "known-issue-no-skip:" run normally. The suite has no Parents so it is
	// not part of any gating suite. It is marked Disruptive because it can hold
	// tests of any kind, including disruptive ones.
	ext.AddGlobalSuite(e.Suite{
		Name: "openshift/machine-config-operator/known-issues",
		Qualifiers: []string{
			isKnownIssueTest(),
		},
		ClusterStability: e.ClusterStabilityDisruptive,
		TestTimeout:      &defaultTimeout,
		Description:      "Tests tracking known issues: those labeled known-issue: are skipped until their bug is fixed, those labeled known-issue-no-skip: still run",
	})

	ext.AddSuite(e.Suite{
		Name: "openshift/machine-config-operator/integration",
		Qualifiers: []string{
			`name.contains("[Suite:openshift/machine-config-operator/integration]")`,
		},
		ClusterStability: e.ClusterStabilityStable,
		TestTimeout:      &defaultTimeout,
		Description:      "IT testing suite of the MCO operator",
	})

	// Register the BeforeEach node that skips known issue tests. This must run
	// before the Ginkgo tree is built below.
	skipKnownIssueTests()

	// If using Ginkgo, build test specs automatically.
	// We pass a custom SelectFunction instead of relying on the default
	// ModuleTestsOnly because the top-level BeforeEach registered by
	// skipKnownIssueTests injects main.go as a code location into every
	// spec, which makes ModuleTestsOnly admit vendored upstream specs.
	specs, err := g.BuildExtensionTestSpecsFromOpenShiftGinkgoSuite(moduleTestsOnlyIgnoringMain())
	if err != nil {
		panic(fmt.Sprintf("couldn't build extension test specs from ginkgo: %+v", err.Error()))
	}

	// Exclude tests with "Exclude:REASON" labels
	specs = specs.MustFilter([]string{
		`!labels.exists(l, l.startsWith("Exclude:"))`,
	})

	// Configure environment flags filters
	applyLabelFilters(specs)

	// Expose the bug URL of known issue tests in the test listings
	annotateKnownIssueTags(specs)

	ext.AddSpecs(specs)
	registry.Register(ext)

	root := &cobra.Command{
		Long: "MCO Extended Test Suite (OTE Based)",
	}

	exutil.InitStandardFlags()

	// Integration tests provision their own cluster, so only the other specs
	// need the cluster-dependent initialization.
	clusterDependentSpecs := specs.Select(func(spec *et.ExtensionTestSpec) bool {
		return !strings.Contains(spec.Name, "[Suite:openshift/machine-config-operator/integration]")
	})
	clusterDependentSpecs.AddBeforeAll(func() {
		// Register a gomega custom formatter that sanitizes URL credentials
		// (e.g. proxy usernames and passwords) and PEM blocks (certificates,
		// private keys) in all gomega failure messages, so that they are never
		// leaked into the test logs.
		format.RegisterCustomFormatter(exutil.SanitizeGomegaValue)

		if err := exutil.InitTest(false); err != nil {
			panic(err)
		}
		e2e.AfterReadingAllFlags(exutil.TestContext)
		e2e.TestContext.DumpLogsOnFailure = true
		exutil.TestContext.DumpLogsOnFailure = true
	})

	root.AddCommand(
		cmd.DefaultExtensionCommands(registry)...,
	)

	if err := func() error {
		return root.Execute()
	}(); err != nil {
		os.Exit(1)
	}
}

// moduleTestsOnlyIgnoringMain replicates the OTE ModuleTestsOnly filter but
// ignores code locations pointing at this binary's main.go. A top-level
// ginkgo.BeforeEach (such as skipKnownIssueTests) injects main.go into every
// spec's code locations; without this exclusion the filter would admit vendored
// upstream specs that have no other local code location.
func moduleTestsOnlyIgnoringMain() et.SelectFunction {
	return func(spec *et.ExtensionTestSpec) bool {
		for _, cl := range spec.CodeLocations {
			if !strings.Contains(cl, "/") {
				continue
			}
			if strings.Contains(cl, "/vendor/") || strings.HasPrefix(cl, "k8s.io/kubernetes") {
				continue
			}
			if strings.Contains(cl, "/cmd/machine-config-tests-ext/main.go") {
				continue
			}
			return true
		}
		return false
	}
}

func setVersion() {
	v.CommitFromGit = version.Hash
	v.BuildDate = version.Date
	const dirtyTreeState = "dirty"
	if !strings.Contains(strings.ToLower(version.Raw), dirtyTreeState) {
		v.GitTreeState = "clean"
	} else {
		v.GitTreeState = dirtyTreeState
	}
}
