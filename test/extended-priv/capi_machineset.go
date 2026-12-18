package extended

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	o "github.com/onsi/gomega"
	exutil "github.com/openshift/machine-config-operator/test/extended-priv/util"
	"github.com/openshift/machine-config-operator/test/extended-priv/util/architecture"
	logger "github.com/openshift/machine-config-operator/test/extended-priv/util/logext"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"k8s.io/apimachinery/pkg/util/wait"
)

// CAPIMachineSet struct to handle CAPI MachineSet resources
type CAPIMachineSet struct {
	Resource
}

// CAPIMachineSetList struct to handle lists of CAPI MachineSet resources
type CAPIMachineSetList struct {
	ResourceList
}

// NewCAPIMachineSet constructs a new CAPIMachineSet struct
func NewCAPIMachineSet(oc *exutil.CLI, namespace, name string) *CAPIMachineSet {
	return &CAPIMachineSet{*NewNamespacedResource(oc, CAPIMachineSetFullName, namespace, name)}
}

// NewCAPIMachineSetList constructs a new CAPIMachineSetList struct
func NewCAPIMachineSetList(oc *exutil.CLI, namespace string) *CAPIMachineSetList {
	return &CAPIMachineSetList{*NewNamespacedResourceList(oc, CAPIMachineSetFullName, namespace)}
}

func (ms CAPIMachineSet) String() string {
	return ms.GetName()
}

func capiAPIAvailable(oc *exutil.CLI) bool {
	for _, crd := range []string{
		CAPIMachineSetsFullName,
		CAPIMachineDeploymentFullName,
	} {
		if !NewResource(oc.AsAdmin(), "customresourcedefinition", crd).Exists() {
			return false
		}
	}
	return true
}

// DeleteCAPIManagedTemplates deletes the CAPI infrastructure templates labeled with
// CAPIManagedTemplateLabel, except those still referenced by a MachineSet or a
// MachineDeployment: deleting a referenced template would leave a dangling
// infrastructureRef that MCO does not repair.
func DeleteCAPIManagedTemplates(oc *exutil.CLI) error {
	if !capiAPIAvailable(oc) {
		logger.Infof("CAPI API is not available, skipping CAPI template cleanup")
		return nil
	}

	platform := exutil.CheckPlatform(oc)
	kind := capiTemplateKindForPlatform(platform)
	if kind == "" {
		logger.Infof("No CAPI template kind for platform %s, skipping template cleanup", platform)
		return nil
	}

	// A reference-collection failure must abort the sweep: an incomplete reference map
	// could lead to deleting templates that are still in use
	referenced, err := referencedCAPITemplateNames(oc)
	if err != nil {
		return fmt.Errorf("not deleting leftover CAPI templates, could not collect the referenced ones: %w", err)
	}

	var cleanupErrs []error
	templateList := NewNamespacedResourceList(oc.AsAdmin(), kind, ClusterAPINamespace)
	templateList.ByLabel(CAPIManagedTemplateLabel)
	templates, err := templateList.GetAll()
	if err != nil {
		cleanupErrs = append(cleanupErrs, fmt.Errorf("error listing %s labeled with %s: %w", kind, CAPIManagedTemplateLabel, err))
	}
	for _, tmpl := range templates {
		if referenced[tmpl.GetName()] {
			continue
		}
		logger.Infof("Deleting leftover %s/%s", kind, tmpl.GetName())
		if err := tmpl.Delete("--ignore-not-found"); err != nil {
			cleanupErrs = append(cleanupErrs, fmt.Errorf("error deleting %s/%s: %w", kind, tmpl.GetName(), err))
		}
	}
	return errors.Join(cleanupErrs...)
}

func capiTemplateKindForPlatform(platform string) string {
	switch platform {
	case AWSPlatform:
		return "awsmachinetemplates"
	case GCPPlatform:
		return "gcpmachinetemplates"
	case AzurePlatform:
		return "azuremachinetemplates"
	case VspherePlatform:
		return "vspheremachinetemplates"
	default:
		return ""
	}
}

