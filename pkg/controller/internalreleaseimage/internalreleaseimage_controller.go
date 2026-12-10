package internalreleaseimage

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	clientset "k8s.io/client-go/kubernetes"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/retry"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"

	configv1 "github.com/openshift/api/config/v1"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	configinformersv1 "github.com/openshift/client-go/config/informers/externalversions/config/v1"
	configlistersv1 "github.com/openshift/client-go/config/listers/config/v1"
	mcfgclientset "github.com/openshift/client-go/machineconfiguration/clientset/versioned"
	"github.com/openshift/client-go/machineconfiguration/clientset/versioned/scheme"
	mcfginformersv1 "github.com/openshift/client-go/machineconfiguration/informers/externalversions/machineconfiguration/v1"
	mcfglistersv1 "github.com/openshift/client-go/machineconfiguration/listers/machineconfiguration/v1"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	templatectrl "github.com/openshift/machine-config-operator/pkg/controller/template"
	"github.com/openshift/machine-config-operator/pkg/osimagestream"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coreinformersv1 "k8s.io/client-go/informers/core/v1"
	corelistersv1 "k8s.io/client-go/listers/core/v1"
)

const (
	maxRetries = 15

	iriFinalizerName     = "internalreleaseimage.machineconfiguration.openshift.io"
	controlPlaneLabelKey = "node-role.kubernetes.io/control-plane"
)

var updateBackoff = wait.Backoff{
	Steps:    5,
	Duration: 100 * time.Millisecond,
	Jitter:   1.0,
}

// Controller defines the InternalReleaseImage controller.
type Controller struct {
	ctx           context.Context
	client        mcfgclientset.Interface
	kubeClient    clientset.Interface
	eventRecorder record.EventRecorder

	syncHandler func(mcp string) error

	iriLister       mcfglistersv1.InternalReleaseImageLister
	iriListerSynced cache.InformerSynced

	ccLister       mcfglistersv1.ControllerConfigLister
	ccListerSynced cache.InformerSynced

	mcLister       mcfglistersv1.MachineConfigLister
	mcListerSynced cache.InformerSynced

	clusterVersionLister       configlistersv1.ClusterVersionLister
	clusterVersionListerSynced cache.InformerSynced

	apiServerLister       configlistersv1.APIServerLister
	apiServerListerSynced cache.InformerSynced

	secretLister       corelistersv1.SecretLister
	secretListerSynced cache.InformerSynced

	mcnLister       mcfglistersv1.MachineConfigNodeLister
	mcnListerSynced cache.InformerSynced

	nodeLister       corelistersv1.NodeLister
	nodeListerSynced cache.InformerSynced

	infraLister       configlistersv1.InfrastructureLister
	infraListerSynced cache.InformerSynced

	queue workqueue.TypedRateLimitingInterface[string]
}

