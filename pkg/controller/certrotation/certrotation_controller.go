package certrotationcontroller

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/url"
	"time"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	coreinformersv1 "k8s.io/client-go/informers/core/v1"
	"k8s.io/client-go/kubernetes"
	corelisterv1 "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/retry"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	"k8s.io/utils/clock"

	configv1 "github.com/openshift/api/config/v1"
	"github.com/openshift/api/features"
	configclientset "github.com/openshift/client-go/config/clientset/versioned"
	configinformersexternal "github.com/openshift/client-go/config/informers/externalversions"
	machineclientset "github.com/openshift/client-go/machine/clientset/versioned"
	mcfgclientset "github.com/openshift/client-go/machineconfiguration/clientset/versioned"

	"github.com/openshift/library-go/pkg/controller/factory"
	"github.com/openshift/library-go/pkg/crypto"
	"github.com/openshift/library-go/pkg/operator/certrotation"
	"github.com/openshift/library-go/pkg/operator/events"
	"github.com/openshift/library-go/pkg/pki"

	aroclientset "github.com/Azure/ARO-RP/pkg/operator/clientset/versioned"

	configinformers "github.com/openshift/client-go/config/informers/externalversions/config/v1"
	configlisterv1 "github.com/openshift/client-go/config/listers/config/v1"

	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
)

const (
	componentName    = "machineconfigcontroller-certrotationcontroller"
	oneYear          = 365 * 24 * time.Hour
	mcsCAExpiry      = 10 * oneYear
	mcsCARefresh     = 8 * oneYear
	mcsTLSKeyExpiry  = mcsCAExpiry
	mcsTLSKeyRefresh = mcsCARefresh
	iriTLSKeyExpiry  = mcsCAExpiry
	workQueueKey     = "key"

	// iriCertificateName is the well-known PKI registry name of the IRI serving
	// certificate (internal-release-image-tls). It is matched exactly against
	// namedCertificates entries in the cluster PKI resource.
	iriCertificateName = "openshift.io/machine-config.internal-release-image-server"

	// defaultMachineManagementCheckInterval is how often Run() re-checks for Machine API or Cluster
	// API MachineSets when none existed at startup. MachineSets can be created after this controller
	// starts, e.g. cluster-bootstrap creates the CAPI MachineSets only once the CAPI CRDs exist.
	defaultMachineManagementCheckInterval = 5 * time.Minute
	// defaultMachineManagementListTimeout bounds each list call made while checking for MachineSets,
	// so that one stalled list neither blocks Run() nor starves the other lists of the same check.
	defaultMachineManagementListTimeout = 30 * time.Second
)

// capiMirroredUserDataSecrets are the user-data secrets that cluster-capi-operator copies, under the
// same name, from the Machine API namespace into the Cluster API namespace, overwriting the copy
// whenever it differs from its source.
var capiMirroredUserDataSecrets = sets.New("worker-user-data")

type CertRotationController struct {
	kubeClient    kubernetes.Interface
	configClient  configclientset.Interface
	mcfgClient    mcfgclientset.Interface
	aroClient     aroclientset.Interface
	machineClient machineclientset.Interface
	dynamicClient dynamic.Interface

	mcoConfigMapInfomer coreinformersv1.ConfigMapInformer
	maoSecretInformer   coreinformersv1.SecretInformer
	capiSecretInformer  coreinformersv1.SecretInformer
	infraInformer       configinformers.InfrastructureInformer

	mcoSecretLister  corelisterv1.SecretLister
	maoSecretLister  corelisterv1.SecretLister
	capiSecretLister corelisterv1.SecretLister
	infraLister      configlisterv1.InfrastructureLister

	hostnamesRotation *DynamicServingRotation
	hostnamesQueue    workqueue.TypedRateLimitingInterface[string]

	// pkiConfigProvider is non-nil only when ConfigurablePKI is enabled; it
	// supplies the cluster PKI configuration that drives key generation for
	// internally-generated certificates, including the IRI serving certificate.
	pkiConfigProvider pki.ConfigProvider

	certRotators []factory.Controller

	// mcsCertRotator rotates the MCS CA and TLS certificate. It is only added to certRotators
	// once the cluster has Machine API or Cluster API MachineSets.
	mcsCertRotator      factory.Controller
	mcsCertRotatorAdded bool
	// machineManagementCheckInterval is the polling interval used while waiting for MachineSets.
	machineManagementCheckInterval time.Duration
	// machineManagementListTimeout is the deadline of each list call made while checking for MachineSets.
	machineManagementListTimeout time.Duration

	recorder events.Recorder

	cachesToSync []cache.InformerSynced

	featureGatesHandler ctrlcommon.FeatureGatesHandler
}

