package kubeletconfig

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	ign3types "github.com/coreos/ignition/v2/config/v3_6/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/diff"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	core "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
	"k8s.io/klog/v2"
	kubeletconfigv1beta1 "k8s.io/kubelet/config/v1beta1"
	"k8s.io/utils/pointer"

	osev1 "github.com/openshift/api/config/v1"
	"github.com/openshift/api/features"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	oseconfigfake "github.com/openshift/client-go/config/clientset/versioned/fake"
	oseinformersv1 "github.com/openshift/client-go/config/informers/externalversions"
	"github.com/openshift/client-go/machineconfiguration/clientset/versioned/fake"
	informers "github.com/openshift/client-go/machineconfiguration/informers/externalversions"
	mcfglistersv1 "github.com/openshift/client-go/machineconfiguration/listers/machineconfiguration/v1"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	"github.com/openshift/machine-config-operator/pkg/version"
	"github.com/openshift/machine-config-operator/test/helpers"
)

var alwaysReady = func() bool { return true }

const (
	templateDir = "../../../templates"
)

type fixture struct {
	t *testing.T

	client    *fake.Clientset
	oseclient *oseconfigfake.Clientset

	ccLister  []*mcfgv1.ControllerConfig
	mcpLister []*mcfgv1.MachineConfigPool
	// mcLister supplies the MachineConfigs the controller reads the target's
	// FIPS state from.
	mcLister        []*mcfgv1.MachineConfig
	mckLister       []*mcfgv1.KubeletConfig
	featLister      []*osev1.FeatureGate
	nodeLister      []*osev1.Node
	apiserverLister []*osev1.APIServer

	actions               []core.Action
	skipActionsValidation bool

	objects    []runtime.Object
	oseobjects []runtime.Object
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{}
	f.t = t
	f.objects = []runtime.Object{}
	f.oseobjects = []runtime.Object{}
	f.apiserverLister = []*osev1.APIServer{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: ctrlcommon.APIServerInstanceName,
			},
		},
	}
	return f
}

func (f *fixture) validateActions() {
	if f.skipActionsValidation {
		f.t.Log("Skipping actions validation")
		return
	}
	actions := filterInformerActions(f.client.Actions())
	if len(f.actions) != len(actions) {
		f.t.Log("Expected Actions:")
		for i := range f.actions {
			f.t.Logf("\t%v %#v", f.actions[i].GetVerb(), f.actions[i])
		}
		f.t.Log("Seen Actions:")
		for i := range actions {
			f.t.Logf("\t%v %#v", actions[i].GetVerb(), actions[i])
		}
		f.t.Errorf("number of seen actions do not match expected actions count")
		return
	}
	for i, action := range actions {
		klog.Infof("  Action: %v", action)

		if len(f.actions) < i+1 {
			f.t.Errorf("%d unexpected actions: %+v", len(actions)-len(f.actions), actions[i:])
			break
		}

		expectedAction := f.actions[i]
		checkAction(expectedAction, action, f.t, i)
	}

	if len(f.actions) > len(actions) {
		f.t.Errorf("%d additional expected actions:%+v", len(f.actions)-len(actions), f.actions[len(actions):])
	}
}

func (f *fixture) validateMachineConfig() {
	actions := filterInformerActions(f.client.Actions())
	for i, actual := range actions {
		expected := f.actions[i]
		if actual.GetVerb() == "update" && actual.GetResource().Resource == "machineconfigs" {
			actualmc := actual.(core.UpdateAction).GetObject().(*mcfgv1.MachineConfig)
			expectedmc := expected.(core.UpdateAction).GetObject().(*mcfgv1.MachineConfig)
			actualKubeletConfig, err := findMachineConfigKubeletConfig(actualmc)
			require.NoError(f.t, err)
			expectedKubeletConfig, err := findMachineConfigKubeletConfig(expectedmc)
			require.NoError(f.t, err)
			if !equality.Semantic.DeepEqual(actualKubeletConfig.FeatureGates, expectedKubeletConfig.FeatureGates) {
				f.t.Errorf("Action %s %s has wrong object\nDiff:\n %s",
					actual.GetVerb(), actual.GetResource().Resource, diff.Diff(actualKubeletConfig.FeatureGates, expectedKubeletConfig.FeatureGates))
			}
			if !equality.Semantic.DeepEqual(actualKubeletConfig.MaxPods, expectedKubeletConfig.MaxPods) {
				f.t.Errorf("Action %s %s has wrong object\nDiff:\n %s",
					actual.GetVerb(), actual.GetResource().Resource, diff.Diff(actualKubeletConfig.MaxPods, expectedKubeletConfig.MaxPods))
			}
		}
	}
}

func newFeatures(name string, labels map[string]string) *osev1.FeatureGate {
	if labels == nil {
		labels = map[string]string{}
	}
	return &osev1.FeatureGate{
		TypeMeta:   metav1.TypeMeta{APIVersion: osev1.GroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels, UID: types.UID(utilrand.String(5))},
		Spec:       osev1.FeatureGateSpec{FeatureGateSelection: osev1.FeatureGateSelection{FeatureSet: ""}},
	}
}

func newControllerConfig(name string, platform osev1.PlatformType) *mcfgv1.ControllerConfig {
	cc := &mcfgv1.ControllerConfig{
		TypeMeta:   metav1.TypeMeta{APIVersion: mcfgv1.SchemeGroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(utilrand.String(5))},
		Spec: mcfgv1.ControllerConfigSpec{
			Infra: &osev1.Infrastructure{
				Status: osev1.InfrastructureStatus{
					EtcdDiscoveryDomain: fmt.Sprintf("%s.tt.testing", name),
					PlatformStatus: &osev1.PlatformStatus{
						Type: platform,
					},
					APIServerURL:         fmt.Sprintf("https://api.%s.tt.testing:6443", name),
					APIServerInternalURL: fmt.Sprintf("https://api-int.%s.tt.testing:6443", name),
				},
			},
		},
		Status: mcfgv1.ControllerConfigStatus{
			Conditions: []mcfgv1.ControllerConfigStatusCondition{
				{
					Type:    mcfgv1.TemplateControllerCompleted,
					Status:  corev1.ConditionTrue,
					Message: "",
				},
				{
					Type:    mcfgv1.TemplateControllerRunning,
					Status:  corev1.ConditionFalse,
					Message: "",
				},
				{
					Type:    mcfgv1.TemplateControllerFailing,
					Status:  corev1.ConditionFalse,
					Message: "",
				},
			},
		},
	}
	return cc
}

func newKubeletConfig(name string, kubeconf *kubeletconfigv1beta1.KubeletConfiguration, selector *metav1.LabelSelector) *mcfgv1.KubeletConfig {
	kcRaw, err := EncodeKubeletConfig(kubeconf, kubeletconfigv1beta1.SchemeGroupVersion, runtime.ContentTypeJSON)
	if err != nil {
		panic(err)
	}

	return &mcfgv1.KubeletConfig{
		TypeMeta:   metav1.TypeMeta{APIVersion: mcfgv1.SchemeGroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(utilrand.String(5)), Generation: 1, CreationTimestamp: metav1.Now()},
		Spec: mcfgv1.KubeletConfigSpec{
			LogLevel: pointer.Int32Ptr(2),
			KubeletConfig: &runtime.RawExtension{
				Raw: kcRaw,
			},
			MachineConfigPoolSelector: selector,
		},
		Status: mcfgv1.KubeletConfigStatus{},
	}
}

func (f *fixture) newController(fgHandler ctrlcommon.FeatureGatesHandler) *Controller {
	f.client = fake.NewSimpleClientset(f.objects...)
	f.oseclient = oseconfigfake.NewSimpleClientset(f.oseobjects...)

	i := informers.NewSharedInformerFactory(f.client, 0)
	featinformer := oseinformersv1.NewSharedInformerFactory(f.oseclient, 0)

	if fgHandler == nil {
		fgHandler = ctrlcommon.NewFeatureGatesHardcodedHandler(nil, nil)
	}

	c := New(templateDir,
		i.Machineconfiguration().V1().MachineConfigPools(),
		i.Machineconfiguration().V1().MachineConfigs(),
		i.Machineconfiguration().V1().ControllerConfigs(),
		i.Machineconfiguration().V1().KubeletConfigs(),
		featinformer.Config().V1().FeatureGates(),
		featinformer.Config().V1().Nodes(),
		featinformer.Config().V1().APIServers(),
		k8sfake.NewSimpleClientset(),
		f.client,
		f.oseclient,
		fgHandler,
	)

	c.tlsGroupPreferencesEnabled = fgHandler.Enabled(features.FeatureGateTLSGroupPreferences)
	c.mcpListerSynced = alwaysReady
	c.mcListerSynced = alwaysReady
	c.mckListerSynced = alwaysReady
	c.ccListerSynced = alwaysReady
	c.featListerSynced = alwaysReady
	c.nodeConfigListerSynced = alwaysReady
	c.apiserverListerSynced = alwaysReady
	c.eventRecorder = &record.FakeRecorder{}

	stopCh := make(chan struct{})
	defer close(stopCh)
	i.Start(stopCh)
	i.WaitForCacheSync(stopCh)

	for _, c := range f.ccLister {
		i.Machineconfiguration().V1().ControllerConfigs().Informer().GetIndexer().Add(c)
	}
	for _, c := range f.mcpLister {
		i.Machineconfiguration().V1().MachineConfigPools().Informer().GetIndexer().Add(c)
	}
	for _, c := range f.mcLister {
		i.Machineconfiguration().V1().MachineConfigs().Informer().GetIndexer().Add(c)
	}
	for _, c := range f.mckLister {
		i.Machineconfiguration().V1().KubeletConfigs().Informer().GetIndexer().Add(c)
	}
	for _, c := range f.featLister {
		featinformer.Config().V1().FeatureGates().Informer().GetIndexer().Add(c)
	}
	for _, c := range f.apiserverLister {
		featinformer.Config().V1().APIServers().Informer().GetIndexer().Add(c)
	}
	for _, c := range f.nodeLister {
		featinformer.Config().V1().Nodes().Informer().GetIndexer().Add(c)
	}

	return c
}

func (f *fixture) run(mcpname string) {
	f.runController(mcpname, false)
}

func (f *fixture) runFeature(featname string, fgHandler ctrlcommon.FeatureGatesHandler) {
	f.runFeatureController(featname, false, fgHandler)
}

func (f *fixture) runNode(nodename string) {
	f.runNodeController(nodename, false)
}

func (f *fixture) runController(mcpname string, expectError bool) {
	c := f.newController(nil)

	err := c.syncHandler(mcpname)
	if !expectError && err != nil {
		f.t.Errorf("error syncing kubeletconfigs: %v", err)
	} else if expectError && err == nil {
		f.t.Error("expected error syncing kubeletconfigs, got nil")
	}

	f.validateActions()
}

func (f *fixture) runFeatureController(featname string, expectError bool, fgHandler ctrlcommon.FeatureGatesHandler) {
	c := f.newController(fgHandler)

	err := c.syncFeatureHandler(featname)
	if !expectError && err != nil {
		f.t.Errorf("error syncing kubeletconfigs: %v", err)
	} else if expectError && err == nil {
		f.t.Error("expected error syncing kubeletconfigs, got nil")
	}

	f.validateActions()
}

func (f *fixture) runNodeController(nodename string, expectError bool) {
	c := f.newController(nil)
	err := c.syncNodeConfigHandler(nodename)
	if !expectError && err != nil {
		f.t.Errorf("error syncing node configs: %v", err)
	} else if expectError && err == nil {
		f.t.Error("expected error syncing node configs, got nil")
	}

	f.validateActions()
}

