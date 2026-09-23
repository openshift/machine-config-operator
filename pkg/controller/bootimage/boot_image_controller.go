package bootimage

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"strings"
	"time"

	osconfigv1 "github.com/openshift/api/config/v1"
	features "github.com/openshift/api/features"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	opv1 "github.com/openshift/api/operator/v1"
	configinformersv1 "github.com/openshift/client-go/config/informers/externalversions/config/v1"
	configlistersv1 "github.com/openshift/client-go/config/listers/config/v1"
	mcfginformersv1 "github.com/openshift/client-go/machineconfiguration/informers/externalversions/machineconfiguration/v1"
	mcfglistersv1 "github.com/openshift/client-go/machineconfiguration/listers/machineconfiguration/v1"
	mcopclientset "github.com/openshift/client-go/operator/clientset/versioned"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kubeErrs "k8s.io/apimachinery/pkg/util/errors"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	k8sversion "k8s.io/apimachinery/pkg/util/version"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/dynamic/dynamiclister"
	coreinformersv1 "k8s.io/client-go/informers/core/v1"
	clientset "k8s.io/client-go/kubernetes"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	corelisterv1 "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/retry"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	"k8s.io/kubectl/pkg/scheme"

	machinev1 "github.com/openshift/api/machine/v1"
	machinev1beta1 "github.com/openshift/api/machine/v1beta1"
	machineclientset "github.com/openshift/client-go/machine/clientset/versioned"
	mapimachineinformersv1 "github.com/openshift/client-go/machine/informers/externalversions/machine/v1"
	mapimachineinformersv1beta1 "github.com/openshift/client-go/machine/informers/externalversions/machine/v1beta1"
	machinelistersv1 "github.com/openshift/client-go/machine/listers/machine/v1"
	machinelistersv1beta1 "github.com/openshift/client-go/machine/listers/machine/v1beta1"

	mcopinformersv1 "github.com/openshift/client-go/operator/informers/externalversions/operator/v1"
	mcoplistersv1 "github.com/openshift/client-go/operator/listers/operator/v1"
	apihelpers "github.com/openshift/machine-config-operator/pkg/apihelpers"
	"github.com/openshift/machine-config-operator/pkg/controller/bootimage/marketplace"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	"github.com/openshift/machine-config-operator/pkg/osimagestream"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// Controller defines the machine-set-boot-image controller.
type Controller struct {
	kubeClient    clientset.Interface
	machineClient machineclientset.Interface
	mcopClient    mcopclientset.Interface
	eventRecorder record.EventRecorder

	syncHandler func(ctx context.Context, event string) error

	mcoCmLister          corelisterv1.ConfigMapLister
	mapiMachineSetLister machinelistersv1beta1.MachineSetLister
	cpmsLister           machinelistersv1.ControlPlaneMachineSetLister
	infraLister          configlistersv1.InfrastructureLister
	mcopLister           mcoplistersv1.MachineConfigurationLister
	clusterVersionLister configlistersv1.ClusterVersionLister
	ccLister             mcfglistersv1.ControllerConfigLister

	mcoCmListerSynced           cache.InformerSynced
	vsphereSecretInformerSynced cache.InformerSynced
	mapiMachineSetListerSynced  cache.InformerSynced
	cpmsListerSynced            cache.InformerSynced
	infraListerSynced           cache.InformerSynced
	mcopListerSynced            cache.InformerSynced
	clusterVersionListerSynced  cache.InformerSynced
	ccListerSynced              cache.InformerSynced

	queue workqueue.TypedRateLimitingInterface[string]

	// dynamic client and informer factory for CAPI resources
	dynamicClient       dynamic.Interface
	capiInformerFactory dynamicinformer.DynamicSharedInformerFactory

	capiMachineSetLister              dynamiclister.NamespaceLister
	capiMachineSetListerSynced        cache.InformerSynced
	capiMachineDeploymentLister       dynamiclister.NamespaceLister
	capiMachineDeploymentListerSynced cache.InformerSynced

	// Cache-backed lister for the platform-specific CAPI infrastructure template type.
	// Wired lazily in Run() after the infra cache has synced, so we know which CRD to watch.
	capiInfraTemplateLister       dynamiclister.NamespaceLister
	capiInfraTemplateListerSynced cache.InformerSynced

	mapiStats                           MachineResourceStats
	cpmsStats                           MachineResourceStats
	capiMachineSetStats                 MachineResourceStats
	capiMachineDeploymentStats          MachineResourceStats
	mapiBootImageState                  map[string]BootImageState
	cpmsBootImageState                  map[string]BootImageState
	capiBootImageState                  map[string]BootImageState
	capiMachineDeploymentBootImageState map[string]BootImageState

	fgHandler ctrlcommon.FeatureGatesHandler
}

// Stats structure for local bookkeeping of machine resources
type MachineResourceStats struct {
	inProgress   int
	skippedCount int
	erroredCount int
	totalCount   int
	syncErr      error
}

// State structure uses for detecting hot loops. Reset when cluster is opted
// out of boot image updates.
// nolint: revive
type BootImageState struct {
	value        []byte
	hotLoopCount int
}

// isFinished checks if all resources have been evaluated
func (mrs MachineResourceStats) isFinished() bool {
	return mrs.totalCount == (mrs.inProgress + mrs.erroredCount)
}

func (mrs MachineResourceStats) getProgressingStatusMessage(name string) string {
	if mrs.skippedCount > 0 {
		return fmt.Sprintf("Reconciled %d of %d %s (%d skipped)", mrs.inProgress-mrs.skippedCount, mrs.totalCount, name, mrs.skippedCount)
	}
	return fmt.Sprintf("Reconciled %d of %d %s", mrs.inProgress, mrs.totalCount, name)
}

func (mrs MachineResourceStats) getDegradedStatusMessage(name string) string {
	return fmt.Sprintf("%d Degraded %s", mrs.erroredCount, name)
}

// GVRs for CAPI core resources and per-platform infrastructure templates
var (
	capiMachineSetGVR        = clusterv1.GroupVersion.WithResource("machinesets")
	capiMachineDeploymentGVR = clusterv1.GroupVersion.WithResource("machinedeployments")
)

// Infrastructure template GVRs are defined in capi_platform_helpers.go alongside their provider imports.

