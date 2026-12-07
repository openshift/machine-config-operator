package certrotationcontroller

import (
	"context"
	"encoding/json"
	"errors"
	"time"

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

func isUserDataSecret(secret corev1.Secret) bool {
	_, hasDerivedFromConfigMapLabel := secret.Labels[ctrlcommon.MachineConfigServerCAManagedByConfigMapKey]
	if hasDerivedFromConfigMapLabel {
		return false
	}
	// These secrets don't really have a label or not, so the determining factor is if they:
	// 1. have a userData field
	// 2. is an ignition config
	userData, exists := secret.Data[ctrlcommon.UserDataKey]
	if !exists {
		return false
	}
	// userData is an ignition config. To save the effort of multiple-version parsing, just parse it as a json
	var userDataIgn interface{}
	if err := json.Unmarshal(userData, &userDataIgn); err != nil {
		klog.Errorf("failed to unmarshal decoded user-data to json (secret %s): %v, skipping secret", secret.Name, err)
		return false
	}

	_, isIgn, err := unstructured.NestedMap(userDataIgn.(map[string]interface{}), ctrlcommon.IgnFieldIgnition)
	if !isIgn || err != nil {
		// Didn't find ignition in user-data, warn but continue
		klog.Infof("Unable to find ignition in user-data, skipping secret %s", secret.Name)
		return false
	}
	return true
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