// filterInformerActions filters list and watch actions for testing resources.
// Since list and watch don't change resource state we can filter it to lower
// nose level in our tests.
func filterInformerActions(actions []core.Action) []core.Action {
	ret := []core.Action{}
	for _, action := range actions {
		if len(action.GetNamespace()) == 0 &&
			(action.Matches("list", "machineconfigpools") ||
				action.Matches("watch", "machineconfigpools") ||
				action.Matches("list", "controllerconfigs") ||
				action.Matches("watch", "controllerconfigs") ||
				action.Matches("list", "kubeletconfigs") ||
				action.Matches("watch", "kubeletconfigs") ||
				action.Matches("list", "machineconfigs") ||
				action.Matches("watch", "machineconfigs")) {
			continue
		}
		ret = append(ret, action)
	}

	return ret
}

// checkAction verifies that expected and actual actions are equal and both have
// same attached resources
func checkAction(expected, actual core.Action, t *testing.T, index int) {
	if !(expected.Matches(actual.GetVerb(), actual.GetResource().Resource) && actual.GetSubresource() == expected.GetSubresource()) {
		if actual.GetVerb() == "patch" {
			actual := actual.(core.PatchAction)
			t.Errorf("Expected(index=%v)\n\t%#v\ngot\n\t%#v\npatch\t%#v", index, expected, actual, string(actual.GetPatch()))
		} else {
			t.Errorf("Expected(index=%v)\n\t%#v\ngot\n\t%#v", index, expected, actual)
		}
		return
	}

	if reflect.TypeOf(actual) != reflect.TypeOf(expected) {
		t.Errorf("Action has wrong type. Expected: %t. Got: %t", expected, actual)
		return
	}

	switch a := actual.(type) {
	case core.CreateAction:
		e, _ := expected.(core.CreateAction)

		if a.GetVerb() != e.GetVerb() || a.GetResource().Resource != e.GetResource().Resource {
			t.Errorf("Action %s:%s has wrong Resource %s:%s", a.GetVerb(), e.GetVerb(), a.GetResource().Resource, e.GetResource().Resource)
		}
	case core.UpdateAction:
		e, _ := expected.(core.UpdateAction)
		expObject := e.GetObject()
		object := a.GetObject()

		if !equality.Semantic.DeepEqual(expObject, object) {
			t.Errorf("Action %s %s has wrong object\nDiff:\n %s",
				a.GetVerb(), a.GetResource().Resource, diff.Diff(expObject, object))
		}
	case core.PatchAction:
		e, _ := expected.(core.PatchAction)
		expPatch := e.GetPatch()
		patch := a.GetPatch()

		if !equality.Semantic.DeepEqual(expPatch, patch) {
			t.Errorf("Action %s %s has wrong patch\nDiff:\n %s",
				a.GetVerb(), a.GetResource().Resource, diff.Diff(expPatch, patch))
		}
	}
}

func (f *fixture) expectGetMachineConfigAction(config *mcfgv1.MachineConfig) {
	f.actions = append(f.actions, core.NewRootGetAction(schema.GroupVersionResource{Version: "v1", Group: "machineconfiguration.openshift.io", Resource: "machineconfigs"}, config.Name))
}

func (f *fixture) expectCreateMachineConfigAction(config *mcfgv1.MachineConfig) {
	f.actions = append(f.actions, core.NewRootCreateAction(schema.GroupVersionResource{Version: "v1", Group: "machineconfiguration.openshift.io", Resource: "machineconfigs"}, config))
}

func (f *fixture) expectUpdateMachineConfigAction(config *mcfgv1.MachineConfig) {
	f.actions = append(f.actions, core.NewRootUpdateAction(schema.GroupVersionResource{Version: "v1", Group: "machineconfiguration.openshift.io", Resource: "machineconfigs"}, config))
}

func (f *fixture) expectPatchKubeletConfig(config *mcfgv1.KubeletConfig, patch []byte) {
	f.actions = append(f.actions, core.NewRootPatchAction(schema.GroupVersionResource{Version: "v1", Group: "machineconfiguration.openshift.io", Resource: "kubeletconfigs"}, config.Name, types.MergePatchType, patch))
}

func (f *fixture) expectUpdateKubeletConfig(config *mcfgv1.KubeletConfig) {
	f.actions = append(f.actions, core.NewRootUpdateSubresourceAction(schema.GroupVersionResource{Version: "v1", Group: "machineconfiguration.openshift.io", Resource: "kubeletconfigs"}, "status", config))
}

func (f *fixture) expectUpdateKubeletConfigRoot(config *mcfgv1.KubeletConfig) {
	f.actions = append(f.actions, core.NewRootUpdateAction(schema.GroupVersionResource{Version: "v1", Group: "machineconfiguration.openshift.io", Resource: "kubeletconfigs"}, config))
}

func (f *fixture) resetActions() {
	f.actions = []core.Action{}
	f.client.ClearActions()
}

var kcfgPatchBytes = []byte(`{"metadata":{"finalizers":["99-master-generated-kubelet"]}}`)

func TestKubeletConfigCreate(t *testing.T) {
	for _, platform := range []osev1.PlatformType{osev1.AWSPlatformType, osev1.NonePlatformType, "unrecognized"} {
		t.Run(string(platform), func(t *testing.T) {
			f := newFixture(t)
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
			f.newController(fgHandler)

			cc := newControllerConfig(ctrlcommon.ControllerConfigName, platform)
			mcp := helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0")
			mcp2 := helpers.NewMachineConfigPool("worker", nil, helpers.WorkerSelector, "v0")
			kc1 := newKubeletConfig("smaller-max-pods", &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))
			kubeletConfigKey, _ := getManagedKubeletConfigKey(mcp, f.client, kc1)
			mcs := helpers.NewMachineConfig(kubeletConfigKey, map[string]string{"node-role/master": ""}, "dummy://", []ign3types.File{{}})
			mcsDeprecated := mcs.DeepCopy()
			mcsDeprecated.Name = getManagedKubeletConfigKeyDeprecated(mcp)

			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, mcp)
			f.mcpLister = append(f.mcpLister, mcp2)
			f.mckLister = append(f.mckLister, kc1)
			f.objects = append(f.objects, kc1)

			f.expectGetMachineConfigAction(mcs)
			f.expectGetMachineConfigAction(mcsDeprecated)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfigRoot(kc1)
			f.expectCreateMachineConfigAction(mcs)
			f.expectPatchKubeletConfig(kc1, kcfgPatchBytes)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfig(kc1)

			f.run(getKey(kc1, t))
		})
	}
}

func TestKubeletConfigMultiCreate(t *testing.T) {
	for _, platform := range []osev1.PlatformType{osev1.AWSPlatformType, osev1.NonePlatformType, "unrecognized"} {
		t.Run(string(platform), func(t *testing.T) {
			f := newFixture(t)
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
			f.newController(fgHandler)

			cc := newControllerConfig(ctrlcommon.ControllerConfigName, platform)
			f.ccLister = append(f.ccLister, cc)

			kcCount := 30
			for i := 0; i < kcCount; i++ {
				f.resetActions()

				poolName := fmt.Sprintf("subpool%v", i)
				poolLabelName := fmt.Sprintf("pools.operator.machineconfiguration.openshift.io/%s", poolName)
				labelSelector := metav1.AddLabelToSelector(&metav1.LabelSelector{}, poolLabelName, "")

				mcp := helpers.NewMachineConfigPool(poolName, nil, labelSelector, "v0")
				mcp.ObjectMeta.Labels[poolLabelName] = ""

				kc := newKubeletConfig(poolName, &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100}, labelSelector)

				f.mcpLister = append(f.mcpLister, mcp)
				f.mckLister = append(f.mckLister, kc)
				f.objects = append(f.objects, kc)

				mcs := helpers.NewMachineConfig(generateManagedKey(kc, 1), labelSelector.MatchLabels, "dummy://", []ign3types.File{{}})
				mcsDeprecated := mcs.DeepCopy()
				mcsDeprecated.Name = getManagedKubeletConfigKeyDeprecated(mcp)

				expectedPatch := fmt.Sprintf("{\"metadata\":{\"finalizers\":[\"99-%v-generated-kubelet\"]}}", poolName)

				f.expectGetMachineConfigAction(mcs)
				f.expectGetMachineConfigAction(mcsDeprecated)
				f.expectGetMachineConfigAction(mcs)
				f.expectUpdateKubeletConfigRoot(kc)
				f.expectCreateMachineConfigAction(mcs)
				f.expectPatchKubeletConfig(kc, []byte(expectedPatch))
				f.expectGetMachineConfigAction(mcs)
				f.expectUpdateKubeletConfig(kc)
				f.run(poolName)
			}
		})
	}
}

func generateManagedKey(kcfg *mcfgv1.KubeletConfig, generation uint64) string {
	return fmt.Sprintf("99-%s-generated-kubelet-%v", kcfg.Name, generation)
}

func TestKubeletConfigAutoSizingReserved(t *testing.T) {
	for _, platform := range []osev1.PlatformType{osev1.AWSPlatformType, osev1.NonePlatformType, "unrecognized"} {
		t.Run(string(platform), func(t *testing.T) {
			f := newFixture(t)
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
			f.newController(fgHandler)

			cc := newControllerConfig(ctrlcommon.ControllerConfigName, platform)
			mcp := helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0")
			mcp2 := helpers.NewMachineConfigPool("worker", nil, helpers.WorkerSelector, "v0")
			autoSizingReservedEnabled := true
			kc1 := &mcfgv1.KubeletConfig{
				TypeMeta:   metav1.TypeMeta{APIVersion: mcfgv1.SchemeGroupVersion.String()},
				ObjectMeta: metav1.ObjectMeta{Name: "kubulet-log", UID: types.UID(utilrand.String(5)), Generation: 1},
				Spec: mcfgv1.KubeletConfigSpec{
					AutoSizingReserved:        &autoSizingReservedEnabled,
					MachineConfigPoolSelector: metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""),
				},
				Status: mcfgv1.KubeletConfigStatus{},
			}
			kubeletConfigKey, _ := getManagedKubeletConfigKey(mcp, f.client, kc1)
			mcs := helpers.NewMachineConfig(kubeletConfigKey, map[string]string{"node-role/master": ""}, "dummy://", []ign3types.File{{}})
			mcsDeprecated := mcs.DeepCopy()
			mcsDeprecated.Name = getManagedKubeletConfigKeyDeprecated(mcp)

			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, mcp)
			f.mcpLister = append(f.mcpLister, mcp2)
			f.mckLister = append(f.mckLister, kc1)
			f.objects = append(f.objects, kc1)

			f.expectGetMachineConfigAction(mcs)
			f.expectGetMachineConfigAction(mcsDeprecated)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfigRoot(kc1)
			f.expectCreateMachineConfigAction(mcs)
			f.expectPatchKubeletConfig(kc1, kcfgPatchBytes)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfig(kc1)

			f.run(getKey(kc1, t))
		})
	}
}

