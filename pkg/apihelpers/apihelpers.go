package apihelpers

// TODO(jkyros): This is here in its own package because it was with the API, but when we migrated the API, it couldn't go with
// it because it was only used in the MCO. I wanted to stuff it in common, but because of how our test suite is set up, that would
// have caused a dependency cycle, so now it's here by itself.

import (
	"fmt"
	"sort"
	"strings"

	configv1 "github.com/openshift/api/config/v1"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	opv1 "github.com/openshift/api/operator/v1"
	mcfglistersv1 "github.com/openshift/client-go/machineconfiguration/listers/machineconfiguration/v1"
	"github.com/openshift/machine-config-operator/pkg/daemon/constants"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/sets"
	k8sversion "k8s.io/apimachinery/pkg/util/version"
	"k8s.io/klog/v2"
)

// This is the list of MCO's default node disruption policies.
var defaultClusterPolicies = opv1.NodeDisruptionPolicyClusterStatus{
	Files: []opv1.NodeDisruptionPolicyStatusFile{
		{
			Path: constants.KubeletAuthFile,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.NoneStatusAction,
				},
			},
		},
		{
			Path: constants.GPGNoRebootPath,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.ReloadStatusAction,
					Reload: &opv1.ReloadService{
						ServiceName: "crio.service",
					},
				},
			},
		},
		{
			Path: constants.ContainerRegistryPolicyPath,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.ReloadStatusAction,
					Reload: &opv1.ReloadService{
						ServiceName: "crio.service",
					},
				},
			},
		},
		{
			Path: constants.ContainerRegistryConfPath,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.SpecialStatusAction,
				},
			},
		},
		{
			Path: constants.SigstoreRegistriesConfigDir,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.ReloadStatusAction,
					Reload: &opv1.ReloadService{
						ServiceName: "crio.service",
					},
				},
			},
		},
		{
			Path: constants.CrioPoliciesDir,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.ReloadStatusAction,
					Reload: &opv1.ReloadService{
						ServiceName: "crio.service",
					},
				},
			},
		},
		{
			Path: constants.OpenShiftNMStateConfigDir,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.NoneStatusAction,
				},
			},
		},
		{
			Path: constants.UserCABundlePath,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.RestartStatusAction,
					Restart: &opv1.RestartService{
						ServiceName: constants.UpdateCATrustServiceName,
					},
				},
				{
					Type: opv1.RestartStatusAction,
					Restart: &opv1.RestartService{
						ServiceName: "crio.service",
					},
				},
			},
		},
		// Add default policy for KubernetesCredentialProvidersDir
		{
			Path: constants.KubernetesCredentialProvidersDir,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.RestartStatusAction,
					Restart: &opv1.RestartService{
						ServiceName: "kubelet.service",
					},
				},
			},
		},
		{
			Path: constants.KubeletCrioImageCredProviderConfPath,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.DaemonReloadStatusAction,
				},
				{
					Type: opv1.RestartStatusAction,
					Restart: &opv1.RestartService{
						ServiceName: "kubelet.service",
					},
				},
			},
		},
		{
			Path: constants.IRIRegistryConfigPath,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.RestartStatusAction,
					Restart: &opv1.RestartService{
						ServiceName: constants.IRIRegistryServiceName,
					},
				},
			},
		},
		{
			Path: constants.IRILoadImageScriptPath,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.RestartStatusAction,
					Restart: &opv1.RestartService{
						ServiceName: constants.IRIRegistryServiceName,
					},
				},
			},
		},
		{
			Path: constants.IRIRootCAPath,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.RestartStatusAction,
					Restart: &opv1.RestartService{
						ServiceName: constants.UpdateCATrustServiceName,
					},
				},
			},
		},
		{
			// The BGP VIP peers file only matters at early boot, before the
			// frr-k8s static pod hands over to the FRRConfiguration CRs;
			// day-2 peer edits must not disrupt nodes.
			Path: "/etc/kubernetes/static-pod-resources/frr-k8s/frr-peers.json",
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.NoneStatusAction,
				},
			},
		},
	},
	Units: []opv1.NodeDisruptionPolicyStatusUnit{
		{
			Name: constants.IRIRegistryServiceName,
			Actions: []opv1.NodeDisruptionPolicyStatusAction{
				{
					Type: opv1.DaemonReloadStatusAction,
				},
				{
					Type: opv1.RestartStatusAction,
					Restart: &opv1.RestartService{
						ServiceName: constants.IRIRegistryServiceName,
					},
				},
			},
		},
	},
	SSHKey: opv1.NodeDisruptionPolicyStatusSSHKey{
		Actions: []opv1.NodeDisruptionPolicyStatusAction{
			{
				Type: opv1.NoneStatusAction,
			},
		},
	},
}

