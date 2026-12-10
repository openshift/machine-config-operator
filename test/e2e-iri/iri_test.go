//go:build !iri_delete

package e2e_iri_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"

	configv1 "github.com/openshift/api/config/v1"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	iripkg "github.com/openshift/machine-config-operator/pkg/controller/internalreleaseimage"
	"github.com/openshift/machine-config-operator/pkg/daemon/constants"
	"github.com/openshift/machine-config-operator/test/framework"
	"github.com/openshift/machine-config-operator/test/helpers"
)

const iriRootCAPath = "/rootfs" + constants.IRIRootCAPath

// curl timeouts for on-node registry probes. Without these curl can hang on a
// wedged or mid-rollout registry for far longer than the poll interval, so a
// polling caller would keep waiting well past its own context deadline.
const (
	curlConnectTimeout = "5"
	curlMaxTime        = "30"
)

func TestIRIResource_Available(t *testing.T) {
	skipIfNoBaremetal(t)

	cs := framework.NewClientSet("")
	ctx := context.Background()

	// Check that the initial InternalReleaseImage resource has been installed.
	_, err := cs.MachineconfigurationV1Interface.InternalReleaseImages().Get(ctx, "cluster", v1.GetOptions{})
	require.NoError(t, err)

	// Verify that the expected MachineConfigs have been created.
	_, err = cs.MachineConfigs().Get(ctx, "02-master-internalreleaseimage", v1.GetOptions{})
	require.NoError(t, err)
	_, err = cs.MachineConfigs().Get(ctx, "02-worker-internalreleaseimage", v1.GetOptions{})
	require.NoError(t, err)
}

func TestMachineConfigNodesStatus(t *testing.T) {
	skipIfNoBaremetal(t)

	cs := framework.NewClientSet("")
	ctx := context.Background()

	cv, err := cs.ClusterVersions().Get(ctx, "version", v1.GetOptions{})
	require.NoError(t, err)

	mcnList, err := cs.MachineConfigNodes().List(ctx, v1.ListOptions{})
	require.NoError(t, err)

	for _, mcn := range mcnList.Items {
		requireCondition(t, mcn.Status.Conditions, string(mcfgv1.MachineConfigNodeInternalReleaseImageDegraded), v1.ConditionFalse)

		require.Len(t, mcn.Status.InternalReleaseImage.Releases, 1)
		r := mcn.Status.InternalReleaseImage.Releases[0]

		expectedVersion := "ocp-release-bundle-" + cv.Status.Desired.Version
		// MCN IRI Name field max len is 64 chars
		if len(expectedVersion) > 64 {
			expectedVersion = expectedVersion[:64]
		}
		require.Equal(t, expectedVersion, r.Name)
		require.NotEmpty(t, r.Image, "OCP release pullspec cannot be empty")

		requireCondition(t, r.Conditions, string(mcfgv1.InternalReleaseImageConditionTypeAvailable), v1.ConditionTrue)
		requireCondition(t, r.Conditions, string(mcfgv1.InternalReleaseImageConditionTypeDegraded), v1.ConditionFalse)
	}
}

func TestInternalReleaseImageAggregatedStatusHappyPath(t *testing.T) {
	skipIfNoBaremetal(t)

	cs := framework.NewClientSet("")
	ctx := context.Background()

	iri, err := cs.MachineconfigurationV1Interface.InternalReleaseImages().Get(ctx, "cluster", v1.GetOptions{})
	require.NoError(t, err)

	require.NotEmpty(t, iri.Status.Releases, "Cluster-level IRI should have aggregated releases")
	baseDomain := getBaseDomain(t, cs)

	// Verify each release in the aggregated status
	for _, release := range iri.Status.Releases {
		// Release should use api-int URL format, not localhost
		require.Contains(t, release.Image, "api-int."+baseDomain, "Aggregated release should use api-int URL")
		require.NotContains(t, release.Image, "localhost", "Aggregated release should not use localhost")

		require.NotEmpty(t, release.Conditions, "Release should have conditions")
	}

	requireCondition(t, iri.Status.Conditions, string(mcfgv1.InternalReleaseImageStatusConditionTypeDegraded), v1.ConditionFalse)

	// The reason should be AllReleasesAvailable in a healthy cluster
	for _, cond := range iri.Status.Conditions {
		if cond.Type == string(mcfgv1.InternalReleaseImageStatusConditionTypeDegraded) {
			require.Equal(t, "AllReleasesAvailable", cond.Reason, "In a healthy cluster, reason should be AllReleasesAvailable")
		}
	}

	require.Len(t, iri.Status.Releases, len(iri.Spec.Releases), "Status releases should match spec releases count")
	for i, specRelease := range iri.Spec.Releases {
		require.Equal(t, specRelease.Name, iri.Status.Releases[i].Name, "Release names should match between spec and status")
	}
}

func TestInternalReleaseImageAggregatesFromMCNs(t *testing.T) {
	skipIfNoBaremetal(t)

	cs := framework.NewClientSet("")
	ctx := context.Background()

	// Get the cluster-level IRI
	iri, err := cs.MachineconfigurationV1Interface.InternalReleaseImages().Get(ctx, "cluster", v1.GetOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, iri.Status.Releases, "Cluster IRI should have releases")

	// Get all MachineConfigNodes
	mcnList, err := cs.MachineConfigNodes().List(ctx, v1.ListOptions{})
	require.NoError(t, err)

	// Filter to control plane nodes (IRI only runs on control plane)
	masterNodes, err := cs.CoreV1Interface.Nodes().List(ctx, v1.ListOptions{
		LabelSelector: "node-role.kubernetes.io/master=",
	})
	require.NoError(t, err)
	require.NotEmpty(t, masterNodes.Items, "Should have control plane nodes")

	controlPlaneMCNs := 0
	for _, mcn := range mcnList.Items {
		// Check if this MCN corresponds to a control plane node
		isMaster := false
		for _, node := range masterNodes.Items {
			if node.Name == mcn.Name {
				isMaster = true
				break
			}
		}

		if !isMaster {
			continue
		}

		controlPlaneMCNs++

		// Verify each control plane MCN has IRI status
		require.NotEmpty(t, mcn.Status.InternalReleaseImage.Releases,
			"Control plane MCN %s should have IRI releases", mcn.Name)

		// Verify MCN releases match the cluster IRI spec
		require.Len(t, mcn.Status.InternalReleaseImage.Releases, len(iri.Spec.Releases),
			"MCN %s should have same number of releases as IRI spec", mcn.Name)

		// Verify MCN has the InternalReleaseImageDegraded condition
		hasIRIDegradedCondition := false
		for _, cond := range mcn.Status.Conditions {
			if cond.Type == string(mcfgv1.MachineConfigNodeInternalReleaseImageDegraded) {
				hasIRIDegradedCondition = true
				// In a healthy cluster, this should be False
				require.Equal(t, v1.ConditionFalse, cond.Status,
					"MCN %s should not be degraded in healthy cluster", mcn.Name)
				break
			}
		}
		require.True(t, hasIRIDegradedCondition,
			"MCN %s should have InternalReleaseImageDegraded condition", mcn.Name)
	}

	require.Greater(t, controlPlaneMCNs, 0, "Should have at least one control plane MCN")

	// Verify cluster IRI aggregates release names from MCNs
	for _, specRelease := range iri.Spec.Releases {
		found := false
		for _, statusRelease := range iri.Status.Releases {
			if statusRelease.Name == specRelease.Name {
				found = true
				break
			}
		}
		require.True(t, found, "Cluster IRI should aggregate release %s from MCNs", specRelease.Name)
	}
}

