package globalpullsecret

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	configv1alpha1 "github.com/openshift/api/config/v1alpha1"
	"github.com/openshift/api/features"
	configclientset "github.com/openshift/client-go/config/clientset/versioned"
	configinformersv1alpha1 "github.com/openshift/client-go/config/informers/externalversions/config/v1alpha1"
	configlistersv1alpha1 "github.com/openshift/client-go/config/listers/config/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	applyconfigcorev1 "k8s.io/client-go/applyconfigurations/core/v1"
	coreinformers "k8s.io/client-go/informers/core/v1"
	clientset "k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"

	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
)

const (
	maxRetries     = 15
	syncKey        = "global-pull-secret"
	controllerName = "machineconfigcontroller-global-pull-credential-controller"
	fieldManager   = "global-pull-credential-controller"

	managedByLabel = "machineconfiguration.openshift.io/managed-by"
	managedByValue = "global-pull-credential-controller"

	appliedCondition         = "Applied"
	mergedReason             = "Merged"
	baselinePrecedenceReason = "BaselinePrecedence"
	duplicateHostnameReason  = "DuplicateHostname"
	reconcileErrorReason     = "ReconcileError"
)

// Controller merges GlobalPullCredential resources into the controller-owned
// openshift-config/pull-secret-merged Secret. The baseline pull-secret is
// never modified.
type Controller struct {
	kubeClient         clientset.Interface
	configClient       configclientset.Interface
	featureGateHandler ctrlcommon.FeatureGatesHandler

	secretLister       corelisters.SecretNamespaceLister
	secretListerSynced cache.InformerSynced

	credentialLister       configlistersv1alpha1.GlobalPullCredentialLister
	credentialListerSynced cache.InformerSynced

	queue workqueue.TypedRateLimitingInterface[string]
}

// New creates a global pull secret controller. secretInformer must be scoped
// to the openshift-config namespace.
func New(
	secretInformer coreinformers.SecretInformer,
	credentialInformer configinformersv1alpha1.GlobalPullCredentialInformer,
	kubeClient clientset.Interface,
	configClient configclientset.Interface,
	featureGateHandler ctrlcommon.FeatureGatesHandler,
) *Controller {
	ctrl := &Controller{
		kubeClient:         kubeClient,
		configClient:       configClient,
		featureGateHandler: featureGateHandler,
		queue: workqueue.NewTypedRateLimitingQueueWithConfig(
			workqueue.DefaultTypedControllerRateLimiter[string](),
			workqueue.TypedRateLimitingQueueConfig[string]{Name: controllerName},
		),
	}

	secretInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    ctrl.addSecret,
		UpdateFunc: ctrl.updateSecret,
		DeleteFunc: ctrl.deleteSecret,
	})
	ctrl.secretLister = secretInformer.Lister().Secrets(ctrlcommon.OpenshiftConfigNamespace)
	ctrl.secretListerSynced = secretInformer.Informer().HasSynced

	credentialInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    ctrl.addCredential,
		UpdateFunc: ctrl.updateCredential,
		DeleteFunc: ctrl.deleteCredential,
	})
	ctrl.credentialLister = credentialInformer.Lister()
	ctrl.credentialListerSynced = credentialInformer.Informer().HasSynced

	return ctrl
}

// Run starts the controller workers. It returns immediately when the feature
// gate is disabled.
func (ctrl *Controller) Run(ctx context.Context, workers int) {
	defer utilruntime.HandleCrash()
	defer ctrl.queue.ShutDown()

	if !ctrl.featureGateHandler.Enabled(features.FeatureGateMultiSecretGlobalPullConfig) {
		klog.Infof("%s: feature gate %s disabled, not starting", controllerName, features.FeatureGateMultiSecretGlobalPullConfig)
		return
	}

	if !cache.WaitForCacheSync(ctx.Done(), ctrl.secretListerSynced, ctrl.credentialListerSynced) {
		return
	}

	klog.Infof("Starting %s", controllerName)
	defer klog.Infof("Shutting down %s", controllerName)

	for i := 0; i < workers; i++ {
		go wait.Until(func() { ctrl.worker(ctx) }, time.Second, ctx.Done())
	}

	<-ctx.Done()
}

