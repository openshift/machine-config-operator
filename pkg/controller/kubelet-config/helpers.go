package kubeletconfig

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"

	ign3types "github.com/coreos/ignition/v2/config/v3_6/types"
	"github.com/imdario/mergo"
	osev1 "github.com/openshift/api/config/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/klog/v2"
	kubeletconfigv1beta1 "k8s.io/kubelet/config/v1beta1"
	kubeletypes "k8s.io/kubernetes/pkg/kubelet/types"

	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	mcfgclientset "github.com/openshift/client-go/machineconfiguration/clientset/versioned"
	"github.com/openshift/machine-config-operator/pkg/apihelpers"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
)

const (
	emptyInput                    = ""
	managedNodeConfigKeyPrefix    = "97"
	managedFeaturesKeyPrefix      = "98"
	managedKubeletConfigKeyPrefix = "99"
	protectKernelDefaultsStr      = "\"protectKernelDefaults\":false"
	kubeletConfigPath             = "/etc/kubernetes/kubelet.conf"
)

func createNewKubeletDynamicSystemReservedIgnition(autoSystemReserved *bool, userDefinedSystemReserved map[string]string) *ign3types.File {
	var autoNodeSizing string
	var systemReservedMemory string
	var systemReservedCPU string
	var systemReservedEphemeralStorage string

	if autoSystemReserved == nil {
		autoNodeSizing = "false"
	} else {
		autoNodeSizing = strconv.FormatBool(*autoSystemReserved)
	}

	if val, ok := userDefinedSystemReserved["memory"]; ok && val != "" {
		systemReservedMemory = val
	} else {
		systemReservedMemory = "1Gi"
	}

	if val, ok := userDefinedSystemReserved["cpu"]; ok && val != "" {
		systemReservedCPU = val
	} else {
		systemReservedCPU = "500m"
	}

	if val, ok := userDefinedSystemReserved["ephemeral-storage"]; ok && val != "" {
		systemReservedEphemeralStorage = val
	} else {
		systemReservedEphemeralStorage = "1Gi"
	}

	config := fmt.Sprintf("NODE_SIZING_ENABLED=%s\nSYSTEM_RESERVED_MEMORY=%s\nSYSTEM_RESERVED_CPU=%s\nSYSTEM_RESERVED_ES=%s\n",
		autoNodeSizing, systemReservedMemory, systemReservedCPU, systemReservedEphemeralStorage)

	r := ctrlcommon.NewIgnFileBytesOverwriting(ctrlcommon.NodeSizingEnabledEnvPath, []byte(config))
	return &r
}

// createSystemGomaxprocsIgnition records the desired behavior; node sizing writes the computed value to /run.
func createSystemGomaxprocsIgnition(behavior mcfgv1.GomaxprocsBehaviorType) *ign3types.File {
	if behavior == "" {
		return nil
	}

	r := ctrlcommon.NewIgnFileBytesOverwriting(ctrlcommon.SystemGomaxprocsEnvPath, []byte(fmt.Sprintf("SYSTEM_GOMAXPROCS_BEHAVIOR=%s\n", behavior)))
	return &r
}

func createNewKubeletLogLevelIgnition(level int32) *ign3types.File {
	config := fmt.Sprintf("[Service]\nEnvironment=\"KUBELET_LOG_LEVEL=%d\"\n", level)
	r := ctrlcommon.NewIgnFileBytesOverwriting("/etc/systemd/system/kubelet.service.d/20-logging.conf", []byte(config))
	return &r
}

func createNewKubeletIgnition(yamlConfig []byte) *ign3types.File {

	r := ctrlcommon.NewIgnFileBytesOverwriting(kubeletConfigPath, yamlConfig)
	return &r
}

func createNewDefaultFeatureGate() *osev1.FeatureGate {
	return &osev1.FeatureGate{
		ObjectMeta: metav1.ObjectMeta{
			Name: ctrlcommon.ClusterFeatureInstanceName,
		},
		Spec: osev1.FeatureGateSpec{
			FeatureGateSelection: osev1.FeatureGateSelection{
				FeatureSet: osev1.Default,
			},
		},
	}
}

func createNewDefaultNodeconfig() *osev1.Node {
	return &osev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: ctrlcommon.ClusterNodeInstanceName,
		},
		Spec: osev1.NodeSpec{},
	}
}

func createNewDefaultNodeconfigWithCgroup(mode osev1.CgroupMode) *osev1.Node {
	return &osev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: ctrlcommon.ClusterNodeInstanceName,
		},
		Spec: osev1.NodeSpec{
			CgroupMode: mode,
		},
	}
}

