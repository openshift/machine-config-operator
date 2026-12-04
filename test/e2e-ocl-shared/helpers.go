package e2e_ocl_shared_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/containers/image/v5/docker"
	"github.com/containers/image/v5/types"
	ign3types "github.com/coreos/ignition/v2/config/v3_5/types"
	"github.com/distribution/reference"
	imagev1 "github.com/openshift/api/image/v1"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	"github.com/openshift/machine-config-operator/pkg/controller/build/constants"
	"github.com/openshift/machine-config-operator/pkg/controller/build/utils"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	"github.com/openshift/machine-config-operator/test/framework"
	"github.com/openshift/machine-config-operator/test/helpers"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	aggerrs "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/yaml"
)

var (
	InspectMC = "inspect-mc"
)

func ApplyMC(t *testing.T, cs *framework.ClientSet, mc *mcfgv1.MachineConfig, skipCleanupAlways, skipCleanupOnlyAfterFailure bool) func() {
	cleanupFunc := helpers.ApplyMC(t, cs, mc)
	t.Logf("Created new MachineConfig %q", mc.Name)

	return MakeIdempotentAndRegister(t, skipCleanupAlways, skipCleanupOnlyAfterFailure, func() {
		cleanupFunc()
		t.Logf("Deleted MachineConfig %q", mc.Name)
	})
}

func CreateMachineOSConfig(t *testing.T, cs *framework.ClientSet, mosc *mcfgv1.MachineOSConfig, skipCleanupAlways, skipCleanupOnlyAfterFailure bool) func() {
	helpers.SetMetadataOnObject(t, mosc)

	_, err := cs.MachineconfigurationV1Interface.MachineOSConfigs().Create(context.TODO(), mosc, metav1.CreateOptions{})
	require.NoError(t, err)

	t.Logf("Created MachineOSConfig %q", mosc.Name)

	return MakeIdempotentAndRegister(t, skipCleanupAlways, skipCleanupOnlyAfterFailure, func() {
		require.NoError(t, cs.MachineconfigurationV1Interface.MachineOSConfigs().Delete(context.TODO(), mosc.Name, metav1.DeleteOptions{}))
		t.Logf("Deleted MachineOSConfig %q", mosc.Name)
	})
}

// Sets up the ImageStream in the desired namesspace. If in a different
// namespace than the MCO, it will create the namespace and clone the pull
// secret into the MCO namespace. Returns the name of the push secret used, the
// image pullspec, and an idempotent cleanup function.
func SetupImageStream(t *testing.T, cs *framework.ClientSet, objMeta metav1.ObjectMeta, skipCleanupAlways, skipCleanupOnlyAfterFailure bool) (string, string, func()) {
	t.Helper()

	cleanups := helpers.NewCleanupFuncs()

	pushSecretName := "builder-push-secret-name"

	// If no namespace is provided, default to the MCO namespace.
	if objMeta.Namespace == "" {
		objMeta.Namespace = ctrlcommon.MCONamespace
	}

	builderSAObjMeta := metav1.ObjectMeta{
		Namespace: objMeta.Namespace,
		Name:      "builder",
	}

	// If we're told to use a different namespace than the MCO namespace, we need
	// to do some additional steps.
	if objMeta.Namespace != ctrlcommon.MCONamespace {
		// Create the namespace.
		cleanups.Add(CreateNamespace(t, cs, objMeta, skipCleanupAlways, skipCleanupOnlyAfterFailure))

		// Wait for the builder service account to exist within the new namespace.
		require.NoError(t, WaitForServiceAccountToExist(cs, builderSAObjMeta))
	}

	// Create the Imagestream.
	pullspec, isCleanupFunc := CreateImagestream(t, cs, objMeta, skipCleanupAlways, skipCleanupOnlyAfterFailure)
	cleanups.Add(isCleanupFunc)

	// Create a long-lived image registry pull secret so that it will not get
	// automatically rotated while the test is running.
	opts := helpers.LongLivedSecretOpts{
		DeleteIfExists: true,
		ServiceAccount: builderSAObjMeta,
		Lifetime:       "24h",
		Secret: metav1.ObjectMeta{
			Namespace: ctrlcommon.MCONamespace,
			Name:      pushSecretName,
		},
	}

	cleanups.Add(helpers.CreateLongLivedPullSecretForTest(context.TODO(), t, cs, opts))

	return pushSecretName, pullspec, MakeIdempotentAndRegister(t, skipCleanupAlways, skipCleanupOnlyAfterFailure, cleanups.Run)
}

// Creates a namespace. Returns an idempotent cleanup function.
func CreateNamespace(t *testing.T, cs *framework.ClientSet, objMeta metav1.ObjectMeta, skipCleanupAlways, skipCleanupOnlyAfterFailure bool) func() {
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: objMeta.Namespace,
		},
	}

	helpers.SetMetadataOnObject(t, ns)

	_, err := cs.CoreV1Interface.Namespaces().Create(context.TODO(), ns, metav1.CreateOptions{})
	require.NoError(t, err)
	t.Logf("Created namespace %q", ns.Name)

	return MakeIdempotentAndRegister(t, skipCleanupAlways, skipCleanupOnlyAfterFailure, func() {
		require.NoError(t, cs.CoreV1Interface.Namespaces().Delete(context.TODO(), ns.Name, metav1.DeleteOptions{}))
		t.Logf("Deleted namespace %q", ns.Name)
	})
}

// There may be a delay between the time a new namespace is created and its
// service accounts to be created. This will wait up to one minute for the
// specified service account to be created.
func WaitForServiceAccountToExist(cs *framework.ClientSet, objMeta metav1.ObjectMeta) error {
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Minute)
	defer cancel()
	return wait.PollUntilContextTimeout(ctx, 1*time.Second, 1*time.Minute, true, func(ctx context.Context) (bool, error) {
		builderSA, err := cs.CoreV1Interface.ServiceAccounts(objMeta.Namespace).Get(ctx, objMeta.Name, metav1.GetOptions{})
		if err != nil && !k8serrors.IsNotFound(err) {
			return false, err
		}

		return builderSA != nil, nil
	})
}