// NewMachineConfigPoolCondition creates a new MachineConfigPool condition.
func NewMachineConfigPoolCondition(condType mcfgv1.MachineConfigPoolConditionType, status corev1.ConditionStatus, reason, message string) *mcfgv1.MachineConfigPoolCondition {
	return &mcfgv1.MachineConfigPoolCondition{
		Type:               condType,
		Status:             status,
		LastTransitionTime: metav1.Now(),
		Reason:             reason,
		Message:            message,
	}
}

// GetMachineConfigPoolCondition returns the condition with the provided type.
func GetMachineConfigPoolCondition(status mcfgv1.MachineConfigPoolStatus, condType mcfgv1.MachineConfigPoolConditionType) *mcfgv1.MachineConfigPoolCondition {
	// in case of sync errors, return the last condition that matches, not the first
	// this exists for redundancy and potential race conditions.
	var LatestState *mcfgv1.MachineConfigPoolCondition
	for i := range status.Conditions {
		c := status.Conditions[i]
		if c.Type == condType {
			LatestState = &c
		}
	}
	return LatestState
}

// SetMachineConfigPoolCondition updates the MachineConfigPool to include the provided condition. If the condition that
// we are about to add already exists and has the same status and reason then we are not going to update.
func SetMachineConfigPoolCondition(status *mcfgv1.MachineConfigPoolStatus, condition mcfgv1.MachineConfigPoolCondition) {
	currentCond := GetMachineConfigPoolCondition(*status, condition.Type)
	if currentCond != nil && currentCond.Status == condition.Status && currentCond.Reason == condition.Reason && currentCond.Message == condition.Message {
		return
	}
	// Do not update lastTransitionTime if the status of the condition doesn't change.
	if currentCond != nil && currentCond.Status == condition.Status {
		condition.LastTransitionTime = currentCond.LastTransitionTime
	}
	newConditions := filterOutMachineConfigPoolCondition(status.Conditions, condition.Type)
	newConditions = append(newConditions, condition)
	status.Conditions = newConditions
}

// filterOutMachineConfigPoolCondition returns a new slice of MachineConfigPool conditions without conditions with the provided type.
func filterOutMachineConfigPoolCondition(conditions []mcfgv1.MachineConfigPoolCondition, condType mcfgv1.MachineConfigPoolConditionType) []mcfgv1.MachineConfigPoolCondition {
	var newConditions []mcfgv1.MachineConfigPoolCondition
	for _, c := range conditions {
		if c.Type == condType {
			continue
		}
		newConditions = append(newConditions, c)
	}
	return newConditions
}

// IsMachineConfigPoolConditionTrue returns true when the conditionType is present and set to `ConditionTrue`
func IsMachineConfigPoolConditionTrue(conditions []mcfgv1.MachineConfigPoolCondition, conditionType mcfgv1.MachineConfigPoolConditionType) bool {
	return IsMachineConfigPoolConditionPresentAndEqual(conditions, conditionType, corev1.ConditionTrue)
}

// IsMachineConfigPoolConditionFalse returns true when the conditionType is present and set to `ConditionFalse`
func IsMachineConfigPoolConditionFalse(conditions []mcfgv1.MachineConfigPoolCondition, conditionType mcfgv1.MachineConfigPoolConditionType) bool {
	return IsMachineConfigPoolConditionPresentAndEqual(conditions, conditionType, corev1.ConditionFalse)
}

// IsMachineConfigPoolConditionPresentAndEqual returns true when conditionType is present and equal to status.
func IsMachineConfigPoolConditionPresentAndEqual(conditions []mcfgv1.MachineConfigPoolCondition, conditionType mcfgv1.MachineConfigPoolConditionType, status corev1.ConditionStatus) bool {
	for _, condition := range conditions {
		if condition.Type == conditionType {
			return condition.Status == status
		}
	}
	return false
}

// NewKubeletConfigCondition returns an instance of a KubeletConfigCondition
func NewKubeletConfigCondition(condType mcfgv1.KubeletConfigStatusConditionType, status corev1.ConditionStatus, message string) *mcfgv1.KubeletConfigCondition {
	return &mcfgv1.KubeletConfigCondition{
		Type:               condType,
		Status:             status,
		LastTransitionTime: metav1.Now(),
		Message:            message,
	}
}