const (
	// MachineAPINamespace is the namespace for Machine API resources.
	MachineAPINamespace = "openshift-machine-api"

	// CAPINamespace is the namespace for Cluster API resources.
	CAPINamespace = "openshift-cluster-api"

	// Key to access stream data from the boot images configmap
	StreamConfigMapKey = "stream"

	// Labels and Annotations required for determining architecture of a machineset
	MachineSetArchAnnotationKey = "capacity.cluster-autoscaler.kubernetes.io/labels"

	ArchLabelKey     = "kubernetes.io/arch="
	OSLabelKey       = "machine.openshift.io/os-id"
	OSStreamLabelKey = "machineconfiguration.openshift.io/osstream"
	WindowsOSLabel   = "Windows"

	// Stream currently supported by the MCO's boot image controller
	// Note: This should be updated along with supportedOSStream in test/extended-priv/util/clusters.go
	SupportedOSStream = osimagestream.StreamNameRHEL9

	// Threshold for hot loop detection
	HotLoopLimit = 3

	// maxRetries is the number of times a sync will be retried before it is dropped out of the queue.
	maxRetries = 15

	// capiInfraTemplateCacheSyncTimeout bounds how long initCAPISetup waits for the
	// AWSMachineTemplate informer cache to sync. An unavailable GVR would otherwise
	// block indefinitely and prevent MAPI and CPMS workers from starting.
	capiInfraTemplateCacheSyncTimeout = 30 * time.Second
)

// New returns a new machine-set-boot-image controller.
func New(
	kubeClient clientset.Interface,
	machineClient machineclientset.Interface,
	dynamicClient dynamic.Interface,
	mcoCmInfomer coreinformersv1.ConfigMapInformer,
	vsphereSecretInformer coreinformersv1.SecretInformer,
	mapiMachineSetInformer mapimachineinformersv1beta1.MachineSetInformer,
	cpmsInformer mapimachineinformersv1.ControlPlaneMachineSetInformer,
	infraInformer configinformersv1.InfrastructureInformer,
	mcopClient mcopclientset.Interface,
	mcopInformer mcopinformersv1.MachineConfigurationInformer,
	clusterVersionInformer configinformersv1.ClusterVersionInformer,
	ccInformer mcfginformersv1.ControllerConfigInformer,
	fgHandler ctrlcommon.FeatureGatesHandler,
) *Controller {
	eventBroadcaster := record.NewBroadcaster()
	eventBroadcaster.StartLogging(klog.Infof)
	eventBroadcaster.StartRecordingToSink(&corev1client.EventSinkImpl{Interface: kubeClient.CoreV1().Events("")})

	ctrl := &Controller{
		kubeClient:    kubeClient,
		machineClient: machineClient,
		mcopClient:    mcopClient,
		eventRecorder: ctrlcommon.NamespacedEventRecorder(eventBroadcaster.NewRecorder(scheme.Scheme, corev1.EventSource{Component: "machineconfigcontroller-machinesetbootimagecontroller"})),
		queue: workqueue.NewTypedRateLimitingQueueWithConfig(
			workqueue.DefaultTypedControllerRateLimiter[string](),
			workqueue.TypedRateLimitingQueueConfig[string]{Name: "machineconfigcontroller-machinesetbootimagecontroller"}),
	}

	ctrl.syncHandler = ctrl.syncAll

	ctrl.mcoCmLister = mcoCmInfomer.Lister()
	ctrl.mapiMachineSetLister = mapiMachineSetInformer.Lister()
	ctrl.cpmsLister = cpmsInformer.Lister()
	ctrl.infraLister = infraInformer.Lister()
	ctrl.mcopLister = mcopInformer.Lister()
	ctrl.clusterVersionLister = clusterVersionInformer.Lister()
	ctrl.ccLister = ccInformer.Lister()

	ctrl.mcoCmListerSynced = mcoCmInfomer.Informer().HasSynced
	ctrl.vsphereSecretInformerSynced = vsphereSecretInformer.Informer().HasSynced
	ctrl.mapiMachineSetListerSynced = mapiMachineSetInformer.Informer().HasSynced
	ctrl.cpmsListerSynced = cpmsInformer.Informer().HasSynced
	ctrl.infraListerSynced = infraInformer.Informer().HasSynced
	ctrl.mcopListerSynced = mcopInformer.Informer().HasSynced
	ctrl.clusterVersionListerSynced = clusterVersionInformer.Informer().HasSynced
	ctrl.ccListerSynced = ccInformer.Informer().HasSynced

	mapiMachineSetInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    ctrl.addMAPIMachineSet,
		UpdateFunc: ctrl.updateMAPIMachineSet,
		DeleteFunc: ctrl.deleteMAPIMachineSet,
	})

	if fgHandler.Enabled(features.FeatureGateManagedBootImagesCPMS) {
		klog.V(4).Infof("ManagedBootImagesCPMS feature gate is enabled, adding CPMS event handlers")
		cpmsInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    ctrl.addControlPlaneMachineSet,
			UpdateFunc: ctrl.updateControlPlaneMachineSet,
			DeleteFunc: ctrl.deleteControlPlaneMachineSet,
		})
	}

	mcoCmInfomer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    ctrl.addConfigMap,
		UpdateFunc: ctrl.updateConfigMap,
		DeleteFunc: ctrl.deleteConfigMap,
	})

	vsphereSecretInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    ctrl.addVSphereCredentialsSecret,
		UpdateFunc: ctrl.updateVSphereCredentialsSecret,
		DeleteFunc: ctrl.deleteVSphereCredentialsSecret,
	})

	mcopInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    ctrl.addMachineConfiguration,
		UpdateFunc: ctrl.updateMachineConfiguration,
		DeleteFunc: ctrl.deleteMachineConfiguration,
	})

	clusterVersionInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: ctrl.updateClusterVersion,
	})

	ccInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    ctrl.addControllerConfig,
		UpdateFunc: ctrl.updateControllerConfig,
	})

	ctrl.fgHandler = fgHandler
	ctrl.dynamicClient = dynamicClient

	ctrl.mapiBootImageState = map[string]BootImageState{}
	ctrl.cpmsBootImageState = map[string]BootImageState{}
	ctrl.capiBootImageState = map[string]BootImageState{}
	ctrl.capiMachineDeploymentBootImageState = map[string]BootImageState{}

	return ctrl
}

// Run executes the machine-set-boot-image controller.
func (ctrl *Controller) Run(ctx context.Context) {
	defer utilruntime.HandleCrash()
	defer ctrl.queue.ShutDown()

	// Phase 1: sync core informers. The infra lister must be warm before we can
	// determine the platform and decide whether CAPI informers are needed.
	coreInformersSynced := []cache.InformerSynced{
		ctrl.vsphereSecretInformerSynced,
		ctrl.mcoCmListerSynced,
		ctrl.mapiMachineSetListerSynced,
		ctrl.cpmsListerSynced,
		ctrl.infraListerSynced,
		ctrl.mcopListerSynced,
		ctrl.clusterVersionListerSynced,
		ctrl.ccListerSynced,
	}
	if !cache.WaitForCacheSync(ctx.Done(), coreInformersSynced...) {
		return
	}

	// Phase 2: CAPI boot image reconciliation is only supported on AWS.
	// Set up all CAPI informers here, after the infra cache is warm, so non-AWS
	// clusters carry zero CAPI overhead.
	// Failures here only skip CAPI setup — MAPI and CPMS workers always start.
	if ctrl.fgHandler.Enabled(features.FeatureGateClusterAPIMachineManagement) {
		ctrl.initCAPISetup(ctx)
	}

	klog.Info("Starting MachineConfigController-MachineSetBootImageController")
	defer klog.Info("Shutting down MachineConfigController-MachineSetBootImageController")

	// This controller needs to run in single thread mode, as the work unit per sync are
	// the same and shouldn't overlap each other.
	go wait.Until(func() { ctrl.worker(ctx) }, time.Second, ctx.Done())

	<-ctx.Done()
}