func TestKubeletConfiglogFile(t *testing.T) {
	for _, platform := range []osev1.PlatformType{osev1.AWSPlatformType, osev1.NonePlatformType, "unrecognized"} {
		t.Run(string(platform), func(t *testing.T) {
			f := newFixture(t)
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
			f.newController(fgHandler)

			cc := newControllerConfig(ctrlcommon.ControllerConfigName, platform)
			mcp := helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0")
			mcp2 := helpers.NewMachineConfigPool("worker", nil, helpers.WorkerSelector, "v0")
			kc1 := &mcfgv1.KubeletConfig{
				TypeMeta:   metav1.TypeMeta{APIVersion: mcfgv1.SchemeGroupVersion.String()},
				ObjectMeta: metav1.ObjectMeta{Name: "kubulet-log", UID: types.UID(utilrand.String(5)), Generation: 1},
				Spec: mcfgv1.KubeletConfigSpec{
					LogLevel:                  pointer.Int32Ptr(5),
					MachineConfigPoolSelector: metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""),
				},
				Status: mcfgv1.KubeletConfigStatus{},
			}
			kubeletConfigKey, _ := getManagedKubeletConfigKey(mcp, f.client, kc1)
			mcs := helpers.NewMachineConfig(kubeletConfigKey, map[string]string{"node-role/master": ""}, "dummy://", []ign3types.File{{}})
			mcsDeprecated := mcs.DeepCopy()
			mcsDeprecated.Name = getManagedKubeletConfigKeyDeprecated(mcp)

			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, mcp)
			f.mcpLister = append(f.mcpLister, mcp2)
			f.mckLister = append(f.mckLister, kc1)
			f.objects = append(f.objects, kc1)

			f.expectGetMachineConfigAction(mcs)
			f.expectGetMachineConfigAction(mcsDeprecated)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfigRoot(kc1)
			f.expectCreateMachineConfigAction(mcs)
			f.expectPatchKubeletConfig(kc1, kcfgPatchBytes)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfig(kc1)

			f.run(getKey(kc1, t))
		})
	}
}

func TestKubeletConfigUpdates(t *testing.T) {
	for _, platform := range []osev1.PlatformType{osev1.AWSPlatformType, osev1.NonePlatformType, "unrecognized"} {
		t.Run(string(platform), func(t *testing.T) {
			f := newFixture(t)
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
			f.newController(fgHandler)

			cc := newControllerConfig(ctrlcommon.ControllerConfigName, platform)
			mcp := helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0")
			mcp2 := helpers.NewMachineConfigPool("worker", nil, helpers.WorkerSelector, "v0")
			kc1 := newKubeletConfig("smaller-max-pods", &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))
			kubeletConfigKey, _ := getManagedKubeletConfigKey(mcp, f.client, kc1)
			cfgIgn, err := kubeletConfigToIgnFile(&kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100, FeatureGates: map[string]bool{"Example": true}})
			require.NoError(t, err)
			mcs := helpers.NewMachineConfig(kubeletConfigKey, map[string]string{"node-role/master": ""}, "dummy://", []ign3types.File{*cfgIgn})
			mcsDeprecated := mcs.DeepCopy()
			mcsDeprecated.Name = getManagedKubeletConfigKeyDeprecated(mcp)

			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, mcp)
			f.mcpLister = append(f.mcpLister, mcp2)
			f.mckLister = append(f.mckLister, kc1)
			f.objects = append(f.objects, kc1)

			f.expectGetMachineConfigAction(mcs)
			f.expectGetMachineConfigAction(mcsDeprecated)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfigRoot(kc1)
			f.expectCreateMachineConfigAction(mcs)
			f.expectPatchKubeletConfig(kc1, kcfgPatchBytes)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfig(kc1)

			c := f.newController(fgHandler)
			stopCh := make(chan struct{})

			err = c.syncHandler(getKey(kc1, t))
			if err != nil {
				t.Errorf("syncHandler returned: %v", err)
			}

			f.validateActions()
			close(stopCh)

			// Perform Update
			f = newFixture(t)

			cfgIgn, err = kubeletConfigToIgnFile(&kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 101, FeatureGates: map[string]bool{"Example": true}})
			require.NoError(t, err)
			mcUpdate := mcs.DeepCopy()
			ignConf, err := ctrlcommon.ParseAndConvertConfig(mcUpdate.Spec.Config.Raw)
			require.NoError(t, err)
			ignConf.Storage.Files = []ign3types.File{*cfgIgn}
			mcUpdate.Spec.Config.Raw = helpers.MarshalOrDie(ignConf)

			// Modify config
			kcUpdate := kc1.DeepCopy()
			kcDecoded, err := DecodeKubeletConfig(kcUpdate.Spec.KubeletConfig.Raw)
			if err != nil {
				t.Errorf("KubeletConfig could not be unmarshalled")
			}
			kcDecoded.MaxPods = 101
			kcRaw, err := EncodeKubeletConfig(kcDecoded, kubeletconfigv1beta1.SchemeGroupVersion, runtime.ContentTypeJSON)
			if err != nil {
				t.Errorf("KubeletConfig could not be marshalled")
			}
			kcUpdate.Spec.KubeletConfig.Raw = kcRaw

			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, mcp)
			f.mcpLister = append(f.mcpLister, mcp2)
			f.mckLister = append(f.mckLister, kcUpdate)
			f.objects = append(f.objects, mcs, kcUpdate) // MachineConfig exists

			c = f.newController(fgHandler)
			stopCh = make(chan struct{})

			klog.Info("Applying update")

			// Apply update
			err = c.syncHandler(getKey(kcUpdate, t))
			if err != nil {
				t.Errorf("syncHandler returned: %v", err)
			}

			f.expectGetMachineConfigAction(mcs)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateMachineConfigAction(mcUpdate)
			f.expectPatchKubeletConfig(kcUpdate, kcfgPatchBytes)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfig(kcUpdate)

			f.validateActions()
			f.validateMachineConfig()

			close(stopCh)
		})
	}
}

func TestMachineConfigUpdateUponFeatureGateUpdate(t *testing.T) {
	for _, platform := range []osev1.PlatformType{osev1.AWSPlatformType, osev1.NonePlatformType, "unrecognized"} {
		t.Run(string(platform), func(t *testing.T) {
			f := newFixture(t)
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
			f.newController(fgHandler)

			cc := newControllerConfig(ctrlcommon.ControllerConfigName, platform)
			mcp := helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0")
			mcp2 := helpers.NewMachineConfigPool("worker", nil, helpers.WorkerSelector, "v0")
			kc1 := newKubeletConfig("smaller-max-pods", &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))
			kubeletConfigKey, _ := getManagedKubeletConfigKey(mcp, f.client, kc1)
			originalKubeletConfiguration := kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100, FeatureGates: map[string]bool{"Example": true}}
			cfgIgn, err := kubeletConfigToIgnFile(&originalKubeletConfiguration)
			if err != nil {
				t.Errorf("kubeletConfigToIgnFile returned: %v", err)
			}
			mcs := helpers.NewMachineConfig(kubeletConfigKey, map[string]string{"node-role/master": ""}, "dummy://", []ign3types.File{*cfgIgn})
			mcs.SetAnnotations(map[string]string{
				ctrlcommon.GeneratedByControllerVersionAnnotationKey: version.Hash,
			})
			mcsDeprecated := mcs.DeepCopy()
			mcsDeprecated.Name = getManagedKubeletConfigKeyDeprecated(mcp)

			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, mcp)
			f.mcpLister = append(f.mcpLister, mcp2)
			f.mckLister = append(f.mckLister, kc1)
			f.objects = append(f.objects, kc1)

			f.expectGetMachineConfigAction(mcs)
			f.expectGetMachineConfigAction(mcsDeprecated)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfigRoot(kc1)
			f.expectCreateMachineConfigAction(mcs)
			f.expectPatchKubeletConfig(kc1, kcfgPatchBytes)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfig(kc1)

			c := f.newController(fgHandler)
			stopCh := make(chan struct{})

			err = c.syncHandler(getKey(kc1, t))
			if err != nil {
				t.Errorf("syncHandler returned: %v", err)
			}

			f.validateActions()
			close(stopCh)

			// Perform Update
			f = newFixture(t)
			originalKubeletConfiguration.FeatureGates = map[string]bool{"Example": true, "Example2": true}
			cfgIgn, err = kubeletConfigToIgnFile(&originalKubeletConfiguration)
			require.NoError(t, err)
			mcUpdate := mcs.DeepCopy()
			ignConf, err := ctrlcommon.ParseAndConvertConfig(mcUpdate.Spec.Config.Raw)
			require.NoError(t, err)
			ignConf.Storage.Files = []ign3types.File{*cfgIgn}
			mcUpdate.Spec.Config.Raw = helpers.MarshalOrDie(ignConf)

			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, mcp)
			f.mcpLister = append(f.mcpLister, mcp2)
			f.mckLister = append(f.mckLister, kc1)
			f.objects = append(f.objects, mcs, kc1) // MachineConfig exists

			// feature gates update
			fgHandler = ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example", "Example2"}, nil)
			c = f.newController(fgHandler)
			stopCh = make(chan struct{})

			// Apply update
			err = c.syncHandler(getKey(kc1, t))
			if err != nil {
				t.Errorf("syncHandler returned: %v", err)
			}

			f.expectGetMachineConfigAction(mcs)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateMachineConfigAction(mcUpdate)
			f.expectPatchKubeletConfig(kc1, kcfgPatchBytes)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfig(kc1)

			f.validateActions()
			f.validateMachineConfig()

			close(stopCh)
		})
	}
}

func TestMachineConfigSkipUpdate(t *testing.T) {
	for _, platform := range []osev1.PlatformType{osev1.AWSPlatformType, osev1.NonePlatformType, "unrecognized"} {
		t.Run(string(platform), func(t *testing.T) {
			f := newFixture(t)
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
			f.newController(fgHandler)

			cc := newControllerConfig(ctrlcommon.ControllerConfigName, platform)
			mcp := helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0")
			mcp2 := helpers.NewMachineConfigPool("worker", nil, helpers.WorkerSelector, "v0")
			kc1 := newKubeletConfig("smaller-max-pods", &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))
			kubeletConfigKey, _ := getManagedKubeletConfigKey(mcp, f.client, kc1)
			originalKubeletConfiguration := kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100, FeatureGates: map[string]bool{"Example": true}}
			cfgIgn, err := kubeletConfigToIgnFile(&originalKubeletConfiguration)
			if err != nil {
				t.Errorf("kubeletConfigToIgnFile returned: %v", err)
			}
			mcs := helpers.NewMachineConfig(kubeletConfigKey, map[string]string{"node-role/master": ""}, "dummy://", []ign3types.File{*cfgIgn})
			mcs.SetAnnotations(map[string]string{
				ctrlcommon.GeneratedByControllerVersionAnnotationKey: version.Hash,
			})
			mcsDeprecated := mcs.DeepCopy()
			mcsDeprecated.Name = getManagedKubeletConfigKeyDeprecated(mcp)

			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, mcp)
			f.mcpLister = append(f.mcpLister, mcp2)
			f.mckLister = append(f.mckLister, kc1)
			f.objects = append(f.objects, kc1)

			f.expectGetMachineConfigAction(mcs)
			f.expectGetMachineConfigAction(mcsDeprecated)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfigRoot(kc1)
			f.expectCreateMachineConfigAction(mcs)
			f.expectPatchKubeletConfig(kc1, kcfgPatchBytes)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfig(kc1)

			c := f.newController(fgHandler)
			stopCh := make(chan struct{})

			err = c.syncHandler(getKey(kc1, t))
			if err != nil {
				t.Errorf("syncHandler returned: %v", err)
			}

			f.validateActions()
			close(stopCh)

			f = newFixture(t)

			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, mcp)
			f.mcpLister = append(f.mcpLister, mcp2)
			f.mckLister = append(f.mckLister, kc1)
			f.objects = append(f.objects, mcs, kc1) // MachineConfig exists

			// no feature gates update
			fgHandler = ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
			c = f.newController(fgHandler)
			stopCh = make(chan struct{})

			klog.Info("Applying no update")

			// Apply update
			err = c.syncHandler(getKey(kc1, t))
			if err != nil {
				t.Errorf("syncHandler returned: %v", err)
			}

			f.expectGetMachineConfigAction(mcs)
			f.expectGetMachineConfigAction(mcs)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfig(kc1)

			f.validateActions()
			f.validateMachineConfig()

			close(stopCh)
		})
	}
}