// New returns a new InternalReleaseImage controller.
func New(
	iriInformer mcfginformersv1.InternalReleaseImageInformer,
	ccInformer mcfginformersv1.ControllerConfigInformer,
	mcInformer mcfginformersv1.MachineConfigInformer,
	clusterVersionInformer configinformersv1.ClusterVersionInformer,
	apiServerInformer configinformersv1.APIServerInformer,
	secretInformer coreinformersv1.SecretInformer,
	mcnInformer mcfginformersv1.MachineConfigNodeInformer,
	nodeInformer coreinformersv1.NodeInformer,
	infraInformer configinformersv1.InfrastructureInformer,
	kubeClient clientset.Interface,
	mcfgClient mcfgclientset.Interface,
) *Controller {
	eventBroadcaster := record.NewBroadcaster()
	eventBroadcaster.StartLogging(klog.Infof)
	eventBroadcaster.StartRecordingToSink(&corev1client.EventSinkImpl{Interface: kubeClient.CoreV1().Events("")})

	ctrl := &Controller{
		client:        mcfgClient,
		kubeClient:    kubeClient,
		eventRecorder: ctrlcommon.NamespacedEventRecorder(eventBroadcaster.NewRecorder(scheme.Scheme, corev1.EventSource{Component: "machineconfigcontroller-internalreleaseimagecontroller"})),
		queue: workqueue.NewTypedRateLimitingQueueWithConfig(
			workqueue.DefaultTypedControllerRateLimiter[string](),
			workqueue.TypedRateLimitingQueueConfig[string]{Name: "machineconfigcontroller-internalreleaseimagecontroller"}),
	}

	ctrl.syncHandler = ctrl.syncInternalReleaseImage

	// Assign the listers and their HasSynced functions BEFORE registering the
	// event handlers below. AddEventHandler on an already-started informer
	// replays synthetic Add events from a separate goroutine, which can invoke
	// handlers (e.g. isControlPlaneNode/isNodeReady, which dereference
	// ctrl.nodeLister) before these fields are assigned. Assigning the listers
	// first eliminates that nil-pointer race.
	ctrl.iriLister = iriInformer.Lister()
	ctrl.iriListerSynced = iriInformer.Informer().HasSynced

	ctrl.ccLister = ccInformer.Lister()
	ctrl.ccListerSynced = ccInformer.Informer().HasSynced

	ctrl.mcLister = mcInformer.Lister()
	ctrl.mcListerSynced = mcInformer.Informer().HasSynced

	ctrl.clusterVersionLister = clusterVersionInformer.Lister()
	ctrl.clusterVersionListerSynced = clusterVersionInformer.Informer().HasSynced

	ctrl.apiServerLister = apiServerInformer.Lister()
	ctrl.apiServerListerSynced = apiServerInformer.Informer().HasSynced

	ctrl.secretLister = secretInformer.Lister()
	ctrl.secretListerSynced = secretInformer.Informer().HasSynced

	ctrl.mcnLister = mcnInformer.Lister()
	ctrl.mcnListerSynced = mcnInformer.Informer().HasSynced

	ctrl.nodeLister = nodeInformer.Lister()
	ctrl.nodeListerSynced = nodeInformer.Informer().HasSynced

	ctrl.infraLister = infraInformer.Lister()
	ctrl.infraListerSynced = infraInformer.Informer().HasSynced

	iriInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    ctrl.addInternalReleaseImage,
		UpdateFunc: ctrl.updateInternalReleaseImage,
		DeleteFunc: ctrl.deleteInternalReleaseImage,
	})

	ccInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: ctrl.updateControllerConfig,
	})

	mcInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: ctrl.updateMachineConfig,
		DeleteFunc: ctrl.deleteMachineConfig,
	})

	// Watch IRI secrets (TLS, auth) and the global pull secret. All are served
	// by the cluster-wide KubeInformerFactory, so a single informer covers all
	// namespaces.
	secretInformer.Informer().AddEventHandler(cache.ResourceEventHandlerDetailedFuncs{
		AddFunc:    ctrl.addSecret,
		UpdateFunc: ctrl.updateSecret,
	})

	apiServerInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    ctrl.addAPIServer,
		UpdateFunc: ctrl.updateAPIServer,
		DeleteFunc: ctrl.deleteAPIServer,
	})

	mcnInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    ctrl.addMachineConfigNode,
		UpdateFunc: ctrl.updateMachineConfigNode,
		DeleteFunc: ctrl.deleteMachineConfigNode,
	})

	nodeInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: ctrl.updateNode,
	})

	return ctrl
}

// Run executes the InternalReleaseImage controller.
func (ctrl *Controller) Run(ctx context.Context, workers int) {
	defer utilruntime.HandleCrash()
	defer ctrl.queue.ShutDown()

	ctrl.ctx = ctx

	if !cache.WaitForCacheSync(ctx.Done(), ctrl.iriListerSynced, ctrl.ccListerSynced, ctrl.mcListerSynced, ctrl.clusterVersionListerSynced, ctrl.apiServerListerSynced, ctrl.secretListerSynced, ctrl.mcnListerSynced, ctrl.nodeListerSynced, ctrl.infraListerSynced) {
		return
	}

	klog.Info("Starting MachineConfigController-InternalReleaseImageController")
	defer klog.Info("Shutting down MachineConfigController-InternalReleaseImageController")

	for i := 0; i < workers; i++ {
		go wait.Until(ctrl.worker, time.Second, ctx.Done())
	}

	<-ctx.Done()
}

// worker runs a worker thread that just dequeues items, processes them, and marks them done.
// It enforces that the syncHandler is never invoked concurrently with the same key.
func (ctrl *Controller) worker() {
	for ctrl.processNextWorkItem() {
	}
}

func (ctrl *Controller) processNextWorkItem() bool {
	key, quit := ctrl.queue.Get()
	if quit {
		return false
	}
	defer ctrl.queue.Done(key)

	err := ctrl.syncHandler(key)
	ctrl.handleErr(err, key)

	return true
}

func (ctrl *Controller) handleErr(err error, key string) {
	if err == nil {
		ctrl.queue.Forget(key)
		return
	}

	if ctrl.queue.NumRequeues(key) < maxRetries {
		klog.V(2).Infof("Error syncing internalreleaseimage %v: %v", key, err)
		ctrl.queue.AddRateLimited(key)
		return
	}

	utilruntime.HandleError(err)
	klog.V(2).Infof("Dropping internalreleaseimage %q out of the queue: %v", key, err)
	ctrl.queue.Forget(key)
	ctrl.queue.AddAfter(key, 1*time.Minute)
}