// initCAPISetup starts CAPI informers when the cluster platform and feature gates require it.
func (ctrl *Controller) initCAPISetup(ctx context.Context) {
	// Guard: infra object must be readable from the already-synced cache.
	infra, err := ctrl.infraLister.Get("cluster")
	if err != nil {
		klog.Errorf("Failed to get infrastructure object, skipping CAPI setup: %v", err)
		return
	}
	// Guard: only AWS with the CAPI boot image gate enabled needs CAPI informers.
	if infra.Status.PlatformStatus == nil ||
		infra.Status.PlatformStatus.Type != osconfigv1.AWSPlatformType ||
		!ctrl.fgHandler.Enabled(features.FeatureGateManagedBootImagesAWSCAPI) {
		return
	}
	// Phase A: MachineSet and MachineDeployment informers.
	ctrl.initCAPIInformers()
	ctrl.capiInformerFactory.Start(ctx.Done())
	if !cache.WaitForCacheSync(ctx.Done(), ctrl.capiMachineSetListerSynced, ctrl.capiMachineDeploymentListerSynced) {
		klog.Error("Timed out waiting for CAPI MachineSet/MachineDeployment caches to sync, disabling CAPI boot image management")
		return
	}
	// Phase B: platform infrastructure template informer (AWS-specific CRD).
	// Use a bounded context so an unavailable GVR doesn't block MAPI/CPMS workers indefinitely.
	ctrl.wireCAPITemplateInformer()
	ctrl.capiInformerFactory.Start(ctx.Done())
	syncCtx, cancel := context.WithTimeout(ctx, capiInfraTemplateCacheSyncTimeout)
	defer cancel()
	if !cache.WaitForCacheSync(syncCtx.Done(), ctrl.capiInfraTemplateListerSynced) {
		klog.Error("Timed out waiting for CAPI infrastructure template cache to sync, disabling CAPI boot image management")
		ctrl.capiMachineSetLister = nil
		ctrl.capiMachineDeploymentLister = nil
		ctrl.capiInfraTemplateLister = nil
	}
}

// initCAPIInformers creates the CAPI dynamic informer factory and registers
// MachineSet and MachineDeployment informers. Called from Run() only on AWS clusters,
// after the infra cache is warm.
func (ctrl *Controller) initCAPIInformers() {
	klog.V(4).Infof("Initialising CAPI MachineSet/MachineDeployment informers for AWS")
	capiFactory := dynamicinformer.NewFilteredDynamicSharedInformerFactory(ctrl.dynamicClient, 0, CAPINamespace, nil)
	ctrl.capiInformerFactory = capiFactory

	capiMSInformer := capiFactory.ForResource(capiMachineSetGVR)
	capiMSInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    ctrl.addCAPIMachineSet,
		UpdateFunc: ctrl.updateCAPIMachineSet,
		DeleteFunc: ctrl.deleteCAPIMachineSet,
	})
	ctrl.capiMachineSetLister = dynamiclister.New(capiMSInformer.Informer().GetIndexer(), capiMachineSetGVR).Namespace(CAPINamespace)
	ctrl.capiMachineSetListerSynced = capiMSInformer.Informer().HasSynced

	capiMDInformer := capiFactory.ForResource(capiMachineDeploymentGVR)
	capiMDInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    ctrl.addCAPIMachineDeployment,
		UpdateFunc: ctrl.updateCAPIMachineDeployment,
		DeleteFunc: ctrl.deleteCAPIMachineDeployment,
	})
	ctrl.capiMachineDeploymentLister = dynamiclister.New(capiMDInformer.Informer().GetIndexer(), capiMachineDeploymentGVR).Namespace(CAPINamespace)
	ctrl.capiMachineDeploymentListerSynced = capiMDInformer.Informer().HasSynced
}

// wireCAPITemplateInformer registers a dynamic informer for AWSMachineTemplates.
// Called from Run() after the Phase 1 cache sync, only on AWS clusters.
func (ctrl *Controller) wireCAPITemplateInformer() {
	tmplInf := ctrl.capiInformerFactory.ForResource(awsMachineTemplateGVR)
	ctrl.capiInfraTemplateLister = dynamiclister.New(tmplInf.Informer().GetIndexer(), awsMachineTemplateGVR).Namespace(CAPINamespace)
	ctrl.capiInfraTemplateListerSynced = tmplInf.Informer().HasSynced
}

// enqueueEvent adds a event to the work queue.
func (ctrl *Controller) enqueueEvent(event string) {
	ctrl.queue.Add(event)
}

// worker runs a worker thread that just dequeues items, processes them, and marks them done.
// It enforces that the syncHandler is never invoked concurrently with the same key.
func (ctrl *Controller) worker(ctx context.Context) {
	for ctrl.processNextWorkItem(ctx) {
	}
}

// processNextWorkItem processes the next work item from the queue.
func (ctrl *Controller) processNextWorkItem(ctx context.Context) bool {
	event, quit := ctrl.queue.Get()
	if quit {
		return false
	}
	defer ctrl.queue.Done(event)

	err := ctrl.syncHandler(ctx, event)
	ctrl.handleErr(err, event)

	return true
}

// handleErr checks if an error happened and makes sure we will retry later.
func (ctrl *Controller) handleErr(err error, event string) {
	if err == nil {
		ctrl.queue.Forget(event)
		return
	}

	if ctrl.queue.NumRequeues(event) < maxRetries {
		klog.V(2).Infof("Error syncing boot image controller for event %v: %v", event, err)
		ctrl.queue.AddRateLimited(event)
		return
	}

	utilruntime.HandleError(err)
	klog.V(2).Infof("Dropping event %q out of the queue: %v", event, err)
	ctrl.queue.Forget(event)
	ctrl.queue.AddAfter(event, 1*time.Minute)
}

func isVSphereCredentialsSecret(obj interface{}) bool {
	key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
	return err == nil && key == ctrlcommon.MCONamespace+"/"+ctrlcommon.VSphereCredentialsSecretName
}

// addVSphereCredentialsSecret triggers reconciliation when the dedicated vSphere
// credentials Secret is created. Other Secrets in the MCO namespace are ignored.
func (ctrl *Controller) addVSphereCredentialsSecret(obj interface{}) {
	if !isVSphereCredentialsSecret(obj) {
		return
	}

	klog.Infof("vSphere credentials Secret added, reconciling enrolled machine resources")
	ctrl.enqueueEvent("VSphereCredentialsSecretAdded")
}

