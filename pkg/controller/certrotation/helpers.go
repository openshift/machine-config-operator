package certrotationcontroller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/vincent-petithory/dataurl"

	machinev1beta1 "github.com/openshift/api/machine/v1beta1"
	machineclientset "github.com/openshift/client-go/machine/clientset/versioned"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// Cluster API resources whose presence means the cluster provisions machines from
// user-data secrets that this controller keeps up to date.
var (
	capiMachineSetGVR        = clusterv1.GroupVersion.WithResource("machinesets")
	capiMachineDeploymentGVR = clusterv1.GroupVersion.WithResource("machinedeployments")
)

// userDataKeyForSecret returns the data key that holds the ignition stub of a user-data secret,
// and false if the secret cannot be a user-data secret.
func userDataKeyForSecret(secret *corev1.Secret) (string, bool) {
	switch secret.Namespace {
	case ctrlcommon.MachineAPINamespace:
		return ctrlcommon.UserDataKey, true
	case ctrlcommon.ClusterAPINamespace:
		// Cluster API bootstrap data secrets declare the format of their data. Other secrets in this
		// namespace, such as the cluster kubeconfig, also use the same data key but are not ignition.
		if string(secret.Data[ctrlcommon.CAPIUserDataFormatKey]) != ctrlcommon.CAPIUserDataFormatIgnition {
			return "", false
		}
		return ctrlcommon.CAPIUserDataKey, true
	default:
		return "", false
	}
}

func isUserDataSecret(secret corev1.Secret) bool {
	_, hasDerivedFromConfigMapLabel := secret.Labels[ctrlcommon.MachineConfigServerCAManagedByConfigMapKey]
	if hasDerivedFromConfigMapLabel {
		return false
	}
	// These secrets don't really have a label or not, so the determining factor is if they:
	// 1. have a user data field (userData for Machine API, value with an ignition format for Cluster API)
	// 2. is an ignition config
	userDataKey, ok := userDataKeyForSecret(&secret)
	if !ok {
		return false
	}
	userData, exists := secret.Data[userDataKey]
	if !exists {
		return false
	}
	// userData is an ignition config. To save the effort of multiple-version parsing, just parse it as a json
	var userDataIgn interface{}
	if err := json.Unmarshal(userData, &userDataIgn); err != nil {
		klog.Errorf("failed to unmarshal decoded user-data to json (secret %s/%s): %v, skipping secret", secret.Namespace, secret.Name, err)
		return false
	}
	userDataIgnMap, ok := userDataIgn.(map[string]interface{})
	if !ok {
		klog.Infof("user-data is not a JSON object, skipping secret %s/%s", secret.Namespace, secret.Name)
		return false
	}

	_, isIgn, err := unstructured.NestedMap(userDataIgnMap, ctrlcommon.IgnFieldIgnition)
	if !isIgn || err != nil {
		// Didn't find ignition in user-data, warn but continue
		klog.Infof("Unable to find ignition in user-data, skipping secret %s/%s", secret.Namespace, secret.Name)
		return false
	}
	return true
}

// setIgnitionCA returns the given ignition stub with its certificate authority replaced by the given
// CA bundle. Stubs with no or several certificate authorities cannot be modified automatically.
func setIgnitionCA(userData, caData []byte) ([]byte, error) {
	var userDataIgn interface{}
	if err := json.Unmarshal(userData, &userDataIgn); err != nil {
		return nil, fmt.Errorf("failed to unmarshal decoded user-data to json: %w", err)
	}
	userDataIgnMap, ok := userDataIgn.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("user-data is not a JSON object")
	}

	ignCAPath := []string{ctrlcommon.IgnFieldIgnition, "security", "tls", "certificateAuthorities"}
	caSlice, found, err := unstructured.NestedFieldNoCopy(userDataIgnMap, ignCAPath...)
	if err != nil {
		return nil, fmt.Errorf("failed to find certificateauthorities field in ignition: %w", err)
	}
	if !found {
		return nil, fmt.Errorf("certificateauthorities field not found in ignition")
	}
	cas, ok := caSlice.([]interface{})
	if !ok || len(cas) == 0 {
		return nil, fmt.Errorf("no CA found in certificateauthorities field in ignition")
	}
	if len(cas) > 1 {
		return nil, fmt.Errorf("additional CAs detected, cannot modify automatically. Aborting")
	}
	ca, ok := cas[0].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("unexpected certificateauthorities entry in ignition")
	}
	ca[ctrlcommon.IgnFieldSource] = dataurl.EncodeBytes(caData)

	updatedIgnition, err := json.Marshal(userDataIgnMap)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal updated ignition back to json: %w", err)
	}
	return updatedIgnition, nil
}

// hasFunctionalMachineAPI returns true if there is at least one Machine API MachineSet in the Machine
// API namespace. The list call gets its own listTimeout, derived from ctx.
func hasFunctionalMachineAPI(ctx context.Context, machineClient machineclientset.Interface, listTimeout time.Duration) bool {
	listCtx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	// Only existence matters, so avoid fetching the whole list
	machinesets, err := machineClient.MachineV1beta1().MachineSets(ctrlcommon.MachineAPINamespace).List(listCtx, metav1.ListOptions{Limit: 1})
	// If we can't list machinesets, we consider the Machine API non-functional
	if err != nil {
		logMachineResourceListError(machinev1beta1.Resource("machinesets"), ctrlcommon.MachineAPINamespace, err)
		return false
	}
	// If there are any machinesets, we consider the Machine API functional
	return len(machinesets.Items) != 0
}

// hasFunctionalClusterAPI returns true if there is at least one Cluster API MachineSet or
// MachineDeployment in the Cluster API namespace. Any error, including the Cluster API CRDs
// not being installed, means Cluster API is not considered functional. Each list call gets its
// own listTimeout, derived from ctx, so that one stalled list does not starve the next one.
func hasFunctionalClusterAPI(ctx context.Context, dynamicClient dynamic.Interface, listTimeout time.Duration) bool {
	for _, gvr := range []schema.GroupVersionResource{capiMachineSetGVR, capiMachineDeploymentGVR} {
		if hasClusterAPIResource(ctx, dynamicClient, gvr, listTimeout) {
			return true
		}
	}
	return false
}

// hasClusterAPIResource returns true if there is at least one of the given Cluster API resource in
// the Cluster API namespace, listing it within listTimeout.
func hasClusterAPIResource(ctx context.Context, dynamicClient dynamic.Interface, gvr schema.GroupVersionResource, listTimeout time.Duration) bool {
	listCtx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	// Only existence matters, so avoid fetching the whole list
	list, err := dynamicClient.Resource(gvr).Namespace(ctrlcommon.ClusterAPINamespace).List(listCtx, metav1.ListOptions{Limit: 1})
	if err != nil {
		logMachineResourceListError(gvr.GroupResource(), ctrlcommon.ClusterAPINamespace, err)
		return false
	}
	return len(list.Items) != 0
}

// logMachineResourceListError logs a failure to list machine management resources. These lists
// are retried periodically, so expected failures are only logged at a debug level: the CRDs are
// missing on clusters that do not have that API, and the context is cancelled on shutdown.
func logMachineResourceListError(resource schema.GroupResource, namespace string, err error) {
	if k8serrors.IsNotFound(err) || errors.Is(err, context.Canceled) {
		klog.V(4).Infof("Unable to list %s in namespace %s: %v", resource, namespace, err)
		return
	}
	klog.Warningf("Error listing %s in namespace %s: %v", resource, namespace, err)
}