func TestInternalReleaseImageStatusConditions(t *testing.T) {
	skipIfNoBaremetal(t)

	cs := framework.NewClientSet("")
	ctx := context.Background()

	iri, err := cs.MachineconfigurationV1Interface.InternalReleaseImages().Get(ctx, "cluster", v1.GetOptions{})
	require.NoError(t, err)

	// Verify cluster-level IRI has Degraded condition
	require.NotEmpty(t, iri.Status.Conditions, "IRI should have status conditions")

	foundDegraded := false
	for _, cond := range iri.Status.Conditions {
		if cond.Type == string(mcfgv1.InternalReleaseImageStatusConditionTypeDegraded) {
			foundDegraded = true

			// Verify condition has reason and message
			require.NotEmpty(t, cond.Reason, "Degraded condition should have a reason")
			require.NotEmpty(t, cond.Message, "Degraded condition should have a message")

			// Verify LastTransitionTime is set
			require.False(t, cond.LastTransitionTime.IsZero(),
				"Degraded condition should have LastTransitionTime set")

			// In a healthy cluster, should be False with AllReleasesAvailable
			require.Equal(t, v1.ConditionFalse, cond.Status,
				"Degraded condition should be False in healthy cluster")
			require.Equal(t, "AllReleasesAvailable", cond.Reason,
				"Degraded condition reason should be AllReleasesAvailable in healthy cluster")
		}
	}
	require.True(t, foundDegraded, "IRI should have Degraded condition")

	// Verify each release has proper conditions
	require.NotEmpty(t, iri.Status.Releases, "IRI should have releases")
	for _, release := range iri.Status.Releases {
		require.NotEmpty(t, release.Conditions, "Release %s should have conditions", release.Name)

		// Check for Available condition
		foundAvailable := false
		foundReleaseDegraded := false

		for _, cond := range release.Conditions {
			require.NotEmpty(t, cond.Reason, "Condition in release %s should have a reason", release.Name)
			require.NotEmpty(t, cond.Message, "Condition in release %s should have a message", release.Name)
			require.False(t, cond.LastTransitionTime.IsZero(),
				"Condition in release %s should have LastTransitionTime", release.Name)

			switch cond.Type {
			case string(mcfgv1.InternalReleaseImageConditionTypeAvailable):
				foundAvailable = true
				// In healthy cluster, Available should be True
				require.Equal(t, v1.ConditionTrue, cond.Status,
					"Available condition should be True for release %s in healthy cluster", release.Name)
			case string(mcfgv1.InternalReleaseImageConditionTypeDegraded):
				foundReleaseDegraded = true
				// In healthy cluster, Degraded should be False
				require.Equal(t, v1.ConditionFalse, cond.Status,
					"Degraded condition should be False for release %s in healthy cluster", release.Name)
			}
		}

		require.True(t, foundAvailable, "Release %s should have Available condition", release.Name)
		require.True(t, foundReleaseDegraded, "Release %s should have Degraded condition", release.Name)
	}
}

func requireCondition(t *testing.T, conditions []v1.Condition, condType string, condStatus v1.ConditionStatus) {
	t.Helper()
	for _, c := range conditions {
		if c.Type == condType && c.Status == condStatus {
			return
		}
	}
	t.Fatalf("expected condition %q with status %q not found", condType, condStatus)
}

func TestIRIController_VerifyIRIRegistryOnAllTheMasterNodes_NoCert(t *testing.T) {
	skipIfOpenShiftCI(t)
	skipIfNoBaremetal(t)

	cs := framework.NewClientSet("")
	authSecret, err := cs.Secrets(ctrlcommon.MCONamespace).Get(context.TODO(), ctrlcommon.InternalReleaseImageAuthSecretName, v1.GetOptions{})
	require.NoError(t, err)
	password := string(authSecret.Data["password"])
	require.NotEmpty(t, password)

	masterNodes, err := cs.CoreV1Interface.Nodes().List(context.TODO(), v1.ListOptions{LabelSelector: "node-role.kubernetes.io/master="})
	require.NoError(t, err)

	// For every control plane node, ping the IRI registry at port 22625,
	// using directly the node IP.
	for _, node := range masterNodes.Items {
		nodeAddr := ""
		for _, addr := range node.Status.Addresses {
			if addr.Type == corev1.NodeInternalIP {
				nodeAddr = addr.Address
				break
			}
		}
		require.NotEmpty(t, nodeAddr)

		client := &http.Client{
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			},
			Timeout: 30 * time.Second,
		}
		pingIRIRegistry(t, client, nodeAddr, ctrlcommon.IRIRegistryUsername, password)
	}
}

func TestIRIController_VerifyIRIRegistryOnApiInt_WithCert(t *testing.T) {
	skipIfOpenShiftCI(t)
	skipIfNoBaremetal(t)

	cs := framework.NewClientSet("")
	ctx := context.Background()

	// Retrieve the root CA (same of MCS).
	cm, err := cs.ConfigMaps("openshift-machine-config-operator").Get(ctx, "machine-config-server-ca", v1.GetOptions{})
	require.NoError(t, err)
	rootCA := []byte(cm.Data["ca-bundle.crt"])
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(rootCA))

	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs: roots,
			},
		},
		Timeout: 30 * time.Second,
	}

	// The api-int DNS entry may be not resolvable in the current environment.
	// Let's fetch directly the related IP address.
	infra, err := cs.Infrastructures().Get(ctx, "cluster", v1.GetOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, infra.Status.PlatformStatus.BareMetal.APIServerInternalIPs)

	authSecret, err := cs.Secrets(ctrlcommon.MCONamespace).Get(ctx, ctrlcommon.InternalReleaseImageAuthSecretName, v1.GetOptions{})
	require.NoError(t, err)
	password := string(authSecret.Data["password"])
	require.NotEmpty(t, password)

	pingIRIRegistry(t, client, infra.Status.PlatformStatus.BareMetal.APIServerInternalIPs[0], ctrlcommon.IRIRegistryUsername, password)
}