// updateVSphereCredentialsSecret triggers reconciliation when credential data in
// the dedicated vSphere Secret changes. Metadata-only updates are ignored.
func (ctrl *Controller) updateVSphereCredentialsSecret(oldObj, newObj interface{}) {
	if !isVSphereCredentialsSecret(newObj) {
		return
	}

	oldSecret, oldOK := oldObj.(*corev1.Secret)
	newSecret, newOK := newObj.(*corev1.Secret)
	if !oldOK || !newOK || reflect.DeepEqual(oldSecret.Data, newSecret.Data) {
		return
	}

	klog.Infof("vSphere credentials Secret updated, reconciling enrolled machine resources")
	ctrl.enqueueEvent("VSphereCredentialsSecretUpdated")
}

// addControllerConfig triggers reconciliation when the cluster's ControllerConfig is
// created. A sync that ran before it existed downloaded boot images without its
// additional trust bundle, and download failures are not retried on their own, so
// they must be retried once the bundle is available. Other ControllerConfigs are
// ignored.
func (ctrl *Controller) addControllerConfig(obj interface{}) {
	cc, ok := obj.(*mcfgv1.ControllerConfig)
	if !ok || cc.Name != ctrlcommon.ControllerConfigName {
		return
	}

	klog.Infof("ControllerConfig %s added, reconciling enrolled machine resources", cc.Name)
	ctrl.enqueueEvent("ControllerConfigAdded")
}

// updateControllerConfig triggers reconciliation when the additional trust bundle in
// the cluster's ControllerConfig changes, so that boot image downloads which failed
// TLS verification are retried with the new CA certificates without waiting for an
// unrelated event. Other ControllerConfig updates are ignored.
func (ctrl *Controller) updateControllerConfig(oldObj, newObj interface{}) {
	oldCC, oldOK := oldObj.(*mcfgv1.ControllerConfig)
	newCC, newOK := newObj.(*mcfgv1.ControllerConfig)
	if !oldOK || !newOK || newCC.Name != ctrlcommon.ControllerConfigName {
		return
	}

	if bytes.Equal(oldCC.Spec.AdditionalTrustBundle, newCC.Spec.AdditionalTrustBundle) {
		return
	}

	klog.Infof("ControllerConfig additional trust bundle updated, reconciling enrolled machine resources")
	ctrl.enqueueEvent("ControllerConfigTrustBundleUpdated")
}

// getAdditionalTrustBundle returns the PEM CA certificates that the operator merges
// from the user CA bundle and the proxy's trusted CA into the ControllerConfig. It is
// read from the informer cache on every sync so that updated or rotated CAs are used
// by the next download without restarting the controller. A missing ControllerConfig
// yields an empty bundle, which keeps the default trust roots.
func (ctrl *Controller) getAdditionalTrustBundle() ([]byte, error) {
	cc, err := ctrl.ccLister.Get(ctrlcommon.ControllerConfigName)
	if apierrors.IsNotFound(err) {
		klog.Warningf("ControllerConfig %s not found; boot image downloads will only trust the default trust roots", ctrlcommon.ControllerConfigName)
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get ControllerConfig %s: %w", ctrlcommon.ControllerConfigName, err)
	}
	return cc.Spec.AdditionalTrustBundle, nil
}

// deleteVSphereCredentialsSecret triggers reconciliation when the dedicated
// vSphere Secret is removed so that its absence is reflected in status.
func (ctrl *Controller) deleteVSphereCredentialsSecret(obj interface{}) {
	if !isVSphereCredentialsSecret(obj) {
		return
	}

	klog.Infof("vSphere credentials Secret deleted, reconciling enrolled machine resources")
	ctrl.enqueueEvent("VSphereCredentialsSecretDeleted")
}

// addMAPIMachineSet handles the addition of a MAPI MachineSet by triggering
// a reconciliation of all enrolled MAPI MachineSets.
func (ctrl *Controller) addMAPIMachineSet(obj interface{}) {

	machineSet := obj.(*machinev1beta1.MachineSet)

	klog.Infof("MAPI MachineSet %s added, reconciling enrolled machine resources", machineSet.Name)

	// Update/Check all machinesets instead of just this one. This prevents needing to maintain a local
	// store of machineset conditions. As this is using a lister, it is relatively inexpensive to do
	// this.
	ctrl.enqueueEvent("MAPIMachineSetAdded")
}

// updateMAPIMachineSet handles updates to a MAPI MachineSet by triggering
// a reconciliation if the ProviderSpec, labels, annotations, or owner references changed.
func (ctrl *Controller) updateMAPIMachineSet(oldMS, newMS interface{}) {

	oldMachineSet := oldMS.(*machinev1beta1.MachineSet)
	newMachineSet := newMS.(*machinev1beta1.MachineSet)

	// Don't take action if there is no change in the MachineSet's ProviderSpec, labels, annotations, owner references,
	// or (when MachineAPIMigration is active) status.authoritativeAPI.
	authoritativeAPIChanged := ctrl.fgHandler.Enabled(features.FeatureGateMachineAPIMigration) &&
		oldMachineSet.Status.AuthoritativeAPI != newMachineSet.Status.AuthoritativeAPI
	if !authoritativeAPIChanged &&
		reflect.DeepEqual(oldMachineSet.Spec.Template.Spec.ProviderSpec, newMachineSet.Spec.Template.Spec.ProviderSpec) &&
		reflect.DeepEqual(oldMachineSet.GetLabels(), newMachineSet.GetLabels()) &&
		reflect.DeepEqual(oldMachineSet.GetAnnotations(), newMachineSet.GetAnnotations()) &&
		reflect.DeepEqual(oldMachineSet.GetOwnerReferences(), newMachineSet.GetOwnerReferences()) {
		return
	}

	klog.Infof("MachineSet %s updated, reconciling enrolled machineset resources", oldMachineSet.Name)

	// Update all machinesets instead of just this one. This prevents needing to maintain a local
	// store of machineset conditions. As this is using a lister, it is relatively inexpensive to do
	// this.
	ctrl.enqueueEvent("MAPIMachineSetUpdated")
}

// deleteMAPIMachineSet handles the deletion of a MAPI MachineSet by triggering
// a reconciliation of all enrolled MAPI MachineSets.
func (ctrl *Controller) deleteMAPIMachineSet(deletedMS interface{}) {

	deletedMachineSet := deletedMS.(*machinev1beta1.MachineSet)

	klog.Infof("MachineSet %s deleted, reconciling enrolled machineset resources", deletedMachineSet.Name)

	// Update all machinesets. This prevents needing to maintain a local
	// store of machineset conditions. As this is using a lister, it is relatively inexpensive to do
	// this.
	ctrl.enqueueEvent("MAPIMachineSetDeleted")
}

// addControlPlaneMachineSet handles the addition of a ControlPlaneMachineSet by triggering
// a reconciliation of all enrolled ControlPlaneMachineSets.
func (ctrl *Controller) addControlPlaneMachineSet(obj interface{}) {

	machineSet := obj.(*machinev1.ControlPlaneMachineSet)

	klog.Infof("ControlPlaneMachineSet %s added, reconciling enrolled machine resources", machineSet.Name)

	// Update/Check all ControlPlaneMachineSets instead of just this one. This prevents needing to maintain a local
	// store of machineset conditions. As this is using a lister, it is relatively inexpensive to do
	// this.
	ctrl.enqueueEvent("ControlPlaneMachineSetAdded")
}