// New returns a new cert rotation controller.
func New(
	kubeClient kubernetes.Interface,
	configClient configclientset.Interface,
	machineClient machineclientset.Interface,
	dynamicClient dynamic.Interface,
	aroClient aroclientset.Interface,
	maoSecretInformer coreinformersv1.SecretInformer,
	capiSecretInformer coreinformersv1.SecretInformer,
	mcoSecretInformer coreinformersv1.SecretInformer,
	mcoConfigMapInfomer coreinformersv1.ConfigMapInformer,
	infraInformer configinformers.InfrastructureInformer,
	configInformerFactory configinformersexternal.SharedInformerFactory,
	featureGatesHandler ctrlcommon.FeatureGatesHandler,
	mcfgClient mcfgclientset.Interface,
) (*CertRotationController, error) {

	recorder := events.NewLoggingEventRecorder(componentName, clock.RealClock{})

	cachesToSync := []cache.InformerSynced{
		maoSecretInformer.Informer().HasSynced,
		capiSecretInformer.Informer().HasSynced,
		mcoSecretInformer.Informer().HasSynced,
		mcoConfigMapInfomer.Informer().HasSynced,
		infraInformer.Informer().HasSynced,
	}

	var pkiConfigProvider pki.ConfigProvider
	if configInformerFactory != nil && featureGatesHandler != nil && featureGatesHandler.Enabled(features.FeatureGateConfigurablePKI) {
		pkiConfigProvider = pki.NewClusterConfigProvider(configInformerFactory.Config().V1alpha1().PKIs().Lister())
		cachesToSync = append(cachesToSync, configInformerFactory.Config().V1alpha1().PKIs().Informer().HasSynced)
	}

	c := &CertRotationController{
		kubeClient:          kubeClient,
		configClient:        configClient,
		mcfgClient:          mcfgClient,
		aroClient:           aroClient,
		machineClient:       machineClient,
		dynamicClient:       dynamicClient,
		recorder:            recorder,
		maoSecretInformer:   maoSecretInformer,
		capiSecretInformer:  capiSecretInformer,
		mcoConfigMapInfomer: mcoConfigMapInfomer,
		mcoSecretLister:     mcoSecretInformer.Lister(),
		maoSecretLister:     maoSecretInformer.Lister(),
		capiSecretLister:    capiSecretInformer.Lister(),
		cachesToSync:        cachesToSync,

		hostnamesRotation: &DynamicServingRotation{hostnamesChanged: make(chan struct{}, 10)},
		pkiConfigProvider: pkiConfigProvider,
		hostnamesQueue: workqueue.NewTypedRateLimitingQueueWithConfig(
			workqueue.DefaultTypedControllerRateLimiter[string](),
			workqueue.TypedRateLimitingQueueConfig[string]{Name: "Hostnames"}),
		infraInformer:       infraInformer,
		infraLister:         infraInformer.Lister(),
		featureGatesHandler: featureGatesHandler,

		machineManagementCheckInterval: defaultMachineManagementCheckInterval,
		machineManagementListTimeout:   defaultMachineManagementListTimeout,
	}

	// The cert controller will begin creating "machine-config-server-ca" configmap & secret in the MCO namespace.
	// The *-user-data secrets in the Machine API namespace, and the Cluster API user-data secrets, will be
	// updated based on these configmap/secrets.
	// For the *-user-data-managed secrets, the operator will begin to use "machine-config-server-ca" configmap
	// instead of root-CA bundle configmap

	machineConfigServerCertRotator := certrotation.NewCertRotationController(
		"MachineConfigServerCertRotator",
		certrotation.RotatedSigningCASecret{
			Namespace: ctrlcommon.MCONamespace,
			Name:      ctrlcommon.MachineConfigServerCAName,
			AdditionalAnnotations: certrotation.AdditionalAnnotations{
				JiraComponent: "Machine Config Operator",
				Description:   "CA used to sign the MachineConfigServer TLS certificate",
			},
			Validity:          mcsCAExpiry,
			Refresh:           mcsCARefresh,
			CertificateName:   "openshift.io/machine-config.ca",
			PKIConfigProvider: pkiConfigProvider,
			Informer:          mcoSecretInformer,
			Lister:            c.mcoSecretLister,
			Client:            kubeClient.CoreV1(),
			EventRecorder:     recorder,
		},
		certrotation.CABundleConfigMap{
			Namespace: ctrlcommon.MCONamespace,
			Name:      ctrlcommon.MachineConfigServerCAName,
			AdditionalAnnotations: certrotation.AdditionalAnnotations{
				JiraComponent: "Machine Config Operator",
				Description:   "CA bundle that stores all valid CAs for the MachineConfigServer TLS certificate",
			},
			Informer:      mcoConfigMapInfomer,
			Lister:        mcoConfigMapInfomer.Lister(),
			Client:        kubeClient.CoreV1(),
			EventRecorder: recorder,
		},
		certrotation.RotatedSelfSignedCertKeySecret{
			Namespace: ctrlcommon.MCONamespace,
			Name:      ctrlcommon.MachineConfigServerTLSSecretName,
			AdditionalAnnotations: certrotation.AdditionalAnnotations{
				JiraComponent: "Machine Config Operator",
				Description:   "Secret containing the MachineConfigServer TLS certificate and key",
			},
			Validity: mcsTLSKeyExpiry,
			Refresh:  mcsTLSKeyRefresh,
			CertCreator: &certrotation.ServingRotation{
				Hostnames:        c.hostnamesRotation.GetHostnames,
				HostnamesChanged: c.hostnamesRotation.hostnamesChanged,
			},
			CertificateName:   "openshift.io/machine-config.server",
			PKIConfigProvider: pkiConfigProvider,
			Informer:          mcoSecretInformer,
			Lister:            c.mcoSecretLister,
			Client:            kubeClient.CoreV1(),
			EventRecorder:     recorder,
		},
		recorder,
		NewCertRotationStatusReporter(),
	)

	// Skip rotating this cert if the cluster does not use MachineSets: Run() only adds the rotator
	// once it finds Machine API or Cluster API MachineSets.
	c.mcsCertRotator = machineConfigServerCertRotator

	return c, nil
}