func (ctrl *Controller) addSecret(obj interface{}) {
	ctrl.enqueueIfSecretChanged(obj.(*corev1.Secret).Name)
}

func (ctrl *Controller) updateSecret(_, cur interface{}) {
	ctrl.enqueueIfSecretChanged(cur.(*corev1.Secret).Name)
}

func (ctrl *Controller) deleteSecret(obj interface{}) {
	secret, ok := obj.(*corev1.Secret)
	if !ok {
		tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
		if !ok {
			utilruntime.HandleError(fmt.Errorf("couldn't get object from tombstone %#v", obj))
			return
		}
		secret, ok = tombstone.Obj.(*corev1.Secret)
		if !ok {
			utilruntime.HandleError(fmt.Errorf("tombstone contained object that is not a Secret %#v", obj))
			return
		}
	}
	ctrl.enqueueIfSecretChanged(secret.Name)
}

func (ctrl *Controller) enqueueIfSecretChanged(secretName string) {
	if secretName == ctrlcommon.GlobalPullSecretName || secretName == ctrlcommon.GlobalPullSecretMergedName {
		ctrl.queue.Add(syncKey)
	}
}

func (ctrl *Controller) addCredential(interface{}) {
	ctrl.queue.Add(syncKey)
}

func (ctrl *Controller) updateCredential(oldObj, newObj interface{}) {
	oldCredential, oldOK := oldObj.(*configv1alpha1.GlobalPullCredential)
	newCredential, newOK := newObj.(*configv1alpha1.GlobalPullCredential)
	if oldOK && newOK && oldCredential.GetGeneration() == newCredential.GetGeneration() {
		return
	}
	ctrl.queue.Add(syncKey)
}

func (ctrl *Controller) deleteCredential(interface{}) {
	ctrl.queue.Add(syncKey)
}

func (ctrl *Controller) worker(ctx context.Context) {
	for ctrl.processNextWorkItem(ctx) {
	}
}

func (ctrl *Controller) processNextWorkItem(ctx context.Context) bool {
	key, quit := ctrl.queue.Get()
	if quit {
		return false
	}
	defer ctrl.queue.Done(key)

	ctrl.handleErr(ctrl.sync(ctx), key)
	return true
}

func (ctrl *Controller) handleErr(err error, key string) {
	if err == nil {
		ctrl.queue.Forget(key)
		return
	}
	if ctrl.queue.NumRequeues(key) < maxRetries {
		klog.V(2).Infof("Error syncing %s: %v", key, err)
		ctrl.queue.AddRateLimited(key)
		return
	}
	utilruntime.HandleError(err)
	klog.V(2).Infof("Dropping %s out of the queue: %v", key, err)
	ctrl.queue.Forget(key)
	ctrl.queue.AddAfter(key, 1*time.Minute)
}

func (ctrl *Controller) sync(ctx context.Context) error {
	startTime := time.Now()
	klog.V(4).Infof("Started syncing %s", controllerName)
	defer func() {
		klog.V(4).Infof("Finished syncing %s (%v)", controllerName, time.Since(startTime))
	}()

	pullSecret, err := ctrl.secretLister.Get(ctrlcommon.GlobalPullSecretName)
	if apierrors.IsNotFound(err) {
		klog.Warningf("%s/%s not found, skipping", ctrlcommon.OpenshiftConfigNamespace, ctrlcommon.GlobalPullSecretName)
		return nil
	}
	if err != nil {
		return fmt.Errorf("getting pull-secret: %w", err)
	}

	credentials, err := ctrl.credentialLister.List(labels.Everything())
	if err != nil {
		return fmt.Errorf("listing GlobalPullCredentials: %w", err)
	}

	entries, err := credentialEntries(credentials)
	if err != nil {
		statusErr := ctrl.setApplied(ctx, credentials, errorStatuses(credentials, err.Error()))
		return errors.Join(err, statusErr)
	}

	result, err := MergeCredentials(pullSecret.Data[corev1.DockerConfigJsonKey], entries)
	if err != nil {
		mergeErr := fmt.Errorf("merging global pull credentials: %w", err)
		statusErr := ctrl.setApplied(ctx, credentials, errorStatuses(credentials, mergeErr.Error()))
		return errors.Join(mergeErr, statusErr)
	}

	if err := ctrl.applyMergedSecret(ctx, result.MergedJSON); err != nil {
		statusErr := ctrl.setApplied(ctx, credentials, errorStatuses(credentials, err.Error()))
		return errors.Join(err, statusErr)
	}

	return ctrl.setApplied(ctx, credentials, result.Statuses)
}