func getConfigNode(ctrl *Controller, key string) (*osev1.Node, error) {
	nodeConfig, err := ctrl.nodeConfigLister.Get(ctrlcommon.ClusterNodeInstanceName)
	if errors.IsNotFound(err) {
		return nil, fmt.Errorf("missing node configuration, key: %v", key)
	} else if err != nil {
		return nil, err
	}
	return nodeConfig, nil
}

// updateOriginalKubeConfigwithNodeConfig updates the original Kubelet Configuration based on the Nodespecific configuration
func updateOriginalKubeConfigwithNodeConfig(node *osev1.Node, originalKubeletConfig *kubeletconfigv1beta1.KubeletConfiguration) error {
	// updating the kubelet specific fields based on the Node's workerlatency profile.
	// (TODO): The durations can be replaced with the defined constants in the openshift/api repository once the respective changes are merged.
	switch node.Spec.WorkerLatencyProfile {
	case osev1.MediumUpdateAverageReaction:
		originalKubeletConfig.NodeStatusUpdateFrequency = metav1.Duration{Duration: osev1.MediumNodeStatusUpdateFrequency}
	case osev1.LowUpdateSlowReaction:
		originalKubeletConfig.NodeStatusUpdateFrequency = metav1.Duration{Duration: osev1.LowNodeStatusUpdateFrequency}
	case osev1.DefaultUpdateDefaultReaction:
		originalKubeletConfig.NodeStatusUpdateFrequency = metav1.Duration{Duration: osev1.DefaultNodeStatusUpdateFrequency}
	case emptyInput:
		return nil
	default:
		return fmt.Errorf("unknown worker latency profile type found %v, failed to update the original kubelet configuration", node.Spec.WorkerLatencyProfile)
	}
	// The kubelet configuration can be updated based on the cgroupmode as well here.
	return nil
}

// updateMachineConfigwithCgroup updates the Machine Config object based on the cgroup mode present in the Config Node resource.
func updateMachineConfigwithCgroup(node *osev1.Node, mc *mcfgv1.MachineConfig) error {
	// updating the Machine Config resource with the relevant cgroup config
	var (
		kernelArgsv1                                            = []string{"systemd.unified_cgroup_hierarchy=0", "systemd.legacy_systemd_cgroup_controller=1"}
		kernelArgsv2                                            = []string{"systemd.unified_cgroup_hierarchy=1", "cgroup_no_v1=\"all\""}
		kernelArgsToAdd, kernelArgsToRemove, adjustedKernelArgs []string
	)
	switch node.Spec.CgroupMode {
	case osev1.CgroupModeV2, osev1.CgroupModeEmpty:
		kernelArgsToAdd = append(kernelArgsToAdd, kernelArgsv2...)
		kernelArgsToRemove = append(kernelArgsToRemove, kernelArgsv1...)
	default:
		return fmt.Errorf("unknown cgroup mode found %v, failed to update the machine config resource", node.Spec.CgroupMode)
	}

	for _, arg := range mc.Spec.KernelArguments {
		// only append the args we want to keep, omitting the undesired
		if !ctrlcommon.InSlice(arg, kernelArgsToRemove) {
			adjustedKernelArgs = append(adjustedKernelArgs, arg)
		}
	}

	for _, arg := range kernelArgsToAdd {
		// add the additional that aren't already there
		if !ctrlcommon.InSlice(arg, adjustedKernelArgs) {
			adjustedKernelArgs = append(adjustedKernelArgs, arg)
		}
	}
	// overwrite the KernelArguments with the adjusted KernelArgs
	mc.Spec.KernelArguments = adjustedKernelArgs
	return nil
}

func findKubeletConfig(mc *mcfgv1.MachineConfig) (*ign3types.File, error) {
	ignCfg, err := ctrlcommon.ParseAndConvertConfig(mc.Spec.Config.Raw)
	if err != nil {
		return nil, fmt.Errorf("parsing Kubelet Ignition config failed with error: %w", err)
	}
	for _, c := range ignCfg.Storage.Files {
		if c.Path == kubeletConfigPath {
			return &c, nil
		}
	}
	return nil, fmt.Errorf("could not find Kubelet Config")
}