func (ctrl *Controller) addInternalReleaseImage(obj interface{}) {
	iri := obj.(*mcfgv1.InternalReleaseImage)
	klog.V(4).Infof("Adding InternalReleaseImage %s", iri.Name)
	ctrl.enqueueInternalReleaseImage()
}

func (ctrl *Controller) updateInternalReleaseImage(old, cur interface{}) {
	oldInternalReleaseImage := old.(*mcfgv1.InternalReleaseImage)
	newInternalReleaseImage := cur.(*mcfgv1.InternalReleaseImage)

	if ctrl.internalReleaseImageChanged(oldInternalReleaseImage, newInternalReleaseImage) {
		klog.V(4).Infof("InternalReleaseImage %s updated", newInternalReleaseImage.Name)
		ctrl.enqueueInternalReleaseImage()
	}
}

func (ctrl *Controller) internalReleaseImageChanged(old, newIRI *mcfgv1.InternalReleaseImage) bool {
	if old.DeletionTimestamp != newIRI.DeletionTimestamp {
		return true
	}
	if !equality.Semantic.DeepEqual(old.Spec, newIRI.Spec) {
		return true
	}
	return false
}

func (ctrl *Controller) deleteInternalReleaseImage(obj interface{}) {
	iri, ok := obj.(*mcfgv1.InternalReleaseImage)
	if !ok {
		tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
		if !ok {
			utilruntime.HandleError(fmt.Errorf("failed to get object from tombstone %#v", obj))
			return
		}
		iri, ok = tombstone.Obj.(*mcfgv1.InternalReleaseImage)
		if !ok {
			utilruntime.HandleError(fmt.Errorf("tombstone contained object that is not a InternalReleaseImage %#v", obj))
			return
		}
	}

	klog.V(4).Infof("InternalReleaseImage %s deleted", iri.Name)
	ctrl.enqueueInternalReleaseImage()
}

func (ctrl *Controller) updateControllerConfig(old, cur interface{}) {
	oldCfg := old.(*mcfgv1.ControllerConfig)
	curCfg := cur.(*mcfgv1.ControllerConfig)

	if oldCfg.Spec.Images[templatectrl.DockerRegistryKey] == curCfg.Spec.Images[templatectrl.DockerRegistryKey] {
		// Not a relevant update for the IRI controller, it can be skipped
		return
	}

	klog.V(4).Infof("ControllerConfig %s update", oldCfg.Name)
	ctrl.enqueueInternalReleaseImage()
}

func (ctrl *Controller) updateMachineConfig(old, _ interface{}) {
	ctrl.processMachineConfigEvent(old, "MachineConfig %s update")
}

func (ctrl *Controller) deleteMachineConfig(obj interface{}) {
	ctrl.processMachineConfigEvent(obj, "MachineConfig %s delete")
}

func (ctrl *Controller) processMachineConfigEvent(obj interface{}, logMsg string) {
	mc := obj.(*mcfgv1.MachineConfig)

	if !strings.HasSuffix(mc.Name, machineConfigNameSuffix) {
		return
	}

	klog.V(4).Infof(logMsg, mc.Name)
	ctrl.enqueueInternalReleaseImage()
}

func (ctrl *Controller) addSecret(obj interface{}, _ bool) {
	secret := obj.(*corev1.Secret)
	if secret.Name != ctrlcommon.InternalReleaseImageTLSSecretName &&
		secret.Name != ctrlcommon.InternalReleaseImageAuthSecretName {
		return
	}
	klog.V(4).Infof("Secret %s added, re-queuing IRI sync", secret.Name)
	ctrl.enqueueInternalReleaseImage()
}

func (ctrl *Controller) updateSecret(_, cur interface{}) {
	secret := cur.(*corev1.Secret)

	if secret.Name != ctrlcommon.InternalReleaseImageTLSSecretName &&
		secret.Name != ctrlcommon.InternalReleaseImageAuthSecretName {
		return
	}

	klog.V(4).Infof("Secret %s updated, re-queuing IRI sync", secret.Name)
	ctrl.enqueueInternalReleaseImage()
}

// addAPIServer re-queues an IRI sync when the cluster APIServer config appears. Only
// the singleton "cluster" instance carries the TLS profile the registry renders from.
func (ctrl *Controller) addAPIServer(obj interface{}) {
	apiServer := obj.(*configv1.APIServer)
	if apiServer.Name != ctrlcommon.APIServerInstanceName {
		return
	}
	klog.V(4).Infof("APIServer %s added, re-queuing IRI sync", apiServer.Name)
	ctrl.enqueueInternalReleaseImage()
}