// referencedCAPITemplateNames returns the names of the infrastructure templates referenced
// by the CAPI MachineSets and MachineDeployments in the cluster. It fails if any inventory
// or reference read fails, so that callers never get an incomplete reference map.
func referencedCAPITemplateNames(oc *exutil.CLI) (map[string]bool, error) {
	referenced := map[string]bool{}

	machineSets, err := NewCAPIMachineSetList(oc.AsAdmin(), ClusterAPINamespace).GetAll()
	if err != nil {
		return nil, fmt.Errorf("error listing CAPI MachineSets: %w", err)
	}
	for _, ms := range machineSets {
		name, err := ms.getInfrastructureTemplateName()
		if err != nil {
			return nil, fmt.Errorf("error getting the infrastructure template referenced by MachineSet %s: %w", ms.GetName(), err)
		}
		if name != "" {
			referenced[name] = true
		}
	}

	machineDeployments, err := NewNamespacedResourceList(oc.AsAdmin(), CAPIMachineDeploymentFullName, ClusterAPINamespace).GetAll()
	if err != nil {
		return nil, fmt.Errorf("error listing CAPI MachineDeployments: %w", err)
	}
	for _, md := range machineDeployments {
		name, err := md.Get(`{.spec.template.spec.infrastructureRef.name}`)
		if err != nil {
			return nil, fmt.Errorf("error getting the infrastructure template referenced by MachineDeployment %s: %w", md.GetName(), err)
		}
		if name != "" {
			referenced[name] = true
		}
	}

	return referenced, nil
}

// DeleteManagedTemplates deletes all infrastructure templates labeled as managed by this machineset.
func (ms CAPIMachineSet) DeleteManagedTemplates() error {
	kind, err := ms.getInfrastructureTemplateKind()
	if err != nil {
		return fmt.Errorf("error getting infrastructure template kind: %w", err)
	}

	kindLower := strings.ToLower(kind) + "s"
	label := CAPIManagedTemplateLabel + "=" + ms.GetName()
	_, err = ms.oc.AsAdmin().WithoutNamespace().Run("delete").Args(kindLower, "-n", ms.GetNamespace(), "-l", label, "--ignore-not-found").Output()
	return err
}

// Delete removes the CAPI MachineSet, its current infrastructure template,
// and any intermediate templates created by recreateTemplateWithModification.
func (ms CAPIMachineSet) Delete(extraParams ...string) error {
	tmplRes, err := ms.getInfrastructureTemplateResource()
	if err != nil {
		logger.Errorf("Error getting infrastructure template for %s: %v. Proceeding with machineset deletion.", ms.GetName(), err)
	}

	if delErr := ms.DeleteManagedTemplates(); delErr != nil {
		logger.Errorf("Error deleting managed templates for %s: %v", ms.GetName(), delErr)
	}

	msErr := ms.Resource.Delete(extraParams...)

	if tmplRes != nil {
		if delErr := tmplRes.Delete("--ignore-not-found"); delErr != nil {
			logger.Errorf("Error deleting infrastructure template %s: %v", tmplRes.GetName(), delErr)
			if msErr == nil {
				msErr = delErr
			}
		}
	}

	return msErr
}

// ScaleTo scales the CAPI MachineSet to the exact given value
func (ms CAPIMachineSet) ScaleTo(scale int) error {
	return ms.Patch("merge", fmt.Sprintf(`{"spec": {"replicas": %d}}`, scale))
}

// AddToScale scales the CAPI MachineSet adding the given value (positive or negative)
func (ms CAPIMachineSet) AddToScale(delta int) error {
	currentReplicas, err := strconv.Atoi(ms.GetOrFail(`{.spec.replicas}`))
	if err != nil {
		return err
	}
	return ms.ScaleTo(currentReplicas + delta)
}

// GetReplicaOfSpec returns the replica number from spec
func (ms CAPIMachineSet) GetReplicaOfSpec() (string, error) {
	return ms.Get(`{.spec.replicas}`)
}

// GetOSStreamLabel returns the machineconfiguration.openshift.io/osstream label value
func (ms CAPIMachineSet) GetOSStreamLabel() (string, error) {
	return ms.GetLabel("machineconfiguration.openshift.io/osstream")
}

// AddOSStreamLabel adds or updates the machineconfiguration.openshift.io/osstream label
func (ms CAPIMachineSet) AddOSStreamLabel(streamName string) error {
	return ms.Patch("merge", fmt.Sprintf(`{"metadata":{"labels":{"machineconfiguration.openshift.io/osstream":"%s"}}}`, streamName))
}