// Creates an OpenShift ImageStream in the MCO namespace for the test and
// registers a cleanup function. Returns the pullspec with the latest tag for
// the newly-created ImageStream.
func CreateImagestream(t *testing.T, cs *framework.ClientSet, objMeta metav1.ObjectMeta, skipCleanupAlways, skipCleanupOnlyAfterFailure bool) (string, func()) {
	is := &imagev1.ImageStream{
		ObjectMeta: metav1.ObjectMeta{
			Name:      objMeta.Name,
			Namespace: objMeta.Namespace,
		},
	}

	helpers.SetMetadataOnObject(t, is)

	created, err := cs.ImageV1Interface.ImageStreams(is.Namespace).Create(context.TODO(), is, metav1.CreateOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, created.Status.DockerImageRepository)

	pullspec := fmt.Sprintf("%s:latest", created.Status.DockerImageRepository)
	t.Logf("Created ImageStream \"%s/%s\", has pullspec %q", is.Namespace, is.Name, pullspec)

	return pullspec, MakeIdempotentAndRegister(t, skipCleanupAlways, skipCleanupOnlyAfterFailure, func() {
		require.NoError(t, cs.ImageV1Interface.ImageStreams(is.Namespace).Delete(context.TODO(), is.Name, metav1.DeleteOptions{}))
		t.Logf("Deleted ImageStream \"%s/%s\"", is.Namespace, is.Name)
	})
}

// Creates a given ConfigMap and registers a cleanup function to delete it.
func CreateConfigMap(t *testing.T, cs *framework.ClientSet, cm *corev1.ConfigMap, skipCleanupAlways, skipCleanupOnlyAfterFailure bool) func() {
	helpers.SetMetadataOnObject(t, cm)

	_, err := cs.CoreV1Interface.ConfigMaps(cm.Namespace).Create(context.TODO(), cm, metav1.CreateOptions{})
	require.NoError(t, err)

	t.Logf("Created ConfigMap \"%s/%s\"", cm.Namespace, cm.Name)

	return MakeIdempotentAndRegister(t, skipCleanupAlways, skipCleanupOnlyAfterFailure, func() {
		require.NoError(t, cs.CoreV1Interface.ConfigMaps(cm.Namespace).Delete(context.TODO(), cm.Name, metav1.DeleteOptions{}))
		t.Logf("Deleted ConfigMap \"%s/%s\"", cm.Namespace, cm.Name)
	})
}

// Creates a given Secret and registers a cleanup function to delete it.
func CreateSecret(t *testing.T, cs *framework.ClientSet, secret *corev1.Secret, skipCleanupAlways, skipCleanupOnlyAfterFailure bool) func() {
	helpers.SetMetadataOnObject(t, secret)

	_, err := cs.CoreV1Interface.Secrets(secret.Namespace).Create(context.TODO(), secret, metav1.CreateOptions{})
	require.NoError(t, err)

	t.Logf("Created secret \"%s/%s\"", secret.Namespace, secret.Name)

	return MakeIdempotentAndRegister(t, skipCleanupAlways, skipCleanupOnlyAfterFailure, func() {
		require.NoError(t, cs.CoreV1Interface.Secrets(ctrlcommon.MCONamespace).Delete(context.TODO(), secret.Name, metav1.DeleteOptions{}))
		t.Logf("Deleted secret \"%s/%s\"", secret.Namespace, secret.Name)
	})
}

// Computes the name of the currently-running MachineOSBuild given a MachineConfigPool and MachineOSConfig.
func GetMachineOSBuildNameForPool(cs *framework.ClientSet, poolName, moscName string) (string, error) {
	mcp, err := cs.MachineconfigurationV1Interface.MachineConfigPools().Get(context.TODO(), poolName, metav1.GetOptions{})
	if err != nil {
		return "", err
	}

	mosc, err := cs.MachineconfigurationV1Interface.MachineOSConfigs().Get(context.TODO(), moscName, metav1.GetOptions{})
	if err != nil {
		return "", err
	}

	mosbs, err := cs.MachineconfigurationV1Interface.MachineOSBuilds().List(context.TODO(), metav1.ListOptions{
		LabelSelector: utils.MachineOSBuildSelector(mosc, mcp).String(),
	})

	if err != nil {
		return "", err
	}

	if len(mosbs.Items) == 1 {
		return mosbs.Items[0].Name, nil
	}

	if len(mosbs.Items) == 0 {
		return "", fmt.Errorf("no MachineOSBuild found for MachineOSConfig %s, MachineConfigPool %s, rendered MachineConfig %s", mosc.Name, mcp.Name, mcp.Spec.Configuration.Name)
	}

	return "", fmt.Errorf("found multiple MachineOSBuilds for MachineOSConfig %s, MachineConfigPool %s, rendered MachineConfig %s", mosc.Name, mcp.Name, mcp.Spec.Configuration.Name)
}

// Waits for the target MachineConfigPool to reach a state defined in a supplied function.
func WaitForPoolToReachState(t *testing.T, cs *framework.ClientSet, poolName string, condFunc func(*mcfgv1.MachineConfigPool) bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	err := wait.PollUntilContextTimeout(ctx, 1*time.Second, 10*time.Minute, true, func(ctx context.Context) (bool, error) {
		mcp, err := cs.MachineconfigurationV1Interface.MachineConfigPools().Get(ctx, poolName, metav1.GetOptions{})
		if err != nil {
			return false, err
		}

		return condFunc(mcp), nil
	})

	require.NoError(t, err, "MachineConfigPool %q did not reach desired state", poolName)
}