func NewCondition(condType string, status metav1.ConditionStatus, reason, message string) *metav1.Condition {
	return &metav1.Condition{
		Type:               condType,
		Status:             status,
		LastTransitionTime: metav1.Now(),
		Reason:             reason,
		Message:            message,
	}
}

// NewContainerRuntimeConfigCondition returns an instance of a ContainerRuntimeConfigCondition
func NewContainerRuntimeConfigCondition(condType mcfgv1.ContainerRuntimeConfigStatusConditionType, status corev1.ConditionStatus, message string) *mcfgv1.ContainerRuntimeConfigCondition {
	return &mcfgv1.ContainerRuntimeConfigCondition{
		Type:               condType,
		Status:             status,
		LastTransitionTime: metav1.Now(),
		Message:            message,
	}
}

// NewControllerConfigStatusCondition creates a new ControllerConfigStatus condition.
func NewControllerConfigStatusCondition(condType mcfgv1.ControllerConfigStatusConditionType, status corev1.ConditionStatus, reason, message string) *mcfgv1.ControllerConfigStatusCondition {
	return &mcfgv1.ControllerConfigStatusCondition{
		Type:               condType,
		Status:             status,
		LastTransitionTime: metav1.Now(),
		Reason:             reason,
		Message:            message,
	}
}

// GetControllerConfigStatusCondition returns the condition with the provided type.
func GetControllerConfigStatusCondition(status mcfgv1.ControllerConfigStatus, condType mcfgv1.ControllerConfigStatusConditionType) *mcfgv1.ControllerConfigStatusCondition {
	for i := range status.Conditions {
		c := status.Conditions[i]
		if c.Type == condType {
			return &c
		}
	}
	return nil
}

// SetControllerConfigStatusCondition updates the ControllerConfigStatus to include the provided condition. If the condition that
// we are about to add already exists and has the same status and reason then we are not going to update.
func SetControllerConfigStatusCondition(status *mcfgv1.ControllerConfigStatus, condition mcfgv1.ControllerConfigStatusCondition) {
	currentCond := GetControllerConfigStatusCondition(*status, condition.Type)
	if currentCond != nil && currentCond.Status == condition.Status && currentCond.Reason == condition.Reason {
		return
	}
	// Do not update lastTransitionTime if the status of the condition doesn't change.
	if currentCond != nil && currentCond.Status == condition.Status {
		condition.LastTransitionTime = currentCond.LastTransitionTime
	}
	newConditions := filterOutControllerConfigStatusCondition(status.Conditions, condition.Type)
	newConditions = append(newConditions, condition)
	status.Conditions = newConditions
}

// filterOutControllerConfigStatusCondition returns a new slice of ControllerConfigStatus conditions without conditions with the provided type.
func filterOutControllerConfigStatusCondition(conditions []mcfgv1.ControllerConfigStatusCondition, condType mcfgv1.ControllerConfigStatusConditionType) []mcfgv1.ControllerConfigStatusCondition {
	var newConditions []mcfgv1.ControllerConfigStatusCondition
	for _, c := range conditions {
		if c.Type == condType {
			continue
		}
		newConditions = append(newConditions, c)
	}
	return newConditions
}

// IsControllerConfigStatusConditionTrue returns true when the conditionType is present and set to `ConditionTrue`
func IsControllerConfigStatusConditionTrue(conditions []mcfgv1.ControllerConfigStatusCondition, conditionType mcfgv1.ControllerConfigStatusConditionType) bool {
	return IsControllerConfigStatusConditionPresentAndEqual(conditions, conditionType, corev1.ConditionTrue)
}

// IsControllerConfigStatusConditionPresentAndEqual returns true when conditionType is present and equal to status.
func IsControllerConfigStatusConditionPresentAndEqual(conditions []mcfgv1.ControllerConfigStatusCondition, conditionType mcfgv1.ControllerConfigStatusConditionType, status corev1.ConditionStatus) bool {
	for _, condition := range conditions {
		if condition.Type == conditionType {
			return condition.Status == status
		}
	}
	return false
}

// IsControllerConfigCompleted checks whether a ControllerConfig is completed by the Template Controller
func IsControllerConfigCompleted(ccName string, ccGetter func(string) (*mcfgv1.ControllerConfig, error)) error {
	cur, err := ccGetter(ccName)
	if err != nil {
		return err
	}

	if cur.Generation != cur.Status.ObservedGeneration {
		return fmt.Errorf("status for ControllerConfig %s is being reported for %d, expecting it for %d", ccName, cur.Status.ObservedGeneration, cur.Generation)
	}

	completed := IsControllerConfigStatusConditionTrue(cur.Status.Conditions, mcfgv1.TemplateControllerCompleted)
	running := IsControllerConfigStatusConditionTrue(cur.Status.Conditions, mcfgv1.TemplateControllerRunning)
	failing := IsControllerConfigStatusConditionTrue(cur.Status.Conditions, mcfgv1.TemplateControllerFailing)
	if completed &&
		!running &&
		!failing {
		return nil
	}
	return fmt.Errorf("ControllerConfig has not completed: completed(%v) running(%v) failing(%v)", completed, running, failing)
}