// RemoveOSStreamLabel removes the machineconfiguration.openshift.io/osstream label
func (ms CAPIMachineSet) RemoveOSStreamLabel() error {
	return ms.Patch("merge", `{"metadata":{"labels":{"machineconfiguration.openshift.io/osstream":null}}}`)
}

// GetOSStream returns the OS stream used by this CAPI MachineSet.
// If the osstream label is set, it returns its value. Otherwise it defaults to rhel-10.
func (ms CAPIMachineSet) GetOSStream() string {
	stream, err := ms.GetOSStreamLabel()
	if err != nil || stream == "" {
		return OSImageStreamRHEL10
	}
	return stream
}

// GetIsReady returns true if the CAPI MachineSet instances are ready
func (ms CAPIMachineSet) GetIsReady() bool {
	configuredReplicasString, err := ms.Get(`{.spec.replicas}`)
	if err != nil {
		logger.Infof("Cannot get configured replicas. Err: %s", err)
		return false
	}

	configuredReplicas, err := strconv.Atoi(configuredReplicasString)
	if err != nil {
		logger.Infof("Could not parse configured replicas. Error: %s", err)
		return false
	}

	statusString, err := ms.Get(`{.status}`)
	if err != nil {
		logger.Infof("Cannot get status. Err: %s", err)
		return false
	}

	status := JSON(statusString)
	replicasData, err := status.GetSafe("replicas")
	if err != nil {
		logger.Infof("Cannot get the replicas in the status. Err: %s", err)
		return false
	}

	readyReplicasData, err := status.GetSafe("readyReplicas")
	if err != nil {
		logger.Infof("Cannot get the readyReplicas in the status. Err: %s", err)
		return false
	}

	if !replicasData.Exists() {
		logger.Infof("Replicasdata does not exist")
		return false
	}
	replicas := replicasData.ToInt()
	if replicas == 0 {
		if replicas == configuredReplicas {
			logger.Infof("Zero replicas")
			return true
		}
		logger.Infof("Zero replicas. Status not updated already.")
		return false
	}
	if !readyReplicasData.Exists() {
		logger.Infof("ReadyReplicasdata does not exist")
		return false
	}
	readyReplicas := readyReplicasData.ToInt()

	logger.Infof("Replicas %d, readyReplicas %d", replicas, readyReplicas)

	replicasAreReady := replicas == readyReplicas
	replicasAreConfigured := replicas == configuredReplicas

	return replicasAreReady && replicasAreConfigured
}

// WaitUntilReady waits until the CAPI MachineSet reports a Ready status
func (ms CAPIMachineSet) WaitUntilReady(duration string) error {
	pDuration, err := time.ParseDuration(duration)
	if err != nil {
		logger.Errorf("Error parsing duration %s. Error: %s", duration, err)
		return err
	}

	pollerr := wait.PollUntilContextTimeout(context.TODO(), 20*time.Second, pDuration, false, func(_ context.Context) (bool, error) {
		return ms.GetIsReady(), nil
	})

	return pollerr
}

// GetMachines returns a slice with the CAPI machines created for this MachineSet
func (ms CAPIMachineSet) GetMachines() ([]*CAPIMachine, error) {
	ml := NewCAPIMachineList(ms.oc, ms.GetNamespace())
	ml.ByLabel("cluster.x-k8s.io/set-name=" + ms.GetName())
	ml.SortByTimestamp()
	return ml.GetAll()
}