// Registers a cleanup function, making it idempotent, and wiring up the skip
// cleanup checks which will cause cleanup to be skipped under certain
// conditions.
func MakeIdempotentAndRegister(t *testing.T, skipCleanupAlways, skipCleanupOnlyAfterFailure bool, cleanupFunc func()) func() {
	cfg := helpers.IdempotentConfig{
		SkipAlways:        skipCleanupAlways,
		SkipOnlyOnFailure: skipCleanupOnlyAfterFailure,
	}

	return helpers.MakeConfigurableIdempotentAndRegister(t, cfg, cleanupFunc)
}

// Registers a cleanup function, making it idempotent and ensures that it will
// always be run, regardless of skip cleanup opts or whether we're in CI.
//
// Note: Use this wrapper only in cases where you want to ensure that a
// function is only called once despite there being multiple calls to the
// returned function. If there is only one call to the returned function
// anyway, use t.Cleanup() instead for clarity.
func MakeIdempotentAndRegisterAlwaysRun(t *testing.T, cleanupFunc func()) func() {
	return helpers.MakeIdempotentAndRegister(t, cleanupFunc)
}

// TODO: Refactor into smaller functions.
func CleanupEphemeralBuildObjects(t *testing.T, cs *framework.ClientSet) {
	labelSelector := utils.OSBuildSelector().String()

	// Any secrets that get created by BuildController should have different
	// label selectors since they're produced differently.
	secretList, err := cs.CoreV1Interface.Secrets(ctrlcommon.MCONamespace).List(context.TODO(), metav1.ListOptions{
		LabelSelector: utils.CanonicalizedSecretSelector().String(),
	})

	require.NoError(t, err)

	cmList, err := cs.CoreV1Interface.ConfigMaps(ctrlcommon.MCONamespace).List(context.TODO(), metav1.ListOptions{
		LabelSelector: labelSelector,
	})

	require.NoError(t, err)

	jobList, err := cs.BatchV1Interface.Jobs(ctrlcommon.MCONamespace).List(context.TODO(), metav1.ListOptions{
		LabelSelector: labelSelector,
	})

	require.NoError(t, err)

	podList, err := cs.CoreV1Interface.Pods(ctrlcommon.MCONamespace).List(context.TODO(), metav1.ListOptions{
		LabelSelector: labelSelector,
	})

	require.NoError(t, err)

	mosbList, err := cs.MachineconfigurationV1Interface.MachineOSBuilds().List(context.TODO(), metav1.ListOptions{})
	require.NoError(t, err)

	moscList, err := cs.MachineconfigurationV1Interface.MachineOSConfigs().List(context.TODO(), metav1.ListOptions{})
	require.NoError(t, err)

	// Helper function to create a fresh timeout context for each resource verification.
	// Each resource gets its own 3-minute timeout to prevent slow deletions from
	// consuming the timeout budget of other resources. Use a 5-second poll interval
	// to significantly reduce API call rate and avoid exhausting the rate limiter
	// (~36 attempts per resource, vs 120 attempts with 1s interval).
	newCleanupAssertion := func() *helpers.Assertions {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		t.Cleanup(cancel)
		return helpers.AssertClientSet(t, cs).WithContext(ctx).WithPollInterval(5 * time.Second).Eventually()
	}

	if len(secretList.Items) == 0 {
		t.Logf("No build-time secrets to clean up")
	}

	if len(cmList.Items) == 0 {
		t.Logf("No ephemeral ConfigMaps to clean up")
	}

	if len(jobList.Items) == 0 {
		t.Logf("No ephemeral Jobs to clean up")
	}

	if len(podList.Items) == 0 {
		t.Logf("No build pods to clean up")
	}

	if len(mosbList.Items) == 0 {
		t.Logf("No MachineOSBuilds to clean up")
	}

	if len(moscList.Items) == 0 {
		t.Logf("No MachineOSConfigs to clean up")
	}

	// Delete owners first (MachineOSConfigs, MachineOSBuilds) before their dependents.
	// MachineOSBuilds have FinalizerDeleteDependents which blocks deletion until owned
	// resources are gone. Deleting ConfigMaps/Secrets before their owners creates a race
	// with Kubernetes GC that causes intermittent timeout failures.
	for _, item := range moscList.Items {
		t.Logf("Cleaning up MachineOSConfig %q", item.Name)
		require.NoError(t, DeleteObject(context.TODO(), t, &item, cs.MachineconfigurationV1Interface.MachineOSConfigs()))
		newCleanupAssertion().MachineOSConfigDoesNotExist(&item)
	}

	for _, item := range mosbList.Items {
		t.Logf("Cleaning up MachineOSBuild %q", item.Name)
		require.NoError(t, DeleteObject(context.TODO(), t, &item, cs.MachineconfigurationV1Interface.MachineOSBuilds()))
		newCleanupAssertion().MachineOSBuildDoesNotExist(&item)

		// Also clean up the digest ConfigMap
		t.Logf("Cleaning up ephemeral digest ConfigMap %q", utils.GetDigestConfigMapName(&item))
		require.NoError(t, CleanupDigestConfigMap(t, cs, &item))
		newCleanupAssertion().ConfigMapDoesNotExist(utils.GetDigestConfigMapName(&item))
	}

	// Now delete Jobs and their dependent resources
	for _, item := range jobList.Items {
		jobUID := string(item.UID)
		t.Logf("Cleaning up build job %q", item.Name)
		bgDeletion := metav1.DeletePropagationBackground
		require.NoError(t, DeleteObjectWithOpts(context.TODO(), t, &item, cs.BatchV1Interface.Jobs(ctrlcommon.MCONamespace), metav1.DeleteOptions{
			PropagationPolicy: &bgDeletion,
		}))
		newCleanupAssertion().JobDoesNotExist(item.Name)

		// Delete any pods that were created by the job
		pods, err := cs.CoreV1Interface.Pods(ctrlcommon.MCONamespace).List(context.TODO(), metav1.ListOptions{
			LabelSelector: "controller-uid=" + jobUID,
		})
		require.NoError(t, err)
		for _, pod := range pods.Items {
			require.NoError(t, DeleteObject(context.TODO(), t, &pod, cs.CoreV1Interface.Pods(ctrlcommon.MCONamespace)))
			newCleanupAssertion().PodDoesNotExist(pod.Name)
		}
	}

	for _, item := range podList.Items {
		t.Logf("Cleaning up build pod %q", item.Name)
		require.NoError(t, DeleteObject(context.TODO(), t, &item, cs.CoreV1Interface.Pods(ctrlcommon.MCONamespace)))
		newCleanupAssertion().PodDoesNotExist(item.Name)
	}

	// Clean up remaining ConfigMaps and Secrets after their owners are deleted
	for _, item := range cmList.Items {
		t.Logf("Cleaning up ephemeral ConfigMap %q", item.Name)
		require.NoError(t, DeleteObject(context.TODO(), t, &item, cs.CoreV1Interface.ConfigMaps(ctrlcommon.MCONamespace)))
		newCleanupAssertion().ConfigMapDoesNotExist(item.Name)
	}

	for _, item := range secretList.Items {
		t.Logf("Cleaning up build-time Secret %s", item.Name)
		require.NoError(t, DeleteObject(context.TODO(), t, &item, cs.CoreV1Interface.Secrets(ctrlcommon.MCONamespace)))
		newCleanupAssertion().SecretDoesNotExist(item.Name)
	}

	// Clean up inspect MC if it exists
	machineConfig, err := cs.MachineConfigs().Get(context.TODO(), InspectMC, metav1.GetOptions{})
	if err == nil {
		t.Logf("Cleaning up MachineConfig %q", InspectMC)
		require.NoError(t, DeleteObject(context.TODO(), t, machineConfig, cs.MachineConfigs()))
		newCleanupAssertion().MachineConfigDoesNotExist(machineConfig)
	}
}