// updateControlPlaneMachineSet handles updates to a ControlPlaneMachineSet by triggering
// a reconciliation if the ProviderSpec, labels, annotations, or owner references changed.
func (ctrl *Controller) updateControlPlaneMachineSet(oldCPMS, newCPMS interface{}) {

	oldMS := oldCPMS.(*machinev1.ControlPlaneMachineSet)
	newMS := newCPMS.(*machinev1.ControlPlaneMachineSet)

	// Don't take action if the there is no change in the MachineSet's ProviderSpec, labels, annotations and ownerreferences
	if reflect.DeepEqual(oldMS.Spec.Template.OpenShiftMachineV1Beta1Machine.Spec.ProviderSpec, newMS.Spec.Template.OpenShiftMachineV1Beta1Machine.Spec.ProviderSpec) &&
		reflect.DeepEqual(oldMS.GetLabels(), newMS.GetLabels()) &&
		reflect.DeepEqual(oldMS.GetAnnotations(), newMS.GetAnnotations()) &&
		reflect.DeepEqual(oldMS.GetOwnerReferences(), newMS.GetOwnerReferences()) {
		return
	}

	klog.Infof("ControlPlaneMachineSet %s updated, reconciling enrolled machineset resources", oldMS.Name)

	// Update all ControlPlaneMachineSets instead of just this one. This prevents needing to maintain a local
	// store of machineset conditions. As this is using a lister, it is relatively inexpensive to do
	// this.
	ctrl.enqueueEvent("ControlPlaneMachineSetUpdated")
}

// deleteControlPlaneMachineSet handles the deletion of a ControlPlaneMachineSet by triggering
// a reconciliation of all enrolled ControlPlaneMachineSets.
func (ctrl *Controller) deleteControlPlaneMachineSet(deletedCPMS interface{}) {

	deletedMachineSet := deletedCPMS.(*machinev1.ControlPlaneMachineSet)

	klog.Infof("ControlPlaneMachineSet %s deleted, reconciling enrolled machineset resources", deletedMachineSet.Name)

	// Update all ControlPlaneMachineSets. This prevents needing to maintain a local
	// store of machineset conditions. As this is using a lister, it is relatively inexpensive to do
	// this.
	ctrl.enqueueEvent("ControlPlaneMachineSetDeleted")
}

// addCAPIMachineSet handles the addition of a CAPI MachineSet by triggering
// a reconciliation of all enrolled CAPI MachineSets.
func (ctrl *Controller) addCAPIMachineSet(obj interface{}) {
	ms := obj.(*unstructured.Unstructured)
	klog.Infof("CAPI MachineSet %s added, reconciling enrolled machine resources", ms.GetName())
	ctrl.enqueueEvent("CAPIMachineSetAdded")
}

// updateCAPIMachineSet handles updates to a CAPI MachineSet by triggering
// a reconciliation if the template, labels, annotations, or owner references changed.
// Comparing only spec.template avoids spurious syncs when the autoscaler changes spec.replicas.
func (ctrl *Controller) updateCAPIMachineSet(oldMS, newMS interface{}) {
	oldMachineSet := oldMS.(*unstructured.Unstructured)
	newMachineSet := newMS.(*unstructured.Unstructured)

	oldSpec, _, _ := unstructured.NestedMap(oldMachineSet.Object, "spec", "template")
	newSpec, _, _ := unstructured.NestedMap(newMachineSet.Object, "spec", "template")

	if reflect.DeepEqual(oldSpec, newSpec) &&
		reflect.DeepEqual(oldMachineSet.GetLabels(), newMachineSet.GetLabels()) &&
		reflect.DeepEqual(oldMachineSet.GetAnnotations(), newMachineSet.GetAnnotations()) &&
		reflect.DeepEqual(oldMachineSet.GetOwnerReferences(), newMachineSet.GetOwnerReferences()) {
		return
	}

	klog.Infof("CAPI MachineSet %s updated, reconciling enrolled machine resources", oldMachineSet.GetName())
	ctrl.enqueueEvent("CAPIMachineSetUpdated")
}

// deleteCAPIMachineSet handles the deletion of a CAPI MachineSet by triggering
// a reconciliation of all enrolled CAPI MachineSets.
func (ctrl *Controller) deleteCAPIMachineSet(obj interface{}) {
	if d, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = d.Obj
	}
	ms, ok := obj.(*unstructured.Unstructured)
	if !ok {
		klog.Errorf("deleteCAPIMachineSet: unexpected object type %T", obj)
		return
	}
	klog.Infof("CAPI MachineSet %s deleted, reconciling enrolled machine resources", ms.GetName())
	ctrl.enqueueEvent("CAPIMachineSetDeleted")
}

// addCAPIMachineDeployment handles the addition of a CAPI MachineDeployment by triggering
// a reconciliation of all enrolled CAPI MachineDeployments.
func (ctrl *Controller) addCAPIMachineDeployment(obj interface{}) {
	md := obj.(*unstructured.Unstructured)
	klog.Infof("CAPI MachineDeployment %s added, reconciling enrolled machine resources", md.GetName())
	ctrl.enqueueEvent("CAPIMachineDeploymentAdded")
}

// updateCAPIMachineDeployment handles updates to a CAPI MachineDeployment by triggering
// a reconciliation if the template, labels, annotations, or owner references changed.
// Comparing only spec.template avoids spurious syncs when the autoscaler changes spec.replicas.
func (ctrl *Controller) updateCAPIMachineDeployment(oldMD, newMD interface{}) {
	oldMachineDeployment := oldMD.(*unstructured.Unstructured)
	newMachineDeployment := newMD.(*unstructured.Unstructured)

	oldSpec, _, _ := unstructured.NestedMap(oldMachineDeployment.Object, "spec", "template")
	newSpec, _, _ := unstructured.NestedMap(newMachineDeployment.Object, "spec", "template")

	if reflect.DeepEqual(oldSpec, newSpec) &&
		reflect.DeepEqual(oldMachineDeployment.GetLabels(), newMachineDeployment.GetLabels()) &&
		reflect.DeepEqual(oldMachineDeployment.GetAnnotations(), newMachineDeployment.GetAnnotations()) &&
		reflect.DeepEqual(oldMachineDeployment.GetOwnerReferences(), newMachineDeployment.GetOwnerReferences()) {
		return
	}

	klog.Infof("CAPI MachineDeployment %s updated, reconciling enrolled machine resources", oldMachineDeployment.GetName())
	ctrl.enqueueEvent("CAPIMachineDeploymentUpdated")
}