// GetMachinesByPhase gets CAPI machines by phase (e.g. Running, Provisioning, Deleting).
// A new CAPI machine starts in phase "Pending" and can reach "Provisioned" without a long
// observable "Provisioning" window, so asking for "Provisioning" matches any of the three phases.
func (ms CAPIMachineSet) GetMachinesByPhase(phase string) ([]ManagedMachine, error) {
	phases := []string{phase}
	timeout := 20 * time.Second
	if phase == MachinePhaseProvisioning {
		phases = []string{MachinePhasePending, MachinePhaseProvisioning, MachinePhaseProvisioned}
		timeout = 5 * time.Minute
	}
	var machines []ManagedMachine
	pollerr := wait.PollUntilContextTimeout(context.TODO(), 1*time.Second, timeout, true, func(_ context.Context) (bool, error) {
		// jsonpath filters only support a single comparison, so query each phase separately.
		// A machine has only one phase, so there are no duplicates.
		machines = nil
		for _, p := range phases {
			ml := NewCAPIMachineList(ms.oc, ms.GetNamespace())
			ml.ByLabel("cluster.x-k8s.io/set-name=" + ms.GetName())
			ml.SetItemsFilter(fmt.Sprintf(`?(@.status.phase=="%s")`, p))
			phaseMachines, err := ml.GetAll()
			if err != nil {
				return false, err
			}
			for _, m := range phaseMachines {
				machines = append(machines, m)
			}
		}
		return len(machines) > 0, nil
	})

	return machines, pollerr
}

// GetNodes returns a slice with all nodes created for this CAPI MachineSet
func (ms CAPIMachineSet) GetNodes() ([]*Node, error) {
	machines, mErr := ms.GetMachines()
	if mErr != nil {
		return nil, mErr
	}

	nodes := []*Node{}
	for _, m := range machines {
		n, nErr := m.GetNode()
		if nErr != nil {
			return nil, nErr
		}
		nodes = append(nodes, n)
	}
	return nodes, nil
}

// GetNodesOrFail returns a slice with all nodes created for this CAPI MachineSet and fails the test on error
func (ms CAPIMachineSet) GetNodesOrFail() []*Node {
	nodes, err := ms.GetNodes()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error getting the nodes that belong to %s", ms)
	return nodes
}

// AllNodesUpdated returns true if all nodes in this CAPI machineset are updated
func (ms CAPIMachineSet) AllNodesUpdated() (bool, error) {
	nodes, err := ms.GetNodes()
	if err != nil {
		return false, err
	}

	for _, node := range nodes {
		updated, err := node.IsUpdated()
		if err != nil {
			return false, err
		}
		if !updated {
			return false, nil
		}
	}

	return true, nil
}

// getInfrastructureTemplateName returns the name of the infrastructure template referenced by this MachineSet
func (ms CAPIMachineSet) getInfrastructureTemplateName() (string, error) {
	return ms.Get(`{.spec.template.spec.infrastructureRef.name}`)
}

// getInfrastructureTemplateKind returns the kind of the infrastructure template (e.g. AWSMachineTemplate)
func (ms CAPIMachineSet) getInfrastructureTemplateKind() (string, error) {
	return ms.Get(`{.spec.template.spec.infrastructureRef.kind}`)
}

// getInfrastructureTemplateResource returns the Resource representing the infrastructure template
func (ms CAPIMachineSet) getInfrastructureTemplateResource() (*Resource, error) {
	kind, err := ms.getInfrastructureTemplateKind()
	if err != nil {
		return nil, fmt.Errorf("error getting infrastructure template kind: %w", err)
	}

	name, err := ms.getInfrastructureTemplateName()
	if err != nil {
		return nil, fmt.Errorf("error getting infrastructure template name: %w", err)
	}

	// Convert kind to lowercase plural form for oc commands (e.g. AWSMachineTemplate -> awsmachinetemplates)
	kindLower := strings.ToLower(kind) + "s"

	return NewNamespacedResource(ms.oc, kindLower, ms.GetNamespace(), name), nil
}

// GetCoreOsBootImage returns the configured boot image from the infrastructure template
func (ms CAPIMachineSet) GetCoreOsBootImage() (string, error) {
	tmplRes, err := ms.getInfrastructureTemplateResource()
	if err != nil {
		return "", err
	}

	switch p := exutil.CheckPlatform(ms.oc); p {
	case AWSPlatform:
		return tmplRes.Get(`{.spec.template.spec.ami.id}`)
	case GCPPlatform:
		disksJSON, err := tmplRes.Get(`{.spec.template.spec.disks}`)
		if err != nil {
			return "", err
		}
		disks := gjson.Parse(disksJSON).Array()
		for _, disk := range disks {
			if disk.Get("boot").Bool() {
				return disk.Get("image").String(), nil
			}
		}
		return tmplRes.Get(`{.spec.template.spec.image}`)
	default:
		return "", fmt.Errorf("CAPIMachineSet.GetCoreOsBootImage is only supported for AWS and GCP platforms, got %s", p)
	}
}