type Deleter interface {
	Delete(context.Context, string, metav1.DeleteOptions) error
}

type KubeObject interface {
	runtime.Object
	GetName() string
}

func DeleteObject(ctx context.Context, t *testing.T, obj KubeObject, deleter Deleter) error {
	return DeleteObjectWithOpts(ctx, t, obj, deleter, metav1.DeleteOptions{})
}

func DeleteObjectWithOpts(ctx context.Context, t *testing.T, obj KubeObject, deleter Deleter, opts metav1.DeleteOptions) error {
	kind, err := utils.GetKindForObject(obj)
	if err != nil && kind == "" {
		kind = "<unknown>"
	}

	err = deleter.Delete(ctx, obj.GetName(), opts)

	if err == nil {
		t.Logf("Cleaned up %s %q", kind, obj.GetName())
		return nil
	}

	if k8serrors.IsNotFound(err) {
		t.Logf("%s %q already cleaned up", kind, obj.GetName())
		return nil
	}

	return err
}

func CleanupDigestConfigMap(t *testing.T, cs *framework.ClientSet, mosb *mcfgv1.MachineOSBuild) error {
	cm, err := cs.CoreV1Interface.ConfigMaps(ctrlcommon.MCONamespace).Get(context.TODO(), utils.GetDigestConfigMapName(mosb), metav1.GetOptions{})
	if err == nil {
		return DeleteObject(context.TODO(), t, cm, cs.CoreV1Interface.ConfigMaps(ctrlcommon.MCONamespace))
	}
	if k8serrors.IsNotFound(err) {
		t.Logf("%s already cleaned up", utils.GetDigestConfigMapName(mosb))
		return nil
	}
	return err
}

// Determines where to write the build logs in the event of a failure.
// ARTIFACT_DIR is a well-known env var provided by the OpenShift CI system.
// Writing to the path in this env var will ensure that any files written to
// that path end up in the OpenShift CI GCP bucket for later viewing.
//
// If this env var is not set, these files will be written to the current
// working directory.
func GetBuildArtifactDir(t *testing.T) string {
	artifactDir := os.Getenv("ARTIFACT_DIR")
	if artifactDir != "" {
		return artifactDir
	}

	cwd, err := os.Getwd()
	require.NoError(t, err)
	return cwd
}

// Writes any ephemeral build objects to disk as YAML files.
func WriteBuildArtifactsToFiles(t *testing.T, cs *framework.ClientSet) {
	lo := metav1.ListOptions{
		LabelSelector: utils.OSBuildSelector().String(),
	}

	archiveName := fmt.Sprintf("%s-build-artifacts.tar.gz", helpers.SanitizeTestName(t))

	archive, err := helpers.NewArtifactArchive(t, archiveName)
	require.NoError(t, err)

	err = aggerrs.NewAggregate([]error{
		WriteConfigMapsToFile(t, cs, lo, archive.StagingDir()),
		WriteBuildPodsToFile(t, cs, lo, archive.StagingDir()),
		WriteMachineOSBuildsToFile(t, cs, archive.StagingDir()),
		WriteMachineOSConfigsToFile(t, cs, archive.StagingDir()),
	})

	require.NoError(t, err, "could not write build artifacts to files, got: %s", err)

	require.NoError(t, archive.WriteArchive(), "could not write archive")
}

// Writes all MachineOSBuilds to a file.
func WriteMachineOSBuildsToFile(t *testing.T, cs *framework.ClientSet, archiveDir string) error {
	mosbList, err := cs.MachineconfigurationV1Interface.MachineOSBuilds().List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		return err
	}

	if len(mosbList.Items) == 0 {
		t.Logf("No MachineOSBuilds to write")
		return nil
	}

	return DumpObjectToYAMLFile(mosbList, filepath.Join(archiveDir, "machineosbuilds.yaml"))
}

// Writes all MachineOSConfigs to a file.
func WriteMachineOSConfigsToFile(t *testing.T, cs *framework.ClientSet, archiveDir string) error {
	moscList, err := cs.MachineconfigurationV1Interface.MachineOSConfigs().List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		return err
	}

	if len(moscList.Items) == 0 {
		t.Logf("No MachineOSConfigs to write")
		return nil
	}

	return DumpObjectToYAMLFile(moscList, filepath.Join(archiveDir, "machineosconfigs.yaml"))
}