// probeMachineManagement checks once whether machines in this cluster are provisioned by Machine API
// or Cluster API MachineSets, whose user-data secrets this controller keeps up to date. Each list
// call gets its own machineManagementListTimeout, derived from ctx, and the check stops at the first
// list that finds a resource.
func (c *CertRotationController) probeMachineManagement(ctx context.Context) bool {
	return hasFunctionalMachineAPI(ctx, c.machineClient, c.machineManagementListTimeout) ||
		hasFunctionalClusterAPI(ctx, c.dynamicClient, c.machineManagementListTimeout)
}

// waitForMachineManagement checks for Machine API or Cluster API MachineSets immediately and then
// every machineManagementCheckInterval until it finds some. It returns false if ctx is cancelled first.
func (c *CertRotationController) waitForMachineManagement(ctx context.Context) bool {
	firstCheck := true
	err := wait.PollUntilContextCancel(ctx, c.machineManagementCheckInterval, true, func(ctx context.Context) (bool, error) {
		found := c.probeMachineManagement(ctx)
		if !found && firstCheck {
			klog.Infof("MCS CA/TLS cert rotator not added: no Machine API or Cluster API MachineSets found, checking again every %s", c.machineManagementCheckInterval)
		}
		firstCheck = false
		return found, nil
	})
	if err != nil {
		klog.Infof("Stopped waiting for MachineSets: %v", err)
		return false
	}
	return true
}

// addMCSCertRotator registers the MCS CA/TLS cert rotator so that Run() starts it.
func (c *CertRotationController) addMCSCertRotator() {
	c.certRotators = append(c.certRotators, c.mcsCertRotator)
	c.mcsCertRotatorAdded = true
}

func (c *CertRotationController) WaitForReady(stopCh <-chan struct{}) {
	klog.Infof("Waiting for %s", componentName)
	defer klog.Infof("Finished waiting for %s", componentName)

	if !cache.WaitForCacheSync(stopCh, c.cachesToSync...) {
		utilruntime.HandleError(fmt.Errorf("caches did not sync"))
		return
	}

}

func (c *CertRotationController) Run(ctx context.Context, workers int) {
	defer utilruntime.HandleCrash()
	klog.Infof("Starting %s", componentName)
	defer klog.Infof("Shutting down %s", componentName)
	c.WaitForReady(ctx.Done())
	// WaitForReady also returns when ctx is cancelled before the caches sync
	if ctx.Err() != nil {
		return
	}

	// Only rotate the MCS certs if the cluster uses MachineSets. They may be created after this
	// controller starts (e.g. during installation), so wait for them instead of shutting down.
	if !c.mcsCertRotatorAdded {
		if !c.waitForMachineManagement(ctx) {
			return
		}
		klog.Infof("Adding MCS CA/TLS cert rotator")
		c.addMCSCertRotator()
	}

	if err := c.PreFlightChecks(); err != nil {
		utilruntime.HandleError(err)
	}

	if err := c.StartInformers(); err != nil {
		utilruntime.HandleError(err)
	}

	if err := c.syncHostnames(); err != nil {
		utilruntime.HandleError(err)
	}

	go wait.Until(c.runHostnames, time.Second, ctx.Done())

	for _, certRotator := range c.certRotators {
		go certRotator.Run(ctx, workers)
	}

	<-ctx.Done()
}