// sortedMCPLister wraps a MachineConfigPoolLister and returns pools sorted by
// name, making pool iteration order deterministic in tests.
type sortedMCPLister struct {
	mcfglistersv1.MachineConfigPoolLister
}

func (s *sortedMCPLister) List(selector labels.Selector) ([]*mcfgv1.MachineConfigPool, error) {
	pools, err := s.MachineConfigPoolLister.List(selector)
	if err != nil {
		return nil, err
	}
	sort.Slice(pools, func(i, j int) bool { return pools[i].Name < pools[j].Name })
	return pools, nil
}

// TestSkipUpdateContinuesToNextPool verifies that when one pool's MC is already
// up-to-date the controller continues regenerating MCs for remaining pools
// instead of returning early (OCPBUGS-84661).
func TestSkipUpdateContinuesToNextPool(t *testing.T) {
	for _, platform := range []osev1.PlatformType{osev1.AWSPlatformType, osev1.NonePlatformType, "unrecognized"} {
		t.Run(string(platform), func(t *testing.T) {
			f := newFixture(t)
			f.skipActionsValidation = true
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)

			cc := newControllerConfig(ctrlcommon.ControllerConfigName, platform)

			// Both pools share a label so a single KubeletConfig targets them.
			// "pool-a" sorts before "pool-b"; with the sorted lister pool-a is always processed first.
			sharedLabel := "custom-kubelet-label"
			poolA := helpers.NewMachineConfigPool("pool-a", nil, helpers.MasterSelector, "v0")
			poolA.Labels[sharedLabel] = ""
			poolB := helpers.NewMachineConfigPool("pool-b", nil, helpers.WorkerSelector, "v0")
			poolB.Labels[sharedLabel] = ""

			kc := newKubeletConfig("multi-pool-kc", &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100},
				metav1.AddLabelToSelector(&metav1.LabelSelector{}, sharedLabel, ""))
			kc.SetAnnotations(map[string]string{ctrlcommon.MCNameSuffixAnnotationKey: ""})
			kc.Status.ObservedGeneration = kc.Generation
			kc.Status.Conditions = []mcfgv1.KubeletConfigCondition{
				{Type: mcfgv1.KubeletConfigSuccess, Status: corev1.ConditionTrue, Message: "Success"},
			}

			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, poolA, poolB)
			f.mckLister = append(f.mckLister, kc)
			f.objects = append(f.objects, kc)

			// Build both MCs with correct kubelet content so feature-gates match.
			f.newController(fgHandler)
			managedKeyA, err := getManagedKubeletConfigKey(poolA, f.client, kc)
			require.NoError(t, err)
			managedKeyB, err := getManagedKubeletConfigKey(poolB, f.client, kc)
			require.NoError(t, err)

			originalKubeletCfg := kubeletconfigv1beta1.KubeletConfiguration{
				MaxPods: 100, FeatureGates: map[string]bool{"Example": true},
			}
			cfgIgn, err := kubeletConfigToIgnFile(&originalKubeletCfg)
			require.NoError(t, err)

			// pool-a MC: fully up-to-date (current controller version).
			mcA := helpers.NewMachineConfig(managedKeyA, map[string]string{"node-role/master": ""}, "dummy://", []ign3types.File{*cfgIgn})
			mcA.SetAnnotations(map[string]string{
				ctrlcommon.GeneratedByControllerVersionAnnotationKey: version.Hash,
			})

			// pool-b MC: exists but carries an old controller version → needs regeneration.
			mcB := helpers.NewMachineConfig(managedKeyB, map[string]string{"node-role/worker": ""}, "dummy://", []ign3types.File{*cfgIgn})
			mcB.SetAnnotations(map[string]string{
				ctrlcommon.GeneratedByControllerVersionAnnotationKey: "old-controller-version",
			})

			f.objects = append(f.objects, mcA, mcB)

			c := f.newController(fgHandler)
			c.mcpLister = &sortedMCPLister{c.mcpLister}

			err = c.syncHandler(getKey(kc, t))
			require.NoError(t, err)

			// pool-a is processed first (sorted) and skipped (up-to-date).
			// With the old "return nil" bug the function would exit here and
			// pool-b would never be regenerated.
			mcBUpdated, err := c.client.MachineconfigurationV1().MachineConfigs().Get(context.TODO(), managedKeyB, metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, version.Hash, mcBUpdated.Annotations[ctrlcommon.GeneratedByControllerVersionAnnotationKey],
				"pool-b MC should have been regenerated even though pool-a was already up-to-date")
		})
	}
}

func TestKubeletConfigDenylistedOptions(t *testing.T) {
	failureTests := []struct {
		name   string
		config *kubeletconfigv1beta1.KubeletConfiguration
	}{
		{
			name: "test banned cgroupdriver",
			config: &kubeletconfigv1beta1.KubeletConfiguration{
				CgroupDriver: "some_value",
			},
		},
		{
			name: "test banned clusterdns",
			config: &kubeletconfigv1beta1.KubeletConfiguration{
				ClusterDNS: []string{"1.1.1.1"},
			},
		},
		{
			name: "test banned clusterdomain",
			config: &kubeletconfigv1beta1.KubeletConfiguration{
				ClusterDomain: "some_value",
			},
		},
		{
			name: "user cannot supply features gates",
			config: &kubeletconfigv1beta1.KubeletConfiguration{
				FeatureGates: map[string]bool{
					"SomeFeatureGate": true,
				},
			},
		},
		{
			name: "test banned failSwapOn",
			config: &kubeletconfigv1beta1.KubeletConfiguration{
				FailSwapOn: pointer.BoolPtr(true),
			},
		},
		{
			name: "test banned swapBehavior",
			config: &kubeletconfigv1beta1.KubeletConfiguration{
				MemorySwap: kubeletconfigv1beta1.MemorySwapConfiguration{
					SwapBehavior: "NoSwap",
				},
			},
		},
	}

	successTests := []struct {
		name   string
		config *kubeletconfigv1beta1.KubeletConfiguration
	}{
		{
			name: "test maxpods",
			config: &kubeletconfigv1beta1.KubeletConfiguration{
				MaxPods: 100,
			},
		},
		{
			name: "raw tlsCurvePreferences alone stays allowed",
			config: &kubeletconfigv1beta1.KubeletConfiguration{
				TLSCurvePreferences: []int32{4588},
			},
		},
	}

	// Failure Tests
	for _, test := range failureTests {
		kc := newKubeletConfig(test.name, test.config, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "", ""))
		err := validateUserKubeletConfig(kc)
		if err == nil {
			t.Errorf("%s: failed", test.name)
		}
	}

	// Successful Tests
	for _, test := range successTests {
		kc := newKubeletConfig(test.name, test.config, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "", ""))
		err := validateUserKubeletConfig(kc)
		if err != nil {
			t.Errorf("%s: failed with %v. should have succeeded", test.name, err)
		}
	}
}

// TestValidateUserKubeletConfigTLSCurvePreferences pins the one case the raw
// tlsCurvePreferences field is rejected in.
// tlsCurvePreferences in the raw kubelet config may be set alongside any TLS profile: the raw
// value overrides the profile at merge time, so the combination is accepted rather than rejected.
func TestValidateUserKubeletConfigTLSCurvePreferences(t *testing.T) {
	customProfile := func(groups ...osev1.TLSGroup) *osev1.TLSSecurityProfile {
		return &osev1.TLSSecurityProfile{
			Type: osev1.TLSProfileCustomType,
			Custom: &osev1.CustomTLSProfile{
				TLSProfileSpec: osev1.TLSProfileSpec{
					Ciphers:       []string{"ECDHE-RSA-AES128-GCM-SHA256"},
					MinTLSVersion: osev1.VersionTLS12,
					Groups:        groups,
				},
			},
		}
	}

	tests := []struct {
		name    string
		raw     []int32
		profile *osev1.TLSSecurityProfile
	}{
		{
			name: "neither set",
		},
		{
			name: "raw only, as an upgraded cluster would have it",
			raw:  []int32{23, 29},
		},
		{
			name:    "groups only",
			profile: customProfile(osev1.TLSGroupSecP256r1),
		},
		{
			name:    "both set, raw wins at merge time",
			raw:     []int32{23, 29},
			profile: customProfile(osev1.TLSGroupSecP256r1),
		},
		{
			name:    "raw with a Custom profile carrying no groups",
			raw:     []int32{23},
			profile: customProfile(),
		},
		{
			name:    "raw with a predefined profile",
			raw:     []int32{23},
			profile: &osev1.TLSSecurityProfile{Type: osev1.TLSProfileIntermediateType},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			kc := newKubeletConfig(test.name,
				&kubeletconfigv1beta1.KubeletConfiguration{TLSCurvePreferences: test.raw},
				metav1.AddLabelToSelector(&metav1.LabelSelector{}, "", ""))
			kc.Spec.TLSSecurityProfile = test.profile

			require.NoError(t, validateUserKubeletConfig(kc))
		})
	}
}

func TestIsControlPlanePool(t *testing.T) {
	tests := []struct {
		name     string
		pool     *mcfgv1.MachineConfigPool
		expected bool
	}{
		{
			name:     "master pool",
			pool:     helpers.NewMachineConfigPool(ctrlcommon.MachineConfigPoolMaster, nil, helpers.MasterSelector, "v0"),
			expected: true,
		},
		{
			name:     "arbiter pool",
			pool:     helpers.NewMachineConfigPool(ctrlcommon.MachineConfigPoolArbiter, nil, helpers.MasterSelector, "v0"),
			expected: true,
		},
		{
			name:     "worker pool",
			pool:     helpers.NewMachineConfigPool(ctrlcommon.MachineConfigPoolWorker, nil, helpers.WorkerSelector, "v0"),
			expected: false,
		},
		{
			name:     "custom pool",
			pool:     helpers.NewMachineConfigPool("custom-pool", nil, helpers.WorkerSelector, "v0"),
			expected: false,
		},
		{
			name: "custom pool derived from master via MatchLabels",
			pool: helpers.NewMachineConfigPool("infra-master", nil,
				&metav1.LabelSelector{MatchLabels: map[string]string{ctrlcommon.MasterLabel: ""}}, "v0"),
			expected: true,
		},
		{
			name: "custom pool derived from master via MatchExpressions Exists",
			pool: helpers.NewMachineConfigPool("infra-master-expr", nil,
				&metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
					{Key: ctrlcommon.MasterLabel, Operator: metav1.LabelSelectorOpExists},
				}}, "v0"),
			expected: true,
		},
		{
			name: "custom pool derived from master via MatchExpressions In",
			pool: helpers.NewMachineConfigPool("infra-master-in", nil,
				&metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
					{Key: ctrlcommon.MasterLabel, Operator: metav1.LabelSelectorOpIn, Values: []string{""}},
				}}, "v0"),
			expected: true,
		},
		{
			name: "custom pool excluding master via MatchExpressions DoesNotExist",
			pool: helpers.NewMachineConfigPool("not-master", nil,
				&metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
					{Key: ctrlcommon.MasterLabel, Operator: metav1.LabelSelectorOpDoesNotExist},
				}}, "v0"),
			expected: false,
		},
		{
			name:     "custom pool with nil node selector",
			pool:     helpers.NewMachineConfigPool("custom-nil", nil, nil, "v0"),
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isControlPlanePool(tt.pool)
			if result != tt.expected {
				t.Errorf("isControlPlanePool(%q) = %v, want %v", tt.pool.Name, result, tt.expected)
			}
		})
	}
}