// AreMCGeneratingSubControllersCompletedForPool performs the required checks to make sure
// the sub-controllers are all done generating their managed MCs for the given pool.
// The function makes sure that the kubelet and container runtime controllers have
// generated the fresh versions of their managed MCs (if required), returning nil
// if the state of the MCs is already the expected one or an error if any of them
// is missing or the status of their associated CR is not Success.
func AreMCGeneratingSubControllersCompletedForPool(crcLister mcfglistersv1.ContainerRuntimeConfigLister, mckLister mcfglistersv1.KubeletConfigLister, mcLister mcfglistersv1.MachineConfigLister, poolName string, poolLabels map[string]string) error {
	if err := areContainerRuntimeConfigsCompletedForPool(crcLister, mcLister, poolName, poolLabels); err != nil {
		return err
	}
	return areKubeletConfigsCompletedForPool(mckLister, mcLister, poolName, poolLabels)
}

func areContainerRuntimeConfigsCompletedForPool(crcLister mcfglistersv1.ContainerRuntimeConfigLister, mcLister mcfglistersv1.MachineConfigLister, poolName string, poolLabels map[string]string) error {
	containerConfigs, err := crcLister.List(labels.Everything())
	if err != nil {
		return err
	}
	var claims []generatedMCClaim
	for _, crc := range containerConfigs {
		selector, err := metav1.LabelSelectorAsSelector(crc.Spec.MachineConfigPoolSelector)
		if err != nil {
			return fmt.Errorf("invalid label selector: %w", err)
		}
		if !selector.Matches(labels.Set(poolLabels)) {
			continue
		}
		if crc.Generation != crc.Status.ObservedGeneration {
			return fmt.Errorf("status for ContainerRuntimeConfig %s is being reported for %d, expecting it for %d", crc.ObjectMeta.Name, crc.Status.ObservedGeneration, crc.Generation)
		}
		if len(crc.Status.Conditions) == 0 || crc.Status.Conditions[len(crc.Status.Conditions)-1].Type != mcfgv1.ContainerRuntimeConfigSuccess {
			return fmt.Errorf("ContainerRuntimeConfig has not completed")
		}
		claims = append(claims, newGeneratedMCClaim(crc.Name, crc.Annotations, crc.Finalizers))
	}

	if len(claims) > 0 {
		if err := verifyGeneratedMCsExist(mcLister, poolName, "containerruntime", len(claims)); err != nil {
			return generatedMCCountError(err, poolName, "containerruntime", "ContainerRuntimeConfig", claims)
		}
	}
	return nil
}

func areKubeletConfigsCompletedForPool(mckLister mcfglistersv1.KubeletConfigLister, mcLister mcfglistersv1.MachineConfigLister, poolName string, poolLabels map[string]string) error {
	kubeletConfigs, err := mckLister.List(labels.Everything())
	if err != nil {
		return err
	}
	var claims []generatedMCClaim
	for _, mck := range kubeletConfigs {
		selector, err := metav1.LabelSelectorAsSelector(mck.Spec.MachineConfigPoolSelector)
		if err != nil {
			return fmt.Errorf("invalid label selector: %w", err)
		}
		if !selector.Matches(labels.Set(poolLabels)) {
			continue
		}
		if mck.Generation != mck.Status.ObservedGeneration {
			return fmt.Errorf("status for KubeletConfig %s is being reported for %d, expecting it for %d", mck.ObjectMeta.Name, mck.Status.ObservedGeneration, mck.Generation)
		}
		if len(mck.Status.Conditions) == 0 {
			return fmt.Errorf("KubeletConfig %q has not completed", mck.Name)
		}
		lastCondition := mck.Status.Conditions[len(mck.Status.Conditions)-1]
		if !((lastCondition.Type == mcfgv1.KubeletConfigAccepted && lastCondition.Status == corev1.ConditionTrue) ||
			lastCondition.Type == mcfgv1.KubeletConfigSuccess) {
			if lastCondition.Message == "" {
				return fmt.Errorf("KubeletConfig %q has not completed", mck.Name)
			}
			return fmt.Errorf("KubeletConfig %q has not completed: %s", mck.Name, lastCondition.Message)
		}
		claims = append(claims, newGeneratedMCClaim(mck.Name, mck.Annotations, mck.Finalizers))
	}

	if len(claims) > 0 {
		if err := verifyGeneratedMCsExist(mcLister, poolName, "kubelet", len(claims)); err != nil {
			return generatedMCCountError(err, poolName, "kubelet", "KubeletConfig", claims)
		}
	}
	return nil
}

