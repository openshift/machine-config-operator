package integration

import (
	"context"
	"fmt"
	"time"

	g "github.com/onsi/ginkgo/v2"
	o "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	exutil "github.com/openshift/machine-config-operator/test/extended-priv/util"
)

const mcoNamespace = "openshift-machine-config-operator"

var (
	machineConfigPools = schema.GroupVersionResource{
		Group: "machineconfiguration.openshift.io", Version: "v1", Resource: "machineconfigpools",
	}
	clusterOperators = schema.GroupVersionResource{
		Group: "config.openshift.io", Version: "v1", Resource: "clusteroperators",
	}
)

var _ = g.Describe("[sig-mco][Suite:openshift/machine-config-operator/integration] MCO integration", func() {
	defer g.GinkgoRecover()

	g.It("smoke: a bare cluster", g.Label("kit.group:smoke"), func() {
		env, err := EnsureBareEnvironment("bare")
		o.Expect(err).NotTo(o.HaveOccurred(), "failed to ensure the bare environment")

		kube, _, err := env.Clients()
		o.Expect(err).NotTo(o.HaveOccurred())

		exutil.By("checking the cluster answers and has nodes")
		nodes, err := kube.CoreV1().Nodes().List(context.Background(), metav1.ListOptions{})
		o.Expect(err).NotTo(o.HaveOccurred())
		o.Expect(nodes.Items).NotTo(o.BeEmpty())
		exutil.By(fmt.Sprintf("cluster %s has %d nodes", env.Cluster, len(nodes.Items)))

		exutil.By("checking nothing was deployed on it")
		pods, err := kube.CoreV1().Pods(mcoNamespace).List(context.Background(), metav1.ListOptions{})
		if err == nil {
			o.Expect(pods.Items).To(o.BeEmpty(), "the bare environment should carry nothing")
		}
	})

	g.It("the MCO deployed from the payload turns healthy", g.Label("kit.group:smoke"), func() {
		env, err := EnsureEnvironment("default", "")
		o.Expect(err).NotTo(o.HaveOccurred(), "failed to ensure the default environment")

		_, dyn, err := env.Clients()
		o.Expect(err).NotTo(o.HaveOccurred())

		exutil.By("waiting for the MachineConfigPools to be updated")
		o.Eventually(func() (bool, error) {
			return allPoolsUpdated(dyn)
		}, 15*time.Minute, 10*time.Second).Should(o.BeTrue(),
			"the MachineConfigPools never updated")

		exutil.By("waiting for the machine-config ClusterOperator to be healthy")
		o.Eventually(func() (bool, error) {
			return clusterOperatorHealthy(dyn)
		}, 15*time.Minute, 10*time.Second).Should(o.BeTrue(),
			"the machine-config ClusterOperator never turned healthy")
	})
})

// allPoolsUpdated reports whether at least one MachineConfigPool exists and
// all of them are Updated.
func allPoolsUpdated(dyn dynamic.Interface) (bool, error) {
	pools, err := dyn.Resource(machineConfigPools).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		return false, err
	}
	if len(pools.Items) == 0 {
		return false, nil
	}
	for _, pool := range pools.Items {
		if status, ok := conditionStatus(&pool, "Updated"); !ok || status != "True" {
			return false, nil
		}
	}
	return true, nil
}

// clusterOperatorHealthy reports whether the machine-config ClusterOperator is
// Available, not Progressing and not Degraded.
func clusterOperatorHealthy(dyn dynamic.Interface) (bool, error) {
	operator, err := dyn.Resource(clusterOperators).Get(context.Background(), "machine-config", metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	for _, want := range []struct{ condition, status string }{
		{"Available", "True"},
		{"Progressing", "False"},
		{"Degraded", "False"},
	} {
		if status, ok := conditionStatus(operator, want.condition); !ok || status != want.status {
			return false, nil
		}
	}
	return true, nil
}

// conditionStatus reads one status condition off an unstructured object.
func conditionStatus(object *unstructured.Unstructured, conditionType string) (string, bool) {
	conditions, found, err := unstructured.NestedSlice(object.Object, "status", "conditions")
	if err != nil || !found {
		return "", false
	}
	for _, condition := range conditions {
		entry, ok := condition.(map[string]any)
		if !ok {
			continue
		}
		if t, _, _ := unstructured.NestedString(entry, "type"); t == conditionType {
			status, _, _ := unstructured.NestedString(entry, "status")
			return status, true
		}
	}
	return "", false
}