// nolint: dupl
func getManagedKubeletConfigKey(pool *mcfgv1.MachineConfigPool, client mcfgclientset.Interface, cfg *mcfgv1.KubeletConfig) (string, error) {
	// Get all the kubelet config CRs
	kcListAll, err := client.MachineconfigurationV1().KubeletConfigs().List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("error listing kubelet configs: %w", err)
	}

	// If there is no kubelet config in the list, return the default MC name with no suffix
	if kcListAll == nil || len(kcListAll.Items) == 0 {
		return ctrlcommon.GetManagedKey(pool, client, managedKubeletConfigKeyPrefix, "kubelet", getManagedKubeletConfigKeyDeprecated(pool))
	}

	var kcList []mcfgv1.KubeletConfig
	for _, kc := range kcListAll.Items {
		selector, err := metav1.LabelSelectorAsSelector(kc.Spec.MachineConfigPoolSelector)
		if err != nil {
			return "", fmt.Errorf("invalid label selector: %w", err)
		}
		if selector.Empty() || !selector.Matches(labels.Set(pool.Labels)) {
			continue
		}
		kcList = append(kcList, kc)
	}

	for _, kc := range kcList {
		if kc.Name != cfg.Name {
			continue
		}
		val, ok := kc.GetAnnotations()[ctrlcommon.MCNameSuffixAnnotationKey]
		if !ok {
			break
		}
		// if an MC name suffix exists, append it to the default MC name and return that as this kubelet config exists and
		// we are probably doing an update action on it
		if val != "" {
			return fmt.Sprintf("%s-%s-generated-kubelet-%s", managedKubeletConfigKeyPrefix, pool.Name, val), nil
		}
		// if the suffix val is "", mc name should not suffixed the cfg to be updated is the first kubelet config has been created
		return ctrlcommon.GetManagedKey(pool, client, managedKubeletConfigKeyPrefix, "kubelet", getManagedKubeletConfigKeyDeprecated(pool))
	}

	// If we are here, this means that
	// 1. a new kubelet config was created, so we have to calculate the suffix value for its MC name
	// 2. or this is an existing kubeletconfig did not get ctrlcommon.MCNameSuffixAnnotationKey set, so we have to set the MCNameSuffixAnnotationKey to the machineconfig suffix it was rendered to, assume for existing kubeletconfig, cfg.Finalizers with the largest suffix is the machine config the kcfg was rendered to
	// if the kubelet config is the only one in the list, mc name should not suffixed since cfg is the first kubelet config to be created
	if len(kcList) == 1 {
		return ctrlcommon.GetManagedKey(pool, client, managedKubeletConfigKeyPrefix, "kubelet", getManagedKubeletConfigKeyDeprecated(pool))
	}
	// if cfg is not a newly created kubeletconfig and did not get ctrlcommon.MCNameSuffixAnnotationKey
	// but has been rendered to a machineconfig, its len(cfg.Finalizers) > 0
	if notLatestKubeletConfigInPool(kcList, cfg) {
		finalizers := cfg.GetFinalizers()
		kubeletMCPrefix := fmt.Sprintf("99-%s-generated-kubelet", pool.Name)
		latestFinalizerIdx := -1
		maxFinalizerSuffix := -1
		for i, f := range finalizers {
			// skip the finalizer:
			// the finalizer is not a machineconfig
			// the finalizer is not generated by kubeletconfig controller of this pool
			if _, err := client.MachineconfigurationV1().MachineConfigs().Get(context.TODO(), f, metav1.GetOptions{}); err != nil {
				klog.Infof("skipping error: %v", fmt.Errorf("kubeletconfig %s has invalid finalizer: %s", cfg.Name, f))
				continue
			}
			if !strings.HasPrefix(f, kubeletMCPrefix) {
				continue
			}
			arr := strings.Split(f, "-")
			suffix, err := strconv.Atoi(arr[len(arr)-1])
			// if the finalizer does not end with a number, make sure it is in the format 99-<poolname>-generated-kubelet
			// otherwise, the kcfg contains invalid finalizer, do not generate managedKey from finalizers
			if err != nil {
				key, err := ctrlcommon.GetManagedKey(pool, nil, managedKubeletConfigKeyPrefix, "kubelet", getManagedKubeletConfigKeyDeprecated(pool))
				if err != nil {
					klog.Infof("skipping error: %v", fmt.Errorf("error generating managedKey for suffix %s: %w", key, err))
					continue
				}
				if f != key {
					klog.Infof("skipping error: %v", fmt.Errorf("finalizer format does not match the managedKubeletConfigKey: %s, want: %s", f, key))
					continue
				}
				// if the suffix is not a number, f is 99-<poolname>-generated-kubelet
				suffix = 0
			}
			if suffix > maxFinalizerSuffix {
				maxFinalizerSuffix = suffix
				latestFinalizerIdx = i
			}
		}

		if latestFinalizerIdx != -1 {
			klog.Infof("return kubeletconfig managedKey from finalizers %s", finalizers[latestFinalizerIdx])
			return finalizers[latestFinalizerIdx], nil
		}
		klog.Infof("skipping error generating managedKey for existing kubeletconfig %s from finalizers", cfg.Name)
	}

	suffixNum := 0
	// Go through the list of kubelet config objects created and get the max suffix value currently created
	for _, item := range kcList {
		val, ok := item.GetAnnotations()[ctrlcommon.MCNameSuffixAnnotationKey]
		if ok && val != "" {
			// Convert the suffix value to int so we can look through the list and grab the max suffix created so far
			intVal, err := strconv.Atoi(val)
			if err != nil {
				return "", fmt.Errorf("error converting %s to int: %w", val, err)
			}
			if intVal > suffixNum {
				suffixNum = intVal
			}
		}
	}

	// The max suffix value that we can go till with this logic is 9 - this means that a user can create up to 10 different kubelet config CRs.
	// However, if there is a kc-1 mapping to mc-1 and kc-2 mapping to mc-2 and the user deletes kc-1, it will delete mc-1 but
	// then if the user creates a kc-new it will map to mc-3. This is what we want as the latest kubelet config created should be higher in priority
	// so that those changes can be rolled out to the nodes. But users will have to be mindful of how many kubelet config CRs they create. Don't think
	// anyone should ever have the need to create 10 when they can simply update an existing kubelet config unless it is to apply to another pool.
	if suffixNum+1 > ctrlcommon.MaxMCNameSuffix {
		return "", fmt.Errorf("max number of supported kubelet config (10) has been reached. Please delete old kubelet configs before retrying")
	}
	// Return the default MC name with the suffixNum+1 value appended to it
	return fmt.Sprintf("%s-%s-generated-kubelet-%s", managedKubeletConfigKeyPrefix, pool.Name, strconv.Itoa(suffixNum+1)), nil
}