// Writes all ConfigMaps that match the OS Build labels to files.
func WriteConfigMapsToFile(t *testing.T, cs *framework.ClientSet, lo metav1.ListOptions, archiveDir string) error {
	cmList, err := cs.CoreV1Interface.ConfigMaps(ctrlcommon.MCONamespace).List(context.TODO(), lo)

	if err != nil {
		return err
	}

	if len(cmList.Items) == 0 {
		t.Logf("No ConfigMaps matching label selector %q found", lo.LabelSelector)
		return nil
	}

	return DumpObjectToYAMLFile(cmList, filepath.Join(archiveDir, "configmaps.yaml"))
}

// Wrttes all pod specs that match the OS Build labels to files.
func WriteBuildPodsToFile(t *testing.T, cs *framework.ClientSet, lo metav1.ListOptions, archiveDir string) error {
	podList, err := cs.CoreV1Interface.Pods(ctrlcommon.MCONamespace).List(context.TODO(), lo)
	if err != nil {
		return err
	}

	if len(podList.Items) == 0 {
		t.Logf("No pods matching label selector %q found", lo.LabelSelector)
		return nil
	}

	return DumpObjectToYAMLFile(podList, filepath.Join(archiveDir, "pods.yaml"))
}

// Dumps a struct to the provided filename in YAML format, creating any
// parent directories as needed.
func DumpObjectToYAMLFile(obj any, filename string) error {
	if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
		return err
	}

	out, err := yaml.Marshal(obj)
	if err != nil {
		return err
	}

	return os.WriteFile(filename, out, 0o755)
}

// Streams the logs from the Machine OS Builder pod containers to a set of
// files. This can provide a valuable window into how / why the e2e test suite
// failed.
func StreamMachineOSBuilderPodLogsToFile(ctx context.Context, t *testing.T, cs *framework.ClientSet, dirPath string) error {
	pods, err := cs.CoreV1Interface.Pods(ctrlcommon.MCONamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "k8s-app=machine-os-builder",
	})

	require.NoError(t, err)

	mobPod := &pods.Items[0]
	return StreamPodContainerLogsToFile(ctx, t, cs, mobPod, dirPath)
}

// Streams the logs for all of the containers running in the build pod. The pod
// logs can provide a valuable window into how / why a given build failed.
func StreamBuildPodLogsToFile(ctx context.Context, t *testing.T, cs *framework.ClientSet, mosb *mcfgv1.MachineOSBuild, dirPath string) error {
	jobName := mosb.Status.Builder.Job.Name

	pod, err := GetPodFromJob(ctx, cs, jobName)
	if err != nil {
		return err
	}

	return StreamPodContainerLogsToFile(ctx, t, cs, pod, dirPath)
}

// Returns a list of pods that match a given job name.
func ListPodsForJob(ctx context.Context, cs *framework.ClientSet, jobName string) (*corev1.PodList, error) {
	job, err := cs.BatchV1Interface.Jobs(ctrlcommon.MCONamespace).Get(ctx, jobName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("could not get job %s: %w", job, err)
	}

	podList, err := cs.CoreV1Interface.Pods(ctrlcommon.MCONamespace).List(ctx, metav1.ListOptions{LabelSelector: fmt.Sprintf("controller-uid=%s", job.UID)})
	if err != nil {
		return nil, fmt.Errorf("could not get pods with job label %s: %w", jobName, err)
	}

	return podList, nil
}

// Retrieves the currently running build pod for a given job name.
func GetPodFromJob(ctx context.Context, cs *framework.ClientSet, jobName string) (*corev1.Pod, error) {
	podList, err := ListPodsForJob(ctx, cs, jobName)
	if err != nil {
		return nil, fmt.Errorf("could not list pods for job %s: %w", jobName, err)
	}

	if podList != nil {
		if len(podList.Items) == 1 {
			return &podList.Items[0], nil
		}

		// this is needed when we test the case for a new pod being created after deleting the existing one
		// as sometimes it takes time for the old pod to be completely deleted
		for _, pod := range podList.Items {
			if IsBuildPodRunning(&pod) {
				return &pod, nil
			}
		}
	}

	return nil, fmt.Errorf("no pod found for job %s", jobName)
}

// Determines if a build pod is running by first examining the init container
// statuses and then the main container statuses.
func IsBuildPodRunning(pod *corev1.Pod) bool {
	for _, status := range pod.Status.InitContainerStatuses {
		if status.State.Running != nil {
			return true
		}
	}

	for _, status := range pod.Status.ContainerStatuses {
		if status.State.Running != nil {
			return true
		}
	}

	return false
}

// getJobForMOSB returns the name of the job that was created for the given MOSB by comparing the job UID
// to the UID stored in the MOSB annotation
func GetJobForMOSB(ctx context.Context, cs *framework.ClientSet, build *mcfgv1.MachineOSBuild) (string, error) {
	jobName := ""
	mosbJobUID := ""

	for mosbJobUID == "" {
		mosb, err := cs.MachineconfigurationV1Interface.MachineOSBuilds().Get(ctx, build.Name, metav1.GetOptions{})
		if err != nil {
			return jobName, fmt.Errorf("could not get MachineOSBuild %s: %w", build.Name, err)
		}
		if mosb.GetAnnotations()[constants.JobUIDAnnotationKey] != "" {
			mosbJobUID = mosb.GetAnnotations()[constants.JobUIDAnnotationKey]
			break
		}
		time.Sleep(1 * time.Second)
	}

	for jobName == "" {
		jobs, err := cs.BatchV1Interface.Jobs(ctrlcommon.MCONamespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return jobName, fmt.Errorf("could not get list of jobs: %w", err)
		}
		for _, job := range jobs.Items {
			if string(job.UID) == mosbJobUID {
				jobName = job.Name
				break
			}
		}
		time.Sleep(1 * time.Second)
	}
	return jobName, nil
}