// GetCoreOsBootImageOrFail returns the configured boot image and fails the test on error
func (ms CAPIMachineSet) GetCoreOsBootImageOrFail() string {
	img, err := ms.GetCoreOsBootImage()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error getting the coreos boot image value in %s", ms)
	return img
}

// GetCoreOSBootImagePath returns the JSON patch path for the boot image in the infrastructure template
func (ms CAPIMachineSet) GetCoreOSBootImagePath(platform string) (string, error) {
	switch platform {
	case AWSPlatform:
		return "/spec/template/spec/ami/id", nil
	default:
		return "", fmt.Errorf("CAPIMachineSet.GetCoreOSBootImagePath is only supported for AWS platform, got %s", platform)
	}
}

// SetCoreOsBootImage sets the boot image in the infrastructure template.
// CAPI infrastructure templates are immutable, so this method creates a new template and updates the machineset.
func (ms CAPIMachineSet) SetCoreOsBootImage(coreosBootImage string) error {
	bootImagePath, err := ms.GetCoreOSBootImagePath(exutil.CheckPlatform(ms.oc))
	if err != nil {
		return err
	}
	jsonBootImagePath := strings.ReplaceAll(strings.TrimPrefix(bootImagePath, "/"), "/", ".")
	return ms.recreateTemplateWithModification(func(resString string) (string, error) {
		return sjson.SetRaw(resString, jsonBootImagePath, QuoteIfNotJSON(coreosBootImage))
	})
}

// getDisksPath returns the sjson dot-notation path for the disks field in the infrastructure template
func (ms CAPIMachineSet) getDisksPath(platform string) (string, error) {
	switch platform {
	case AWSPlatform:
		return "spec.template.spec.nonRootVolumes", nil
	default:
		return "", fmt.Errorf("CAPI getDisksPath is not implemented for platform %s", platform)
	}
}

// SetInfrastructureTemplate updates the machineset's infrastructureRef to point to a different template
func (ms CAPIMachineSet) SetInfrastructureTemplate(newTemplateName string) error {
	logger.Infof("Updating machineset %s to point to template %s", ms.GetName(), newTemplateName)
	return ms.Patch("merge", fmt.Sprintf(`{"spec":{"template":{"spec":{"infrastructureRef":{"name":"%s"}}}}}`, newTemplateName))
}

// recreateTemplateWithModification creates a new infrastructure template with the modification applied
// and updates the machineset to point to it.
func (ms CAPIMachineSet) recreateTemplateWithModification(modifyFunc func(string) (string, error)) error {
	newTemplateName := ms.GetName() + "-" + exutil.GetRandomString()

	newTmpl, err := ms.duplicateInfrastructureTemplate(newTemplateName, ms.GetName(), modifyFunc)
	if err != nil {
		return err
	}

	if err := ms.SetInfrastructureTemplate(newTemplateName); err != nil {
		if delErr := newTmpl.Delete(); delErr != nil {
			logger.Errorf("Failed to clean up new template %s after machineset patch failure: %v", newTemplateName, delErr)
		}
		return fmt.Errorf("error updating machineset %s to reference new template: %w", ms.GetName(), err)
	}

	return nil
}

// PatchDisks sets the disks field in the CAPI infrastructure template. disksJSON is a raw JSON array.
// CAPI infrastructure templates are immutable, so this method creates a new template and updates the machineset.
func (ms CAPIMachineSet) PatchDisks(platform, disksJSON string) error {
	disksField, err := ms.getDisksPath(platform)
	if err != nil || disksField == "" {
		return err
	}
	return ms.recreateTemplateWithModification(func(resString string) (string, error) {
		return sjson.SetRaw(resString, disksField, disksJSON)
	})
}

// AppendDisks appends disk objects to the existing disks array in the CAPI infrastructure template.
// disksJSON is a raw JSON array; each element is appended individually.
// CAPI infrastructure templates are immutable, so this method creates a new template and updates the machineset.
func (ms CAPIMachineSet) AppendDisks(platform string, disks ...string) error {
	disksField, err := ms.getDisksPath(platform)
	if err != nil || disksField == "" {
		return err
	}
	return ms.recreateTemplateWithModification(func(resString string) (string, error) {
		for _, disk := range disks {
			resString, err = sjson.SetRaw(resString, disksField+".-1", disk)
			if err != nil {
				return "", err
			}
		}
		return resString, nil
	})
}