func TestStaticPodPathPoolValidation(t *testing.T) {
	kcWithNonEmptyStaticPodPath := newKubeletConfig(
		"test-staticpodpath-nonempty",
		&kubeletconfigv1beta1.KubeletConfiguration{
			StaticPodPath: "/some/path",
		},
		metav1.AddLabelToSelector(&metav1.LabelSelector{}, "", ""),
	)

	masterPool := helpers.NewMachineConfigPool(ctrlcommon.MachineConfigPoolMaster, nil, helpers.MasterSelector, "v0")
	arbiterPool := helpers.NewMachineConfigPool(ctrlcommon.MachineConfigPoolArbiter, nil, helpers.MasterSelector, "v0")
	workerPool := helpers.NewMachineConfigPool(ctrlcommon.MachineConfigPoolWorker, nil, helpers.WorkerSelector, "v0")
	customPool := helpers.NewMachineConfigPool("custom-pool", nil, helpers.WorkerSelector, "v0")
	// custom pool derived from master via node selector
	masterDerivedPool := helpers.NewMachineConfigPool("infra-master", nil,
		&metav1.LabelSelector{MatchLabels: map[string]string{ctrlcommon.MasterLabel: ""}}, "v0")

	// non-empty staticPodPath should be rejected for all pools
	err := validateStaticPodPathGivenPool(kcWithNonEmptyStaticPodPath, masterPool)
	if err == nil {
		t.Error("expected error for non-empty staticPodPath on master pool, got nil")
	}

	err = validateStaticPodPathGivenPool(kcWithNonEmptyStaticPodPath, arbiterPool)
	if err == nil {
		t.Error("expected error for non-empty staticPodPath on arbiter pool, got nil")
	}

	err = validateStaticPodPathGivenPool(kcWithNonEmptyStaticPodPath, masterDerivedPool)
	if err == nil {
		t.Error("expected error for non-empty staticPodPath on master-derived custom pool, got nil")
	}

	err = validateStaticPodPathGivenPool(kcWithNonEmptyStaticPodPath, workerPool)
	if err == nil {
		t.Error("expected error for non-empty staticPodPath on worker pool, got nil")
	}

	err = validateStaticPodPathGivenPool(kcWithNonEmptyStaticPodPath, customPool)
	if err == nil {
		t.Error("expected error for non-empty staticPodPath on custom pool, got nil")
	}

	// empty staticPodPath should be allowed for worker and custom pools
	kcWithEmptyStaticPodPath := newKubeletConfig(
		"test-staticpodpath-empty",
		&kubeletconfigv1beta1.KubeletConfiguration{
			StaticPodPath: "",
		},
		metav1.AddLabelToSelector(&metav1.LabelSelector{}, "", ""),
	)

	err = validateStaticPodPathGivenPool(kcWithEmptyStaticPodPath, workerPool)
	if err != nil {
		t.Errorf("expected no error for empty staticPodPath on worker pool, got: %v", err)
	}

	err = validateStaticPodPathGivenPool(kcWithEmptyStaticPodPath, customPool)
	if err != nil {
		t.Errorf("expected no error for empty staticPodPath on custom pool, got: %v", err)
	}

	// control plane pools should reject staticPodPath even when set to ""
	kcExplicitEmpty := kcWithEmptyStaticPodPath.DeepCopy()
	kcExplicitEmpty.Spec.KubeletConfig.Raw = []byte(`{"staticPodPath":""}`)

	err = validateStaticPodPathGivenPool(kcExplicitEmpty, masterPool)
	if err == nil {
		t.Error("expected error for explicitly empty staticPodPath on master pool, got nil")
	}

	err = validateStaticPodPathGivenPool(kcExplicitEmpty, arbiterPool)
	if err == nil {
		t.Error("expected error for explicitly empty staticPodPath on arbiter pool, got nil")
	}
}

func TestKubeletConfigLogLevel(t *testing.T) {
	// Test cases for valid LogLevel values
	validLogLevels := []struct {
		name     string
		logLevel *int32
	}{
		{
			name:     "LogLevel 0 - minimal logging",
			logLevel: pointer.Int32Ptr(0),
		},
		{
			name:     "LogLevel 2 - default",
			logLevel: pointer.Int32Ptr(2),
		},
		{
			name:     "LogLevel 10 - max verbosity",
			logLevel: pointer.Int32Ptr(10),
		},
		{
			name:     "LogLevel nil - unset",
			logLevel: nil,
		},
	}

	// Test cases for invalid LogLevel values
	invalidLogLevels := []struct {
		name     string
		logLevel *int32
	}{
		{
			name:     "LogLevel -1 - negative",
			logLevel: pointer.Int32Ptr(-1),
		},
		{
			name:     "LogLevel 11 - above max",
			logLevel: pointer.Int32Ptr(11),
		},
	}

	// Test valid LogLevel values
	for _, test := range validLogLevels {
		t.Run(test.name, func(t *testing.T) {
			kc := &mcfgv1.KubeletConfig{
				TypeMeta:   metav1.TypeMeta{APIVersion: mcfgv1.SchemeGroupVersion.String()},
				ObjectMeta: metav1.ObjectMeta{Name: "test-loglevel", UID: types.UID(utilrand.String(5))},
				Spec: mcfgv1.KubeletConfigSpec{
					LogLevel:                  test.logLevel,
					MachineConfigPoolSelector: metav1.AddLabelToSelector(&metav1.LabelSelector{}, "", ""),
				},
			}
			err := validateUserKubeletConfig(kc)
			if err != nil {
				t.Errorf("%s: validation failed with error: %v, but should have succeeded", test.name, err)
			}
		})
	}

	// Test invalid LogLevel values
	for _, test := range invalidLogLevels {
		t.Run(test.name, func(t *testing.T) {
			kc := &mcfgv1.KubeletConfig{
				TypeMeta:   metav1.TypeMeta{APIVersion: mcfgv1.SchemeGroupVersion.String()},
				ObjectMeta: metav1.ObjectMeta{Name: "test-loglevel", UID: types.UID(utilrand.String(5))},
				Spec: mcfgv1.KubeletConfigSpec{
					LogLevel:                  test.logLevel,
					MachineConfigPoolSelector: metav1.AddLabelToSelector(&metav1.LabelSelector{}, "", ""),
				},
			}
			err := validateUserKubeletConfig(kc)
			if err == nil {
				t.Errorf("%s: validation succeeded but should have failed for LogLevel %d", test.name, *test.logLevel)
			} else {
				expectedErrMsg := fmt.Sprintf("KubeletConfig's LogLevel is not valid [0,10]: %d", *test.logLevel)
				if !strings.Contains(err.Error(), expectedErrMsg) {
					t.Errorf("%s: expected error message containing '%s', got '%s'", test.name, expectedErrMsg, err.Error())
				}
			}
		})
	}
}

func TestKubeletFeatureExists(t *testing.T) {
	for _, platform := range []osev1.PlatformType{osev1.AWSPlatformType, osev1.NonePlatformType, "Unrecognized"} {
		t.Run(string(platform), func(t *testing.T) {
			f := newFixture(t)
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
			f.newController(fgHandler)

			cc := newControllerConfig(ctrlcommon.ControllerConfigName, platform)
			mcp := helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0")
			mcp2 := helpers.NewMachineConfigPool("worker", nil, helpers.WorkerSelector, "v0")
			kc1 := newKubeletConfig("smaller-max-pods", &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))
			kubeletConfigKey, _ := getManagedKubeletConfigKey(mcp, f.client, kc1)
			mcs := helpers.NewMachineConfig(kubeletConfigKey, map[string]string{"node-role/master": ""}, "dummy://", []ign3types.File{{}})
			mcsDeprecated := mcs.DeepCopy()
			mcsDeprecated.Name = getManagedKubeletConfigKeyDeprecated(mcp)

			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, mcp)
			f.mcpLister = append(f.mcpLister, mcp2)
			f.mckLister = append(f.mckLister, kc1)
			f.objects = append(f.objects, kc1)

			features := newFeatures("cluster", nil)
			f.featLister = append(f.featLister, features)

			f.expectGetMachineConfigAction(mcs)
			f.expectGetMachineConfigAction(mcsDeprecated)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfigRoot(kc1)
			f.expectCreateMachineConfigAction(mcs)
			f.expectPatchKubeletConfig(kc1, kcfgPatchBytes)
			f.expectGetMachineConfigAction(mcs)
			f.expectUpdateKubeletConfig(kc1)

			f.run(getKey(kc1, t))
		})
	}
}

func getKey(config *mcfgv1.KubeletConfig, t *testing.T) string {
	key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(config)
	if err != nil {
		t.Errorf("Unexpected error getting key for config %v: %v", config.Name, err)
		return ""
	}
	return key
}

func getKeyFromFeatureGate(gate *osev1.FeatureGate, t *testing.T) string {
	key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(gate)
	if err != nil {
		t.Errorf("Unexpected error getting key for FeatureGate %v: %v", gate.Name, err)
		return ""
	}
	return key
}

func getKeyFromConfigNode(node *osev1.Node, t *testing.T) string {
	key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(node)
	if err != nil {
		t.Errorf("Unexpected error getting key for Config Node %v: %v", node.Name, err)
		return ""
	}
	return key
}

func TestCleanUpStatusConditions(t *testing.T) {
	type status struct {
		curtStatus   []mcfgv1.KubeletConfigCondition
		newStatus    mcfgv1.KubeletConfigCondition
		expectStatus []mcfgv1.KubeletConfigCondition
	}

	newDiffCondition := mcfgv1.KubeletConfigCondition{
		LastTransitionTime: metav1.Now(),
		Message:            "Status: new",
	}
	newSameCondition := mcfgv1.KubeletConfigCondition{
		LastTransitionTime: metav1.Now(),
		Message:            "same status",
	}
	conditionsTest := []status{
		// append new status to current conditions
		{
			curtStatus: []mcfgv1.KubeletConfigCondition{},
			newStatus:  newDiffCondition,
			expectStatus: []mcfgv1.KubeletConfigCondition{{
				LastTransitionTime: newDiffCondition.LastTransitionTime,
				Message:            newDiffCondition.Message,
			}},
		},
		// update only timestamp
		{
			curtStatus: []mcfgv1.KubeletConfigCondition{
				{
					Message: "same status",
				},
				{
					Message: "same status",
				},
			},
			newStatus: newSameCondition,
			expectStatus: []mcfgv1.KubeletConfigCondition{
				{
					Message: "same status",
				},
				newSameCondition,
			},
		},
		// append new condition keeps status limit to 3
		{
			curtStatus: []mcfgv1.KubeletConfigCondition{
				{
					Message: "status 1",
				},
				{
					Message: "status 2",
				},
				{
					Message: "status 3",
				},
			},
			newStatus: newDiffCondition,
			expectStatus: []mcfgv1.KubeletConfigCondition{
				{
					Message: "status 2",
				},
				{
					Message: "status 3",
				},
				newDiffCondition,
			},
		},
	}

	for _, tc := range conditionsTest {
		cleanUpStatusConditions(&tc.curtStatus, tc.newStatus)
		for i := 0; i < len(tc.expectStatus); i++ {
			if tc.curtStatus[i].Message != tc.expectStatus[i].Message {
				t.Fatal("expect: ", tc.expectStatus, "actual: ", tc.curtStatus[i])
			}
		}
	}
}