func notLatestKubeletConfigInPool(kcList []mcfgv1.KubeletConfig, cfg *mcfgv1.KubeletConfig) bool {
	for _, kc := range kcList {
		if kc.CreationTimestamp.Compare(cfg.CreationTimestamp.Time) > 0 {
			return true
		}
	}
	return false
}

// conflictingKubeletConfig returns the older KubeletConfig that selects pool and already
// owns managedKey. The mc-name-suffix annotation is stored once per KubeletConfig, so a
// config that was the only one in the first pool it synced keeps suffix "" and then
// resolves to 99-<pool>-generated-kubelet in every other pool it selects. An empty name
// means cfg is the owner of managedKey, or no other KubeletConfig owns it.
func conflictingKubeletConfig(pool *mcfgv1.MachineConfigPool, client mcfgclientset.Interface, cfg *mcfgv1.KubeletConfig, managedKey string) (string, error) {
	kcList, err := kubeletConfigsSelectingPool(pool, client)
	if err != nil {
		return "", err
	}

	var current *mcfgv1.KubeletConfig
	var oldestOwner *mcfgv1.KubeletConfig
	for i := range kcList {
		kc := &kcList[i]
		if kc.Name == cfg.Name {
			current = kc
			continue
		}
		if !kubeletConfigOwnsManagedKey(pool, kc, managedKey) {
			continue
		}
		if oldestOwner == nil || kubeletConfigIsNewer(oldestOwner, kc) {
			oldestOwner = kc
		}
	}
	if oldestOwner == nil {
		return "", nil
	}

	self := cfg
	if current != nil {
		self = current
	}
	// The oldest owner keeps the MachineConfig. A later KubeletConfig must not write it.
	if kubeletConfigIsNewer(oldestOwner, self) {
		return "", nil
	}
	return oldestOwner.Name, nil
}

func kubeletConfigConflictMessage(cfgName, otherName, poolName, managedKey string) string {
	return fmt.Sprintf("KubeletConfig %q conflicts with KubeletConfig %q in pool %q: both resolve to MachineConfig %q. A KubeletConfig should target a single pool; narrow the selector or merge the settings into one KubeletConfig.", cfgName, otherName, poolName, managedKey)
}

func kubeletConfigsSelectingPool(pool *mcfgv1.MachineConfigPool, client mcfgclientset.Interface) ([]mcfgv1.KubeletConfig, error) {
	kcListAll, err := client.MachineconfigurationV1().KubeletConfigs().List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("error listing kubelet configs: %w", err)
	}
	var kcList []mcfgv1.KubeletConfig
	for _, kc := range kcListAll.Items {
		selector, err := metav1.LabelSelectorAsSelector(kc.Spec.MachineConfigPoolSelector)
		if err != nil {
			return nil, fmt.Errorf("invalid label selector: %w", err)
		}
		if selector.Empty() || !selector.Matches(labels.Set(pool.Labels)) {
			continue
		}
		kcList = append(kcList, kc)
	}
	return kcList, nil
}