// deleteCAPIMachineDeployment handles the deletion of a CAPI MachineDeployment by triggering
// a reconciliation of all enrolled CAPI MachineDeployments.
func (ctrl *Controller) deleteCAPIMachineDeployment(obj interface{}) {
	if d, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = d.Obj
	}
	md, ok := obj.(*unstructured.Unstructured)
	if !ok {
		klog.Errorf("deleteCAPIMachineDeployment: unexpected object type %T", obj)
		return
	}
	klog.Infof("CAPI MachineDeployment %s deleted, reconciling enrolled machine resources", md.GetName())
	ctrl.enqueueEvent("CAPIMachineDeploymentDeleted")
}

// addConfigMap handles the addition of the boot images ConfigMap by triggering
// a reconciliation of all enrolled machine resources.
func (ctrl *Controller) addConfigMap(obj interface{}) {

	configMap := obj.(*corev1.ConfigMap)

	// Take no action if this isn't the "golden" config map
	if configMap.Name != ctrlcommon.BootImagesConfigMapName {
		return
	}

	klog.Infof("configMap %s added, reconciling enrolled machine resources", configMap.Name)

	// Update all machinesets since the "golden" configmap has been added
	ctrl.enqueueEvent("BootImageConfigMapAdded")
}

// updateConfigMap handles updates to the boot images ConfigMap by triggering
// a reconciliation of all enrolled machine resources if the resource version changed.
func (ctrl *Controller) updateConfigMap(oldCM, newCM interface{}) {

	oldConfigMap := oldCM.(*corev1.ConfigMap)
	newConfigMap := newCM.(*corev1.ConfigMap)

	// Take no action if this isn't the "golden" config map
	if oldConfigMap.Name != ctrlcommon.BootImagesConfigMapName {
		return
	}

	// Only take action if the there is an actual change in the configMap Object
	if oldConfigMap.ResourceVersion == newConfigMap.ResourceVersion {
		return
	}

	klog.Infof("configMap %s updated, reconciling enrolled machine resources", oldConfigMap.Name)

	// Update all machinesets since the "golden" configmap has been updated
	ctrl.enqueueEvent("BootImageConfigMapUpdated")
}

// deleteConfigMap handles the deletion of the boot images ConfigMap by triggering
// a reconciliation of all enrolled machine resources.
func (ctrl *Controller) deleteConfigMap(obj interface{}) {

	configMap := obj.(*corev1.ConfigMap)

	// Take no action if this isn't the "golden" config map
	if configMap.Name != ctrlcommon.BootImagesConfigMapName {
		return
	}

	klog.Infof("configMap %s deleted, reconciling enrolled machine resources", configMap.Name)

	// Update all machinesets since the "golden" configmap has been deleted
	ctrl.enqueueEvent("BootImageConfigMapDeleted")
}

// addMachineConfiguration handles the addition of the cluster-level MachineConfiguration
// by triggering a reconciliation of all enrolled machine resources.
func (ctrl *Controller) addMachineConfiguration(obj interface{}) {

	machineConfiguration := obj.(*opv1.MachineConfiguration)

	// Take no action if this isn't the "cluster" level MachineConfiguration object
	if machineConfiguration.Name != ctrlcommon.MCOOperatorKnobsObjectName {
		klog.V(4).Infof("MachineConfiguration %s updated, but does not match %s, skipping bootimage sync", machineConfiguration.Name, ctrlcommon.MCOOperatorKnobsObjectName)
		return
	}

	klog.Infof("Bootimages management configuration has been added, reconciling enrolled machine resources")

	// Update/Check machinesets since the boot images configuration knob was updated
	ctrl.enqueueEvent("BootImageUpdateConfigurationAdded")
}

// updateMachineConfiguration handles updates to the cluster-level MachineConfiguration
// by triggering a reconciliation if the ManagedBootImagesStatus changed.
func (ctrl *Controller) updateMachineConfiguration(oldMC, newMC interface{}) {

	oldMachineConfiguration := oldMC.(*opv1.MachineConfiguration)
	newMachineConfiguration := newMC.(*opv1.MachineConfiguration)

	// Take no action if this isn't the "cluster" level MachineConfiguration object
	if oldMachineConfiguration.Name != ctrlcommon.MCOOperatorKnobsObjectName {
		klog.V(4).Infof("MachineConfiguration %s updated, but does not match %s, skipping bootimage sync", oldMachineConfiguration.Name, ctrlcommon.MCOOperatorKnobsObjectName)
		return
	}

	// Skip reconciliation if neither ManagedBootImagesStatus nor BootImageSkewEnforcementStatus has changed.
	if reflect.DeepEqual(oldMachineConfiguration.Status.ManagedBootImagesStatus, newMachineConfiguration.Status.ManagedBootImagesStatus) &&
		reflect.DeepEqual(oldMachineConfiguration.Status.BootImageSkewEnforcementStatus, newMachineConfiguration.Status.BootImageSkewEnforcementStatus) {
		return
	}

	klog.Infof("Bootimages management configuration has been updated, reconciling enrolled machine resources")

	// Update all machinesets since the boot images configuration knob was updated
	ctrl.enqueueEvent("BootImageUpdateConfigurationUpdated")
}

// deleteMachineConfiguration handles the deletion of the cluster-level MachineConfiguration
// by triggering a reconciliation of all enrolled machine resources.
func (ctrl *Controller) deleteMachineConfiguration(obj interface{}) {

	machineConfiguration := obj.(*opv1.MachineConfiguration)

	// Take no action if this isn't the "cluster" level MachineConfiguration object
	if machineConfiguration.Name != ctrlcommon.MCOOperatorKnobsObjectName {
		klog.V(4).Infof("MachineConfiguration %s deleted, but does not match %s, skipping bootimage sync", machineConfiguration.Name, ctrlcommon.MCOOperatorKnobsObjectName)
		return
	}

	klog.Infof("Bootimages management configuration has been deleted, reconciling enrolled machine resources")

	// Update/Check machinesets since the boot images configuration knob was updated
	ctrl.enqueueEvent("BootImageUpdateConfigurationDeleted")
}

// updateClusterVersion handles updates to the ClusterVersion object. It triggers
// a reconciliation only when the cluster transitions to a stable state (i.e. the
// most recent history entry flips from partial to completed), which signals that
// an install or upgrade just finished.
func (ctrl *Controller) updateClusterVersion(oldCV, newCV interface{}) {
	oldClusterVersion := oldCV.(*osconfigv1.ClusterVersion)
	newClusterVersion := newCV.(*osconfigv1.ClusterVersion)

	oldHistory := oldClusterVersion.Status.History
	newHistory := newClusterVersion.Status.History

	oldStable := len(oldHistory) > 0 && oldHistory[0].State == osconfigv1.CompletedUpdate
	newStable := len(newHistory) > 0 && newHistory[0].State == osconfigv1.CompletedUpdate

	if !oldStable && newStable {
		klog.Infof("Cluster reached stable state (version %s), triggering boot image reconciliation", newHistory[0].Version)
		ctrl.enqueueEvent("ClusterVersionStable")
	}
}