// verifyGeneratedMCsExist checks that the expected number of generated MCs
// (99-<poolName>-generated-<suffix>) exist for the pool. The prefix "99" and
// the naming convention match what the kubelet-config and container-runtime-config
// sub-controllers produce via ctrlcommon.GetManagedKey.
func verifyGeneratedMCsExist(mcLister mcfglistersv1.MachineConfigLister, poolName, kind string, expectedCount int) error {
	prefix := fmt.Sprintf("99-%s-generated-%s", poolName, kind)
	allMCs, err := mcLister.List(labels.Everything())
	if err != nil {
		return err
	}
	found := 0
	for _, mc := range allMCs {
		if strings.HasPrefix(mc.Name, prefix) {
			found++
		}
	}
	if found < expectedCount {
		return fmt.Errorf("expected at least %d generated %s MachineConfig(s) with prefix %q for pool %s, found %d", expectedCount, kind, prefix, poolName, found)
	}
	return nil
}

// mcNameSuffixAnnotationKey is machineconfiguration.openshift.io/mc-name-suffix.
// It is duplicated from pkg/controller/common so this package does not import it.
const mcNameSuffixAnnotationKey = "machineconfiguration.openshift.io/mc-name-suffix"

// generatedMCClaim is one KubeletConfig or ContainerRuntimeConfig that selects a pool.
type generatedMCClaim struct {
	name       string
	finalizers []string
	suffix     string
	hasSuffix  bool
}

func newGeneratedMCClaim(name string, annotations map[string]string, finalizers []string) generatedMCClaim {
	claim := generatedMCClaim{name: name, finalizers: finalizers}
	suffix, ok := annotations[mcNameSuffixAnnotationKey]
	if !ok {
		return claim
	}
	claim.hasSuffix = true
	claim.suffix = suffix
	return claim
}

// generatedMCCountError appends the configs that resolve to the same generated
// MachineConfig, so a pool stalled by a suffix collision names those configs.
func generatedMCCountError(err error, poolName, kind, resource string, claims []generatedMCClaim) error {
	detail := describeGeneratedMCConflicts(poolName, kind, resource, claims)
	if detail == "" {
		return err
	}
	return fmt.Errorf("%s: %s", err.Error(), detail)
}

func describeGeneratedMCConflicts(poolName, kind, resource string, claims []generatedMCClaim) string {
	prefix := fmt.Sprintf("99-%s-generated-%s", poolName, kind)
	ownersByMC := map[string][]string{}
	for _, claim := range claims {
		seen := map[string]struct{}{}
		add := func(mcName string) {
			if mcName != prefix && !strings.HasPrefix(mcName, prefix+"-") {
				return
			}
			if _, ok := seen[mcName]; ok {
				return
			}
			seen[mcName] = struct{}{}
			ownersByMC[mcName] = append(ownersByMC[mcName], claim.name)
		}
		for _, finalizer := range claim.finalizers {
			add(finalizer)
		}
		if claim.hasSuffix {
			if claim.suffix == "" {
				add(prefix)
			} else {
				add(prefix + "-" + claim.suffix)
			}
		}
	}

	mcNames := make([]string, 0, len(ownersByMC))
	for mcName, owners := range ownersByMC {
		if len(owners) > 1 {
			mcNames = append(mcNames, mcName)
		}
	}
	sort.Strings(mcNames)

	parts := make([]string, 0, len(mcNames))
	for _, mcName := range mcNames {
		owners := append([]string(nil), ownersByMC[mcName]...)
		sort.Strings(owners)
		parts = append(parts, fmt.Sprintf("%s %s resolve to MachineConfig %q", resource, joinQuotedNames(owners), mcName))
	}
	return strings.Join(parts, "; ")
}

func joinQuotedNames(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("%q", names[0])
	case 2:
		return fmt.Sprintf("%q and %q", names[0], names[1])
	default:
		quoted := make([]string, len(names)-1)
		for i := 0; i < len(names)-1; i++ {
			quoted[i] = fmt.Sprintf("%q", names[i])
		}
		return fmt.Sprintf("%s, and %q", strings.Join(quoted, ", "), names[len(names)-1])
	}
}