// credentialEntries converts the listed credentials into merge inputs. The
// CRD schema guarantees the spec fields are present and the decoded username
// is colon-free; the colon check is retained as a defensive guard.
func credentialEntries(credentials []*configv1alpha1.GlobalPullCredential) ([]CredentialEntry, error) {
	entries := make([]CredentialEntry, 0, len(credentials))
	for _, credential := range credentials {
		username := string(credential.Spec.Auth.Username)
		if strings.Contains(username, ":") {
			return entries, fmt.Errorf("invalid username for GlobalPullCredential %q: username must not contain a colon", credential.Name)
		}
		entries = append(entries, CredentialEntry{
			Name:     credential.Name,
			Hostname: credential.Spec.Hostname,
			Username: username,
			Password: string(credential.Spec.Auth.Password),
		})
	}
	return entries, nil
}

func (ctrl *Controller) applyMergedSecret(ctx context.Context, mergedJSON []byte) error {
	required := applyconfigcorev1.
		Secret(ctrlcommon.GlobalPullSecretMergedName, ctrlcommon.OpenshiftConfigNamespace).
		WithLabels(map[string]string{managedByLabel: managedByValue}).
		WithType(corev1.SecretTypeDockerConfigJson).
		WithData(map[string][]byte{corev1.DockerConfigJsonKey: mergedJSON})

	if _, err := ctrl.kubeClient.CoreV1().Secrets(ctrlcommon.OpenshiftConfigNamespace).Apply(ctx, required, metav1.ApplyOptions{FieldManager: fieldManager, Force: true}); err != nil {
		return fmt.Errorf("applying %s: %w", ctrlcommon.GlobalPullSecretMergedName, err)
	}
	return nil
}

func errorStatuses(credentials []*configv1alpha1.GlobalPullCredential, message string) map[string]credentialStatus {
	statuses := make(map[string]credentialStatus, len(credentials))
	for _, credential := range credentials {
		statuses[credential.Name] = credentialStatus{
			Reason:  reconcileErrorReason,
			Message: message,
		}
	}
	return statuses
}

func (ctrl *Controller) setApplied(
	ctx context.Context,
	credentials []*configv1alpha1.GlobalPullCredential,
	statuses map[string]credentialStatus,
) error {
	var errs []error
	for _, credential := range credentials {
		status, ok := statuses[credential.Name]
		if !ok {
			errs = append(errs, fmt.Errorf("missing reconcile status for GlobalPullCredential %q", credential.Name))
			continue
		}
		condition := metav1.Condition{
			Type:               appliedCondition,
			Status:             metav1.ConditionFalse,
			Reason:             status.Reason,
			Message:            status.Message,
			ObservedGeneration: credential.Generation,
		}
		if status.Applied {
			condition.Status = metav1.ConditionTrue
		}
		if err := ctrl.updateCredentialStatus(ctx, credential, condition); err != nil {
			errs = append(errs, fmt.Errorf("updating status for GlobalPullCredential %q: %w", credential.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (ctrl *Controller) updateCredentialStatus(ctx context.Context, credential *configv1alpha1.GlobalPullCredential, condition metav1.Condition) error {
	updated := credential.DeepCopy()
	if updated.Status.Conditions == nil {
		updated.Status.Conditions = make([]metav1.Condition, 0, 1)
	}
	if !meta.SetStatusCondition(&updated.Status.Conditions, condition) {
		return nil
	}

	if _, err := ctrl.configClient.ConfigV1alpha1().GlobalPullCredentials().UpdateStatus(ctx, updated, metav1.UpdateOptions{FieldManager: fieldManager}); err != nil {
		return fmt.Errorf("updating status for GlobalPullCredential %q: %w", credential.Name, err)
	}
	return nil
}