func pingIRIRegistry(t *testing.T, client *http.Client, ipAddr, username, password string) {
	iriRegistryUrl := fmt.Sprintf("https://%s:%d/v2/", ipAddr, ctrlcommon.IRIRegistryPort)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, iriRegistryUrl, nil)
	require.NoError(t, err)
	req.SetBasicAuth(username, password)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)
	apiVersion := resp.Header.Get("Docker-Distribution-Api-Version")
	require.Equal(t, "registry/2.0", apiVersion)
}

// getBaseDomain retrieves the cluster's base domain from the ControllerConfig.
func getBaseDomain(t *testing.T, cs *framework.ClientSet) string {
	t.Helper()
	cconfig, err := cs.ControllerConfigs().Get(context.Background(), ctrlcommon.ControllerConfigName, v1.GetOptions{})
	require.NoError(t, err)
	require.NotNil(t, cconfig.Spec.DNS)
	require.NotEmpty(t, cconfig.Spec.DNS.Spec.BaseDomain)
	return cconfig.Spec.DNS.Spec.BaseDomain
}

// curlIRIRegistry runs curl against the IRI registry /v2/ endpoint via the MCD
// pod on the given master node. The MCD pod runs on the host network and can
// reach api-int:22625, making this approach work in CI where the port is not
// reachable from the test runner.
//
// A non-empty password is sent to curl as a config file on stdin rather than as
// an `-u` or `-H` argument, because argv ends up in the kube-apiserver audit
// log that CI archives -- see helpers.ExecCmdOnNodeWithStdinAndErrorContext.
// Returns the HTTP status code string (e.g. "200", "401") and any exec error.
func curlIRIRegistry(ctx context.Context, cs *framework.ClientSet, node corev1.Node, baseDomain, password string) (string, error) {
	url := fmt.Sprintf("https://api-int.%s:%d/v2/", baseDomain, ctrlcommon.IRIRegistryPort)
	args := []string{"curl", "-s", "--cacert", iriRootCAPath, "-o", "/dev/null", "-w", "%{http_code}"}

	stdin := ""
	if password != "" {
		stdin = helpers.CurlConfigUser(ctrlcommon.IRIRegistryUsername, password)
		args = append(args, "--config", "-")
	}

	args = append(args, url)
	out, err := helpers.ExecCmdOnNodeWithStdinAndErrorContext(ctx, cs, node, stdin, args...)
	return strings.TrimSpace(out), err
}

func TestIRIAuth_UnauthenticatedRequestReturns401(t *testing.T) {
	cs := framework.NewClientSet("")
	ctx := context.Background()

	_, err := cs.Secrets(ctrlcommon.MCONamespace).Get(ctx, ctrlcommon.InternalReleaseImageAuthSecretName, v1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		t.Skip("IRI auth secret not found, authentication is not enabled")
	}
	require.NoError(t, err)

	baseDomain := getBaseDomain(t, cs)
	node := helpers.GetRandomNode(t, cs, "master")

	statusCode, err := curlIRIRegistry(ctx, cs, node, baseDomain, "")
	require.NoError(t, err)
	require.Equal(t, "401", statusCode, "unauthenticated request should return 401")
}

func TestIRIAuth_AuthenticatedRequestSucceeds(t *testing.T) {
	cs := framework.NewClientSet("")
	ctx := context.Background()

	authSecret, err := cs.Secrets(ctrlcommon.MCONamespace).Get(ctx, ctrlcommon.InternalReleaseImageAuthSecretName, v1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		t.Skip("IRI auth secret not found, authentication is not enabled")
	}
	require.NoError(t, err)

	password := string(authSecret.Data["password"])
	require.NotEmpty(t, password)

	baseDomain := getBaseDomain(t, cs)
	node := helpers.GetRandomNode(t, cs, "master")

	statusCode, err := curlIRIRegistry(ctx, cs, node, baseDomain, password)
	require.NoError(t, err)
	require.Equal(t, "200", statusCode, "authenticated request should succeed")
}

// TestIRIController_VerifyTLSProfileEnforced verifies that changing the cluster's
// APIServer TLS profile actually changes what the IRI registry will negotiate.
//
// The test deliberately changes the profile rather than reading whichever one the
// cluster happens to have. A cluster on the default Intermediate profile resolves to
// tls1.2, which is also the registry's own built-in default, so a test that only
// observes the default passes identically with this feature reverted.
//
// It asserts TLS 1.2 before the change and TLS 1.3 after it. Both are versions the
// RHCOS system crypto policy allows the client to offer, so a handshake failure is
// attributable to the registry rejecting the version rather than to curl declining to
// offer it -- which would not be true of a TLS 1.0 or 1.1 probe.
//
// Uses ExecCmdOnNode to run curl on the node directly, since port 22625 is not
// accessible from the CI test runner.
func TestIRIController_VerifyTLSProfileEnforced(t *testing.T) {
	skipIfNoBaremetal(t)

	cs := framework.NewClientSet("")
	ctx := context.Background()

	// Fetch authentication credentials for the IRI registry.
	authSecret, err := cs.Secrets(ctrlcommon.MCONamespace).Get(ctx, ctrlcommon.InternalReleaseImageAuthSecretName, v1.GetOptions{})
	require.NoError(t, err)
	password := string(authSecret.Data["password"])
	require.NotEmpty(t, password)

	// Find a master node to exec commands on.
	masterNodes, err := cs.CoreV1Interface.Nodes().List(ctx, v1.ListOptions{LabelSelector: "node-role.kubernetes.io/master="})
	require.NoError(t, err)
	require.NotEmpty(t, masterNodes.Items)
	node := masterNodes.Items[0]

	apiServerCfg, err := cs.ConfigV1Interface.APIServers().Get(ctx, ctrlcommon.APIServerInstanceName, v1.GetOptions{})
	require.NoError(t, err)
	originalProfile := apiServerCfg.Spec.TLSSecurityProfile

	// Registered before the first change so the cluster is restored even if a wait
	// below times out partway through a control plane roll.
	t.Cleanup(func() { setIRITLSProfile(t, cs, node, password, originalProfile) })

	// Normalize to Intermediate rather than assuming the cluster starts on the default
	// profile: a cluster that already sets Modern would otherwise fail the TLS 1.2
	// baseline for a reason that has nothing to do with the registry. On the usual
	// unset-profile cluster this resolves to what is already rendered, so the IRI
	// controller produces an identical MachineConfig and nothing rolls.
	//
	// The matching sub-struct has to be set alongside Type: the APIServer CRD rejects
	// a profile that names a type without it.
	setIRITLSProfile(t, cs, node, password, &configv1.TLSSecurityProfile{
		Type:         configv1.TLSProfileIntermediateType,
		Intermediate: &configv1.IntermediateTLSProfile{},
	})

	// Baseline: Intermediate resolves to tls1.2, and the client is able to negotiate
	// it. Without this the post-change assertion cannot distinguish "the registry now
	// refuses TLS 1.2" from "this client never offered TLS 1.2".
	t.Run("TLS 1.2 is accepted before the profile changes", func(t *testing.T) {
		require.True(t, iriRegistryAcceptsTLS(t, cs, node, password, "1.2"))
	})

	setIRITLSProfile(t, cs, node, password, &configv1.TLSSecurityProfile{
		Type:   configv1.TLSProfileModernType,
		Modern: &configv1.ModernTLSProfile{},
	})

	t.Run("TLS 1.3 is accepted with the Modern profile", func(t *testing.T) {
		require.True(t, iriRegistryAcceptsTLS(t, cs, node, password, "1.3"),
			"registry should accept TLS 1.3 under the Modern profile")
	})

	t.Run("TLS 1.2 is rejected with the Modern profile", func(t *testing.T) {
		require.False(t, iriRegistryAcceptsTLS(t, cs, node, password, "1.2"),
			"registry should reject TLS 1.2 under the Modern profile, which sets a minimum of TLS 1.3")
	})
}