// updateConditions updates the boot image update conditions on the MachineConfiguration status
// based on the current state of machine resource reconciliation.
func (ctrl *Controller) updateConditions(ctx context.Context, newReason string, syncError error, targetConditionType string) {

	mcop, err := ctrl.mcopClient.OperatorV1().MachineConfigurations().Get(ctx, ctrlcommon.MCOOperatorKnobsObjectName, metav1.GetOptions{})
	if err != nil {
		klog.Errorf("error updating progressing condition: %s", err)
		return
	}
	newConditions := mcop.Status.DeepCopy().Conditions
	// If no conditions exist, populate some sane defaults
	if newConditions == nil {
		newConditions = getDefaultConditions()
	}

	for i, condition := range newConditions {
		if condition.Type == targetConditionType {
			if condition.Type == opv1.MachineConfigurationBootImageUpdateProgressing {
				messages := []string{
					ctrl.mapiStats.getProgressingStatusMessage("MAPI MachineSets"),
					ctrl.cpmsStats.getProgressingStatusMessage("ControlPlaneMachineSets"),
					ctrl.capiMachineSetStats.getProgressingStatusMessage("CAPI MachineSets"),
					ctrl.capiMachineDeploymentStats.getProgressingStatusMessage("CAPI MachineDeployments"),
				}
				newConditions[i].Message = strings.Join(messages, " | ")
				newConditions[i].Reason = newReason
				// If all machine resources have been processed, then the controller is no longer progressing.
				if ctrl.mapiStats.isFinished() && ctrl.cpmsStats.isFinished() && ctrl.capiMachineSetStats.isFinished() && ctrl.capiMachineDeploymentStats.isFinished() {
					newConditions[i].Status = metav1.ConditionFalse
				} else {
					newConditions[i].Status = metav1.ConditionTrue
				}
			} else if condition.Type == opv1.MachineConfigurationBootImageUpdateDegraded {
				messages := []string{
					ctrl.mapiStats.getDegradedStatusMessage("MAPI MachineSets"),
					ctrl.cpmsStats.getDegradedStatusMessage("ControlPlaneMachineSets"),
					ctrl.capiMachineSetStats.getDegradedStatusMessage("CAPI MachineSets"),
					ctrl.capiMachineDeploymentStats.getDegradedStatusMessage("CAPI MachineDeployments"),
				}
				allErrs := kubeErrs.NewAggregate([]error{
					syncError,
					ctrl.mapiStats.syncErr,
					ctrl.cpmsStats.syncErr,
					ctrl.capiMachineSetStats.syncErr,
					ctrl.capiMachineDeploymentStats.syncErr,
				})
				if allErrs == nil {
					newConditions[i].Message = strings.Join(messages, " | ")
				} else {
					newConditions[i].Message = fmt.Sprintf("%s | Error(s): %s", strings.Join(messages, " | "), allErrs.Error())
				}
				newConditions[i].Reason = newReason
				isDegraded := syncError != nil ||
					ctrl.mapiStats.erroredCount > 0 ||
					ctrl.cpmsStats.erroredCount > 0 ||
					ctrl.capiMachineSetStats.erroredCount > 0 ||
					ctrl.capiMachineDeploymentStats.erroredCount > 0
				if isDegraded {
					newConditions[i].Status = metav1.ConditionTrue
				} else {
					newConditions[i].Status = metav1.ConditionFalse
				}
			}
			// Check if there is a change in the condition before updating LastTransitionTime
			if len(mcop.Status.Conditions) == 0 || !reflect.DeepEqual(newConditions[i], mcop.Status.Conditions[i]) {
				newConditions[i].LastTransitionTime = metav1.Now()
			}
			break
		}
	}
	// Only make an API call if there is an update to the Conditions field
	if !reflect.DeepEqual(newConditions, mcop.Status.Conditions) {
		mcop.Status.Conditions = newConditions
		ctrl.updateMachineConfigurationStatus(ctx, mcop.Status)
	}
}

// updateClusterBootImage updates the cluster boot image record if the skew enforcement is set to Automatic mode.
// For marketplace clusters, rhcosVersion is the full RHCOS release string (e.g. "9.6.20260210-0") parsed from
// the selected AMI's description and stored directly into ClusterBootImageAutomatic.RHCOSVersion; version
// comparisons use cmpRHCOSVersion which compares only the major.minor portion. The value may reflect one minor
// version older than the stream target when the target AMI has not yet replicated to the region.
// For non-marketplace clusters, rhcosVersion is empty and the OCP version is recorded in RHCOSVersion instead.
func (ctrl *Controller) updateClusterBootImage(ctx context.Context, rhcosVersion string) {

	mcop, err := ctrl.mcopClient.OperatorV1().MachineConfigurations().Get(ctx, ctrlcommon.MCOOperatorKnobsObjectName, metav1.GetOptions{})
	if err != nil {
		klog.Errorf("error updating cluster boot image record: %s", err)
		return
	}
	// No action to take if not in automatic mode
	if mcop.Status.BootImageSkewEnforcementStatus.Mode != opv1.BootImageSkewEnforcementModeStatusAutomatic {
		return
	}

	newBootImageSkewEnforcementStatus := mcop.Status.BootImageSkewEnforcementStatus.DeepCopy()

	if rhcosVersion != "" {
		// Marketplace clusters: record the RHCOS version that was actually installed so skew
		// enforcement compares against what the MCO achieved, not the OCP target.
		newBootImageSkewEnforcementStatus.Automatic = opv1.ClusterBootImageAutomatic{
			RHCOSVersion: rhcosVersion,
		}
	} else {
		// Get OCP version of last boot image update from configmap
		configMap, err := ctrl.mcoCmLister.ConfigMaps(ctrlcommon.MCONamespace).Get(ctrlcommon.BootImagesConfigMapName)
		if err != nil {
			klog.Warningf("Failed to get boot images configmap: %v, skipping cluster boot image record update", err)
			return
		}

		releaseVersion, found := configMap.Data[ctrlcommon.OCPReleaseVersionKey]
		if !found {
			klog.Warningf("OCP release version not found in boot images configmap, skipping cluster boot image record update")
			return
		}

		// Parse and extract semantic version (major.minor.patch) for API validation
		parsedVersion, err := k8sversion.ParseGeneric(releaseVersion)
		if err != nil {
			klog.Warningf("Failed to parse release version %q from configmap: %v, skipping cluster boot image record update", releaseVersion, err)
			return
		}
		ocpVersion := fmt.Sprintf("%d.%d.%d", parsedVersion.Major(), parsedVersion.Minor(), parsedVersion.Patch())

		newBootImageSkewEnforcementStatus.Automatic = opv1.ClusterBootImageAutomatic{
			OCPVersion: ocpVersion,
		}
	}

	// Only make an API call if there is an update to the skew enforcement status
	if !reflect.DeepEqual(mcop.Status.BootImageSkewEnforcementStatus, *newBootImageSkewEnforcementStatus) {
		mcop.Status.BootImageSkewEnforcementStatus = *newBootImageSkewEnforcementStatus
		ctrl.updateMachineConfigurationStatus(ctx, mcop.Status)
	}
}