func TestRemoveLegacyConditions(t *testing.T) {
	conditions := []mcfgv1.KubeletConfigCondition{
		{Type: mcfgv1.KubeletConfigSuccess, Status: corev1.ConditionTrue, Message: "Success"},
		{Type: mcfgv1.KubeletConfigAccepted, Status: corev1.ConditionTrue, Message: "Success"},
		{Type: mcfgv1.KubeletConfigFailure, Status: corev1.ConditionTrue, Message: "Error"},
	}

	removeLegacyConditions(&conditions)
	require.Equal(t, 1, len(conditions))
	assert.Equal(t, mcfgv1.KubeletConfigAccepted, conditions[0].Type)
}

func TestKubeletConfigResync(t *testing.T) {
	for _, platform := range []osev1.PlatformType{osev1.AWSPlatformType, osev1.NonePlatformType, "unrecognized"} {
		t.Run(string(platform), func(t *testing.T) {
			f := newFixture(t)
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
			f.newController(fgHandler)

			cc := newControllerConfig(ctrlcommon.ControllerConfigName, platform)
			mcp := helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0")
			mcp2 := helpers.NewMachineConfigPool("worker", nil, helpers.WorkerSelector, "v0")
			kc1 := newKubeletConfig("smaller-max-pods", &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))
			kc2 := newKubeletConfig("smaller-max-pods-2", &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 200}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))

			kubeletConfigKey, _ := getManagedKubeletConfigKey(mcp, f.client, kc1)
			mcs := helpers.NewMachineConfig(kubeletConfigKey, map[string]string{"node-role/master": ""}, "dummy://", []ign3types.File{{}})
			mcsDeprecated := mcs.DeepCopy()
			mcsDeprecated.Name = getManagedKubeletConfigKeyDeprecated(mcp)

			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, mcp)
			f.mcpLister = append(f.mcpLister, mcp2)
			f.mckLister = append(f.mckLister, kc1)
			f.objects = append(f.objects, kc1)

			c := f.newController(fgHandler)
			err := c.syncHandler(getKey(kc1, t))
			if err != nil {
				t.Errorf("syncHandler returned: %v", err)
			}

			f.mckLister = append(f.mckLister, kc2)
			f.objects = append(f.objects, kc2)

			c = f.newController(fgHandler)
			err = c.syncHandler(getKey(kc2, t))
			if err != nil {
				t.Errorf("syncHandler returned: %v", err)
			}

			val := kc2.GetAnnotations()[ctrlcommon.MCNameSuffixAnnotationKey]
			require.Equal(t, "1", val)

			val = kc1.GetAnnotations()[ctrlcommon.MCNameSuffixAnnotationKey]
			require.Equal(t, "", val)

			// resync kc1 and kc2
			c = f.newController(fgHandler)
			err = c.syncHandler(getKey(kc1, t))
			if err != nil {
				t.Errorf("syncHandler returned: %v", err)
			}
			val = kc1.GetAnnotations()[ctrlcommon.MCNameSuffixAnnotationKey]
			require.Equal(t, "", val)

			c = f.newController(fgHandler)
			err = c.syncHandler(getKey(kc2, t))
			if err != nil {
				t.Errorf("syncHandler returned: %v", err)
			}
			val = kc2.GetAnnotations()[ctrlcommon.MCNameSuffixAnnotationKey]
			require.Equal(t, "1", val)
		})
	}
}

func TestKubeletConfigRejectsSharedGeneratedMachineConfig(t *testing.T) {
	f := newFixture(t)
	fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)

	cc := newControllerConfig(ctrlcommon.ControllerConfigName, osev1.NonePlatformType)
	worker := helpers.NewMachineConfigPool("worker", nil, helpers.WorkerSelector, "v0")
	workerSelector := metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/worker", "")

	owner := newKubeletConfig("set-pids-limit", &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100}, workerSelector)
	owner.CreationTimestamp = metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	owner.Annotations = map[string]string{ctrlcommon.MCNameSuffixAnnotationKey: ""}
	owner.Finalizers = []string{"99-worker-generated-kubelet"}

	// Suffix "" was stored when this config synced a pool where it was the only KubeletConfig.
	// It must not overwrite the worker MachineConfig the older config already owns.
	newer := newKubeletConfig("auto-sizing-reserved", &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 200}, workerSelector)
	newer.CreationTimestamp = metav1.NewTime(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	newer.Annotations = map[string]string{ctrlcommon.MCNameSuffixAnnotationKey: ""}
	newer.Finalizers = []string{"99-master-generated-kubelet"}

	workerMC := helpers.NewMachineConfigWithAnnotation(
		"99-worker-generated-kubelet",
		map[string]string{"node-role/worker": ""},
		map[string]string{"test-marker": "keep"},
		"dummy://",
		nil,
	)

	f.ccLister = append(f.ccLister, cc)
	f.mcpLister = append(f.mcpLister, worker)
	f.mckLister = append(f.mckLister, owner, newer)
	f.objects = append(f.objects, owner, newer, workerMC)

	c := f.newController(fgHandler)
	err := c.syncHandler(getKey(newer, t))
	require.Error(t, err)
	var forgotten *forgetError
	require.ErrorAs(t, err, &forgotten)
	require.Equal(t, `KubeletConfig "auto-sizing-reserved" conflicts with KubeletConfig "set-pids-limit" in pool "worker": both resolve to MachineConfig "99-worker-generated-kubelet". A KubeletConfig should target a single pool; narrow the selector or merge the settings into one KubeletConfig.`, err.Error())

	updated, getErr := c.client.MachineconfigurationV1().KubeletConfigs().Get(context.TODO(), newer.Name, metav1.GetOptions{})
	require.NoError(t, getErr)
	var accepted *mcfgv1.KubeletConfigCondition
	for i := range updated.Status.Conditions {
		if updated.Status.Conditions[i].Type == mcfgv1.KubeletConfigAccepted {
			cond := updated.Status.Conditions[i]
			accepted = &cond
		}
	}
	require.NotNil(t, accepted)
	require.Equal(t, corev1.ConditionFalse, accepted.Status)
	require.Equal(t, err.Error(), accepted.Message)
	require.Equal(t, []string{"99-master-generated-kubelet"}, updated.Finalizers)

	gotMC, getErr := c.client.MachineconfigurationV1().MachineConfigs().Get(context.TODO(), workerMC.Name, metav1.GetOptions{})
	require.NoError(t, getErr)
	require.Equal(t, "keep", gotMC.Annotations["test-marker"])
}

func TestAddAnnotationExistingKubeletConfig(t *testing.T) {
	for _, platform := range []osev1.PlatformType{osev1.AWSPlatformType, osev1.NonePlatformType, "unrecognized"} {
		t.Run(string(platform), func(t *testing.T) {
			f := newFixture(t)
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
			f.newController(fgHandler)

			cc := newControllerConfig(ctrlcommon.ControllerConfigName, platform)
			mcp := helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0")
			mcp2 := helpers.NewMachineConfigPool("worker", nil, helpers.WorkerSelector, "v0")

			kcMCKey := "99-master-generated-kubelet"
			kc1MCKey := "99-master-generated-kubelet-1"
			kc := newKubeletConfig("smaller-max-pods", &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))
			kc.Finalizers = []string{kcMCKey}
			kc1 := newKubeletConfig("smaller-max-pods-1", &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 200}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))
			kc1.SetAnnotations(map[string]string{ctrlcommon.MCNameSuffixAnnotationKey: "1"})
			kc1.Finalizers = []string{kc1MCKey}
			cfgIgn, err := kubeletConfigToIgnFile(&kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100, FeatureGates: map[string]bool{"Example": true}})
			require.NoError(t, err)
			kcMC := helpers.NewMachineConfig(kcMCKey, map[string]string{"node-role/master": ""}, "dummy://", []ign3types.File{*cfgIgn})

			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, mcp)
			f.mcpLister = append(f.mcpLister, mcp2)
			f.mckLister = append(f.mckLister, kc, kc1)
			f.objects = append(f.objects, kc, kc1, kcMC)

			// kc created before kc1,
			// make sure kc does not have annotation machineconfiguration.openshift.io/mc-name-suffix before sync, kc1 has annotation machineconfiguration.openshift.io/mc-name-suffix
			_, ok := kc.GetAnnotations()[ctrlcommon.MCNameSuffixAnnotationKey]
			require.False(t, ok)
			val := kc1.GetAnnotations()[ctrlcommon.MCNameSuffixAnnotationKey]
			require.Equal(t, "1", val)

			// no new machine config will be created
			f.expectGetMachineConfigAction(kcMC)
			f.expectGetMachineConfigAction(kcMC)
			f.expectUpdateKubeletConfigRoot(kc)
			f.expectUpdateMachineConfigAction(kcMC)
			f.expectPatchKubeletConfig(kc, []byte("{}"))
			f.expectGetMachineConfigAction(kcMC)
			f.expectUpdateKubeletConfig(kc)

			c := f.newController(fgHandler)
			err = c.syncHandler(getKey(kc, t))
			if err != nil {
				t.Errorf("syncHandler returned: %v", err)
			}

			f.validateActions()

			// kc annotation machineconfiguration.openshift.io/mc-name-suffix after sync
			val = kc.GetAnnotations()[ctrlcommon.MCNameSuffixAnnotationKey]
			require.Equal(t, "", val)
			kcFinalizers := kc.GetFinalizers()
			require.Equal(t, 1, len(kcFinalizers))
			require.Equal(t, kcMCKey, kcFinalizers[0])
		})
	}
}