// setIRITLSProfile sets the cluster APIServer TLS profile and blocks until the IRI
// registry on the given node is serving the resulting configuration and the master
// pool has finished rolling.
//
// The registry check is what the assertions care about: the profile change has to
// travel through the IRI controller, a re-rendered MachineConfig, and an MCD-driven
// daemon-reload and service restart, and MachineConfigPool status alone does not say
// the last of those has happened.
//
// The pool check is what the rest of the suite cares about. The registry on one node
// goes green as soon as that node has the new config, while the other masters are
// still rebooting. Returning there leaves the control plane mid-roll, and the next
// test to run -- TestIRIController_IRIDelete, in its own binary right after this one
// -- then finds no ready master node and fails.
func setIRITLSProfile(t *testing.T, cs *framework.ClientSet, node corev1.Node, password string, profile *configv1.TLSSecurityProfile) {
	t.Helper()
	ctx := context.Background()

	// The condition has to describe the whole end state, not just "the new minimum
	// version is accepted". A registry on Intermediate already accepts TLS 1.3, since
	// tls1.2 is a floor rather than a pin, so waiting only for TLS 1.3 would return on
	// the first poll -- before the Modern config had been applied -- and hand the
	// caller a registry that still accepts TLS 1.2.
	settled := func() bool { return iriRegistryAcceptsTLS(t, cs, node, password, "1.2") }
	wanted := "accept TLS 1.2"
	if profile != nil && profile.Type == configv1.TLSProfileModernType {
		settled = func() bool {
			return iriRegistryAcceptsTLS(t, cs, node, password, "1.3") &&
				!iriRegistryAcceptsTLS(t, cs, node, password, "1.2")
		}
		wanted = "accept TLS 1.3 and refuse TLS 1.2"
	}
	t.Logf("Setting APIServer TLS profile to %v and waiting for the IRI registry to %s", profile, wanted)

	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		apiServerCfg, err := cs.ConfigV1Interface.APIServers().Get(ctx, ctrlcommon.APIServerInstanceName, v1.GetOptions{})
		if err != nil {
			return err
		}
		apiServerCfg.Spec.TLSSecurityProfile = profile
		_, err = cs.ConfigV1Interface.APIServers().Update(ctx, apiServerCfg, v1.UpdateOptions{})
		return err
	})
	require.NoError(t, err)

	// The control plane rolls to pick up the new profile, so this is slow.
	//
	// Both halves are needed, and neither is sufficient alone. Waiting only on the
	// pool would return immediately when the profile resolves to what is already
	// rendered and nothing rolls, and would also accept a pool that still reports the
	// pre-change state as Updated. Waiting only on the registry returns mid-roll.
	err = wait.PollUntilContextTimeout(ctx, 30*time.Second, 40*time.Minute, true, func(ctx context.Context) (bool, error) {
		return settled() && masterPoolIsSettled(ctx, t, cs), nil
	})
	require.NoError(t, err, "IRI registry did not %s after the profile change, or the master pool did not finish rolling", wanted)
}

// masterPoolIsSettled reports whether every master has the pool's current target
// config and is ready.
func masterPoolIsSettled(ctx context.Context, t *testing.T, cs *framework.ClientSet) bool {
	t.Helper()

	mcp, err := cs.MachineConfigPools().Get(ctx, "master", v1.GetOptions{})
	if err != nil {
		t.Logf("Could not read the master pool: %v", err)
		return false
	}
	return mcp.Status.MachineCount > 0 &&
		mcp.Status.UpdatedMachineCount == mcp.Status.MachineCount &&
		mcp.Status.ReadyMachineCount == mcp.Status.MachineCount &&
		mcp.Status.DegradedMachineCount == 0
}

// iriRegistryAcceptsTLS reports whether the IRI registry on the node completes a
// request pinned to exactly the given TLS version.
//
// The registry credential goes in on stdin as a curl config file: `oc rsh`
// encodes argv into the exec request URI, which the kube-apiserver audit log
// records and CI archives. Keep it out of the argument list.
func iriRegistryAcceptsTLS(t *testing.T, cs *framework.ClientSet, node corev1.Node, password, version string) bool {
	t.Helper()

	out, err := helpers.ExecCmdOnNodeWithStdinAndError(cs, node,
		helpers.CurlConfigUser(ctrlcommon.IRIRegistryUsername, password),
		"curl", "-s", "-k", "-o", "/dev/null", "-w", "%{http_code}",
		"--config", "-",
		"--tlsv"+version, "--tls-max", version,
		"https://localhost:22625/v2/")
	if err != nil {
		t.Logf("TLS %s request to the IRI registry failed: %v", version, err)
		return false
	}
	return strings.TrimSpace(out) == "200"
}