func getServerIPsFromInfra(cfg *configv1.Infrastructure) []string {
	if cfg.Status.PlatformStatus == nil {
		return []string{}
	}
	switch cfg.Status.PlatformStatus.Type {
	case configv1.BareMetalPlatformType:
		if cfg.Status.PlatformStatus.BareMetal == nil {
			return []string{}
		}
		return cfg.Status.PlatformStatus.BareMetal.APIServerInternalIPs
	case configv1.OvirtPlatformType:
		if cfg.Status.PlatformStatus.Ovirt == nil {
			return []string{}
		}
		return cfg.Status.PlatformStatus.Ovirt.APIServerInternalIPs
	case configv1.OpenStackPlatformType:
		if cfg.Status.PlatformStatus.OpenStack == nil {
			return []string{}
		}

		return cfg.Status.PlatformStatus.OpenStack.APIServerInternalIPs
	case configv1.VSpherePlatformType:
		if cfg.Status.PlatformStatus.VSphere == nil {
			return []string{}
		}
		if cfg.Status.PlatformStatus.VSphere.APIServerInternalIPs != nil {
			return cfg.Status.PlatformStatus.VSphere.APIServerInternalIPs
		}
		return cfg.Status.PlatformStatus.VSphere.APIServerInternalIPs
	case configv1.NutanixPlatformType:
		if cfg.Status.PlatformStatus.Nutanix == nil {
			return []string{}
		}
		return cfg.Status.PlatformStatus.Nutanix.APIServerInternalIPs
	default:
		return []string{}
	}
}

func (c *CertRotationController) StartInformers() error {

	if _, err := c.mcoConfigMapInfomer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.addConfigMap,
		UpdateFunc: c.updateConfigMap,
	}); err != nil {
		return fmt.Errorf("unable to attach configmap handler: %w", err)
	}
	if _, err := c.maoSecretInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.addSecret,
		UpdateFunc: c.updateSecret,
	}); err != nil {
		return fmt.Errorf("unable to attach secret handler: %w", err)
	}
	if _, err := c.capiSecretInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.addSecret,
		UpdateFunc: c.updateSecret,
	}); err != nil {
		return fmt.Errorf("unable to attach Cluster API secret handler: %w", err)
	}
	if _, err := c.infraInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(_ any) { c.hostnamesQueue.Add(workQueueKey) },
		UpdateFunc: func(_, _ any) { c.hostnamesQueue.Add(workQueueKey) },
		DeleteFunc: func(_ any) { c.hostnamesQueue.Add(workQueueKey) },
	}); err != nil {
		return fmt.Errorf("unable to attach infra handler: %w", err)
	}
	return nil
}

func (c *CertRotationController) PreFlightChecks() error {

	// Ensure machine-config-server-tls secret is of the kubernetes.io/tls type. The cert-rotation-controller expects this type
	// On a cluster where the MCS CA/cert is not managed, the secret will be of the opaque type, and we'll have to do this one
	// time change.

	// Retrieve the machine-config-server-tls secret
	mcsTLSSecret, err := c.kubeClient.CoreV1().Secrets(ctrlcommon.MCONamespace).Get(context.Background(), ctrlcommon.MachineConfigServerTLSSecretName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("cannot get MCS TLS secret: %w", err)
	}

	// Check if the secret type needs to be updated to kubernetes.io/tls
	if mcsTLSSecret.Type != corev1.SecretTypeTLS {
		klog.Infof("Migration to %s for %s required", corev1.SecretTypeTLS, ctrlcommon.MachineConfigServerTLSSecretName)

		// Delete the existing secret
		if err := c.kubeClient.CoreV1().Secrets(ctrlcommon.MCONamespace).Delete(context.Background(), ctrlcommon.MachineConfigServerTLSSecretName, metav1.DeleteOptions{}); err != nil {
			return err
		}
		// Clone a new secret of the correct type, with the same data
		newSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      ctrlcommon.MachineConfigServerTLSSecretName,
				Namespace: ctrlcommon.MCONamespace,
			},
			Data: mcsTLSSecret.Data,
			Type: corev1.SecretTypeTLS,
		}
		// Recreate the secret. is this necessary? It will be updated in the first loop
		if _, err := c.kubeClient.CoreV1().Secrets(ctrlcommon.MCONamespace).Create(context.Background(), newSecret, metav1.CreateOptions{}); err != nil {
			return err
		}
		klog.Infof("Migration to %s for %s successful", corev1.SecretTypeTLS, ctrlcommon.MachineConfigServerTLSSecretName)
	}

	return nil
}