// Merges the cluster's default node disruption policies with the user defined policies, if any.
func MergeClusterPolicies(userDefinedClusterPolicies opv1.NodeDisruptionPolicyConfig) opv1.NodeDisruptionPolicyClusterStatus {
	mergedClusterPolicies := opv1.NodeDisruptionPolicyClusterStatus{}

	// Add default file policies to the merged list.
	mergedClusterPolicies.Files = append(mergedClusterPolicies.Files, defaultClusterPolicies.Files...)

	// Iterate through user file policies.
	// If there is a conflict with default policy, replace that entry in the merged list with the user defined policy.
	// If there was no conflict, add the user defined policy as a new entry to the merged list.
	for _, userDefinedPolicyFile := range userDefinedClusterPolicies.Files {
		override := false
		for i, defaultPolicyFile := range defaultClusterPolicies.Files {
			if defaultPolicyFile.Path == userDefinedPolicyFile.Path {
				mergedClusterPolicies.Files[i] = convertSpecFileToStatusFile(userDefinedPolicyFile)
				override = true
				break
			}
		}
		if !override {
			mergedClusterPolicies.Files = append(mergedClusterPolicies.Files, convertSpecFileToStatusFile(userDefinedPolicyFile))
		}
	}

	// Add default service unit policies to the merged list.
	mergedClusterPolicies.Units = append(mergedClusterPolicies.Units, defaultClusterPolicies.Units...)

	// Iterate through user service unit policies.
	// If there is a conflict with default policy, replace that entry in the merged list with the user defined policy.
	// If there was no conflict, add the user defined policy as a new entry to the merged list.
	for _, userDefinedPolicyUnit := range userDefinedClusterPolicies.Units {
		override := false
		for i, defaultPolicyUnit := range defaultClusterPolicies.Units {
			if defaultPolicyUnit.Name == userDefinedPolicyUnit.Name {
				mergedClusterPolicies.Units[i] = convertSpecUnitToStatusUnit(userDefinedPolicyUnit)
				override = true
				break
			}
		}
		if !override {
			mergedClusterPolicies.Units = append(mergedClusterPolicies.Units, convertSpecUnitToStatusUnit(userDefinedPolicyUnit))
		}
	}

	// If no user defined SSH policy exists, use the cluster defaults.
	if len(userDefinedClusterPolicies.SSHKey.Actions) == 0 {
		mergedClusterPolicies.SSHKey = *defaultClusterPolicies.SSHKey.DeepCopy()
	} else {
		mergedClusterPolicies.SSHKey = convertSpecSSHKeyToStatusSSHKey(*userDefinedClusterPolicies.SSHKey.DeepCopy())
	}
	return mergedClusterPolicies
}

// converts NodeDisruptionPolicySpecFile -> NodeDisruptionPolicyStatusFile
func convertSpecFileToStatusFile(specFile opv1.NodeDisruptionPolicySpecFile) opv1.NodeDisruptionPolicyStatusFile {
	statusFile := opv1.NodeDisruptionPolicyStatusFile{Path: specFile.Path, Actions: []opv1.NodeDisruptionPolicyStatusAction{}}
	for _, action := range specFile.Actions {
		statusFile.Actions = append(statusFile.Actions, convertSpecActiontoStatusAction(action))
	}
	return statusFile
}

// converts NodeDisruptionPolicySpecUnit -> NodeDisruptionPolicyStatusUnit
func convertSpecUnitToStatusUnit(specUnit opv1.NodeDisruptionPolicySpecUnit) opv1.NodeDisruptionPolicyStatusUnit {
	statusUnit := opv1.NodeDisruptionPolicyStatusUnit{Name: specUnit.Name, Actions: []opv1.NodeDisruptionPolicyStatusAction{}}
	for _, action := range specUnit.Actions {
		statusUnit.Actions = append(statusUnit.Actions, convertSpecActiontoStatusAction(action))
	}
	return statusUnit
}

// converts NodeDisruptionPolicySpecSSHKey -> NodeDisruptionPolicyStatusSSHKey
func convertSpecSSHKeyToStatusSSHKey(specSSHKey opv1.NodeDisruptionPolicySpecSSHKey) opv1.NodeDisruptionPolicyStatusSSHKey {
	statusSSHKey := opv1.NodeDisruptionPolicyStatusSSHKey{Actions: []opv1.NodeDisruptionPolicyStatusAction{}}
	for _, action := range specSSHKey.Actions {
		statusSSHKey.Actions = append(statusSSHKey.Actions, convertSpecActiontoStatusAction(action))
	}
	return statusSSHKey
}