// getIRIReleasePullSpec queries the IRI registry's release-images tags list and
// returns a pullspec of the form api-int.<baseDomain>:<port>/openshift/release-images:<tag>.
// It retries until tags are available to handle brief registry stabilization delays
// after credential restores or pool rollouts.
//
// The credential goes in on stdin as a curl config file rather than in argv --
// see helpers.ExecCmdOnNodeWithStdin for why argv is not a safe place for it.
func getIRIReleasePullSpec(t *testing.T, cs *framework.ClientSet, node corev1.Node, baseDomain, password string) string {
	t.Helper()
	url := fmt.Sprintf("https://api-int.%s:%d/v2/openshift/release-images/tags/list", baseDomain, ctrlcommon.IRIRegistryPort)

	var tag string
	err := wait.PollUntilContextTimeout(context.Background(), 10*time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		body, err := helpers.ExecCmdOnNodeWithStdinAndErrorContext(ctx, cs, node,
			helpers.CurlConfigUser(ctrlcommon.IRIRegistryUsername, password),
			"curl", "-s",
			"--connect-timeout", curlConnectTimeout, "--max-time", curlMaxTime,
			"--cacert", iriRootCAPath, "--config", "-", url)
		if err != nil {
			t.Logf("exec error querying IRI release-images tags: %v", err)
			return false, nil
		}
		body = strings.TrimSpace(body)
		var tagsResp struct {
			Tags []string `json:"tags"`
		}
		if err := json.Unmarshal([]byte(body), &tagsResp); err != nil || len(tagsResp.Tags) == 0 {
			return false, nil
		}
		tag = tagsResp.Tags[0]
		return true, nil
	})
	require.NoError(t, err, "timed out waiting for IRI release-images tags to be available")

	return fmt.Sprintf("api-int.%s:%d/openshift/release-images:%s", baseDomain, ctrlcommon.IRIRegistryPort, tag)
}

// verifyCanPullFromIRI creates a pod with imagePullPolicy:Always using the
// given IRI registry image and verifies the kubelet can authenticate and pull
// it. Returns nil when the image is pulled successfully (pod reaches Running,
// Succeeded, or Failed phase — all indicate auth succeeded). If the pod hits
// ImagePullBackOff (CRI-O may cache auth failures briefly), it is deleted and
// recreated to force a fresh authentication attempt.
func verifyCanPullFromIRI(t *testing.T, cs *framework.ClientSet, ctx context.Context, node corev1.Node, imageRef, podName string) error {
	t.Helper()
	newPod := func(name string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: v1.ObjectMeta{
				Name:      name,
				Namespace: ctrlcommon.MCONamespace,
			},
			Spec: corev1.PodSpec{
				NodeName:      node.Name,
				RestartPolicy: corev1.RestartPolicyNever,
				Containers: []corev1.Container{
					{
						Name:            "iri-pull-test",
						Image:           imageRef,
						ImagePullPolicy: corev1.PullAlways,
						// The command may fail if the image has no shell; that is
						// acceptable — we only care that the image was pulled.
						Command: []string{"sh", "-c", "exit 0"},
					},
				},
			},
		}
	}

	attempt := 0
	return wait.PollUntilContextTimeout(ctx, 5*time.Second, 10*time.Minute, true, func(ctx context.Context) (bool, error) {
		name := fmt.Sprintf("%s-%d", podName, attempt)
		attempt++
		if _, err := cs.Pods(ctrlcommon.MCONamespace).Create(ctx, newPod(name), v1.CreateOptions{}); err != nil {
			return false, fmt.Errorf("failed to create pull-test pod: %w", err)
		}
		defer func() {
			// Best-effort cleanup: a leaked pull-test pod must not fail the
			// test, but a delete failure other than NotFound is worth seeing
			// in the test output.
			if err := cs.Pods(ctrlcommon.MCONamespace).Delete(context.Background(), name, v1.DeleteOptions{}); err != nil && !k8serrors.IsNotFound(err) {
				t.Logf("failed to delete pull-test pod %s/%s: %v", ctrlcommon.MCONamespace, name, err)
			}
		}()

		err := waitForPodImagePull(ctx, cs, name)
		if errors.Is(err, errImagePullBackOff) {
			// CRI-O cached the auth failure — outer loop retries with a new pod.
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return true, nil
	})
}

// errImagePullBackOff is returned by waitForPodImagePull when the pod hits
// ImagePullBackOff or ErrImagePull, indicating a cached auth failure.
var errImagePullBackOff = errors.New("ImagePullBackOff")

// waitForPodImagePull polls the given pod until its image is pulled (pod
// reaches Running/Succeeded, or Failed with evidence that a container ran)
// or returns errImagePullBackOff if CRI-O rejects the pull due to a cached
// auth failure. It polls for as long as the supplied context allows, so the
// caller owns the deadline.
func waitForPodImagePull(ctx context.Context, cs *framework.ClientSet, podName string) error {
	return wait.PollUntilContextCancel(ctx, 3*time.Second, true, func(ctx context.Context) (bool, error) {
		p, err := cs.Pods(ctrlcommon.MCONamespace).Get(ctx, podName, v1.GetOptions{})
		if err != nil {
			return false, err
		}
		for _, s := range p.Status.ContainerStatuses {
			if s.State.Waiting == nil {
				continue
			}
			switch s.State.Waiting.Reason {
			case "ImagePullBackOff", "ErrImagePull":
				return false, errImagePullBackOff
			}
		}
		switch p.Status.Phase {
		case corev1.PodRunning, corev1.PodSucceeded:
			return true, nil
		case corev1.PodFailed:
			if containerReachedRunning(p) {
				return true, nil
			}
			return false, fmt.Errorf("pod %s failed (reason: %s) without evidence of a successful image pull", podName, p.Status.Reason)
		}
		return false, nil
	})
}

// containerReachedRunning reports whether any container in the pod has
// evidence of having run, which implies the image was pulled successfully.
// A Running state or a non-zero restart count is definitive. A Terminated
// state counts only when it has a non-zero StartedAt, which excludes
// synthetic ContainerStatusUnknown entries the kubelet inserts without the
// container having actually started.
func containerReachedRunning(p *corev1.Pod) bool {
	for _, s := range p.Status.ContainerStatuses {
		if containerStarted(s) {
			return true
		}
	}
	for _, s := range p.Status.InitContainerStatuses {
		if containerStarted(s) {
			return true
		}
	}
	return false
}

func containerStarted(s corev1.ContainerStatus) bool {
	if s.State.Running != nil || s.RestartCount > 0 {
		return true
	}
	return s.State.Terminated != nil && !s.State.Terminated.StartedAt.IsZero()
}