func (c *CertRotationController) addConfigMap(obj interface{}) {

	configMap := obj.(*corev1.ConfigMap)

	// Take no action if this isn't the machine-config-server-ca configMap
	if configMap.Name != ctrlcommon.MachineConfigServerCAName {
		return
	}

	klog.Infof("configMap %s added, reconciling user data secrets and IRI certificate", configMap.Name)

	go func() {
		c.reconcileUserDataSecrets()
		c.reconcileIRICertificate()
	}()
}

func (c *CertRotationController) updateConfigMap(oldCM, newCM interface{}) {

	oldConfigMap := oldCM.(*corev1.ConfigMap)
	newConfigMap := newCM.(*corev1.ConfigMap)

	// Take no action if this isn't the machine-config-server-ca configMap
	if oldConfigMap.Name != ctrlcommon.MachineConfigServerCAName {
		return
	}

	// Only take action if the there is an actual change in the configMap
	if oldConfigMap.ResourceVersion == newConfigMap.ResourceVersion {
		return
	}

	klog.Infof("configMap %s updated, reconciling user data secrets and IRI certificate", oldConfigMap.Name)

	go func() {
		c.reconcileUserDataSecrets()
		c.reconcileIRICertificate()
	}()
}

func (c *CertRotationController) addSecret(obj interface{}) {

	secret := obj.(*corev1.Secret)

	// Take no action if this is not a user-data secret
	if !isUserDataSecret(*secret) {
		return
	}

	klog.Infof("secret %s/%s added, ensuring CA is up to date", secret.Namespace, secret.Name)

	go c.reconcileAndLogSecret(*secret)
}

func (c *CertRotationController) updateSecret(oldS, newS interface{}) {

	oldSecret := oldS.(*corev1.Secret)
	newSecret := newS.(*corev1.Secret)

	// Only take action if there is an actual change in the secret, not on resyncs
	if oldSecret.ResourceVersion == newSecret.ResourceVersion {
		return
	}

	// Take no action if this is not a user-data secret. Check the new secret, as an update can turn
	// a secret into one (e.g. a Cluster API secret that gains an ignition format) or out of one
	// (e.g. a secret that gains the managed-by-configmap label).
	if !isUserDataSecret(*newSecret) {
		return
	}

	klog.Infof("secret %s/%s updated, ensuring CA is up to date", newSecret.Namespace, newSecret.Name)

	go c.reconcileAndLogSecret(*newSecret)
}

func (c *CertRotationController) reconcileUserDataSecrets() {
	// Reconcile the Machine API secrets before the Cluster API ones: Cluster API user-data secrets
	// that are copies of a Machine API secret are only updated once their source is (see
	// reconcileSecret), so this lets both be updated in a single pass.
	userDataSecretSources := []struct {
		namespace string
		lister    corelisterv1.SecretLister
	}{
		{namespace: ctrlcommon.MachineAPINamespace, lister: c.maoSecretLister},
		{namespace: ctrlcommon.ClusterAPINamespace, lister: c.capiSecretLister},
	}
	for _, src := range userDataSecretSources {
		secrets, err := src.lister.Secrets(src.namespace).List(labels.Everything())
		if err != nil {
			klog.Errorf("cannot list secrets in namespace %s: %v", src.namespace, err)
			continue
		}
		for _, secret := range secrets {
			// Only reconcile user-data secrets
			if !isUserDataSecret(*secret) {
				continue
			}
			klog.V(4).Infof("Reconciling secret %s/%s", secret.Namespace, secret.Name)
			c.reconcileAndLogSecret(*secret)
		}
	}
}

func (c *CertRotationController) reconcileAndLogSecret(secret corev1.Secret) {
	if err := c.reconcileSecret(secret); err != nil {
		klog.Errorf("error reconciling secret %s/%s: %v", secret.Namespace, secret.Name, err)
	}
}