func kubeletConfigOwnsManagedKey(pool *mcfgv1.MachineConfigPool, kc *mcfgv1.KubeletConfig, managedKey string) bool {
	for _, finalizer := range kc.Finalizers {
		if finalizer == managedKey {
			return true
		}
	}
	suffix, ok := kc.GetAnnotations()[ctrlcommon.MCNameSuffixAnnotationKey]
	if !ok {
		return false
	}
	if managedKubeletConfigKeyForSuffix(pool.Name, suffix) == managedKey {
		return true
	}
	// Suffix "" is the unsuffixed generated name. During upgrade that name can still
	// be the deprecated 99-<pool>-<uid>-kubelet key.
	return suffix == "" && managedKey == getManagedKubeletConfigKeyDeprecated(pool)
}

func managedKubeletConfigKeyForSuffix(poolName, suffix string) string {
	if suffix == "" {
		return fmt.Sprintf("%s-%s-generated-kubelet", managedKubeletConfigKeyPrefix, poolName)
	}
	return fmt.Sprintf("%s-%s-generated-kubelet-%s", managedKubeletConfigKeyPrefix, poolName, suffix)
}

// kubeletConfigIsNewer reports whether a was created after b. Equal timestamps use
// the name so exactly one of the two configs is treated as the later one.
func kubeletConfigIsNewer(a, b *mcfgv1.KubeletConfig) bool {
	switch a.CreationTimestamp.Compare(b.CreationTimestamp.Time) {
	case 1:
		return true
	case -1:
		return false
	default:
		return a.Name > b.Name
	}
}

func getManagedFeaturesKey(pool *mcfgv1.MachineConfigPool, client mcfgclientset.Interface) (string, error) {
	return ctrlcommon.GetManagedKey(pool, client, managedFeaturesKeyPrefix, "kubelet", getManagedFeaturesKeyDeprecated(pool))
}

// Deprecated: use getManagedFeaturesKey
func getManagedFeaturesKeyDeprecated(pool *mcfgv1.MachineConfigPool) string {
	return fmt.Sprintf("%s-%s-%s-kubelet", managedFeaturesKeyPrefix, pool.Name, pool.ObjectMeta.UID)
}

func getManagedNodeConfigKey(pool *mcfgv1.MachineConfigPool, client mcfgclientset.Interface) (string, error) {
	return ctrlcommon.GetManagedKey(pool, client, managedNodeConfigKeyPrefix, "kubelet", fmt.Sprintf("%s-%s-%s-kubelet", managedNodeConfigKeyPrefix, pool.Name, pool.ObjectMeta.UID))
}

// Deprecated: use getManagedKubeletConfigKey
func getManagedKubeletConfigKeyDeprecated(pool *mcfgv1.MachineConfigPool) string {
	return fmt.Sprintf("%s-%s-%s-kubelet", managedKubeletConfigKeyPrefix, pool.Name, pool.ObjectMeta.UID)
}

// validates a KubeletConfig and returns an error if invalid
// nolint:gocyclo
func validateUserKubeletConfig(cfg *mcfgv1.KubeletConfig) error {
	if cfg.Spec.LogLevel != nil && (*cfg.Spec.LogLevel < 0 || *cfg.Spec.LogLevel > 10) {
		return fmt.Errorf("KubeletConfig's LogLevel is not valid [0,10]: %d", *cfg.Spec.LogLevel)
	}
	if cfg.Spec.KubeletConfig == nil || cfg.Spec.KubeletConfig.Raw == nil {
		return nil
	}
	kcDecoded, err := DecodeKubeletConfig(cfg.Spec.KubeletConfig.Raw)
	if err != nil {
		return fmt.Errorf("KubeletConfig could not be unmarshalled, err: %w", err)
	}

	// Check all the fields a user cannot set within the KubeletConfig CR.
	// If a user were to set these values, the system may become unrecoverable
	// (ie: not recover after a reboot).
	// Therefore, if the KubeletConfig CR instance contains a non-zero or non-empty value
	// for one of the following fields, the MCC will not apply the CR and error out instead.
	if kcDecoded.CgroupDriver != "" {
		return fmt.Errorf("KubeletConfiguration: cgroupDriver is not allowed to be set, but contains: %s", kcDecoded.CgroupDriver)
	}
	if len(kcDecoded.ClusterDNS) > 0 {
		return fmt.Errorf("KubeletConfiguration: clusterDNS is not allowed to be set, but contains: %s", kcDecoded.ClusterDNS)
	}
	if kcDecoded.ClusterDomain != "" {
		return fmt.Errorf("KubeletConfiguration: clusterDomain is not allowed to be set, but contains: %s", kcDecoded.ClusterDomain)
	}
	if len(kcDecoded.FeatureGates) > 0 {
		return fmt.Errorf("KubeletConfiguration: featureGates is not allowed to be set, but contains: %v", kcDecoded.FeatureGates)
	}
	if kcDecoded.FailSwapOn != nil {
		return fmt.Errorf("KubeletConfiguration: failSwapOn is not allowed to be set, but contains: %v", *kcDecoded.FailSwapOn)
	}
	if kcDecoded.MemorySwap.SwapBehavior != "" {
		return fmt.Errorf("KubeletConfiguration: swapBehavior is not allowed to be set, but contains: %s", kcDecoded.MemorySwap.SwapBehavior)
	}
	if kcDecoded.SystemReserved != nil && len(kcDecoded.SystemReserved) > 0 &&
		cfg.Spec.AutoSizingReserved != nil && *cfg.Spec.AutoSizingReserved {
		return fmt.Errorf("KubeletConfiguration: autoSizingReserved and systemdReserved cannot be set together")
	}
	// Validate that systemReservedCgroup matches systemCgroups if both are set
	if kcDecoded.SystemReservedCgroup != "" && kcDecoded.SystemCgroups != "" && kcDecoded.SystemReservedCgroup != kcDecoded.SystemCgroups {
		return fmt.Errorf("KubeletConfiguration: systemReservedCgroup (%s) must match systemCgroups (%s)", kcDecoded.SystemReservedCgroup, kcDecoded.SystemCgroups)
	}
	return nil
}