// converts NodeDisruptionPolicySpecAction -> NodeDisruptionPolicyStatusAction
func convertSpecActiontoStatusAction(action opv1.NodeDisruptionPolicySpecAction) opv1.NodeDisruptionPolicyStatusAction {
	switch action.Type {
	case opv1.DaemonReloadSpecAction:
		return opv1.NodeDisruptionPolicyStatusAction{Type: opv1.DaemonReloadStatusAction}
	case opv1.DrainSpecAction:
		return opv1.NodeDisruptionPolicyStatusAction{Type: opv1.DrainStatusAction}
	case opv1.NoneSpecAction:
		return opv1.NodeDisruptionPolicyStatusAction{Type: opv1.NoneStatusAction}
	case opv1.RebootSpecAction:
		return opv1.NodeDisruptionPolicyStatusAction{Type: opv1.RebootStatusAction}
	case opv1.ReloadSpecAction:
		return opv1.NodeDisruptionPolicyStatusAction{Type: opv1.ReloadStatusAction, Reload: &opv1.ReloadService{
			ServiceName: action.Reload.ServiceName,
		}}
	case opv1.RestartSpecAction:
		return opv1.NodeDisruptionPolicyStatusAction{Type: opv1.RestartStatusAction, Restart: &opv1.RestartService{
			ServiceName: action.Restart.ServiceName,
		}}
	default: // We should never be here as this is guarded by API validation. The return statement is to silence errors.
		klog.Fatal("Unexpected action type found in Node Disruption Status calculation")
		return opv1.NodeDisruptionPolicyStatusAction{Type: opv1.RebootStatusAction}
	}
}

// Checks if a list of NodeDisruptionActions contain any action from the set of target actions
func CheckNodeDisruptionActionsForTargetActions(actions []opv1.NodeDisruptionPolicyStatusAction, targetActions ...opv1.NodeDisruptionPolicyStatusActionType) bool {
	currentActions := sets.New[opv1.NodeDisruptionPolicyStatusActionType]()
	for _, action := range actions {
		currentActions.Insert(action.Type)
	}

	return currentActions.HasAny(targetActions...)
}

// HasMAPIMachineSetManager checks if a MachineManager entry for a target resource exists.
func HasMAPIMachineSetManager(machineManagers []opv1.MachineManager, resource opv1.MachineManagerMachineSetsResourceType) bool {
	return HasMachineManager(machineManagers, resource, opv1.MachineAPI)
}

// GetMAPIMachineSetManager returns a target machine resource's machine manager. This should ideally
// only be called if the machine manager exists in the list, returns None if not found.
func GetMAPIMachineSetManager(machineManagers []opv1.MachineManager, resource opv1.MachineManagerMachineSetsResourceType) opv1.MachineManager {
	return GetMachineManager(machineManagers, resource, opv1.MachineAPI)
}

// HasMAPIMachineSetManagerWithMode checks if a MachineManager entry for a target resource exists with the specified mode.
func HasMAPIMachineSetManagerWithMode(machineManagers []opv1.MachineManager, resource opv1.MachineManagerMachineSetsResourceType, mode opv1.MachineManagerSelectorMode) bool {
	return HasMachineManagerWithMode(machineManagers, resource, opv1.MachineAPI, mode)
}

// HasMachineManagerWithMode checks if a MachineManager entry exists for a given resource, API group, and mode.
func HasMachineManagerWithMode(machineManagers []opv1.MachineManager, resource opv1.MachineManagerMachineSetsResourceType, apiGroup opv1.MachineManagerMachineSetsAPIGroupType, mode opv1.MachineManagerSelectorMode) bool {
	for _, manager := range machineManagers {
		if manager.Resource == resource && manager.APIGroup == apiGroup {
			return manager.Selection.Mode == mode
		}
	}
	return false
}

// HasMachineManager checks if a MachineManager entry exists for a given resource and API group.
// Use this instead of HasMAPIMachineSetManager when the API group must also match (e.g. to
// distinguish CAPI MachineSets from MAPI MachineSets).
func HasMachineManager(machineManagers []opv1.MachineManager, resource opv1.MachineManagerMachineSetsResourceType, apiGroup opv1.MachineManagerMachineSetsAPIGroupType) bool {
	for _, manager := range machineManagers {
		if manager.Resource == resource && manager.APIGroup == apiGroup {
			return true
		}
	}
	return false
}