// waitForIRICredentialsAccepted polls the IRI registry from the given node
// until it accepts the supplied password. The registry only accepts a password
// once MCD has written the matching htpasswd (02-<role> MachineConfig) to the
// node, so this doubles as a rollout progress check for that MachineConfig.
func waitForIRICredentialsAccepted(ctx context.Context, t *testing.T, cs *framework.ClientSet, node corev1.Node, baseDomain, password string) error {
	t.Helper()
	return wait.PollUntilContextTimeout(ctx, 10*time.Second, 10*time.Minute, true, func(ctx context.Context) (bool, error) {
		code, err := curlIRIRegistry(ctx, cs, node, baseDomain, password)
		if err != nil {
			t.Logf("exec error polling IRI registry: %v", err)
			return false, nil
		}
		return code == "200", nil
	})
}

// waitForKubeletIRIAuth polls /var/lib/kubelet/config.json on the given node
// until the IRI registry entry carries the credentials for password. That file
// comes from the pull secret (00-<role>) MachineConfig, which is rendered and
// rolled out after the htpasswd (02-<role>) one, so it lags the registry-side
// rotation checked by waitForIRICredentialsAccepted.
func waitForKubeletIRIAuth(ctx context.Context, t *testing.T, cs *framework.ClientSet, node corev1.Node, baseDomain, password string) error {
	t.Helper()
	iriHost := fmt.Sprintf("api-int.%s:%d", baseDomain, ctrlcommon.IRIRegistryPort)
	wantAuth := base64.StdEncoding.EncodeToString([]byte(ctrlcommon.IRIRegistryUsername + ":" + password))
	return wait.PollUntilContextTimeout(ctx, 10*time.Second, 10*time.Minute, true, func(ctx context.Context) (bool, error) {
		out, err := helpers.ExecCmdOnNodeWithErrorContext(ctx, cs, node,
			"cat", "/rootfs/var/lib/kubelet/config.json")
		if err != nil {
			t.Logf("exec error reading kubelet config.json: %v", err)
			return false, nil
		}
		out = strings.TrimSpace(out)
		var cfg map[string]interface{}
		if jsonErr := json.Unmarshal([]byte(out), &cfg); jsonErr != nil {
			return false, nil
		}
		auths, _ := cfg["auths"].(map[string]interface{})
		entry, _ := auths[iriHost].(map[string]interface{})
		return entry["auth"] == wantAuth, nil
	})
}

func TestIRIAuth_CredentialRotation(t *testing.T) {
	cs := framework.NewClientSet("")
	ctx := context.Background()

	authSecret, err := cs.Secrets(ctrlcommon.MCONamespace).Get(ctx, ctrlcommon.InternalReleaseImageAuthSecretName, v1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		t.Skip("IRI auth secret not found, authentication is not enabled")
	}
	require.NoError(t, err)

	originalPassword := string(authSecret.Data["password"])
	originalHtpasswd := string(authSecret.Data["htpasswd"])
	require.NotEmpty(t, originalPassword)

	baseDomain := getBaseDomain(t, cs)

	// Get the IRI release image pullspec for pod-based pull verification.
	// The pullspec is constructed from the registry's tags list so it references
	// the local IRI registry, not the original quay.io source.
	node := helpers.GetRandomNode(t, cs, "master")
	iriImageRef := getIRIReleasePullSpec(t, cs, node, baseDomain, originalPassword)

	// Restore credentials on test completion.
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()

		secret, err := cs.Secrets(ctrlcommon.MCONamespace).Get(cleanupCtx, ctrlcommon.InternalReleaseImageAuthSecretName, v1.GetOptions{})
		if err != nil {
			t.Errorf("cleanup: failed to get auth secret: %v", err)
			return
		}
		secret.Data["password"] = []byte(originalPassword)
		secret.Data["htpasswd"] = []byte(originalHtpasswd)
		if _, err := cs.Secrets(ctrlcommon.MCONamespace).Update(cleanupCtx, secret, v1.UpdateOptions{}); err != nil {
			t.Errorf("cleanup: failed to restore auth secret: %v", err)
			return
		}
		t.Logf("Cleanup: restored auth secret, waiting for rollout...")

		// Restoring the secret kicks off the same two sequential rollouts as the
		// rotation itself: 02-master (htpasswd) and then 00-master (pull secret).
		// Wait on the node-observable end state of both before touching the pool
		// condition — right after the secret write the pool is still reporting
		// Updated from the previous rollout, so WaitForPoolCompleteAny on its own
		// would return immediately and leave the node mid-rollout for later tests.
		if err := waitForIRICredentialsAccepted(cleanupCtx, t, cs, node, baseDomain, originalPassword); err != nil {
			t.Errorf("cleanup: original registry credentials were not accepted again: %v", err)
		}
		if err := waitForKubeletIRIAuth(cleanupCtx, t, cs, node, baseDomain, originalPassword); err != nil {
			t.Errorf("cleanup: kubelet config.json was not restored with the original IRI credentials: %v", err)
		}

		// Both MachineConfigs have landed on this node; wait for the pool to
		// finish rolling them out to the remaining masters.
		if err := helpers.WaitForPoolCompleteAny(t, cs, "master"); err != nil {
			t.Errorf("cleanup: MCP rollout did not complete: %v", err)
		}
		t.Logf("Cleanup: credential restoration complete")
	})

	// Verify kubelet can pull from the IRI registry with the current credentials.
	t.Logf("Verifying kubelet can pull from IRI registry before rotation...")
	require.NoError(t, verifyCanPullFromIRI(t, cs, ctx, node, iriImageRef, "iri-pull-pre-rotation"),
		"kubelet should be able to pull from IRI registry before credential rotation")
	t.Logf("Pre-rotation pull verified")

	// Trigger rotation by writing a new password.
	newPassword := fmt.Sprintf("rotated-%d", time.Now().UnixNano())
	authSecret.Data["password"] = []byte(newPassword)
	delete(authSecret.Data, "htpasswd") // controller will regenerate
	_, err = cs.Secrets(ctrlcommon.MCONamespace).Update(ctx, authSecret, v1.UpdateOptions{})
	require.NoError(t, err)
	t.Logf("Updated auth secret password to trigger rotation")

	// Wait for the controller to regenerate htpasswd.
	t.Logf("Waiting for controller to regenerate htpasswd...")
	err = wait.PollUntilContextTimeout(ctx, 5*time.Second, 5*time.Minute, true, func(ctx context.Context) (bool, error) {
		secret, err := cs.Secrets(ctrlcommon.MCONamespace).Get(ctx, ctrlcommon.InternalReleaseImageAuthSecretName, v1.GetOptions{})
		if err != nil {
			return false, err
		}
		return iripkg.HtpasswdMatchesPassword(string(secret.Data["htpasswd"]), ctrlcommon.IRIRegistryUsername, newPassword), nil
	})
	require.NoError(t, err, "timed out waiting for htpasswd regeneration")
	t.Logf("Controller regenerated htpasswd")

	// Poll until the new credentials are accepted. The registry only accepts
	// them once MCD has written the new htpasswd file to the node, so this
	// also serves as the rollout completion check.
	t.Logf("Waiting for new credentials to be accepted on node...")
	err = waitForIRICredentialsAccepted(ctx, t, cs, node, baseDomain, newPassword)
	require.NoError(t, err, "timed out waiting for new credentials to be accepted after rotation")
	t.Logf("New credentials accepted")

	// Wait for the full master pool rollout to complete before asserting old
	// credentials are rejected. The curlIRIRegistry check above only proves one
	// backend accepted the new htpasswd; without waiting for pool completion the
	// old-credential probe could land on an unrotated master via the api-int VIP.
	t.Logf("Waiting for master pool rollout to complete...")
	require.NoError(t, helpers.WaitForPoolCompleteAny(t, cs, "master"), "master pool rollout did not complete after credential rotation")
	t.Logf("Master pool rollout complete")

	statusCode, err := curlIRIRegistry(ctx, cs, node, baseDomain, originalPassword)
	require.NoError(t, err)
	require.Equal(t, "401", statusCode, "old credentials should be rejected after rotation")
	t.Logf("Old credentials correctly rejected with %s", statusCode)

	// Wait for the template controller to re-render 00-master with the new pull
	// secret credentials and for MCD to apply it. Rotation triggers two sequential
	// MC rollouts: first 02-master (htpasswd), then 00-master (pull secret).
	// WaitForPoolCompleteAny returns after the first; we need the second to complete
	// before the kubelet pull check so /var/lib/kubelet/config.json is updated.
	t.Logf("Waiting for pull secret credentials to be updated on node...")
	err = waitForKubeletIRIAuth(ctx, t, cs, node, baseDomain, newPassword)
	require.NoError(t, err, "timed out waiting for kubelet config.json to be updated with new IRI credentials")
	t.Logf("Kubelet config.json updated with new credentials")

	// Verify kubelet can still pull from the IRI registry with the new credentials.
	// This exercises the full kubelet pull path (/var/lib/kubelet/config.json) rather
	// than just raw HTTP auth.
	t.Logf("Verifying kubelet can pull from IRI registry after rotation...")
	require.NoError(t, verifyCanPullFromIRI(t, cs, ctx, node, iriImageRef, "iri-pull-post-rotation"),
		"kubelet should be able to pull from IRI registry after credential rotation")
	t.Logf("Post-rotation pull verified")

	t.Logf("Credential rotation completed successfully")
}