// updateAPIServer re-queues an IRI sync when the cluster APIServer TLS profile
// changes. Other fields do not affect the rendered registry unit.
func (ctrl *Controller) updateAPIServer(old, cur interface{}) {
	oldAPIServer := old.(*configv1.APIServer)
	newAPIServer := cur.(*configv1.APIServer)
	if newAPIServer.Name != ctrlcommon.APIServerInstanceName {
		return
	}
	if equality.Semantic.DeepEqual(oldAPIServer.Spec.TLSSecurityProfile, newAPIServer.Spec.TLSSecurityProfile) {
		return
	}
	klog.V(4).Infof("APIServer %s TLS profile updated, re-queuing IRI sync", newAPIServer.Name)
	ctrl.enqueueInternalReleaseImage()
}

// deleteAPIServer re-queues an IRI sync when the cluster APIServer config goes away,
// so the registry falls back to the default profile. Without this the rendered
// MachineConfig keeps the deleted profile's values until some unrelated event happens
// to queue a sync.
func (ctrl *Controller) deleteAPIServer(obj interface{}) {
	apiServer, ok := obj.(*configv1.APIServer)
	if !ok {
		tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
		if !ok {
			utilruntime.HandleError(fmt.Errorf("failed to get object from tombstone %#v", obj))
			return
		}
		apiServer, ok = tombstone.Obj.(*configv1.APIServer)
		if !ok {
			utilruntime.HandleError(fmt.Errorf("tombstone contained object that is not an APIServer %#v", obj))
			return
		}
	}

	if apiServer.Name != ctrlcommon.APIServerInstanceName {
		return
	}

	klog.V(4).Infof("APIServer %s deleted, re-queuing IRI sync", apiServer.Name)
	ctrl.enqueueInternalReleaseImage()
}

func (ctrl *Controller) addMachineConfigNode(obj interface{}) {
	mcn := obj.(*mcfgv1.MachineConfigNode)
	klog.V(4).Infof("Adding MachineConfigNode %s", mcn.Name)

	if ctrl.isControlPlaneNode(mcn.Name) {
		ctrl.enqueueInternalReleaseImage()
	}
}

func (ctrl *Controller) updateMachineConfigNode(_, cur interface{}) {
	newMCN := cur.(*mcfgv1.MachineConfigNode)

	if !ctrl.isControlPlaneNode(newMCN.Name) {
		return
	}

	klog.V(4).Infof("MachineConfigNode %s updated", newMCN.Name)
	ctrl.enqueueInternalReleaseImage()
}

func (ctrl *Controller) deleteMachineConfigNode(obj interface{}) {
	mcn, ok := obj.(*mcfgv1.MachineConfigNode)
	if !ok {
		tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
		if !ok {
			utilruntime.HandleError(fmt.Errorf("failed to get object from tombstone %#v", obj))
			return
		}
		mcn, ok = tombstone.Obj.(*mcfgv1.MachineConfigNode)
		if !ok {
			utilruntime.HandleError(fmt.Errorf("tombstone contained object that is not a MachineConfigNode %#v", obj))
			return
		}
	}

	if !ctrl.isControlPlaneNode(mcn.Name) {
		return
	}

	klog.V(4).Infof("MachineConfigNode %s deleted", mcn.Name)
	ctrl.enqueueInternalReleaseImage()
}

func (ctrl *Controller) updateNode(_, cur interface{}) {
	newNode := cur.(*corev1.Node)

	if !ctrl.isControlPlaneNode(newNode.Name) {
		return
	}

	klog.V(4).Infof("Node %s updated", newNode.Name)
	ctrl.enqueueInternalReleaseImage()
}

// isControlPlaneNode checks if a node is a control plane node by checking its labels.
// Returns true if the node has the master or control-plane role label.
func (ctrl *Controller) isControlPlaneNode(nodeName string) bool {
	// Defensive guard: the nodeLister may not be assigned yet if an event
	// handler fires during controller construction. Treat the node as
	// non-control-plane rather than panicking on a nil lister.
	if ctrl.nodeLister == nil {
		// Do not log the node name: node names can contain internal hostnames
		// or other infrastructure identifiers. Log only the lister state.
		klog.Warning("nodeLister not initialized yet; treating node as non-control-plane")
		return false
	}

	node, err := ctrl.nodeLister.Get(nodeName)
	if err != nil {
		klog.V(4).Infof("Failed to get node %s: %v", nodeName, err)
		return false
	}

	// Check for control plane labels
	if _, ok := node.Labels[ctrlcommon.MasterLabel]; ok {
		return true
	}
	if _, ok := node.Labels[controlPlaneLabelKey]; ok {
		return true
	}

	return false
}