// GetMachineManager returns the MachineManager for the given resource and API group.
// Returns a Mode=None manager if not found.
func GetMachineManager(machineManagers []opv1.MachineManager, resource opv1.MachineManagerMachineSetsResourceType, apiGroup opv1.MachineManagerMachineSetsAPIGroupType) opv1.MachineManager {
	for _, manager := range machineManagers {
		if manager.Resource == resource && manager.APIGroup == apiGroup {
			return manager
		}
	}
	return opv1.MachineManager{Resource: resource, APIGroup: apiGroup, Selection: opv1.MachineManagerSelector{Mode: opv1.None}}
}

// MergeMachineManager updates or adds a MachineManager entry for the target MachineSets resource
// with the specified manager, preserving other MachineManager entries.
func MergeMachineManager(status *opv1.MachineConfigurationStatus, manager opv1.MachineManager) {
	var result opv1.ManagedBootImages
	// Grab existing machine managers from status
	existing := status.ManagedBootImagesStatus
	// Handle nil case by initializing
	if existing.MachineManagers != nil {
		result = *existing.DeepCopy()
	} else {
		result = opv1.ManagedBootImages{MachineManagers: []opv1.MachineManager{}}
	}

	// Look for existing MachineSet MachineManager
	found := false
	for i := range result.MachineManagers {
		if result.MachineManagers[i].Resource == manager.Resource &&
			result.MachineManagers[i].APIGroup == manager.APIGroup {
			result.MachineManagers[i].Selection = manager.Selection
			found = true
			break
		}
	}

	// If not found, append a new MachineManager for regular MachineSets
	if !found {
		result.MachineManagers = append(result.MachineManagers, opv1.MachineManager{
			Resource:  manager.Resource,
			APIGroup:  manager.APIGroup,
			Selection: manager.Selection,
		})
	}

	status.ManagedBootImagesStatus = result
}

// GetSkewEnforcementStatusAutomaticWithOCPVersion returns a BootImageSkewEnforcementStatus with Automatic mode and the given OCP version.
func GetSkewEnforcementStatusAutomaticWithOCPVersion(ocpVersion string) opv1.BootImageSkewEnforcementStatus {
	return opv1.BootImageSkewEnforcementStatus{
		Mode: opv1.BootImageSkewEnforcementModeStatusAutomatic,
		Automatic: opv1.ClusterBootImageAutomatic{
			OCPVersion: ocpVersion,
		},
	}
}

// GetSkewEnforcementStatusManualWithOCPVersion returns a BootImageSkewEnforcementStatus with Manual mode and the given OCP version.
func GetSkewEnforcementStatusManualWithOCPVersion(ocpVersion string) opv1.BootImageSkewEnforcementStatus {
	return opv1.BootImageSkewEnforcementStatus{
		Mode: opv1.BootImageSkewEnforcementModeStatusManual,
		Manual: opv1.ClusterBootImageManual{
			Mode:       opv1.ClusterBootImageSpecModeOCPVersion,
			OCPVersion: ocpVersion,
		},
	}
}

// GetSkewEnforcementStatusNone returns a BootImageSkewEnforcementStatus with None mode.
func GetSkewEnforcementStatusNone() opv1.BootImageSkewEnforcementStatus {
	return opv1.BootImageSkewEnforcementStatus{
		Mode: opv1.BootImageSkewEnforcementModeStatusNone,
	}
}

// GetOCPInstallVersion extracts the install-time OCP version from
// ClusterVersion history — the oldest completed update entry, normalised to Major.Minor.Patch.
// Returns "0.0.0" as a conservative fallback if the history is empty or the version cannot be parsed.
func GetOCPInstallVersion(clusterVersion *configv1.ClusterVersion) string {
	// This is not possible, but return a sane value to avoid API validation failures.
	if len(clusterVersion.Status.History) == 0 {
		klog.Warning("ClusterVersion has no history, cannot determine install version")
		return "0.0.0"
	}
	var installVersion string
	for i := len(clusterVersion.Status.History) - 1; i >= 0; i-- {
		if clusterVersion.Status.History[i].State == configv1.CompletedUpdate {
			installVersion = clusterVersion.Status.History[i].Version
			break
		}
	}
	if installVersion == "" {
		installVersion = clusterVersion.Status.History[len(clusterVersion.Status.History)-1].Version
	}
	parsedVersion, err := k8sversion.ParseGeneric(installVersion)
	if err != nil {
		// Version strings from ClusterVersion history are always valid semver in practice.
		// Log a warning and return 0.0.0 as a sanity check.
		klog.Warningf("Failed to parse install version %q: %v", installVersion, err)
		return "0.0.0"
	}
	return fmt.Sprintf("%d.%d.%d", parsedVersion.Major(), parsedVersion.Minor(), parsedVersion.Patch())
}