func TestIRIController_ShouldPreventDeletionWhenInUse(t *testing.T) {
	skipIfNoBaremetal(t)

	cs := framework.NewClientSet("")
	ctx := context.Background()

	// Get the InternalReleaseImage resource
	iri, err := cs.MachineconfigurationV1Interface.InternalReleaseImages().Get(ctx, "cluster", v1.GetOptions{})
	require.NoError(t, err)

	// Verify the IRI has releases in its status
	require.NotEmpty(t, iri.Status.Releases, "IRI should have releases in status")

	// Get the ClusterVersion to know what release the cluster is using
	cv, err := cs.ClusterVersions().Get(ctx, "version", v1.GetOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, cv.Status.Desired.Image, "ClusterVersion should have a desired image")

	// Verify that at least one release in IRI matches the current cluster version
	// Note: Compare SHA256 digests, not full URLs, because IRI uses api-int registry
	// while ClusterVersion uses the external registry
	cvDigest := extractSHA256Digest(cv.Status.Desired.Image)
	require.NotEmpty(t, cvDigest, "ClusterVersion image should have a SHA256 digest")

	matchFound := false
	for _, release := range iri.Status.Releases {
		releaseDigest := extractSHA256Digest(release.Image)
		if releaseDigest == cvDigest {
			matchFound = true
			break
		}
	}
	require.True(t, matchFound, "IRI should contain a release matching the current cluster version (digest: %s)", cvDigest)

	// Attempt to delete the InternalReleaseImage - this should fail
	err = cs.MachineconfigurationV1Interface.InternalReleaseImages().Delete(ctx, "cluster", v1.DeleteOptions{})
	require.Error(t, err, "Deleting IRI while in use should fail")

	// Verify the error is an Invalid error from the ValidatingAdmissionPolicy
	// ValidatingAdmissionPolicy returns Invalid (422) errors, not Forbidden (403)
	require.True(t, k8serrors.IsInvalid(err), "Error should be an Invalid error from admission policy, got: %v", err)
	require.Contains(t, err.Error(), "Cannot delete InternalReleaseImage while the cluster is using a release bundle from this resource",
		"Error message should indicate the IRI is in use")

	// Verify the IRI still exists
	iri, err = cs.MachineconfigurationV1Interface.InternalReleaseImages().Get(ctx, "cluster", v1.GetOptions{})
	require.NoError(t, err, "IRI should still exist after failed deletion attempt")
	require.NotNil(t, iri, "IRI should not be nil")
}