// GetArchitecture returns the architecture configured for this CAPI MachineSet
func (ms CAPIMachineSet) GetArchitecture() (architecture.Architecture, error) {
	labeledArch, err := ms.Get(`{.metadata.annotations.capacity\.cluster-autoscaler\.kubernetes\.io/labels}`)
	if err != nil {
		return architecture.UNKNOWN, err
	}

	if !strings.Contains(labeledArch, "kubernetes.io/arch=") {
		logger.Infof("No arch annotation in the CAPI machineset. Getting architecture from existing nodes created by %s", ms.GetName())
		nodes, err := ms.GetNodes()
		if err != nil {
			return architecture.UNKNOWN, err
		}

		if len(nodes) == 0 {
			logger.Infof("CAPI machineset %s has no replicas. Getting the architecture from a master node", ms.GetName())
			masterMCP := NewMachineConfigPool(ms.GetOC().AsAdmin(), MachineConfigPoolMaster)
			nodes, err = masterMCP.GetNodes()
			if err != nil {
				return architecture.UNKNOWN, err
			}

			if len(nodes) == 0 {
				return architecture.UNKNOWN, fmt.Errorf("CAPI machineset %s has no replicas and no master nodes found, so we cannot get the architecture", ms.GetName())
			}
		}

		narch, err := nodes[0].GetArchitecture()
		if err != nil {
			return architecture.UNKNOWN, err
		}

		return narch, nil
	}

	for _, label := range strings.Split(labeledArch, ",") {
		label = strings.TrimSpace(label)
		if archValue, found := strings.CutPrefix(label, "kubernetes.io/arch="); found {
			return architecture.FromString(archValue), nil
		}
	}

	return architecture.UNKNOWN, fmt.Errorf("kubernetes.io/arch label not found in annotation: %s", labeledArch)
}

// GetArchitectureOrFail returns the architecture and fails the test on error
func (ms CAPIMachineSet) GetArchitectureOrFail() architecture.Architecture {
	arch, err := ms.GetArchitecture()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error getting the annotated architecture in %s", ms)
	return arch
}

// SetArchitecture sets the architecture annotation for this CAPI MachineSet
func (ms CAPIMachineSet) SetArchitecture(arch string) error {
	return ms.SetAutoscalerLabels("kubernetes.io/arch=" + arch)
}

// SetAutoscalerLabels sets the capacity.cluster-autoscaler.kubernetes.io/labels annotation
func (ms CAPIMachineSet) SetAutoscalerLabels(labels string) error {
	marshaledLabels, err := json.Marshal(labels)
	if err != nil {
		return fmt.Errorf("failed to marshal labels: %w", err)
	}
	return ms.Patch("merge",
		fmt.Sprintf(`{"metadata":{"annotations":{"capacity.cluster-autoscaler.kubernetes.io/labels":%s}}}`,
			string(marshaledLabels)))
}

// GetUserDataSecret returns the secret used for user-data.
// In CAPI the secret is referenced via .spec.template.spec.bootstrap.dataSecretName
func (ms CAPIMachineSet) GetUserDataSecret() (*Secret, error) {
	secretName, err := ms.Get(`{.spec.template.spec.bootstrap.dataSecretName}`)
	if err != nil {
		return nil, err
	}
	return NewSecret(ms.GetOC(), ClusterAPINamespace, secretName), nil
}

// GetManagedUserDataSecret returns the user-data secret wrapped in a ManagedUserDataSecret for CAPI
func (ms CAPIMachineSet) GetManagedUserDataSecret() (ManagedUserDataSecret, error) {
	secret, err := ms.GetUserDataSecret()
	if err != nil {
		return nil, err
	}
	return NewCAPIUserDataSecret(secret), nil
}

// SetUserDataSecret configures the CAPI machineset to use the provided user-data secret
func (ms CAPIMachineSet) SetUserDataSecret(userDataSecretName string) error {
	return ms.Patch("json", `[{ "op": "replace", "path": "/spec/template/spec/bootstrap/dataSecretName", "value": "`+userDataSecretName+`" }]`)
}