// reconcileSecret updates the ignition stub of a user-data secret to trust the current MCS CA bundle.
func (c *CertRotationController) reconcileSecret(secret corev1.Secret) error {
	userDataKey, ok := userDataKeyForSecret(&secret)
	if !ok {
		return fmt.Errorf("not a user-data secret")
	}

	caData, err := c.getMCSCABundle()
	if err != nil {
		return err
	}

	// Check if a content update to security.tls.certificateAuthorities is required
	userData := secret.Data[userDataKey]
	updatedIgnition, err := setIgnitionCA(userData, caData)
	if err != nil {
		return err
	}
	if bytes.Equal(userData, updatedIgnition) {
		klog.V(4).Infof("Secret %s/%s already updated to use the latest CA, nothing to do", secret.Namespace, secret.Name)
		return nil
	}

	if secret.Namespace == ctrlcommon.ClusterAPINamespace && capiMirroredUserDataSecrets.Has(secret.Name) {
		// cluster-capi-operator reverts any change to its copy that makes it differ from the source.
		// Only update the copy once its source trusts the current CA (both then end up with the same
		// content), or the two controllers would keep overwriting each other. Once the source is
		// updated, the copy is updated either here or by cluster-capi-operator. Other Cluster API
		// user-data secrets are updated directly.
		stale, err := c.isMachineAPISourceStale(secret.Name, caData)
		if err != nil {
			return err
		}
		if stale {
			klog.Infof("Not updating secret %s/%s until its source %s/%s uses the latest CA", secret.Namespace, secret.Name, ctrlcommon.MachineAPINamespace, secret.Name)
			return nil
		}
	}

	// If an update is required, apply the new ignition content and update the secret.
	// The secret usually comes from an informer cache and shares its Data map with the
	// cached object, which must not be mutated, so work on a deep copy.
	updatedSecret := secret.DeepCopy()
	updatedSecret.Data[userDataKey] = updatedIgnition
	if _, err := c.kubeClient.CoreV1().Secrets(secret.Namespace).Update(context.TODO(), updatedSecret, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("could not update secret: %w", err)
	}

	klog.Infof("Successfully modified %s/%s secret", secret.Namespace, secret.Name)
	return nil
}

// getMCSCABundle returns the current MCS CA bundle.
func (c *CertRotationController) getMCSCABundle() ([]byte, error) {
	// Do a fresh get here since the lister will be likely out of date
	mcsCABundle, err := c.kubeClient.CoreV1().ConfigMaps(ctrlcommon.MCONamespace).Get(context.TODO(), ctrlcommon.MachineConfigServerCAName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("cannot read MCS CA bundle configmap: %w", err)
	}

	// Extract the CAs from the machine-config-server-ca configmap bundle
	caData, err := ctrlcommon.GetCAsFromConfigMap(mcsCABundle, "ca-bundle.crt")
	if err != nil {
		return nil, fmt.Errorf("could not find MCS CA bundle at %s", ctrlcommon.MachineConfigServerCAName)
	}
	return caData, nil
}

// isMachineAPISourceStale returns true if there is a Machine API secret with the given name that is
// not known to trust the given MCS CA bundle yet.
func (c *CertRotationController) isMachineAPISourceStale(name string, caData []byte) (bool, error) {
	// Do a fresh get, the source may just have been updated by this controller
	source, err := c.kubeClient.CoreV1().Secrets(ctrlcommon.MachineAPINamespace).Get(context.TODO(), name, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cannot get source secret %s/%s: %w", ctrlcommon.MachineAPINamespace, name, err)
	}
	if !isUserDataSecret(*source) {
		// This controller does not update the source, so it cannot be relied on to ever match
		return true, nil
	}

	sourceUserData := source.Data[ctrlcommon.UserDataKey]
	updatedSourceUserData, err := setIgnitionCA(sourceUserData, caData)
	if err != nil {
		return false, fmt.Errorf("cannot check the CA of source secret %s/%s: %w", ctrlcommon.MachineAPINamespace, name, err)
	}
	return !bytes.Equal(sourceUserData, updatedSourceUserData), nil
}

