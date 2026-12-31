package template

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// These tests execute the rendered /opt/libexec/openshift-azure-routes.sh
// against stubbed nft, crictl, ip and hostname binaries. The unit tests in
// cloud_routes_test.go prove the right script reaches the node; these prove the
// script behaves, in particular that it is idempotent and quiet when nothing
// changes. Both matter because openshift-azure-routes.timer now runs it every
// 30 seconds for the first 15 minutes after boot (OCPBUGS-61487), where it used
// to run only when apiserver-watcher touched a VIP file.
const (
	azureRoutesTestVIPv4 = "10.0.0.100"
	azureRoutesTestVIPv6 = "fd00::100"
	azureRoutesTestMp0v4 = "10.130.0.2"
	azureRoutesTestMp0v6 = "fd01:0:0:1::2"
	azureRoutesTestHost  = "test-master-0"

	// The script hardcodes the directory it reads VIP state from. Rather than
	// making the shipped script configurable just for the tests, rewrite the
	// assignment, the way TestDynamicSystemReservedGOMAXPROCS rewrites the path
	// in dynamic-system-reserved-calc.sh.
	azureRoutesRunDirLiteral = `RUN_DIR="/run/cloud-routes"`
)

// crictlStub records every invocation and keeps a small model of the OVN
// logical router policies, so that a later run sees the routes an earlier run
// added. Without that state, every run looks like the first one and an
// idempotency test would pass vacuously.
const crictlStub = `#!/bin/bash
set -u

state="@STATE@"
policies="${state}/policies"
touch "${policies}"
printf '%s\n' "$*" >> "${state}/crictl.log"

case "${1}" in
ps)
    echo "CONTAINER IMAGE CREATED STATE NAME"
    echo "ovnkube-container image 1-hour-ago Running ovnkube-controller"
    ;;
exec)
    # crictl exec -i <container> ovn-nbctl <subcommand> [args...]
    shift 3
    if [ "${1}" != "ovn-nbctl" ]; then
        echo "stub: unexpected command: $*" >&2
        exit 1
    fi
    shift
    subcommand="${1}"
    shift
    case "${subcommand}" in
    lr-policy-list)
        cat "${policies}"
        ;;
    lr-policy-add)
        # <router> <priority> <match> reroute <nexthop>, printed in the column
        # layout ovn-nbctl uses, because the script reads the VIP out of $8.
        printf '      %s %s reroute %s\n' "${2}" "${3}" "${5}" >> "${policies}"
        ;;
    lr-policy-del)
        # <router> <priority> [<match>]
        if [ "$#" -ge 3 ]; then
            grep -v -F -- "${3}" "${policies}" > "${policies}.tmp" || true
        else
            grep -v -F -- " ${2} " "${policies}" > "${policies}.tmp" || true
        fi
        mv "${policies}.tmp" "${policies}"
        ;;
    *)
        echo "stub: unexpected ovn-nbctl subcommand: ${subcommand}" >&2
        exit 1
        ;;
    esac
    ;;
*)
    echo "stub: unexpected crictl invocation: $*" >&2
    exit 1
    ;;
esac
`

// nftStub captures the ruleset the script pipes in, so that the tests can
// assert on the VIP redirect rules without a writable nftables.
const nftStub = `#!/bin/bash
set -u

state="@STATE@"
printf '%s\n' "$*" >> "${state}/nft.log"
if [ "${1:-}" = "-f" ]; then
    cat >> "${state}/nft.input"
fi
`

// ipStub answers the one query the script makes: the addresses of ovn-k8s-mp0,
// which become the reroute next hops.
const ipStub = `#!/bin/bash
echo "ovn-k8s-mp0 UP @MP0V4@/23 @MP0V6@/64"
`

const hostnameStub = `#!/bin/bash
echo "@HOST@"
`

// azureRoutesScript is a rendered openshift-azure-routes.sh set up to run
// against stubs in a temporary directory.
type azureRoutesScript struct {
	path   string
	runDir string
	state  string
	binDir string
}