// isNodeReady checks if a node is ready by examining its Ready condition.
func (ctrl *Controller) isNodeReady(nodeName string) bool {
	// Defensive guard: the nodeLister may not be assigned yet if an event
	// handler fires during controller construction. Treat the node as not
	// ready rather than panicking on a nil lister.
	if ctrl.nodeLister == nil {
		// Do not log the node name: node names can contain internal hostnames
		// or other infrastructure identifiers. Log only the lister state.
		klog.Warning("nodeLister not initialized yet; treating node as not ready")
		return false
	}

	node, err := ctrl.nodeLister.Get(nodeName)
	if err != nil {
		klog.V(4).Infof("Failed to get node %s: %v", nodeName, err)
		return false
	}

	for _, cond := range node.Status.Conditions {
		if cond.Type == corev1.NodeReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

// getClusterDomain returns the cluster domain from the Infrastructure resource.
func (ctrl *Controller) getClusterDomain() (string, error) {
	infra, err := ctrl.infraLister.Get("cluster")
	if err != nil {
		return "", fmt.Errorf("failed to get Infrastructure: %w", err)
	}

	// Get the internal API server URL from Infrastructure status.
	// This is the api-int URL used by nodes to contact the API server.
	// Format: https://api-int.<cluster-domain>:6443
	apiServerURL := infra.Status.APIServerInternalURL
	if apiServerURL == "" {
		return "", fmt.Errorf("Infrastructure APIServerInternalURL is empty")
	}

	// Parse "https://api-int.<cluster-domain>:6443" to extract <cluster-domain>
	domain := strings.TrimPrefix(apiServerURL, "https://api-int.")
	domain = strings.TrimSuffix(domain, apiServerInternalURLPort)

	return domain, nil
}

// enqueueInternalReleaseImage enqueues the IRI resource for reconciliation.
// IRI is a singleton resource named "cluster".
func (ctrl *Controller) enqueueInternalReleaseImage() {
	ctrl.queue.Add(ctrlcommon.InternalReleaseImageInstanceName)
}

// syncInternalReleaseImage will sync the InternalReleaseImage with the given key.
// This function is not meant to be invoked concurrently with the same key.
// nolint: gocyclo
func (ctrl *Controller) syncInternalReleaseImage(key string) (syncErr error) {
	startTime := time.Now()
	klog.V(4).Infof("Started syncing InternalReleaseImage %q (%v)", key, startTime)
	defer func() {
		klog.V(4).Infof("Finished syncing InternalReleaseImage %q (%v)", key, time.Since(startTime))
	}()

	_, name, err := cache.SplitMetaNamespaceKey(key)
	if err != nil {
		return err
	}

	// Fetch the InternalReleaseImage
	iri, err := ctrl.iriLister.Get(name)
	if errors.IsNotFound(err) {
		klog.V(4).Infof("InternalReleaseImage %v has been deleted", key)
		return nil
	}
	if err != nil {
		return err
	}

	// Deep-copy otherwise we are mutating our cache.
	iri = iri.DeepCopy()

	// Check for Deleted InternalReleaseImage. Re-render MCs with a disabled
	// service so the MCD stops the registry via the normal NDP restart cycle,
	// then remove finalizers to garbage-collect the IRI.
	if !iri.DeletionTimestamp.IsZero() {
		if len(iri.GetFinalizers()) > 0 {
			return ctrl.disableAndRemoveFinalizer(iri)
		}
		return nil
	}

	// Update status condition on function exit based on sync result
	defer func() {
		if statusErr := ctrl.updateInternalReleaseImageStatusWithReleases(iri, syncErr); statusErr != nil {
			if syncErr != nil {
				// Already have a sync error, just log the status update failure
				klog.Warningf("Error updating InternalReleaseImage status: %v", statusErr)
			} else {
				// Sync succeeded but status update failed, propagate the error
				syncErr = fmt.Errorf("failed to update InternalReleaseImage status: %w", statusErr)
			}
		}
	}()

	cconfig, err := ctrl.ccLister.Get(ctrlcommon.ControllerConfigName)
	if err != nil {
		return fmt.Errorf("could not get ControllerConfig: %w", err)
	}

	iriSecret, err := ctrl.secretLister.Secrets(ctrlcommon.MCONamespace).Get(ctrlcommon.InternalReleaseImageTLSSecretName)
	if err != nil {
		return fmt.Errorf("could not get Secret %s: %w", ctrlcommon.InternalReleaseImageTLSSecretName, err)
	}

	iriRegistryCredentialsSecret, err := ctrl.secretLister.Secrets(ctrlcommon.MCONamespace).Get(ctrlcommon.InternalReleaseImageAuthSecretName)
	if err != nil {
		return fmt.Errorf("could not get Secret %s: %w", ctrlcommon.InternalReleaseImageAuthSecretName, err)
	}

	tlsProfile, err := ctrl.getTLSProfile()
	if err != nil {
		return err
	}

	for _, role := range SupportedRoles {
		r := NewRendererByRole(role, iriSecret, iriRegistryCredentialsSecret, cconfig, tlsProfile)

		mc, err := ctrl.mcLister.Get(r.GetMachineConfigName())
		isNotFound := errors.IsNotFound(err)
		if err != nil && !isNotFound {
			return fmt.Errorf("could not get MachineConfig: %w", err)
		}
		if isNotFound {
			mc, err = r.createEmptyMachineConfig()
			if err != nil {
				return fmt.Errorf("could not create MachineConfig: %w", err)
			}
		}

		err = r.RenderAndSetIgnition(mc)
		if err != nil {
			return fmt.Errorf("could not generate IRI configs: %w", err)
		}
		err = ctrl.createOrUpdateMachineConfig(isNotFound, mc)
		if err != nil {
			return fmt.Errorf("could not create/update MachineConfig: %w", err)
		}
	}

	if err := ctrl.addFinalizerToInternalReleaseImage(iri); err != nil {
		return fmt.Errorf("could not add finalizer: %w", err)
	}

	if err := ctrl.mergeIRICredentialsIntoGlobalPullSecret(ctrl.ctx, iriRegistryCredentialsSecret, cconfig); err != nil {
		return fmt.Errorf("could not merge IRI credentials into global pull secret: %w", err)
	}

	// Initialize status if empty
	if err := ctrl.initializeInternalReleaseImageStatus(iri); err != nil {
		return fmt.Errorf("could not initialize status: %w", err)
	}

	return nil
}

// mergeIRICredentialsIntoGlobalPullSecret ensures the global pull secret
// in openshift-config contains IRI registry authentication entries so the
// machine-config-server serves ignition with credentials that let joining
// nodes pull from the IRI registry.
func (ctrl *Controller) mergeIRICredentialsIntoGlobalPullSecret(ctx context.Context, authSecret *corev1.Secret, cconfig *mcfgv1.ControllerConfig) error {
	password, baseDomain, err := ctrlcommon.ExtractIRICredentials(authSecret, cconfig)
	if err != nil {
		return err
	}

	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	globalPullSecret, err := ctrl.kubeClient.CoreV1().Secrets(ctrlcommon.OpenshiftConfigNamespace).Get(reqCtx, ctrlcommon.GlobalPullSecretName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("could not get global pull secret: %w", err)
	}

	pullSecretRaw := globalPullSecret.Data[corev1.DockerConfigJsonKey]
	merged, changed, err := ctrlcommon.MergeIRIRegistryCredentialsIntoPullSecret(pullSecretRaw, password, baseDomain)
	if err != nil {
		return fmt.Errorf("could not merge IRI credentials: %w", err)
	}
	if !changed {
		return nil
	}

	klog.Infof("Updating global pull secret with IRI registry credentials")
	updated := globalPullSecret.DeepCopy()
	updated.Data[corev1.DockerConfigJsonKey] = merged
	_, err = ctrl.kubeClient.CoreV1().Secrets(ctrlcommon.OpenshiftConfigNamespace).Update(reqCtx, updated, metav1.UpdateOptions{})
	return err
}

// initializeInternalReleaseImageStatus initializes the status of an InternalReleaseImage
// if it is empty. It populates the status with release bundle entries from the spec,
// setting the Image field from the current ClusterVersion and adding initial conditions.
func (ctrl *Controller) initializeInternalReleaseImageStatus(iri *mcfgv1.InternalReleaseImage) error {
	// Only initialize if status is empty and spec has releases
	if len(iri.Status.Releases) != 0 || len(iri.Spec.Releases) == 0 {
		return nil
	}

	klog.V(4).Infof("Initializing status for InternalReleaseImage %s", iri.Name)

	// Get the release payload image from ClusterVersion
	clusterVersion, err := osimagestream.GetClusterVersion(ctrl.clusterVersionLister)
	if err != nil {
		return fmt.Errorf("error getting ClusterVersion for InternalReleaseImage status initialization: %w", err)
	}
	releaseImage, err := osimagestream.GetReleasePayloadImage(clusterVersion)
	if err != nil {
		return fmt.Errorf("error getting Release Image from ClusterVersion for InternalReleaseImage status initialization: %w", err)
	}

	// Build status releases from spec releases
	statusReleases := make([]mcfgv1.InternalReleaseImageBundleStatus, 0, len(iri.Spec.Releases))
	for _, specRelease := range iri.Spec.Releases {
		statusRelease := mcfgv1.InternalReleaseImageBundleStatus{
			Name:  specRelease.Name,
			Image: releaseImage,
			Conditions: []metav1.Condition{
				{
					Type:               string(mcfgv1.InternalReleaseImageConditionTypeAvailable),
					Status:             metav1.ConditionTrue,
					LastTransitionTime: metav1.Now(),
					Reason:             "Installed",
					Message:            "Release bundle is available",
				},
			},
		}
		statusReleases = append(statusReleases, statusRelease)
	}

	iri.Status.Releases = statusReleases

	// Update the status subresource
	if err := retry.RetryOnConflict(updateBackoff, func() error {
		_, err := ctrl.client.MachineconfigurationV1().InternalReleaseImages().UpdateStatus(context.TODO(), iri, metav1.UpdateOptions{})
		return err
	}); err != nil {
		return fmt.Errorf("failed to update InternalReleaseImage status: %w", err)
	}

	klog.V(2).Infof("Initialized status for InternalReleaseImage %s with %d releases", iri.Name, len(statusReleases))
	return nil
}

// updateInternalReleaseImageStatusWithReleases updates the InternalReleaseImage status conditions
// and aggregated release status based on the provided error.
// If err is nil, it sets Degraded=False, otherwise Degraded=True.
// This method also aggregates MCN IRI status to centralize all status update logic.
func (ctrl *Controller) updateInternalReleaseImageStatusWithReleases(
	iri *mcfgv1.InternalReleaseImage,
	err error,
) error {
	// Aggregate MCN IRI status before entering retry loop
	aggregatedReleases, iriStatus, degradedNodes, notReadyNodes, aggErr := ctrl.aggregateMCNIRIStatus(iri)
	if aggErr != nil {
		klog.Warningf("Failed to aggregate MCN IRI status: %v", aggErr)
	}

	return retry.RetryOnConflict(updateBackoff, func() error {
		// Get the latest version of the IRI directly from the API server to avoid conflicts
		latestIRI, getErr := ctrl.client.MachineconfigurationV1().InternalReleaseImages().Get(context.TODO(), iri.Name, metav1.GetOptions{})
		if getErr != nil {
			return getErr
		}
		newIRI := latestIRI.DeepCopy()

		// Prepare the condition based on error state or IRI status
		var condition metav1.Condition
		if err != nil {
			// Set Degraded=True when there's a sync error
			condition = metav1.Condition{
				Type:               string(mcfgv1.InternalReleaseImageStatusConditionTypeDegraded),
				Status:             metav1.ConditionTrue,
				Reason:             "SyncError",
				Message:            fmt.Sprintf("Error syncing InternalReleaseImage: %v", err),
				ObservedGeneration: newIRI.Generation,
			}
		} else {
			// Use IRIStatus from aggregation to determine condition
			switch iriStatus {
			case IRIStatusAllReleasesAvailable:
				condition = metav1.Condition{
					Type:               string(mcfgv1.InternalReleaseImageStatusConditionTypeDegraded),
					Status:             metav1.ConditionFalse,
					Reason:             IRIStatusAllReleasesAvailable,
					Message:            "All the release images are available",
					ObservedGeneration: newIRI.Generation,
				}
			case IRIStatusAPIIntNotAvailable:
				// Extract the api-int URL from the release image for the error message
				apiIntURL := "api-int"
				if len(aggregatedReleases) > 0 && aggregatedReleases[0].Image != "" {
					// Extract just the host:port from the full pullspec
					// Image format: "api-int.<domain>:22625/openshift/release-images@sha256:..."
					parts := strings.SplitN(aggregatedReleases[0].Image, "/", 2)
					if len(parts) > 0 {
						apiIntURL = parts[0]
					}
				}
				condition = metav1.Condition{
					Type:               string(mcfgv1.InternalReleaseImageStatusConditionTypeDegraded),
					Status:             metav1.ConditionTrue,
					Reason:             IRIStatusAPIIntNotAvailable,
					Message:            fmt.Sprintf("Unable to reach any registry via %s", apiIntURL),
					ObservedGeneration: newIRI.Generation,
				}
			case IRIStatusSomeNodesNotAvailable:
				condition = metav1.Condition{
					Type:               string(mcfgv1.InternalReleaseImageStatusConditionTypeDegraded),
					Status:             metav1.ConditionTrue,
					Reason:             IRIStatusSomeNodesNotAvailable,
					Message:            fmt.Sprintf("The following nodes are not ready: [%s]. See the related Node resource status for more details.", strings.Join(notReadyNodes, ", ")),
					ObservedGeneration: newIRI.Generation,
				}
			case IRIStatusSomeRegistriesUnavailable:
				condition = metav1.Condition{
					Type:               string(mcfgv1.InternalReleaseImageStatusConditionTypeDegraded),
					Status:             metav1.ConditionTrue,
					Reason:             IRIStatusSomeRegistriesUnavailable,
					Message:            fmt.Sprintf("The following nodes are degraded: [%s]. See the related MachineConfigNode resource status for more details.", strings.Join(degradedNodes, ", ")),
					ObservedGeneration: newIRI.Generation,
				}
			default:
				condition = metav1.Condition{
					Type:               string(mcfgv1.InternalReleaseImageStatusConditionTypeDegraded),
					Status:             metav1.ConditionFalse,
					Reason:             IRIStatusAllReleasesAvailable,
					Message:            "All the release images are available",
					ObservedGeneration: newIRI.Generation,
				}
			}
		}

		// Update the condition and check if it actually changed
		conditionChanged := meta.SetStatusCondition(&newIRI.Status.Conditions, condition)

		// Check if releases changed
		releasesChanged := aggregatedReleases != nil && !equality.Semantic.DeepEqual(newIRI.Status.Releases, aggregatedReleases)

		// Only update if something changed
		if !conditionChanged && !releasesChanged {
			return nil
		}

		// Update the releases with aggregated data
		if aggregatedReleases != nil {
			newIRI.Status.Releases = aggregatedReleases
		}

		// Update the status subresource only if something changed
		_, updateErr := ctrl.client.MachineconfigurationV1().InternalReleaseImages().UpdateStatus(context.TODO(), newIRI, metav1.UpdateOptions{})
		return updateErr
	})
}

func (ctrl *Controller) createOrUpdateMachineConfig(isNotFound bool, mc *mcfgv1.MachineConfig) error {
	return retry.RetryOnConflict(updateBackoff, func() error {
		var err error
		if isNotFound {
			_, err = ctrl.client.MachineconfigurationV1().MachineConfigs().Create(context.TODO(), mc, metav1.CreateOptions{})
		} else {
			_, err = ctrl.client.MachineconfigurationV1().MachineConfigs().Update(context.TODO(), mc, metav1.UpdateOptions{})
		}
		return err
	})
}

func (ctrl *Controller) addFinalizerToInternalReleaseImage(iri *mcfgv1.InternalReleaseImage) error {
	if ctrlcommon.InSlice(iriFinalizerName, iri.Finalizers) {
		return nil
	}

	iri.Finalizers = append(iri.Finalizers, iriFinalizerName)
	_, err := ctrl.client.MachineconfigurationV1().InternalReleaseImages().Update(context.TODO(), iri, metav1.UpdateOptions{})
	return err
}

// getTLSProfile fetches the cluster APIServer TLS security profile, or nil if the
// APIServer object does not exist or does not set one. Interpreting nil is left to
// the renderer.
//
// IRI is a new Tech Preview component with no prior TLS behavior, so we always
// honor the cluster TLS profile regardless of APIServer.Spec.TLSAdherence.
// The tlsAdherence field exists to provide a migration path for existing components
// that historically ignored the cluster profile; that concern does not apply here.
func (ctrl *Controller) getTLSProfile() (*configv1.TLSSecurityProfile, error) {
	apiServer, err := ctrl.apiServerLister.Get(ctrlcommon.APIServerInstanceName)
	if err != nil && !errors.IsNotFound(err) {
		return nil, fmt.Errorf("could not get APIServer: %w", err)
	}
	if apiServer != nil {
		return apiServer.Spec.TLSSecurityProfile, nil
	}
	return nil, nil
}

// disableAndRemoveFinalizer re-renders the master IRI MachineConfig with a
// disabled service (no-op ExecStart=/bin/true), then removes the finalizer so
// the IRI can be garbage-collected. Only the master role is updated because the
// iri-registry service runs exclusively on control-plane nodes. The MCD picks
// up the updated MC through its normal sync cycle: NDP fires DaemonReload+Restart,
// which stops the old podman container and starts the no-op service.
func (ctrl *Controller) disableAndRemoveFinalizer(iri *mcfgv1.InternalReleaseImage) error {
	r := NewSimpleRenderer("master")

	mc, err := ctrl.mcLister.Get(r.GetMachineConfigName())
	if err != nil {
		return fmt.Errorf("could not get MachineConfig %s: %w", r.GetMachineConfigName(), err)
	}

	mc = mc.DeepCopy()
	if err := r.RenderDisabledRegistryService(mc); err != nil {
		return fmt.Errorf("could not render disabled registry service for %s: %w", r.GetMachineConfigName(), err)
	}

	if err := ctrl.createOrUpdateMachineConfig(false, mc); err != nil {
		return fmt.Errorf("could not update MachineConfig %s: %w", r.GetMachineConfigName(), err)
	}

	iri.Finalizers = []string{}
	_, err = ctrl.client.MachineconfigurationV1().InternalReleaseImages().Update(context.TODO(), iri, metav1.UpdateOptions{})
	return err
}
