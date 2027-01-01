package integration

import (
	"context"
	"fmt"
	"time"

	g "github.com/onsi/ginkgo/v2"
	o "github.com/onsi/gomega"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	exutil "github.com/openshift/machine-config-operator/test/extended-priv/util"
)

var machineConfigs = schema.GroupVersionResource{
	Group: "machineconfiguration.openshift.io", Version: "v1", Resource: "machineconfigs",
}

const (
	workerPool         = "worker"
	customMCName       = "mco-it-custom-file"
	customMCFile       = "/etc/mco-it/message.txt"
	customMCFileSource = "data:,hello%20from%20mco-it"
)

var _ = g.Describe("[sig-mco][Suite:openshift/machine-config-operator/integration] MCO integration", func() {
	defer g.GinkgoRecover()

	// Runs in its own group (and cluster) because it mutates the cluster.
	g.It("rolls a custom MachineConfig through the pools", g.Label("kit.group:mco-deployment"), func() {
		env, err := EnsureEnvironment("default", "")
		o.Expect(err).NotTo(o.HaveOccurred(), "failed to ensure the default environment")
		_, dyn, err := env.Clients()
		o.Expect(err).NotTo(o.HaveOccurred())

		exutil.By("applying a MachineConfig with a file in it")
		o.Expect(applyCustomConfig(dyn)).To(o.Succeed())

		exutil.By("waiting for the worker pool to roll to a config with the file")
		o.Eventually(func() error {
			return poolRolledToFile(dyn, workerPool, customMCFile, customMCFileSource)
		}, 10*time.Minute, 10*time.Second).Should(o.Succeed(),
			"the worker pool never rolled to a config carrying the file")
	})
})

// applyCustomConfig creates the test's MachineConfig for the worker pool.
func applyCustomConfig(dyn dynamic.Interface) error {
	config := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": machineConfigs.GroupVersion().String(),
		"kind":       "MachineConfig",
		"metadata": map[string]any{
			"name":   customMCName,
			"labels": map[string]any{"machineconfiguration.openshift.io/role": workerPool},
		},
		"spec": map[string]any{
			"config": map[string]any{
				"ignition": map[string]any{"version": "3.2.0"},
				"storage": map[string]any{
					"files": []any{map[string]any{
						"path":     customMCFile,
						"mode":     int64(0o644),
						"contents": map[string]any{"source": customMCFileSource},
					}},
				},
			},
		},
	}}

	_, err := dyn.Resource(machineConfigs).Create(context.Background(), config, metav1.CreateOptions{})
	// A reused environment may already have this config.
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

// poolRolledToFile returns nil once the pool is Updated, not Degraded, and
// its rendered config contains the file; otherwise it returns the reason why not.
func poolRolledToFile(dyn dynamic.Interface, pool, path, source string) error {
	ctx := context.Background()
	object, err := dyn.Resource(machineConfigPools).Get(ctx, pool, metav1.GetOptions{})
	if err != nil {
		return err
	}
	for _, want := range []struct{ condition, status string }{
		{"Updated", "True"},
		{"Degraded", "False"},
	} {
		if got, ok := conditionStatus(object, want.condition); !ok || got != want.status {
			return fmt.Errorf("the pool is not %s=%s yet", want.condition, want.status)
		}
	}

	rolled, _, _ := unstructured.NestedString(object.Object, "status", "configuration", "name")
	if rolled == "" {
		return fmt.Errorf("the pool reports no config it rolled to")
	}
	config, err := dyn.Resource(machineConfigs).Get(ctx, rolled, metav1.GetOptions{})
	if err != nil {
		return err
	}
	file, found := findFile(config, path)
	if !found {
		return fmt.Errorf("the pool rolled to %s, which does not carry %s yet", rolled, path)
	}
	if got, _, _ := unstructured.NestedString(file, "contents", "source"); got != source {
		return fmt.Errorf("%s in %s has source %q, want %q", path, rolled, got, source)
	}
	return nil
}

// findFile returns the ignition file entry with the given path.
func findFile(config *unstructured.Unstructured, path string) (map[string]any, bool) {
	files, found, _ := unstructured.NestedSlice(config.Object, "spec", "config", "storage", "files")
	if !found {
		return nil, false
	}
	for _, file := range files {
		entry, ok := file.(map[string]any)
		if !ok {
			continue
		}
		if name, _, _ := unstructured.NestedString(entry, "path"); name == path {
			return entry, true
		}
	}
	return nil, false
}