// Attaches a follower to each of the containers within a given pod in order to
// stream their logs to disk for future debugging.
func StreamPodContainerLogsToFile(ctx context.Context, t *testing.T, cs *framework.ClientSet, pod *corev1.Pod, dirPath string) error {
	errGroup, egCtx := errgroup.WithContext(ctx)

	// Stream logs from init containers
	for _, container := range pod.Spec.InitContainers {
		pod := pod.DeepCopy()

		errGroup.Go(func() error {
			return StreamContainerLogToFile(egCtx, t, cs, pod, container, dirPath)
		})
	}

	// Stream logs from regular containers
	for _, container := range pod.Spec.Containers {
		pod := pod.DeepCopy()

		// Because we follow the logs for each container in a build pod, this
		// blocks the current Goroutine. So we run each log stream operation in a
		// separate Goroutine to avoid blocking the main Goroutine.
		errGroup.Go(func() error {
			return StreamContainerLogToFile(egCtx, t, cs, pod, container, dirPath)
		})
	}

	// Only propagate errors that are not a context cancellation.
	if err := errGroup.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}

	return nil
}

// Streams the logs for a given container to a file.
func StreamContainerLogToFile(ctx context.Context, t *testing.T, cs *framework.ClientSet, pod *corev1.Pod, container corev1.Container, dirPath string) error {
	// Wait for the container to be ready to stream logs
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			logger, err := cs.CoreV1Interface.Pods(ctrlcommon.MCONamespace).GetLogs(pod.Name, &corev1.PodLogOptions{
				Container: container.Name,
				Follow:    true,
			}).Stream(ctx)

			if err != nil {
				// If the container is waiting to start (e.g., PodInitializing), wait and retry
				if strings.Contains(err.Error(), "waiting to start") || strings.Contains(err.Error(), "PodInitializing") {
					time.Sleep(5 * time.Second)
					continue
				}
				return fmt.Errorf("could not get logs for container %s in pod %s: %w", container.Name, pod.Name, err)
			}
			defer logger.Close()

			filename := filepath.Join(dirPath, fmt.Sprintf("%s-%s-%s.log", t.Name(), pod.Name, container.Name))

			file, err := os.Create(filename)
			if err != nil {
				return err
			}

			defer file.Close()

			t.Logf("Streaming pod (%s) container (%s) logs to %s", pod.Name, container.Name, filename)
			if _, err := io.Copy(file, logger); err != nil {
				return fmt.Errorf("could not write pod logs to %s: %w", filename, err)
			}

			return nil
		}
	}
}

// Skips a given test if it is detected that the cluster is running OKD. We
// skip these tests because they're either irrelevant for OKD or would fail.
func SkipOnOKD(t *testing.T) {
	cs := framework.NewClientSet("")

	isOKD, err := helpers.IsOKDCluster(cs)
	require.NoError(t, err)

	if isOKD {
		t.Logf("OKD detected, skipping test %s", t.Name())
		t.Skip()
	}
}

func SkipOnOCP(t *testing.T) {
	cs := framework.NewClientSet("")
	isOKD, err := helpers.IsOKDCluster(cs)
	require.NoError(t, err)

	if !isOKD {
		t.Logf("OCP detected, skipping test %s", t.Name())
		t.Skip()
	}
}

// Extracts the contents of a directory within a given container to a temporary
// directory. Next, it loads them into a bytes map keyed by filename. It does
// not handle nested directories, so use with caution.
func ConvertFilesFromContainerImageToBytesMap(t *testing.T, pullspec, containerFilepath string) map[string][]byte {
	tempDir := t.TempDir()

	path := fmt.Sprintf("%s:%s", containerFilepath, tempDir)
	cmd := exec.Command("oc", "image", "extract", pullspec, "--path", path)
	t.Logf("Extracting files under %q from %q to %q; running %s", containerFilepath, pullspec, tempDir, cmd.String())
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	require.NoError(t, cmd.Run())

	out := map[string][]byte{}

	isCentosImage := strings.Contains(pullspec, "centos")

	err := filepath.Walk(tempDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		if info.IsDir() {
			return nil
		}

		contents, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		if isCentosImage {
			contents = bytes.ReplaceAll(contents, []byte("$stream"), []byte("9-stream"))
		}

		// Replace $stream with 9-stream in any of the Centos repo content we pulled.
		out[filepath.Base(path)] = contents
		return nil
	})

	require.NoError(t, err)

	return out
}

// Skips the test if the entitlement secret is not present.
func SkipIfEntitlementNotPresent(t *testing.T, cs *framework.ClientSet) {

	_, err := cs.CoreV1Interface.Secrets(constants.EtcPkiEntitlementSecretName).Get(context.TODO(), ctrlcommon.OpenshiftConfigManagedNamespace, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		t.Logf("Secret %q not found in %q, skipping test", constants.EtcPkiEntitlementSecretName, ctrlcommon.OpenshiftConfigManagedNamespace)
		t.Skip()
		return
	}
	// No other errors are expected.
	require.NoError(t, err)
}

// Uses the centos stream 9 container and extracts the contents of both the
// /etc/yum.repos.d and /etc/pki/rpm-gpg directories and injects those into a
// ConfigMap and Secret, respectively. This is so that the build process will
// consume those objects as part of the build process, injecting them into the
// build context.
func InjectYumRepos(t *testing.T, cs *framework.ClientSet, skipCleanupAlways, skipCleanupOnlyAfterFailure bool) func() {
	tempDir := t.TempDir()

	yumReposPath := filepath.Join(tempDir, "yum-repos-d")
	require.NoError(t, os.MkdirAll(yumReposPath, 0o755))

	centosPullspec := "quay.io/centos/centos:stream9"
	yumReposContents := ConvertFilesFromContainerImageToBytesMap(t, centosPullspec, "/etc/yum.repos.d/")
	rpmGpgContents := ConvertFilesFromContainerImageToBytesMap(t, centosPullspec, "/etc/pki/rpm-gpg/")

	configMapCleanupFunc := CreateConfigMap(t, cs, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "etc-yum-repos-d",
			Namespace: ctrlcommon.MCONamespace,
		},
		// Note: Even though the BuildController retrieves this ConfigMap, it only
		// does so to determine whether or not it is present. It does not look at
		// its contents. For that reason, we can use the BinaryData field here
		// because the Build Pod will use its contents the same regardless of
		// whether its string data or binary data.
		BinaryData: yumReposContents,
	}, skipCleanupAlways, skipCleanupOnlyAfterFailure)

	secretCleanupFunc := CreateSecret(t, cs, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "etc-pki-rpm-gpg",
			Namespace: ctrlcommon.MCONamespace,
		},
		Data: rpmGpgContents,
	}, skipCleanupAlways, skipCleanupOnlyAfterFailure)

	return MakeIdempotentAndRegister(t, skipCleanupAlways, skipCleanupOnlyAfterFailure, func() {
		configMapCleanupFunc()
		secretCleanupFunc()
	})
}