// SetPool configures the CAPI machineset so that new machines boot directly into the given MCP
func (ms CAPIMachineSet) SetPool(poolName string) error {
	return ms.SetUserDataSecret(fmt.Sprintf("%s-user-data-managed", poolName))
}

// duplicateInfrastructureTemplate clones the infrastructure template referenced by this machineset
// with a new name, optionally applying extra modifications to the cloned JSON before creation.
// The cloned template is labeled with ownerName for garbage collection by DeleteManagedTemplates.
func (ms CAPIMachineSet) duplicateInfrastructureTemplate(newTemplateName, ownerName string, extraModifications func(string) (string, error)) (*Resource, error) {
	tmplRes, err := ms.getInfrastructureTemplateResource()
	if err != nil {
		return nil, err
	}

	labeledModifyFunc := func(resString string) (string, error) {
		resString, err := sjson.Set(resString, "metadata.labels."+strings.ReplaceAll(CAPIManagedTemplateLabel, "/", "\\/"), ownerName)
		if err != nil {
			return "", err
		}
		if extraModifications != nil {
			return extraModifications(resString)
		}
		return resString, nil
	}

	clonedTmpl, err := CloneResource(tmplRes, newTemplateName, ms.GetNamespace(), labeledModifyFunc)
	if err != nil {
		return nil, fmt.Errorf("error cloning infrastructure template %s: %w", tmplRes.GetName(), err)
	}

	return clonedTmpl, nil
}

// Duplicate creates a new CAPI MachineSet by cloning, with 0 replicas.
// It also clones the infrastructure template so the new machineset has its own template.
func (ms CAPIMachineSet) Duplicate(newName string) (ManagedMachineResource, error) {
	newMs := NewCAPIMachineSet(ms.oc, ms.GetNamespace(), newName)
	newTemplateName := newName

	// Clone the infrastructure template
	clonedTmpl, err := ms.duplicateInfrastructureTemplate(newTemplateName, newName, nil)
	if err != nil {
		return newMs, err
	}

	// Clone the machineset pointing to the new template
	_, err = CloneResource(&ms, newName, ms.GetNamespace(),
		func(resString string) (string, error) {
			newResString, err := sjson.Set(resString, "spec.replicas", 0)
			if err != nil {
				return "", err
			}

			newResString, err = sjson.Set(newResString, `spec.selector.matchLabels.cluster\.x-k8s\.io/set-name`, newName)
			if err != nil {
				return "", err
			}

			newResString, err = sjson.Set(newResString, `spec.template.metadata.labels.cluster\.x-k8s\.io/set-name`, newName)
			if err != nil {
				return "", err
			}

			newResString, err = sjson.Set(newResString, "spec.template.spec.infrastructureRef.name", newTemplateName)
			if err != nil {
				return "", err
			}

			return newResString, nil
		},
	)

	if err != nil {
		// Clean up the cloned template if machineset creation fails
		if delErr := clonedTmpl.Delete(); delErr != nil {
			logger.Errorf("Failed to delete cloned infrastructure template %s: %v", clonedTmpl.GetName(), delErr)
		}
		return newMs, err
	}

	logger.Infof("A new CAPI machineset %s has been created by cloning %s (template: %s)", newMs.GetName(), ms.GetName(), newTemplateName)
	return newMs, nil
}