// resetClusterBootImage writes the cluster's install OCP version into ClusterBootImageAutomatic when
// one or more MachineSets were reconcileSkipped. The recorded value can no longer be trusted as an
// accurate description of the full cluster state (a newly-added or changed MachineSet may be on an
// older image), so we fall back to the install version — the oldest version we can reliably claim —
// so that the skew check correctly surfaces a violation if the cluster is genuinely out of date.
func (ctrl *Controller) resetClusterBootImage(ctx context.Context) {
	mcop, err := ctrl.mcopClient.OperatorV1().MachineConfigurations().Get(ctx, ctrlcommon.MCOOperatorKnobsObjectName, metav1.GetOptions{})
	if err != nil {
		klog.Errorf("error resetting cluster boot image record: %s", err)
		return
	}
	if mcop.Status.BootImageSkewEnforcementStatus.Mode != opv1.BootImageSkewEnforcementModeStatusAutomatic {
		return
	}

	// Default to a conservative value to be on the safe side.
	ocpVersion := "0.0.0"
	clusterVersion, err := ctrl.clusterVersionLister.Get("version")
	if err != nil {
		klog.Warningf("Failed to get ClusterVersion for boot image reset: %v", err)
	} else {
		ocpVersion = apihelpers.GetOCPInstallVersion(clusterVersion)
	}

	newBootImageSkewEnforcementStatus := mcop.Status.BootImageSkewEnforcementStatus.DeepCopy()
	newBootImageSkewEnforcementStatus.Automatic = opv1.ClusterBootImageAutomatic{
		OCPVersion: ocpVersion,
	}
	if !reflect.DeepEqual(mcop.Status.BootImageSkewEnforcementStatus, *newBootImageSkewEnforcementStatus) {
		klog.Infof("Resetting cluster boot image record to install version %s due to reconcileSkipped MachineSets", ocpVersion)
		mcop.Status.BootImageSkewEnforcementStatus = *newBootImageSkewEnforcementStatus
		ctrl.updateMachineConfigurationStatus(ctx, mcop.Status)
	}
}

// updateMachineConfigurationStatus updates the MachineConfiguration status using retry logic to handle concurrent updates.
func (ctrl *Controller) updateMachineConfigurationStatus(ctx context.Context, mcopStatus opv1.MachineConfigurationStatus) {
	// Using a retry here as there may be concurrent reconiliation loops updating conditions for multiple
	// resources at the same time and their local stores may be out of date
	klog.V(4).Infof("MachineConfiguration status update: %v", mcopStatus)
	if err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		mcop, err := ctrl.mcopClient.OperatorV1().MachineConfigurations().Get(ctx, ctrlcommon.MCOOperatorKnobsObjectName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		mcop.Status = mcopStatus
		_, err = ctrl.mcopClient.OperatorV1().MachineConfigurations().UpdateStatus(ctx, mcop, metav1.UpdateOptions{})
		if err != nil {
			return err
		}
		return nil
	}); err != nil {
		klog.Errorf("error updating MachineConfiguration status: %v", err)
	}

}

// getDefaultConditions returns the default boot image update conditions when no
// machine resources are enrolled.
func getDefaultConditions() []metav1.Condition {
	// These are boilerplate conditions, with no machine resources enrolled.
	return []metav1.Condition{
		{
			Type:               opv1.MachineConfigurationBootImageUpdateProgressing,
			Message:            "Reconciled 0 of 0 MAPI MachineSets | Reconciled 0 of 0 ControlPlaneMachineSets | Reconciled 0 of 0 CAPI MachineSets | Reconciled 0 of 0 CAPI MachineDeployments",
			Reason:             "NA",
			LastTransitionTime: metav1.Now(),
			Status:             metav1.ConditionFalse,
		},
		{
			Type:               opv1.MachineConfigurationBootImageUpdateDegraded,
			Message:            "0 Degraded MAPI MachineSets | 0 Degraded ControlPlaneMachineSets | 0 Degraded CAPI MachineSets | 0 CAPI MachineDeployments",
			Reason:             "NA",
			LastTransitionTime: metav1.Now(),
			Status:             metav1.ConditionFalse,
		}}

}

// syncAll will attempt to sync all supported machine resources
func (ctrl *Controller) syncAll(ctx context.Context, event string) error {
	klog.V(4).Infof("Syncing boot image controller for event: %s", event)

	// Wait for MachineConfiguration/cluster to be ready before syncing any machine resources
	if err := ctrl.waitForMachineConfigurationReady(ctx); err != nil {
		ctrl.updateConditions(ctx, event, fmt.Errorf("MachineConfiguration was not ready: %w", err), opv1.MachineConfigurationBootImageUpdateDegraded)
		return err
	}

	// Skip reconciliation while the cluster is installing or upgrading.
	// External services may not yet be reachable during these transitions
	// (e.g. vCenter on vSphere), and boot image updates are only meaningful
	// once the cluster has reached a stable state.
	stable, err := ctrl.isClusterStable()
	if err != nil {
		return fmt.Errorf("failed to check cluster stability: %w", err)
	}
	if !stable {
		klog.Infof("Cluster install or upgrade in progress, deferring boot image reconciliation")
		return nil
	}

	ctrl.syncControlPlaneMachineSets(ctx, event)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	rhcosVersion := ctrl.syncMAPIMachineSets(ctx, event)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if ctrl.fgHandler.Enabled(features.FeatureGateClusterAPIMachineManagement) {
		for _, v := range []string{
			ctrl.syncCAPIMachineSets(ctx, event),
			ctrl.syncCAPIMachineDeployments(ctx, event),
		} {
			if v != "" && (rhcosVersion == "" || marketplace.CmpRHCOSVersion(v, rhcosVersion) < 0) {
				rhcosVersion = v
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}

	noSkips := ctrl.mapiStats.skippedCount == 0 && ctrl.mapiStats.erroredCount == 0
	noErrors := ctrl.mapiStats.erroredCount == 0
	if ctrl.fgHandler.Enabled(features.FeatureGateClusterAPIMachineManagement) {
		noSkips = noSkips &&
			ctrl.capiMachineSetStats.skippedCount == 0 &&
			ctrl.capiMachineSetStats.erroredCount == 0 &&
			ctrl.capiMachineDeploymentStats.skippedCount == 0 &&
			ctrl.capiMachineDeploymentStats.erroredCount == 0
		noErrors = noErrors &&
			ctrl.capiMachineSetStats.erroredCount == 0 &&
			ctrl.capiMachineDeploymentStats.erroredCount == 0
	}
	switch {
	case noSkips:
		ctrl.updateClusterBootImage(ctx, rhcosVersion)
	case noErrors:
		ctrl.resetClusterBootImage(ctx)
	}

	return nil
}