// validateStaticPodPathGivenPool validates staticPodPath based on the target pool.
// Control plane pools cannot have staticPodPath set at all.
// Worker and custom pools may only set staticPodPath to "" to disable static pods.
func validateStaticPodPathGivenPool(cfg *mcfgv1.KubeletConfig, pool *mcfgv1.MachineConfigPool) error {
	if cfg.Spec.KubeletConfig == nil || cfg.Spec.KubeletConfig.Raw == nil {
		return nil
	}
	if isControlPlanePool(pool) {
		if strings.Contains(string(cfg.Spec.KubeletConfig.Raw), "\"staticPodPath\"") {
			return fmt.Errorf("KubeletConfiguration: staticPodPath is not allowed to be set for control plane pool %q", pool.Name)
		}
		return nil
	}
	kcDecoded, err := DecodeKubeletConfig(cfg.Spec.KubeletConfig.Raw)
	if err != nil {
		return fmt.Errorf("KubeletConfig could not be unmarshalled, err: %w", err)
	}
	if kcDecoded.StaticPodPath != "" {
		return fmt.Errorf("KubeletConfiguration: staticPodPath must be empty for pool %q, but contains: %s", pool.Name, kcDecoded.StaticPodPath)
	}
	return nil
}

// isControlPlanePool returns true if the pool targets control plane nodes,
// either by name (master, arbiter) or by selecting nodes with the master label.
func isControlPlanePool(pool *mcfgv1.MachineConfigPool) bool {
	if pool.Name == ctrlcommon.MachineConfigPoolMaster || pool.Name == ctrlcommon.MachineConfigPoolArbiter {
		return true
	}
	if pool.Spec.NodeSelector == nil {
		return false
	}
	if pool.Spec.NodeSelector.MatchLabels != nil {
		if _, ok := pool.Spec.NodeSelector.MatchLabels[ctrlcommon.MasterLabel]; ok {
			return true
		}
	}
	for _, expr := range pool.Spec.NodeSelector.MatchExpressions {
		if expr.Key == ctrlcommon.MasterLabel && (expr.Operator == metav1.LabelSelectorOpExists || expr.Operator == metav1.LabelSelectorOpIn) {
			return true
		}
	}
	return false
}

// wrapErrorWithCondition converts an error into a KubeletConfigCondition with type KubeletConfigAccepted.
// If err is non-nil, the condition status is set to False; otherwise it is set to True.
// Optional args can provide a format string and values to override the default condition message.
func wrapErrorWithCondition(err error, args ...interface{}) mcfgv1.KubeletConfigCondition {
	var condition *mcfgv1.KubeletConfigCondition
	if err != nil {
		condition = apihelpers.NewKubeletConfigCondition(
			mcfgv1.KubeletConfigAccepted,
			corev1.ConditionFalse,
			fmt.Sprintf("Error: %v", err),
		)
	} else {
		condition = apihelpers.NewKubeletConfigCondition(
			mcfgv1.KubeletConfigAccepted,
			corev1.ConditionTrue,
			"Success",
		)
	}
	if len(args) > 0 {
		format, ok := args[0].(string)
		if ok {
			condition.Message = fmt.Sprintf(format, args[1:]...)
		}
	}
	return *condition
}