// TestCleanUpDuplicatedMC test the function removes the MC from the MC list
// if the MC is of old GeneratedByControllerVersionAnnotationKey.
func TestCleanUpDuplicatedMC(t *testing.T) {
	v := version.Hash
	version.Hash = "3.2.0"
	versionDegrade := "3.1.0"
	defer func() {
		version.Hash = v
	}()
	for _, platform := range []osev1.PlatformType{osev1.AWSPlatformType, osev1.NonePlatformType, "unrecognized"} {
		t.Run(string(platform), func(t *testing.T) {
			f := newFixture(t)
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
			f.newController(fgHandler)
			cc := newControllerConfig(ctrlcommon.ControllerConfigName, platform)
			mcp := helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0")
			f.ccLister = append(f.ccLister, cc)
			f.mcpLister = append(f.mcpLister, mcp)

			// test case: kubeletconfig kc1, two machine config was generated from it: 99-master-generated-kubelet, 99-master-generated-kubelet-1
			// action: upgrade, only 99-master-generated-kubelet-1 will update GeneratedByControllerVersionAnnotationKey
			// expect result: 99-master-generated-kubelet will be deleted
			kc1 := newKubeletConfig("smaller-max-pods", &kubeletconfigv1beta1.KubeletConfiguration{MaxPods: 100}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))
			kc1.SetAnnotations(map[string]string{
				ctrlcommon.MCNameSuffixAnnotationKey: "1",
			})
			f.mckLister = append(f.mckLister, kc1)
			f.objects = append(f.objects, kc1)

			ctrl := f.newController(fgHandler)

			// machineconfig with wrong version needs to be removed
			machineConfigDegrade := mcfgv1.MachineConfig{
				ObjectMeta: metav1.ObjectMeta{Name: "99-master-generated-kubelet", UID: types.UID(utilrand.String(5))},
			}
			machineConfigDegrade.Annotations = make(map[string]string)
			machineConfigDegrade.Annotations[ctrlcommon.GeneratedByControllerVersionAnnotationKey] = versionDegrade
			ctrl.client.MachineconfigurationV1().MachineConfigs().Create(context.TODO(), &machineConfigDegrade, metav1.CreateOptions{})

			// MC will be upgraded
			machineConfigUpgrade := mcfgv1.MachineConfig{
				ObjectMeta: metav1.ObjectMeta{Name: "99-master-generated-kubelet-1", UID: types.UID(utilrand.String(5))},
			}
			machineConfigUpgrade.Annotations = make(map[string]string)
			machineConfigUpgrade.Annotations[ctrlcommon.GeneratedByControllerVersionAnnotationKey] = versionDegrade
			ctrl.client.MachineconfigurationV1().MachineConfigs().Create(context.TODO(), &machineConfigUpgrade, metav1.CreateOptions{})

			// machine config has no substring "generated-xxx" will stay
			machineConfigDegradeNotGen := mcfgv1.MachineConfig{
				ObjectMeta: metav1.ObjectMeta{Name: "custom-kubelet", UID: types.UID(utilrand.String(5))},
			}
			machineConfigDegradeNotGen.Annotations = make(map[string]string)
			machineConfigDegradeNotGen.Annotations[ctrlcommon.GeneratedByControllerVersionAnnotationKey] = versionDegrade
			ctrl.client.MachineconfigurationV1().MachineConfigs().Create(context.TODO(), &machineConfigDegradeNotGen, metav1.CreateOptions{})

			// before the upgrade, 3 machine config exist
			mcList, err := ctrl.client.MachineconfigurationV1().MachineConfigs().List(context.TODO(), metav1.ListOptions{})
			require.NoError(t, err)
			require.Len(t, mcList.Items, 3)

			if err := ctrl.syncHandler(getKey(kc1, t)); err != nil {
				t.Errorf("syncHandler returned: %v", err)
			}

			// successful test: only custom and upgraded MCs stay
			mcList, err = ctrl.client.MachineconfigurationV1().MachineConfigs().List(context.TODO(), metav1.ListOptions{})
			require.NoError(t, err)
			assert.Equal(t, 2, len(mcList.Items))
			actual := make(map[string]mcfgv1.MachineConfig)
			for _, mc := range mcList.Items {
				require.GreaterOrEqual(t, len(mc.Annotations), 1)
				actual[mc.Name] = mc
			}
			_, ok := actual[machineConfigDegradeNotGen.Name]
			require.True(t, ok, "expect custom-kubelet in the list, but got false")
			_, ok = actual[machineConfigUpgrade.Name]
			require.True(t, ok, "expect 99-master-generated-kubelet-1 in the list, but got false")
		})
	}
}

// This test ensures that that the rendering works properly for all types of TLS security profiles
func TestKubeletConfigTLSGroupsOverride(t *testing.T) {
	custom := func(groups ...osev1.TLSGroup) *osev1.TLSSecurityProfile {
		return &osev1.TLSSecurityProfile{
			Type: osev1.TLSProfileCustomType,
			Custom: &osev1.CustomTLSProfile{
				TLSProfileSpec: osev1.TLSProfileSpec{
					Ciphers:       []string{"ECDHE-RSA-AES128-GCM-SHA256"},
					MinTLSVersion: osev1.VersionTLS12,
					Groups:        groups,
				},
			},
		}
	}

	tests := []struct {
		name       string
		apiServer  *osev1.TLSSecurityProfile
		kubelet    *osev1.TLSSecurityProfile
		rawCurves  []int32
		targetFIPS bool
		want       []int32
	}{
		{
			name: "default Intermediate groups apply with no profiles",
			want: []int32{4588, 29, 23, 24},
		},
		{
			name:    "KubeletConfig groups apply with no cluster-wide profile",
			kubelet: custom(osev1.TLSGroupSecP256r1, osev1.TLSGroupX25519),
			want:    []int32{23, 29},
		},
		{
			name:      "KubeletConfig groups win over APIServer groups",
			apiServer: custom(osev1.TLSGroupX25519),
			kubelet:   custom(osev1.TLSGroupSecP384r1),
			want:      []int32{24},
		},
		{
			name:      "a named KubeletConfig profile replaces inherited Custom groups",
			apiServer: custom(osev1.TLSGroupX25519),
			kubelet:   &osev1.TLSSecurityProfile{Type: osev1.TLSProfileIntermediateType},
			want:      []int32{4588, 29, 23, 24},
		},
		{
			name:      "a Custom KubeletConfig profile without groups clears inherited groups",
			apiServer: custom(osev1.TLSGroupX25519),
			kubelet:   custom(),
		},
		{
			name:      "APIServer groups survive when the KubeletConfig sets no profile",
			apiServer: custom(osev1.TLSGroupX25519),
			want:      []int32{29},
		},
		{
			name:      "raw curves override APIServer groups",
			apiServer: custom(osev1.TLSGroupX25519),
			rawCurves: []int32{23},
			want:      []int32{23},
		},
		{
			name:      "non-FIPS target keeps raw curves",
			rawCurves: []int32{4588},
			want:      []int32{4588},
		},
		{
			name:       "FIPS target drops non-approved raw curves",
			rawCurves:  []int32{4588},
			targetFIPS: true,
			want:       nil,
		},
		{
			name:       "FIPS target keeps only approved raw curves",
			rawCurves:  []int32{23, 4588},
			targetFIPS: true,
			want:       []int32{23},
		},
	}

	for _, gateEnabled := range []bool{false, true} {
		for _, test := range tests {
			t.Run(fmt.Sprintf("gate=%t/%s", gateEnabled, test.name), func(t *testing.T) {
				f := newFixture(t)
				fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
				if gateEnabled {
					fgHandler = ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{features.FeatureGateTLSGroupPreferences}, nil)
				}

				f.apiserverLister = []*osev1.APIServer{{
					ObjectMeta: metav1.ObjectMeta{Name: ctrlcommon.APIServerInstanceName},
					Spec:       osev1.APIServerSpec{TLSSecurityProfile: test.apiServer},
				}}
				f.ccLister = append(f.ccLister, newControllerConfig(ctrlcommon.ControllerConfigName, osev1.AWSPlatformType))
				f.mcpLister = append(f.mcpLister, helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0"))
				if test.targetFIPS {
					f.mcLister = append(f.mcLister, fipsMachineConfig("master"))
				}

				kc := newKubeletConfig("tls-groups", &kubeletconfigv1beta1.KubeletConfiguration{TLSCurvePreferences: test.rawCurves},
					metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))
				kc.Spec.TLSSecurityProfile = test.kubelet
				f.mckLister = append(f.mckLister, kc)
				f.objects = append(f.objects, kc)

				ctrl := f.newController(fgHandler)
				require.NoError(t, ctrl.syncHandler(getKey(kc, t)))

				got := renderedKubeletConfig(t, ctrl, "99-master-generated-kubelet")
				want := test.want
				if !gateEnabled && len(test.rawCurves) == 0 {
					want = nil
				}
				require.Equal(t, want, got.TLSCurvePreferences)
			})
		}
	}
}

// renderedKubeletConfig pulls /etc/kubernetes/kubelet.conf back out of a generated
// MachineConfig and decodes it.
func renderedKubeletConfig(t *testing.T, ctrl *Controller, mcName string) *kubeletconfigv1beta1.KubeletConfiguration {
	t.Helper()

	mc, err := ctrl.client.MachineconfigurationV1().MachineConfigs().Get(context.TODO(), mcName, metav1.GetOptions{})
	require.NoError(t, err)
	ign, err := ctrlcommon.ParseAndConvertConfig(mc.Spec.Config.Raw)
	require.NoError(t, err)

	for _, file := range ign.Storage.Files {
		if file.Path != kubeletConfigPath {
			continue
		}
		contents, err := ctrlcommon.DecodeIgnitionFileContents(file.Contents.Source, file.Contents.Compression)
		require.NoError(t, err)
		decoded, err := DecodeKubeletConfig(contents)
		require.NoError(t, err)
		return decoded
	}

	t.Fatalf("%s does not contain /etc/kubernetes/kubelet.conf", mcName)
	return nil
}

func TestKubeletConfigTLSRender(t *testing.T) {
	TestCases := []struct {
		name      string
		apiserver *osev1.APIServer
	}{
		{
			name:      "Empty API server object",
			apiserver: &osev1.APIServer{ObjectMeta: metav1.ObjectMeta{Name: ctrlcommon.APIServerInstanceName}},
		},
		{
			name:      "Empty TLS profile",
			apiserver: &osev1.APIServer{ObjectMeta: metav1.ObjectMeta{Name: ctrlcommon.APIServerInstanceName}},
		},
		{
			name: "Old TLS profile",
			apiserver: &osev1.APIServer{
				ObjectMeta: metav1.ObjectMeta{Name: ctrlcommon.APIServerInstanceName},
				Spec: osev1.APIServerSpec{
					TLSSecurityProfile: &osev1.TLSSecurityProfile{Type: osev1.TLSProfileOldType},
				},
			},
		},
		{
			name: "Intermediate TLS profile",
			apiserver: &osev1.APIServer{
				ObjectMeta: metav1.ObjectMeta{Name: ctrlcommon.APIServerInstanceName},
				Spec: osev1.APIServerSpec{
					TLSSecurityProfile: &osev1.TLSSecurityProfile{Type: osev1.TLSProfileIntermediateType},
				},
			},
		},
		{
			name: "Custom TLS profile",
			apiserver: &osev1.APIServer{
				ObjectMeta: metav1.ObjectMeta{Name: ctrlcommon.APIServerInstanceName},
				Spec: osev1.APIServerSpec{
					TLSSecurityProfile: &osev1.TLSSecurityProfile{
						Type: osev1.TLSProfileCustomType,
						Custom: &osev1.CustomTLSProfile{
							TLSProfileSpec: osev1.TLSProfileSpec{
								Ciphers: []string{
									"TLS_AES_128_GCM_SHA256",
									"TLS_AES_256_GCM_SHA384",
									"TLS_CHACHA20_POLY1305_SHA256",
									"ECDHE-ECDSA-AES128-GCM-SHA256",
									"ECDHE-RSA-AES128-GCM-SHA256",
									"ECDHE-ECDSA-AES256-GCM-SHA384",
								},
								MinTLSVersion: osev1.VersionTLS12,
							},
						},
					},
				},
			},
		},
		{
			name: "Custom TLS profile with groups",
			apiserver: &osev1.APIServer{
				ObjectMeta: metav1.ObjectMeta{Name: ctrlcommon.APIServerInstanceName},
				Spec: osev1.APIServerSpec{
					TLSSecurityProfile: &osev1.TLSSecurityProfile{
						Type: osev1.TLSProfileCustomType,
						Custom: &osev1.CustomTLSProfile{
							TLSProfileSpec: osev1.TLSProfileSpec{
								Ciphers:       []string{"TLS_AES_128_GCM_SHA256"},
								MinTLSVersion: osev1.VersionTLS13,
								Groups:        []osev1.TLSGroup{osev1.TLSGroupX25519MLKEM768, osev1.TLSGroupX25519},
							},
						},
					},
				},
			},
		},
	}

	for _, testCase := range TestCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			cc := newControllerConfig(ctrlcommon.ControllerConfigName, osev1.AWSPlatformType)
			f.ccLister = append(f.ccLister, cc)

			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
			ctrl := f.newController(fgHandler)

			kubeletConfig, err := generateOriginalKubeletConfigIgn(cc, ctrl.templatesDir, "master", fgHandler, testCase.apiserver, ctrlcommon.TLSGroupsOptions{})
			if err != nil {
				t.Errorf("could not generate kubelet config from templates %v", err)
			}
			contents, err := ctrlcommon.DecodeIgnitionFileContents(kubeletConfig.Contents.Source, kubeletConfig.Contents.Compression)
			require.NoError(t, err)
			originalKubeConfig, err := DecodeKubeletConfig(contents)
			require.NoError(t, err)
			// Generate expected profiles from helper function
			var expectedTLSCipherSuites []string
			var expectedTLSMinVersion string
			// Use an intermediate profile for the nil cases
			if testCase.apiserver == nil || testCase.apiserver.Spec.TLSSecurityProfile == nil {
				expectedTLSMinVersion, expectedTLSCipherSuites = ctrlcommon.GetSecurityProfileCiphers(&osev1.TLSSecurityProfile{Type: osev1.TLSProfileIntermediateType})
			} else {
				expectedTLSMinVersion, expectedTLSCipherSuites = ctrlcommon.GetSecurityProfileCiphers(testCase.apiserver.Spec.TLSSecurityProfile)
			}

			require.Equal(t, originalKubeConfig.TLSCipherSuites, expectedTLSCipherSuites)
			require.Equal(t, originalKubeConfig.TLSMinVersion, expectedTLSMinVersion)

			var expectedTLSCurvePreferences []int32
			if testCase.apiserver != nil {
				expectedTLSCurvePreferences = ctrlcommon.GetSecurityProfileGroups(testCase.apiserver.Spec.TLSSecurityProfile, ctrlcommon.TLSGroupsOptions{})
			}
			require.Equal(t, expectedTLSCurvePreferences, originalKubeConfig.TLSCurvePreferences)
			if expectedTLSCurvePreferences == nil {
				require.NotContains(t, string(contents), "tlsCurvePreferences")
			}
		})
	}
}