// DuplicateWithBootImage creates a new CAPI MachineSet by cloning, with the boot image set
// in the infrastructure template at creation time.
func (ms CAPIMachineSet) DuplicateWithBootImage(newName, bootImage string) (ManagedMachineResource, error) {
	newMs := NewCAPIMachineSet(ms.oc, ms.GetNamespace(), newName)
	newTemplateName := newName
	platform := exutil.CheckPlatform(ms.oc)
	bootImagePath, err := ms.GetCoreOSBootImagePath(platform)
	if err != nil {
		return newMs, err
	}

	// Transform the JSON patch path to sjson dot-notation
	jsonBootImagePath := strings.ReplaceAll(strings.TrimPrefix(bootImagePath, "/"), "/", ".")

	// Clone the infrastructure template with the boot image modified at creation time
	clonedTmpl, err := ms.duplicateInfrastructureTemplate(newTemplateName, newName, func(resString string) (string, error) {
		return sjson.SetRaw(resString, jsonBootImagePath, QuoteIfNotJSON(bootImage))
	})
	if err != nil {
		return newMs, err
	}

	// Clone the machineset pointing to the new template
	_, err = CloneResource(&ms, newName, ms.GetNamespace(),
		func(resString string) (string, error) {
			newResString, err := sjson.Set(resString, "spec.replicas", 0)
			if err != nil {
				return "", err
			}

			newResString, err = sjson.Set(newResString, `spec.selector.matchLabels.cluster\.x-k8s\.io/set-name`, newName)
			if err != nil {
				return "", err
			}

			newResString, err = sjson.Set(newResString, `spec.template.metadata.labels.cluster\.x-k8s\.io/set-name`, newName)
			if err != nil {
				return "", err
			}

			newResString, err = sjson.Set(newResString, "spec.template.spec.infrastructureRef.name", newTemplateName)
			if err != nil {
				return "", err
			}

			return newResString, nil
		},
	)

	if err != nil {
		if delErr := clonedTmpl.Delete(); delErr != nil {
			logger.Errorf("Failed to delete cloned infrastructure template %s: %v", clonedTmpl.GetName(), delErr)
		}
		return newMs, err
	}

	logger.Infof("A new CAPI machineset %s has been created by cloning %s with boot image %s (template: %s)", newMs.GetName(), ms.GetName(), bootImage, newTemplateName)
	return newMs, nil
}

// GetWorkspaceFolder is not applicable for CAPI MachineSets
func (ms CAPIMachineSet) GetWorkspaceFolder() (string, error) {
	return "", fmt.Errorf("GetWorkspaceFolder is not supported for CAPI MachineSets")
}

// GetVSphereFailureDomain is not applicable for CAPI MachineSets
func (ms CAPIMachineSet) GetVSphereFailureDomain() (string, error) {
	return "", fmt.Errorf("GetVSphereFailureDomain is not supported for CAPI MachineSets")
}

// GetVSphereConnectionInfo is not applicable for CAPI MachineSets
func (ms CAPIMachineSet) GetVSphereConnectionInfo() (*exutil.VSphereConnectionInfo, error) {
	return nil, fmt.Errorf("GetVSphereConnectionInfo is not supported for CAPI MachineSets")
}

func (ms CAPIMachineSet) GetAPIGroup() string {
	return CAPIApiGroup
}

// GetAll returns a []*CAPIMachineSet list with all existing CAPI machinesets
func (msl *CAPIMachineSetList) GetAll() ([]*CAPIMachineSet, error) {
	allMSResources, err := msl.ResourceList.GetAll()
	if err != nil {
		return nil, err
	}
	allMS := make([]*CAPIMachineSet, 0, len(allMSResources))

	for _, msRes := range allMSResources {
		allMS = append(allMS, NewCAPIMachineSet(msl.oc, msRes.GetNamespace(), msRes.GetName()))
	}

	return allMS, nil
}

// GetAllOrFail returns a []*CAPIMachineSet list and fails the test if retrieval fails
func (msl *CAPIMachineSetList) GetAllOrFail() []*CAPIMachineSet {
	allMs, err := msl.GetAll()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error getting the list of existing CAPI MachineSets")
	o.ExpectWithOffset(1, allMs).NotTo(o.BeEmpty(), "No CAPI MachineSets found in namespace %s", msl.GetNamespace())

	return allMs
}

// GetReplicas returns a []*CAPIMachineSet list with all CAPI machinesets matching the replica condition
func (msl *CAPIMachineSetList) GetReplicas(comparison string, replicas int) ([]*CAPIMachineSet, error) {
	allowedComparisons := []string{"<", ">", "==", "!="}
	validComparison := false

	for _, ac := range allowedComparisons {
		if comparison == ac {
			validComparison = true
			break
		}
	}

	if !validComparison {
		return nil, fmt.Errorf("the provided comparison %s is not in the allowed comparisons list %s",
			comparison, allowedComparisons)
	}

	filter := fmt.Sprintf(`?(@.spec.replicas%s%d)`, comparison, replicas)
	msl.SetItemsFilter(filter)

	return msl.GetAll()
}

// Compile-time interface checks
var _ ManagedMachineResource = &CAPIMachineSet{}
var _ ManagedMachine = &CAPIMachine{}