// LEGACY: legacyConditionFromAccepted converts a KubeletConfigAccepted condition to the
// corresponding deprecated KubeletConfigSuccess or KubeletConfigFailure condition for backwards
// compatibility with downstream consumers (openshift/origin, openshift/oc).
// TODO(OCPNODE-4040): Remove once openshift/origin and openshift/oc use KubeletConfigAccepted.
func legacyConditionFromAccepted(cond mcfgv1.KubeletConfigCondition) mcfgv1.KubeletConfigCondition {
	if cond.Status == corev1.ConditionTrue {
		return *apihelpers.NewKubeletConfigCondition(mcfgv1.KubeletConfigSuccess, corev1.ConditionTrue, cond.Message)
	}
	return *apihelpers.NewKubeletConfigCondition(mcfgv1.KubeletConfigFailure, corev1.ConditionTrue, cond.Message)
}

func DecodeKubeletConfig(data []byte) (*kubeletconfigv1beta1.KubeletConfiguration, error) {
	config := &kubeletconfigv1beta1.KubeletConfiguration{}
	d := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), len(data))
	if err := d.Decode(config); err != nil {
		return nil, err
	}
	return config, nil
}

func EncodeKubeletConfig(internal *kubeletconfigv1beta1.KubeletConfiguration, targetVersion schema.GroupVersion, contentType string) ([]byte, error) {
	encoder, err := newKubeletconfigJSONEncoder(targetVersion, contentType)
	if err != nil {
		return nil, err
	}
	data, err := runtime.Encode(encoder, internal)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func newKubeletconfigJSONEncoder(targetVersion schema.GroupVersion, contentType string) (runtime.Encoder, error) {
	scheme := runtime.NewScheme()
	kubeletconfigv1beta1.AddToScheme(scheme)
	codecs := serializer.NewCodecFactory(scheme)
	info, ok := runtime.SerializerInfoForMediaType(codecs.SupportedMediaTypes(), contentType)
	if !ok {
		return nil, fmt.Errorf("unsupported media type %q", contentType)
	}
	return codecs.EncoderForVersion(info.Serializer, targetVersion), nil
}

// kubeletConfigToIgnFile converts a KubeletConfiguration to an Ignition File
func kubeletConfigToIgnFile(cfg *kubeletconfigv1beta1.KubeletConfiguration) (*ign3types.File, error) {
	cfgJSON, err := EncodeKubeletConfig(cfg, kubeletconfigv1beta1.SchemeGroupVersion, runtime.ContentTypeYAML)
	if err != nil {
		return nil, fmt.Errorf("could not encode kubelet configuration: %w", err)
	}
	cfgIgn := createNewKubeletIgnition(cfgJSON)
	return cfgIgn, nil
}

// generateKubeletIgnFiles generates the Ignition files from the kubelet config
func generateKubeletIgnFiles(kubeletConfig *mcfgv1.KubeletConfig, originalKubeConfig *kubeletconfigv1beta1.KubeletConfiguration, systemGomaxprocsBehavior mcfgv1.GomaxprocsBehaviorType, fipsEnabled bool) (*ign3types.File, *ign3types.File, *ign3types.File, *ign3types.File, error) {
	var (
		kubeletIgnition            *ign3types.File
		logLevelIgnition           *ign3types.File
		autoSizingReservedIgnition *ign3types.File
		systemGomaxprocsIgnition   *ign3types.File
	)
	userDefinedSystemReserved := make(map[string]string)

	if kubeletConfig.Spec.KubeletConfig != nil && kubeletConfig.Spec.KubeletConfig.Raw != nil {
		specKubeletConfig, err := DecodeKubeletConfig(kubeletConfig.Spec.KubeletConfig.Raw)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("could not deserialize the new Kubelet config: %w", err)
		}

		if val, ok := specKubeletConfig.SystemReserved["memory"]; ok {
			userDefinedSystemReserved["memory"] = val
			delete(specKubeletConfig.SystemReserved, "memory")
		}

		if val, ok := specKubeletConfig.SystemReserved["cpu"]; ok {
			userDefinedSystemReserved["cpu"] = val
			delete(specKubeletConfig.SystemReserved, "cpu")
		}

		if val, ok := specKubeletConfig.SystemReserved["ephemeral-storage"]; ok {
			userDefinedSystemReserved["ephemeral-storage"] = val
			delete(specKubeletConfig.SystemReserved, "ephemeral-storage")
		}

		// FeatureGates must be set from the FeatureGate.
		// Remove them here to prevent the specKubeletConfig merge overwriting them.
		specKubeletConfig.FeatureGates = nil

		// "protectKernelDefaults" is a boolean, optional field with `omitempty` json tag in the upstream kubelet configuration
		// This field has been set to `true` by default in OCP recently
		// As this field is an optional one with the above tag, it gets omitted when a user inputs it to `false`
		// Reference: https://github.com/golang/go/issues/13284
		// Adding a workaround to decide if the user has actually set the field to `false`
		if strings.Contains(string(kubeletConfig.Spec.KubeletConfig.Raw), protectKernelDefaultsStr) {
			originalKubeConfig.ProtectKernelDefaults = false
		}
		// Merge the Old and New
		err = mergo.Merge(originalKubeConfig, specKubeletConfig, mergo.WithOverride)
		if err != nil {
			return nil, nil, nil, nil, fmt.Errorf("could not merge original config and new config: %w", err)
		}

		// Raw kubelet config overrides the profile-derived curves, so re-apply the FIPS
		// policy to the winning list.
		if fipsEnabled {
			originalKubeConfig.TLSCurvePreferences = ctrlcommon.FilterFIPSApprovedCurvePreferences(originalKubeConfig.TLSCurvePreferences)
		}

		// Empty strings are ignored by mergo, so we need to set them to empty string for SystemReservedCgroup explicitly
		// Else the old value is retained. Tested by test/e2e-2of2/kubeletcfg_test.go
		// However, only clear it if the user explicitly sets enforceNodeAllocatable without system-reserved enforcement
		if specKubeletConfig.SystemReservedCgroup == "" && len(specKubeletConfig.EnforceNodeAllocatable) > 0 {
			// User explicitly set enforceNodeAllocatable - check if it contains system-reserved enforcement
			hasSystemReservedEnforcement := false
			for _, val := range specKubeletConfig.EnforceNodeAllocatable {
				if val == kubeletypes.SystemReservedEnforcementKey || val == kubeletypes.SystemReservedCompressibleEnforcementKey {
					hasSystemReservedEnforcement = true
					break
				}
			}

			// Only clear systemReservedCgroup if user explicitly set enforceNodeAllocatable without system-reserved enforcement
			// This prevents validation error: "systemReservedCgroup must be specified when system-reserved is in enforceNodeAllocatable"
			if !hasSystemReservedEnforcement {
				originalKubeConfig.SystemReservedCgroup = ""
			}
		}
	}

	if originalKubeConfig.ReservedSystemCPUs != "" {
		klog.Infof("reservedSystemCPUs is set to %s, disabling systemReservedCgroup enforcement", originalKubeConfig.ReservedSystemCPUs)
		originalKubeConfig.SystemReservedCgroup = ""
		// Filter out system-reserved enforcement keys and ensure pods is present
		filtered := []string{}
		hasPods := false
		for _, val := range originalKubeConfig.EnforceNodeAllocatable {
			// Skip system-reserved enforcement keys
			if val == kubeletypes.SystemReservedEnforcementKey ||
				val == kubeletypes.SystemReservedCompressibleEnforcementKey {
				continue
			}
			if val == kubeletypes.NodeAllocatableEnforcementKey {
				hasPods = true
			}
			filtered = append(filtered, val)
		}
		// Ensure pods enforcement is always present
		if !hasPods {
			filtered = append([]string{kubeletypes.NodeAllocatableEnforcementKey}, filtered...)
		}
		originalKubeConfig.EnforceNodeAllocatable = filtered
	}

	if originalKubeConfig.SystemReservedCgroup != "" && originalKubeConfig.SystemCgroups != "" {
		if originalKubeConfig.SystemReservedCgroup != originalKubeConfig.SystemCgroups {
			return nil, nil, nil, nil, fmt.Errorf("invalid merged configuration: systemReservedCgroup (%s) must match systemCgroups (%s)", originalKubeConfig.SystemReservedCgroup, originalKubeConfig.SystemCgroups)
		}
	}

	// Encode the new config into an Ignition File
	kubeletIgnition, err := kubeletConfigToIgnFile(originalKubeConfig)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("could not encode JSON: %w", err)
	}

	if kubeletConfig.Spec.LogLevel != nil {
		logLevelIgnition = createNewKubeletLogLevelIgnition(*kubeletConfig.Spec.LogLevel)
	}
	if kubeletConfig.Spec.AutoSizingReserved != nil && len(userDefinedSystemReserved) == 0 {
		autoSizingReservedIgnition = createNewKubeletDynamicSystemReservedIgnition(kubeletConfig.Spec.AutoSizingReserved, userDefinedSystemReserved)
	}
	if len(userDefinedSystemReserved) > 0 {
		autoSizingReservedIgnition = createNewKubeletDynamicSystemReservedIgnition(nil, userDefinedSystemReserved)
	}
	systemGomaxprocsIgnition = createSystemGomaxprocsIgnition(systemGomaxprocsBehavior)

	return kubeletIgnition, logLevelIgnition, autoSizingReservedIgnition, systemGomaxprocsIgnition, nil
}