// newAzureRoutesScript renders the script, points it at a temporary VIP state
// directory and installs the stub binaries it shells out to.
func newAzureRoutesScript(t *testing.T) azureRoutesScript {
	t.Helper()

	script := renderPlatform(t, "azure").requireFileContents(t, masterRole, azureRoutesScriptPath)
	require.Contains(t, script, azureRoutesRunDirLiteral,
		"the script no longer sets RUN_DIR the way these tests rewrite it")

	root := t.TempDir()
	s := azureRoutesScript{
		path:   filepath.Join(root, "openshift-azure-routes.sh"),
		runDir: filepath.Join(root, "cloud-routes"),
		state:  filepath.Join(root, "state"),
		binDir: filepath.Join(root, "bin"),
	}
	for _, dir := range []string{s.runDir, s.state, s.binDir} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}

	writeExecutable(t, s.path,
		strings.Replace(script, azureRoutesRunDirLiteral, `RUN_DIR="`+s.runDir+`"`, 1))

	stubs := map[string]string{
		"crictl":   strings.ReplaceAll(crictlStub, "@STATE@", s.state),
		"nft":      strings.ReplaceAll(nftStub, "@STATE@", s.state),
		"hostname": strings.ReplaceAll(hostnameStub, "@HOST@", azureRoutesTestHost),
	}
	ip := strings.ReplaceAll(ipStub, "@MP0V4@", azureRoutesTestMp0v4)
	stubs["ip"] = strings.ReplaceAll(ip, "@MP0V6@", azureRoutesTestMp0v6)

	for name, contents := range stubs {
		writeExecutable(t, filepath.Join(s.binDir, name), contents)
	}

	return s
}

// run executes the script and returns everything it wrote to stdout and stderr.
func (s azureRoutesScript) run(t *testing.T, args ...string) string {
	t.Helper()

	cmd := exec.Command("bash", append([]string{s.path}, args...)...)
	// The stubs must shadow any real nft/crictl/ip on the host: without this
	// the script would reach the machine the test runs on.
	cmd.Env = append(os.Environ(), "PATH="+s.binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "running the script: %s", output)
	return string(output)
}

// writeVIPFile writes one of the .up/.down files apiserver-watcher maintains.
func (s azureRoutesScript) writeVIPFile(t *testing.T, name string) {
	t.Helper()
	writeTestFile(t, filepath.Join(s.runDir, name), "", 0o644)
}

// crictlCalls counts the recorded crictl invocations containing substr.
func (s azureRoutesScript) crictlCalls(t *testing.T, substr string) int {
	t.Helper()

	path := filepath.Join(s.state, "crictl.log")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return 0
	}

	count := 0
	for _, line := range strings.Split(readTestFile(t, path), "\n") {
		if strings.Contains(line, substr) {
			count++
		}
	}
	return count
}

// policies returns the OVN logical router policies the stub currently holds.
func (s azureRoutesScript) policies(t *testing.T) []string {
	t.Helper()

	path := filepath.Join(s.state, "policies")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	contents := strings.TrimSpace(readTestFile(t, path))
	if contents == "" {
		return nil
	}
	return strings.Split(contents, "\n")
}

// nftRuleset returns everything the script has piped into nft, across every
// run so far.
func (s azureRoutesScript) nftRuleset(t *testing.T) string {
	t.Helper()
	return readTestFile(t, filepath.Join(s.state, "nft.input"))
}

// lastVIPRules returns just the redirect rules the most recent run synced:
// everything written after its final flush of the VIP chain. The nft input
// accumulates across runs, so tests that run the script more than once have to
// look at the last batch rather than the whole file.
func (s azureRoutesScript) lastVIPRules(t *testing.T) string {
	t.Helper()

	const flush = "flush chain inet azure-vips redirect-vips"
	ruleset := s.nftRuleset(t)
	idx := strings.LastIndex(ruleset, flush)
	require.GreaterOrEqual(t, idx, 0, "the script never flushed the VIP chain")
	return strings.TrimSpace(ruleset[idx+len(flush):])
}

// TestAzureRoutesScriptAddsRouteForUpVIP covers the main path: an upfile means
// the VIP is redirected in nftables and rerouted in OVN.
func TestAzureRoutesScriptAddsRouteForUpVIP(t *testing.T) {
	s := newAzureRoutesScript(t)
	s.writeVIPFile(t, azureRoutesTestVIPv4+".up")

	output := s.run(t, "start")

	require.Contains(t, output,
		"adding route: ovn-nbctl lr-policy-add ovn_cluster_router 1010 inport == rtos-"+
			azureRoutesTestHost+" && ip4.dst == "+azureRoutesTestVIPv4+" reroute "+azureRoutesTestMp0v4)

	require.Contains(t, s.nftRuleset(t), "add table inet azure-vips")
	require.Contains(t, s.lastVIPRules(t), "ip daddr { "+azureRoutesTestVIPv4+",")

	require.Equal(t, 1, s.crictlCalls(t, "lr-policy-add"))
	require.Len(t, s.policies(t), 1)
}