func NewMachineConfig(name, pool string) *mcfgv1.MachineConfig {
	mode := 420
	testfiledata := fmt.Sprintf("data:,%s-%s", name, pool)
	path := fmt.Sprintf("/etc/%s-%s", name, pool)
	file := ign3types.File{
		Node: ign3types.Node{
			Path: path,
		},
		FileEmbedded1: ign3types.FileEmbedded1{
			Contents: ign3types.Resource{
				Source: &testfiledata,
			},
			Mode: &mode,
		},
	}

	return helpers.NewMachineConfig(name, helpers.MCLabelForRole(pool), "", []ign3types.File{file})
}

// newMachineConfigWithExtensions returns the same base MC, but adds the given extensions to trigger an image rebuild
func NewMachineConfigTriggersImageRebuild(name, pool string, exts []string) *mcfgv1.MachineConfig {
	mc := NewMachineConfig(name, pool)
	mc.Spec.Extensions = append(mc.Spec.Extensions, exts...)
	return mc
}

// NewMachineConfigWithStorageSections returns a MC that includes storage.disks
// and storage.filesystems sections. These are install-time-only sections that
// the MCD cannot reconcile at runtime. This is useful for testing the OCL
// revert path with irreconcilable storage sections present in the rendered config.
func NewMachineConfigWithStorageSections(name, pool string) *mcfgv1.MachineConfig {
	mc := NewMachineConfig(name, pool)

	ignCfg, err := ctrlcommon.ParseAndConvertConfig(mc.Spec.Config.Raw)
	if err != nil {
		panic(fmt.Sprintf("failed to parse Ignition config: %v", err))
	}

	ignCfg.Storage.Disks = []ign3types.Disk{
		{Device: "/dev/test-ocl-revert"},
	}
	format := "xfs"
	ignCfg.Storage.Filesystems = []ign3types.Filesystem{
		{Device: "/dev/test-ocl-revert-part1", Path: helpers.StrToPtr("/var/lib/test-ocl-revert"), Format: &format},
	}

	mc.Spec.Config.Raw = helpers.MarshalOrDie(ignCfg)
	return mc
}

// newMachineConfigWithKernelType returns the same base MC, but adds the given kernel
func NewMachineConfigWithKernelType(name, pool, kernelType string) *mcfgv1.MachineConfig {
	mc := NewMachineConfig(name, pool)
	mc.Spec.KernelType = kernelType
	return mc
}

func CompareKernelType(t *testing.T, foundKernel, requiredKernelType string) bool {
	switch requiredKernelType {
	case ctrlcommon.KernelTypeDefault:
		return !strings.Contains(foundKernel, "rt") && !strings.Contains(foundKernel, "64k")
	case ctrlcommon.KernelTypeRealtime:
		return strings.Contains(foundKernel, "rt")
	case ctrlcommon.KernelType64kPages:
		return strings.Contains(foundKernel, "64k")
	default:
		t.Logf("Unsupported kernel type requested in MC %s", requiredKernelType)
		return false
	}
}

// Gets an override image pullspec for TestGracefulBuildFailureRecovery. We
// override this option to produce a faster test failure since the image we
// select will both be smaller than the OS image as well as not contain the
// required binaries such as Ignition, rpm-ostree, etc.
//
// This will use the MCO's image from the machine-config-operator-images
// ConfigMap if it is found to be a digested image. Otherwise, it will get the
// digested image pullspec for registry.fedoraproject.org/fedora:latest. The
// reason why we look up that image is because it does not require a pull
// secret in order to get its digest, which the BaseOSImagePullspec field
// requires.
func GetImagePullspecForFailureTest(ctx context.Context, cs *framework.ClientSet) (string, error) {
	images, err := ctrlcommon.GetImagesConfig(ctx, cs.GetKubeclient())
	if err != nil {
		return "", err
	}

	parsed, err := docker.ParseReference("//" + images.MachineConfigOperator)
	if err != nil {
		return "", err
	}

	switch parsed.DockerReference().(type) {
	case reference.Digested:
		return images.MachineConfigOperator, nil
	case reference.Tagged:
		return ResolveTaggedPullspecToDigestedPullspec(ctx, "registry.fedoraproject.org/fedora:latest")
	default:
		return "", fmt.Errorf("unknown image reference spec %q", images.MachineConfigOperator)
	}
}

func GetBadContainerFileForFailureTest() []mcfgv1.MachineOSContainerfile {
	return []mcfgv1.MachineOSContainerfile{{
		ContainerfileArch: mcfgv1.NoArch,
		Content:           "THIS IS A BAD CONTAINERFILE",
	}}
}

// Talks to an image registry to get the digested image pullspec for the
// supplied image pullspec. Note: Only supports public image registries. This
// is the same as doing:
// $ skopeo inspect docker://image-pullspec | jq '.Digest'
func ResolveTaggedPullspecToDigestedPullspec(ctx context.Context, pullspec string) (string, error) {
	sysCtx := &types.SystemContext{}

	tagged, err := docker.ParseReference("//" + pullspec)
	if err != nil {
		return "", err
	}

	digest, err := docker.GetDigest(ctx, sysCtx, tagged)
	if err != nil {
		return "", err
	}

	canonical, err := reference.WithDigest(reference.TrimNamed(tagged.DockerReference()), digest)
	if err != nil {
		return "", err
	}

	return canonical.String(), nil
}