// This test ensures that a user defined kubeletConfiguration overrides the TLS profile
// specified by the APIServer object and the one under the KubeletConfig CR's own spec.
func TestKubeletConfigTLSOverride(t *testing.T) {
	f := newFixture(t)
	fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)
	f.newController(fgHandler)
	cc := newControllerConfig(ctrlcommon.ControllerConfigName, osev1.AWSPlatformType)
	mcp := helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0")
	f.apiserverLister = []*osev1.APIServer{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: ctrlcommon.APIServerInstanceName,
			},
			Spec: osev1.APIServerSpec{
				TLSSecurityProfile: &osev1.TLSSecurityProfile{Type: osev1.TLSProfileOldType},
			},
		},
	}

	f.ccLister = append(f.ccLister, cc)
	f.mcpLister = append(f.mcpLister, mcp)

	overrideTLSMinVersion, overrideTLSCiphers := ctrlcommon.GetSecurityProfileCiphers(&osev1.TLSSecurityProfile{Type: osev1.TLSProfileIntermediateType})
	userDefinedKC := newKubeletConfig("tls-override", &kubeletconfigv1beta1.KubeletConfiguration{TLSCipherSuites: overrideTLSCiphers, TLSMinVersion: overrideTLSMinVersion}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))

	// The CR also asks for a different TLS profile under spec; the raw kubelet config must
	// still win, exactly as mergo has always applied it to every other kubelet field.
	userDefinedKC.Spec.TLSSecurityProfile = &osev1.TLSSecurityProfile{
		Type: osev1.TLSProfileCustomType,
		Custom: &osev1.CustomTLSProfile{
			TLSProfileSpec: osev1.TLSProfileSpec{
				Ciphers:       []string{"TLS_AES_256_GCM_SHA384"},
				MinTLSVersion: osev1.VersionTLS13,
			},
		},
	}

	f.mckLister = append(f.mckLister, userDefinedKC)
	f.objects = append(f.objects, userDefinedKC)

	ctrl := f.newController(fgHandler)

	if err := ctrl.syncHandler(getKey(userDefinedKC, t)); err != nil {
		t.Errorf("syncHandler returned: %v", err)
	}

	// Grab the MachineConfig generated by the controller, and decode the content of the kubelet config file
	generatedConfig, err := ctrl.client.MachineconfigurationV1().MachineConfigs().Get(context.TODO(), "99-master-generated-kubelet", metav1.GetOptions{})
	require.NoError(t, err)

	generatedIgnConfig, err := ctrlcommon.ParseAndConvertConfig(generatedConfig.Spec.Config.Raw)
	require.NoError(t, err)
	var kubeletConfigFile ign3types.File
	for _, file := range generatedIgnConfig.Storage.Files {
		if file.Path == kubeletConfigPath {
			kubeletConfigFile = file
		}
	}
	require.NotEmpty(t, kubeletConfigFile)

	// Decode this to a native KubeletConfiguration object
	contents, err := ctrlcommon.DecodeIgnitionFileContents(kubeletConfigFile.Contents.Source, kubeletConfigFile.Contents.Compression)
	require.NoError(t, err)
	kc, err := DecodeKubeletConfig(contents)
	require.NoError(t, err)

	// The rendered config carries the raw values, not the ones from spec.tlsSecurityProfile.
	specMinVersion, specCiphers := ctrlcommon.GetSecurityProfileCiphers(userDefinedKC.Spec.TLSSecurityProfile)
	require.NotEqual(t, overrideTLSCiphers, specCiphers, "the spec profile must differ from the raw config for this assertion to be meaningful")
	require.NotEqual(t, overrideTLSMinVersion, specMinVersion)
	require.Equal(t, kc.TLSCipherSuites, overrideTLSCiphers)
	require.Equal(t, kc.TLSMinVersion, overrideTLSMinVersion)
}

// TestKubeletConfigRawOverridesRenderedFields tests the general precedence between
// spec.kubeletConfig (raw) and everything else: the raw config is merged last with
// mergo.WithOverride, so it wins over values rendered from the templates and over values
// derived from the CR's spec.tlsSecurityProfile. Fields it does not mention are untouched.
func TestKubeletConfigRawOverridesRenderedFields(t *testing.T) {
	f := newFixture(t)
	fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{"Example"}, nil)

	f.apiserverLister = []*osev1.APIServer{{
		ObjectMeta: metav1.ObjectMeta{Name: ctrlcommon.APIServerInstanceName},
		Spec:       osev1.APIServerSpec{TLSSecurityProfile: &osev1.TLSSecurityProfile{Type: osev1.TLSProfileOldType}},
	}}
	f.ccLister = append(f.ccLister, newControllerConfig(ctrlcommon.ControllerConfigName, osev1.AWSPlatformType))
	f.mcpLister = append(f.mcpLister, helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0"))

	// The master template renders maxPods 250, containerLogMaxSize 50Mi, podPidsLimit 4096,
	// kubeAPIQPS 50 and staticPodPath /etc/kubernetes/manifests.
	podPidsLimit := int64(8192)
	overrideTLSMinVersion, overrideTLSCiphers := ctrlcommon.GetSecurityProfileCiphers(&osev1.TLSSecurityProfile{Type: osev1.TLSProfileIntermediateType})
	kc := newKubeletConfig("raw-wins", &kubeletconfigv1beta1.KubeletConfiguration{
		MaxPods:             500,
		ContainerLogMaxSize: "100Mi",
		PodPidsLimit:        &podPidsLimit,
		TLSCipherSuites:     overrideTLSCiphers,
		TLSMinVersion:       overrideTLSMinVersion,
	}, metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))

	// The CR's spec asks for a different TLS profile; raw wins for TLS too, same as above.
	kc.Spec.TLSSecurityProfile = &osev1.TLSSecurityProfile{
		Type: osev1.TLSProfileCustomType,
		Custom: &osev1.CustomTLSProfile{
			TLSProfileSpec: osev1.TLSProfileSpec{
				Ciphers:       []string{"TLS_AES_256_GCM_SHA384"},
				MinTLSVersion: osev1.VersionTLS13,
			},
		},
	}

	f.mckLister = append(f.mckLister, kc)
	f.objects = append(f.objects, kc)

	ctrl := f.newController(fgHandler)
	require.NoError(t, ctrl.syncHandler(getKey(kc, t)))

	got := renderedKubeletConfig(t, ctrl, "99-master-generated-kubelet")

	// Raw values win, whether their source was the template or spec.tlsSecurityProfile.
	require.Equal(t, int32(500), got.MaxPods)
	require.Equal(t, "100Mi", got.ContainerLogMaxSize)
	require.NotNil(t, got.PodPidsLimit)
	require.Equal(t, int64(8192), *got.PodPidsLimit)
	require.Equal(t, overrideTLSCiphers, got.TLSCipherSuites)
	require.Equal(t, overrideTLSMinVersion, got.TLSMinVersion)

	// Fields raw does not mention keep the values rendered from the templates.
	require.NotNil(t, got.KubeAPIQPS)
	require.Equal(t, int32(50), *got.KubeAPIQPS)
	require.Equal(t, "/etc/kubernetes/manifests", got.StaticPodPath)
}

// fipsMachineConfig models the installer's FIPS MachineConfig for a role.
func fipsMachineConfig(role string) *mcfgv1.MachineConfig {
	return &mcfgv1.MachineConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:   fmt.Sprintf("99-%s-fips", role),
			Labels: map[string]string{ctrlcommon.MachineConfigRoleLabel: role},
		},
		Spec: mcfgv1.MachineConfigSpec{FIPS: true},
	}
}

// KubeletConfig overrides must follow the target MachineConfigs' FIPS setting.
func TestKubeletConfigTLSGroupsFollowTargetFIPS(t *testing.T) {
	profile := &osev1.TLSSecurityProfile{
		Type: osev1.TLSProfileCustomType,
		Custom: &osev1.CustomTLSProfile{
			TLSProfileSpec: osev1.TLSProfileSpec{
				Ciphers:       []string{"ECDHE-RSA-AES128-GCM-SHA256"},
				MinTLSVersion: osev1.VersionTLS12,
				Groups: []osev1.TLSGroup{
					osev1.TLSGroupX25519MLKEM768,
					osev1.TLSGroupSecP256r1,
				},
			},
		},
	}

	for _, test := range []struct {
		name       string
		targetFIPS bool
		want       []int32
	}{
		{name: "non-FIPS target keeps the post-quantum group", targetFIPS: false, want: []int32{4588, 23}},
		{name: "FIPS target drops it", targetFIPS: true, want: []int32{23}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			fgHandler := ctrlcommon.NewFeatureGatesHardcodedHandler([]osev1.FeatureGateName{features.FeatureGateTLSGroupPreferences}, nil)

			f.ccLister = append(f.ccLister, newControllerConfig(ctrlcommon.ControllerConfigName, osev1.AWSPlatformType))
			f.mcpLister = append(f.mcpLister, helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v0"))
			if test.targetFIPS {
				f.mcLister = append(f.mcLister, fipsMachineConfig("master"))
			}

			kc := newKubeletConfig("tls-groups-fips", &kubeletconfigv1beta1.KubeletConfiguration{},
				metav1.AddLabelToSelector(&metav1.LabelSelector{}, "pools.operator.machineconfiguration.openshift.io/master", ""))
			kc.Spec.TLSSecurityProfile = profile
			f.mckLister = append(f.mckLister, kc)
			f.objects = append(f.objects, kc)

			ctrl := f.newController(fgHandler)
			require.NoError(t, ctrl.syncHandler(getKey(kc, t)))

			got := renderedKubeletConfig(t, ctrl, "99-master-generated-kubelet")
			require.Equal(t, test.want, got.TLSCurvePreferences)
		})
	}
}