func (c *CertRotationController) reconcileIRICertificate() {
	// Check that the IRI cluster resource exists to confirm the feature is actually enabled
	if _, err := c.mcfgClient.MachineconfigurationV1().InternalReleaseImages().Get(context.TODO(), ctrlcommon.InternalReleaseImageInstanceName, metav1.GetOptions{}); err != nil {
		if k8serrors.IsNotFound(err) {
			klog.V(4).Infof("Skipping IRI certificate reconciliation: InternalReleaseImage %q not found", ctrlcommon.InternalReleaseImageInstanceName)
		} else {
			klog.Errorf("Error checking InternalReleaseImage %q resource: %v", ctrlcommon.InternalReleaseImageInstanceName, err)
		}
		return
	}

	klog.Infof("Reconciling IRI certificate")

	ca, err := c.loadMCSCA()
	if err != nil {
		klog.Errorf("Cannot load MCS CA for IRI cert reconciliation: %v", err)
		return
	}

	hostnames, err := c.getIRIHostnames()
	if err != nil {
		klog.Errorf("Cannot determine IRI hostnames: %v", err)
		return
	}

	iriSecret, err := c.kubeClient.CoreV1().Secrets(ctrlcommon.MCONamespace).Get(context.TODO(), ctrlcommon.InternalReleaseImageTLSSecretName, metav1.GetOptions{})
	if err != nil {
		klog.Errorf("Cannot get IRI TLS secret %s: %v", ctrlcommon.InternalReleaseImageTLSSecretName, err)
		return
	}

	if c.isIRICertValid(iriSecret, ca, hostnames) {
		klog.Infof("IRI TLS certificate is still valid under the current MCS CA, skipping rotation")
		return
	}

	// Resolve the key generator from the cluster PKI configuration only when a
	// rotation is actually needed, so no-op reconciles do not surface errors
	// from a missing or invalid PKI resource. A missing resource is an error,
	// never a signal to fall back to defaults (the provider's contract).
	var keyGen crypto.KeyPairGenerator
	if c.pkiConfigProvider != nil {
		spec, err := c.pkiConfigProvider.Config()
		if err != nil {
			klog.Errorf("Cannot read cluster PKI configuration for IRI certificate: %v", err)
			c.recorder.Warningf("IRICertRotationPKIConfigReadFailed", "cannot read cluster PKI configuration: %v", err)
			return
		}
		cfg, err := pki.ResolveCertificateConfig(spec.Certificates, pki.CertificateTypeServer, iriCertificateName)
		if err != nil {
			klog.Errorf("Cannot resolve PKI configuration for IRI certificate %q: %v", iriCertificateName, err)
			c.recorder.Warningf("IRICertRotationPKIConfigResolveFailed", "cannot resolve PKI configuration for IRI certificate %q: %v", iriCertificateName, err)
			return
		}
		keyGen = cfg.Key
	}

	certPEM, keyPEM, err := c.generateIRICert(ca, hostnames, keyGen)
	if err != nil {
		klog.Errorf("Cannot generate IRI TLS certificate: %v", err)
		return
	}

	if err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		current, err := c.kubeClient.CoreV1().Secrets(ctrlcommon.MCONamespace).Get(context.TODO(), ctrlcommon.InternalReleaseImageTLSSecretName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		updated := current.DeepCopy()
		if updated.Data == nil {
			updated.Data = map[string][]byte{}
		}
		updated.Data[corev1.TLSCertKey] = certPEM
		updated.Data[corev1.TLSPrivateKeyKey] = keyPEM
		_, err = c.kubeClient.CoreV1().Secrets(ctrlcommon.MCONamespace).Update(context.TODO(), updated, metav1.UpdateOptions{})
		return err
	}); err != nil {
		klog.Errorf("Cannot update IRI TLS secret: %v", err)
		return
	}
	klog.Infof("Successfully updated IRI TLS secret %s", ctrlcommon.InternalReleaseImageTLSSecretName)
}

// loadMCSCA retrieves the MCS CA secret and returns the parsed CA.
func (c *CertRotationController) loadMCSCA() (*crypto.CA, error) {
	caSecret, err := c.kubeClient.CoreV1().Secrets(ctrlcommon.MCONamespace).Get(context.TODO(), ctrlcommon.MachineConfigServerCAName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("cannot get MCS CA secret: %w", err)
	}

	caCert := caSecret.Data[corev1.TLSCertKey]
	caKey := caSecret.Data[corev1.TLSPrivateKeyKey]
	if len(caCert) == 0 || len(caKey) == 0 {
		return nil, fmt.Errorf("MCS CA secret %s is missing cert or key data", ctrlcommon.MachineConfigServerCAName)
	}

	return crypto.GetCAFromBytes(caCert, caKey)
}