// TODO: Deduplicate this definition from machine-config-operator/devex/internal/pkg/rollout/rollout.go
// Having "internal" in the module path prevents us from reusing it here since
// it is internal to the devex directory.
func SetDeploymentReplicas(t *testing.T, cs *framework.ClientSet, deployment metav1.ObjectMeta, replicas int32) error {
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		t.Logf("Setting replicas for %s/%s to %d", deployment.Namespace, deployment.Name, replicas)
		scale, err := cs.AppsV1Interface.Deployments(deployment.Namespace).GetScale(context.TODO(), deployment.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}

		scale.Spec.Replicas = replicas

		_, err = cs.AppsV1Interface.Deployments(deployment.Namespace).UpdateScale(context.TODO(), deployment.Name, scale, metav1.UpdateOptions{})
		return err
	})
}

// Scales down the machine-os-builder, machine-config-opreator, and
// cluster-version-operator deployments. Registers and returns an idempotent
// function that will scale the deployments back to their original values.
func ScaleDownDeployments(t *testing.T, cs *framework.ClientSet) func() {
	deployments := []metav1.ObjectMeta{
		// Scale down the cluster-version-operator since it could set the desired
		// replicas for the MCO to 1.
		{
			Name:      "cluster-version-operator",
			Namespace: "openshift-cluster-version",
		},
		// Scale down the machine-config-operator since it could set the desired
		// replicas for the build controller to 1.
		{
			Name:      "machine-config-operator",
			Namespace: ctrlcommon.MCONamespace,
		},
		// Scale down the machine-os-builder since we want to simulate its pod
		// being rescheduled.
		{
			Name:      "machine-os-builder",
			Namespace: ctrlcommon.MCONamespace,
		},
	}

	restoreFuncs := []func(){}

	for _, deployment := range deployments {
		restoreFuncs = append(restoreFuncs, ScaleDownDeployment(t, cs, deployment))
	}

	return helpers.MakeIdempotentAndRegister(t, func() {
		// Restore the deployments in the reverse order by which we disabled them.
		// Not really necessary, but we want to ensure that the machine-os-builder
		// deployment starts back up as soon as possible.
		slices.Reverse(restoreFuncs)

		for _, restoreFunc := range restoreFuncs {
			restoreFunc()
		}
	})
}

// Scales down a given deployment unless that deployment is already set to zero
// replicas, in which case it no-ops. Registers and returns an idempotent
// restoral function that will revert the deployment back to its original
// setting.
func ScaleDownDeployment(t *testing.T, cs *framework.ClientSet, deployment metav1.ObjectMeta) func() {
	ctx := context.TODO()

	originalDeployment, err := cs.AppsV1Interface.Deployments(deployment.Namespace).Get(ctx, deployment.Name, metav1.GetOptions{})
	require.NoError(t, err)

	originalReplicas := *originalDeployment.Spec.Replicas

	// We check if the original replica count is zero. This is because it is very
	// common for a dev sandbox cluster to at least have the CVO disabled.
	if originalReplicas == 0 {
		t.Logf("Original replica count for deployment %s/%s set to 0, skipping scale down", deployment.Namespace, deployment.Name)

		return helpers.MakeIdempotentAndRegister(t, func() {
			t.Logf("Original replica count for deployment %s/%s set to 0, skipping restore", deployment.Namespace, deployment.Name)
		})
	}

	require.NoError(t, SetDeploymentReplicas(t, cs, deployment, 0))

	return helpers.MakeIdempotentAndRegister(t, func() {
		require.NoError(t, SetDeploymentReplicas(t, cs, deployment, originalReplicas))
	})
}

// forceMachineOSBuildToFail() repeatedly deletes the build pod associated
// with the given MachineOSBuild so that the job will fail.
func ForceMachineOSBuildToFail(ctx context.Context, t *testing.T, cs *framework.ClientSet, mosb *mcfgv1.MachineOSBuild) error {
	start := time.Now()

	jobName, err := GetJobForMOSB(ctx, cs, mosb)
	if err != nil {
		return fmt.Errorf("could not identify job for MachineOSBuild %s: %w", mosb.Name, err)
	}

	t.Logf("Found job %s for MachineOSBuild %s, will delete pods belonging to this job to cause build failure", jobName, mosb.Name)

	return wait.PollUntilContextTimeout(ctx, 1*time.Second, 5*time.Minute, true, func(ctx context.Context) (bool, error) {
		job, err := cs.BatchV1Interface.Jobs(ctrlcommon.MCONamespace).Get(ctx, jobName, metav1.GetOptions{})
		if err != nil {
			return false, fmt.Errorf("could not get job %s for MachineOSBuild %s: %w", jobName, mosb.Name, err)
		}

		for _, condition := range job.Status.Conditions {
			if condition.Reason == batchv1.JobReasonBackoffLimitExceeded && condition.Status == corev1.ConditionTrue {
				t.Logf("Job %s has indicated failure after %s", jobName, time.Since(start))
				return true, nil
			}
		}

		podList, err := ListPodsForJob(ctx, cs, jobName)
		if err != nil {
			return false, fmt.Errorf("could not list pods for job %s: %w", jobName, err)
		}

		for _, pod := range podList.Items {
			if pod.DeletionTimestamp == nil {
				t.Logf("Deleting pod %s belonging to job %s", pod.Name, jobName)
				if err := cs.CoreV1Interface.Pods(ctrlcommon.MCONamespace).Delete(ctx, pod.Name, metav1.DeleteOptions{}); err != nil {
					return false, fmt.Errorf("could not delete pod %s: %w", pod.Name, err)
				}
			}
		}

		return false, nil
	})
}