// TestAzureRoutesScriptIsIdempotent is the property the timer depends on. The
// service is now triggered roughly 30 times in the boot window, so a run that
// re-adds or re-deletes an already correct route would churn OVN and flood the
// journal for 15 minutes after every boot.
func TestAzureRoutesScriptIsIdempotent(t *testing.T) {
	s := newAzureRoutesScript(t)
	s.writeVIPFile(t, azureRoutesTestVIPv4+".up")

	s.run(t, "start")
	require.Equal(t, 1, s.crictlCalls(t, "lr-policy-add"), "the first run must add the route")

	for i := 2; i <= 4; i++ {
		s.run(t, "start")
		require.Equal(t, 1, s.crictlCalls(t, "lr-policy-add"),
			"run %d re-added a route that was already present", i)
		require.Equal(t, 0, s.crictlCalls(t, "lr-policy-del"),
			"run %d removed a route that is still wanted", i)
		require.Len(t, s.policies(t), 1, "run %d changed the OVN policies", i)
	}
}

// TestAzureRoutesScriptIsQuietWhenNothingChanges guards the logging reduction
// that went in with the timer. systemd already logs a start/stop pair per
// invocation; if the script also logged on every run, 30 invocations per boot
// window would bury the journal. This is the regression that put the pull
// request on hold once already.
func TestAzureRoutesScriptIsQuietWhenNothingChanges(t *testing.T) {
	s := newAzureRoutesScript(t)
	s.writeVIPFile(t, azureRoutesTestVIPv4+".up")

	require.NotEmpty(t, s.run(t, "start"), "the run that adds a route must say so")
	require.Empty(t, s.run(t, "start"), "a run that changes nothing must not log anything")
}

// TestAzureRoutesScriptTreatsVIPWithDownfileAsDown covers the precedence rule
// between the two files apiserver-watcher writes.
func TestAzureRoutesScriptTreatsVIPWithDownfileAsDown(t *testing.T) {
	s := newAzureRoutesScript(t)
	s.writeVIPFile(t, azureRoutesTestVIPv4+".up")
	s.writeVIPFile(t, azureRoutesTestVIPv4+".down")

	output := s.run(t, "start")

	require.Contains(t, output, azureRoutesTestVIPv4+" has upfile and downfile, marking as down")
	require.Equal(t, 0, s.crictlCalls(t, "lr-policy-add"), "a VIP that is down must not be rerouted")
	require.Empty(t, s.lastVIPRules(t), "a VIP that is down must not be redirected in nftables")
}

// TestAzureRoutesScriptRemovesStaleRoute covers reconciliation in the other
// direction: once the upfile is gone the OVN policy has to go with it. This is
// the path the timer exists to re-run after a missed file event.
func TestAzureRoutesScriptRemovesStaleRoute(t *testing.T) {
	s := newAzureRoutesScript(t)
	s.writeVIPFile(t, azureRoutesTestVIPv4+".up")

	s.run(t, "start")
	require.Len(t, s.policies(t), 1)

	require.NoError(t, os.Remove(filepath.Join(s.runDir, azureRoutesTestVIPv4+".up")))

	output := s.run(t, "start")

	require.Contains(t, output, "removing stale route: ovn-nbctl lr-policy-del ovn_cluster_router 1010 inport == rtos-"+
		azureRoutesTestHost+" && ip4.dst == "+azureRoutesTestVIPv4)
	require.Equal(t, 1, s.crictlCalls(t, "lr-policy-del"))
	require.Empty(t, s.policies(t))
	require.Empty(t, s.lastVIPRules(t), "the stale VIP is still redirected in nftables")
}

// TestAzureRoutesScriptAddsIPv6Route covers the v6 branch, which the script
// selects purely by looking for a colon in the VIP file name.
func TestAzureRoutesScriptAddsIPv6Route(t *testing.T) {
	if _, err := os.Stat("/proc/net/if_inet6"); err != nil {
		t.Skip("the script only reconciles IPv6 routes when /proc/net/if_inet6 exists")
	}

	s := newAzureRoutesScript(t)
	s.writeVIPFile(t, azureRoutesTestVIPv6+".up")

	output := s.run(t, "start")

	require.Contains(t, output, "ip6.dst == "+azureRoutesTestVIPv6+" reroute "+azureRoutesTestMp0v6)
	require.Contains(t, s.lastVIPRules(t), "ip6 daddr { "+azureRoutesTestVIPv6+",")
	require.Equal(t, 1, s.crictlCalls(t, "lr-policy-add"))
	require.Len(t, s.policies(t), 1)
}