func TestIRIController_ShouldRestoreMachineConfigsWhenModified(t *testing.T) {
	skipIfNoBaremetal(t)

	cases := []struct {
		name       string
		userAction func(t *testing.T, ctx context.Context, cs *framework.ClientSet, configs []*mcfgv1.MachineConfig)
	}{
		{
			name: "user deletes all the IRI machine configs",
			userAction: func(t *testing.T, ctx context.Context, cs *framework.ClientSet, configs []*mcfgv1.MachineConfig) {
				// Delete all the IRI MachineConfigs found.
				for _, mc := range configs {
					err := cs.MachineConfigs().Delete(ctx, mc.Name, v1.DeleteOptions{})
					require.NoError(t, err)
				}
			},
		},
		{
			name: "user patches all the IRI machine configs",
			userAction: func(t *testing.T, ctx context.Context, cs *framework.ClientSet, configs []*mcfgv1.MachineConfig) {
				// Update all the IRI MachineConfigs found.
				for _, mc := range configs {
					updatedMC := mc.DeepCopy()
					updatedMC.Spec.OSImageURL = "some-unused-value"
					_, err := cs.MachineConfigs().Update(ctx, updatedMC, v1.UpdateOptions{})
					require.NoError(t, err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := framework.NewClientSet("")
			ctx := context.Background()

			// Check that initially IRI MachineConfigs are defined.
			machineConfigs, err := cs.MachineConfigs().List(ctx, v1.ListOptions{})
			require.NoError(t, err)
			iriMachineConfigs := []*mcfgv1.MachineConfig{}
			for _, mc := range machineConfigs.Items {
				if strings.HasSuffix(mc.Name, "-internalreleaseimage") {
					iriMachineConfigs = append(iriMachineConfigs, mc.DeepCopy())
				}
			}
			require.NotEmpty(t, iriMachineConfigs)

			// Apply the user action.
			tc.userAction(t, ctx, cs, iriMachineConfigs)

			// Wait until all of them will be restored.
			err = wait.PollUntilContextTimeout(ctx, 1*time.Second, 1*time.Minute, true, func(ctx context.Context) (done bool, err error) {
				for _, oldMC := range iriMachineConfigs {
					newMC, err := cs.MachineConfigs().Get(ctx, oldMC.Name, v1.GetOptions{})
					if k8serrors.IsNotFound(err) {
						return false, nil
					}
					if err != nil {
						return true, err
					}
					// Check that the ignition is really the same.
					oldIgn, err := ctrlcommon.ParseAndConvertConfig(oldMC.Spec.Config.Raw)
					require.NoError(t, err)
					newIgn, err := ctrlcommon.ParseAndConvertConfig(newMC.Spec.Config.Raw)
					require.NoError(t, err)
					if !reflect.DeepEqual(oldIgn, newIgn) {
						return true, fmt.Errorf("newer version of MachineConfig %s is different from the original one.", oldMC.Name)
					}
				}
				return true, nil
			})
			require.NoError(t, err)
		})
	}
}

// TestCertRotation_IRICertIsRegeneratedOnCARotation verifies that when the MCS CA
// rotates, the cert rotation controller regenerates the IRI TLS certificate and
// signs it with the new CA.
func TestCertRotation_IRICertIsRegeneratedOnCARotation(t *testing.T) {
	skipIfNoBaremetal(t)

	cs := framework.NewClientSet("")
	ctx := context.Background()

	// Record the current IRI TLS cert so we can detect when it changes.
	iriSecret, err := cs.Secrets(ctrlcommon.MCONamespace).Get(ctx, ctrlcommon.InternalReleaseImageTLSSecretName, v1.GetOptions{})
	require.NoError(t, err)
	originalCert := iriSecret.Data[corev1.TLSCertKey]
	require.NotEmpty(t, originalCert, "IRI TLS cert should be present before rotation")

	// Trigger MCS CA rotation by deleting the CA secret. library-go's
	// CertRotationController recreates the secret with a new keypair and then
	// reconciles the machine-config-server-ca ConfigMap (the CA bundle). The
	// configmap update event fires updateConfigMap(), which calls
	// reconcileIRICertificate() to regenerate the IRI TLS cert.
	err = cs.Secrets(ctrlcommon.MCONamespace).Delete(ctx, ctrlcommon.MachineConfigServerCAName, v1.DeleteOptions{})
	require.NoError(t, err)

	// Wait for the IRI TLS cert to be replaced.
	err = wait.PollUntilContextTimeout(ctx, 5*time.Second, 5*time.Minute, true, func(ctx context.Context) (bool, error) {
		updated, err := cs.Secrets(ctrlcommon.MCONamespace).Get(ctx, ctrlcommon.InternalReleaseImageTLSSecretName, v1.GetOptions{})
		if err != nil {
			return false, err
		}
		return !bytes.Equal(updated.Data[corev1.TLSCertKey], originalCert), nil
	})
	require.NoError(t, err, "IRI TLS cert should have been rotated after MCS CA rotation")

	// Verify the new cert is signed by the new MCS CA bundle.
	cm, err := cs.ConfigMaps(ctrlcommon.MCONamespace).Get(ctx, ctrlcommon.MachineConfigServerCAName, v1.GetOptions{})
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM([]byte(cm.Data["ca-bundle.crt"])))

	iriSecret, err = cs.Secrets(ctrlcommon.MCONamespace).Get(ctx, ctrlcommon.InternalReleaseImageTLSSecretName, v1.GetOptions{})
	require.NoError(t, err)

	block, _ := pem.Decode(iriSecret.Data[corev1.TLSCertKey])
	require.NotNil(t, block, "Should be able to decode rotated IRI TLS cert PEM")
	iriCert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)

	_, err = iriCert.Verify(x509.VerifyOptions{
		Roots:     roots,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	require.NoError(t, err, "Rotated IRI TLS cert should be signed by the new MCS CA")
}

// TestIRIController_VerifyMLKEMSupport verifies that the IRI registry supports
// ML-KEM (post-quantum) key exchange as required for OpenShift 4.22+.
func TestIRIController_VerifyMLKEMSupport(t *testing.T) {
	skipIfNoBaremetal(t)

	cs := framework.NewClientSet("")

	baseDomain := getBaseDomain(t, cs)
	node := helpers.GetRandomNode(t, cs, "master")

	target := fmt.Sprintf("api-int.%s:%d", baseDomain, ctrlcommon.IRIRegistryPort)

	output := helpers.ExecCmdOnNode(t, cs, node,
		"bash", "-c",
		fmt.Sprintf("echo | openssl s_client -connect %s -CAfile %s -groups X25519MLKEM768 -tls1_3 -verify_return_error 2>&1 | grep -E 'Cipher|TLSv1.3|group'",
			target, iriRootCAPath))

	t.Logf("openssl s_client output:\n%s", output)

	require.Contains(t, output, "TLSv1.3", "IRI registry should support TLS 1.3")
	require.True(t,
		strings.Contains(output, "X25519MLKEM768") || strings.Contains(output, "x25519_mlkem768"),
		"IRI registry should support X25519MLKEM768 (ML-KEM) key exchange. Output: %s", output)
}

// extractSHA256Digest extracts the SHA256 digest from an OCI image reference.
// Example: "registry.example.com/repo/image@sha256:abc123..." → "sha256:abc123..."
// Returns empty string if no digest is found.
func extractSHA256Digest(imageRef string) string {
	// Split on @ to get the digest part
	parts := strings.SplitN(imageRef, "@", 2)
	if len(parts) != 2 {
		return ""
	}
	digest := parts[1]
	// Verify it's a sha256 digest
	if strings.HasPrefix(digest, "sha256:") {
		return digest
	}
	return ""
}