// getIRIHostnames returns the SANs for the IRI TLS certificate: apiInt hostname + localhost.
func (c *CertRotationController) getIRIHostnames() ([]string, error) {
	cfg, err := c.infraLister.Get("cluster")
	if err != nil {
		return nil, fmt.Errorf("unable to get cluster infrastructure resource: %w", err)
	}

	if cfg.Status.APIServerInternalURL == "" {
		return nil, fmt.Errorf("no APIServerInternalURL found in cluster infrastructure resource")
	}

	apiserverIntURL, err := url.Parse(cfg.Status.APIServerInternalURL)
	if err != nil {
		return nil, fmt.Errorf("cannot parse APIServerInternalURL: %w", err)
	}

	// Include platform VIPs to match the SANs the installer generates for the IRI cert.
	// The installer adds platform VIPs as both DNS names and IP addresses; we include
	// them here so isIRICertValid passes for the installer-generated cert without
	// triggering a spurious rotation during cluster installation.
	hostnames := canonicalizeHostnames(append([]string{apiserverIntURL.Hostname(), "localhost", "127.0.0.1", "::1"}, getServerIPsFromInfra(cfg)...))
	return hostnames, nil
}

// generateIRICert generates a new IRI TLS certificate signed by the given CA.
// When keyGen is non-nil (ConfigurablePKI enabled), the leaf key is generated
// per the cluster PKI configuration via the PKI-aware constructor, which
// derives the signature algorithm from the CA signer key. Otherwise the legacy
// RSA path is used; its template hardcodes SHA256WithRSA, so the signature
// algorithm is cleared to keep the legacy path working under a non-RSA CA.
func (c *CertRotationController) generateIRICert(ca *crypto.CA, hostnames []string, keyGen crypto.KeyPairGenerator) (certPEM, keyPEM []byte, err error) {
	var certConfig *crypto.TLSCertificateConfig
	if keyGen != nil {
		certConfig, err = ca.NewServerCertificate(sets.New(hostnames...), keyGen, crypto.WithLifetime(iriTLSKeyExpiry))
	} else {
		certConfig, err = ca.MakeServerCert(sets.New(hostnames...), iriTLSKeyExpiry, func(template *x509.Certificate) error {
			template.SignatureAlgorithm = 0
			return nil
		})
	}
	if err != nil {
		return nil, nil, fmt.Errorf("cannot generate IRI TLS certificate: %w", err)
	}

	certPEM, keyPEM, err = certConfig.GetPEMBytes()
	if err != nil {
		return nil, nil, fmt.Errorf("cannot get PEM bytes for IRI TLS certificate: %w", err)
	}

	return certPEM, keyPEM, nil
}

// isIRICertValid checks whether the existing IRI certificate is signed by the given CA,
// has not expired, and covers all expected hostnames in its SANs.
func (c *CertRotationController) isIRICertValid(iriSecret *corev1.Secret, ca *crypto.CA, expectedHostnames []string) bool {
	certPEM := iriSecret.Data[corev1.TLSCertKey]
	keyPEM := iriSecret.Data[corev1.TLSPrivateKeyKey]
	if len(certPEM) == 0 || len(keyPEM) == 0 {
		return false
	}

	// Verify cert and key form a valid keypair before doing anything else
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		klog.Infof("Existing IRI TLS secret has an invalid keypair: %v", err)
		return false
	}

	// Decode the first PEM block (the leaf certificate)
	block, _ := pem.Decode(certPEM)
	if block == nil {
		klog.Warningf("Cannot decode PEM from existing IRI TLS certificate")
		return false
	}

	iriCert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		klog.Warningf("Cannot parse existing IRI TLS certificate: %v", err)
		return false
	}

	// Build a cert pool with the current CA to verify against
	caPool := x509.NewCertPool()
	for _, caCert := range ca.Config.Certs {
		caPool.AddCert(caCert)
	}

	// Verify the IRI cert is signed by the current CA and is not expired
	_, err = iriCert.Verify(x509.VerifyOptions{
		Roots:       caPool,
		CurrentTime: time.Now(),
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	if err != nil {
		klog.Infof("Existing IRI TLS certificate is not valid under current MCS CA: %v", err)
		return false
	}

	// Verify the cert SANs exactly match the expected hostname set; any drift
	// (missing or extra SANs) means the cert must be rotated.
	// The certificate constructors add all hostnames to DNSNames and also add IP strings to
	// IPAddresses, so compare a unified set of all SAN strings.
	certSANs := sets.New(iriCert.DNSNames...)
	for _, ip := range iriCert.IPAddresses {
		certSANs.Insert(ip.String())
	}
	if !certSANs.Equal(sets.New(expectedHostnames...)) {
		klog.Infof("IRI TLS certificate SANs differ from expected set, rotation needed")
		return false
	}

	return true
}
