package certrotationcontroller

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	machinev1beta1 "github.com/openshift/api/machine/v1beta1"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	fakemachineclientset "github.com/openshift/client-go/machine/clientset/versioned/fake"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	arov1alpha1 "github.com/Azure/ARO-RP/pkg/operator/apis/aro.openshift.io/v1alpha1"
)

func getGoodMAOSecret(name string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ctrlcommon.MachineAPINamespace,
		},
		Data: map[string][]byte{"disableTemplating": []byte("true"), "userData": []byte(`{"ignition":{"config":{"merge":[{"source":"https://test-cluster-api:22623/config/worker"}]},"security":{"tls":{"certificateAuthorities":[{"source":"data:text/plain;charset=utf-8;base64,LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0tClJPT1QgQ0EgREFUQQotLS0tLUVORCBDRVJUSUZJQ0FURS0tLS0tCg=="}]}},"version":"3.2.0"}}`)},
	}
}

// getGoodCAPISecret returns a Cluster API user-data secret, as synced by cluster-capi-operator from
// the Machine API user-data secret of the same name.
func getGoodCAPISecret(name string) *corev1.Secret {
	maoSecret := getGoodMAOSecret(name)
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ctrlcommon.ClusterAPINamespace,
		},
		Data: map[string][]byte{
			ctrlcommon.CAPIUserDataKey:       maoSecret.Data[ctrlcommon.UserDataKey],
			ctrlcommon.CAPIUserDataFormatKey: []byte(ctrlcommon.CAPIUserDataFormatIgnition),
		},
	}
}

// getManagedCAPISecret returns a <pool>-user-data-managed secret in the Cluster API namespace, as the
// operator writes it: a copy of the Machine API managed secret that keeps its managed-by-configmap
// label, with the ignition config under the Cluster API keys. The operator keeps these up to date.
func getManagedCAPISecret(name string) *corev1.Secret {
	secret := getGoodCAPISecret(name)
	secret.Labels = map[string]string{ctrlcommon.MachineConfigServerCAManagedByConfigMapKey: ""}
	return secret
}

// getCAPIKubeconfigSecret returns a Cluster API kubeconfig secret, which uses the same data key as the
// Cluster API user-data secrets but is not one.
func getCAPIKubeconfigSecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-cluster-kubeconfig",
			Namespace: ctrlcommon.ClusterAPINamespace,
		},
		Type: "cluster.x-k8s.io/secret",
		Data: map[string][]byte{ctrlcommon.CAPIUserDataKey: []byte("apiVersion: v1\nkind: Config\n")},
	}
}

func getBadMAOSecret(name string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ctrlcommon.MachineAPINamespace,
		},
		Data: map[string][]byte{"disableTemplating": []byte("true"), "userData": []byte(`bad data`)},
	}
}

func getMachineSet(name string) *machinev1beta1.MachineSet {
	return &machinev1beta1.MachineSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ctrlcommon.MachineAPINamespace,
		},
	}
}

func getCAPIResource(kind, name, namespace string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion(clusterv1.GroupVersion.String())
	obj.SetKind(kind)
	obj.SetName(name)
	obj.SetNamespace(namespace)
	return obj
}

func getCAPIMachineSet(name string) *unstructured.Unstructured {
	return getCAPIResource("MachineSet", name, ctrlcommon.ClusterAPINamespace)
}

func getCAPIMachineDeployment(name string) *unstructured.Unstructured {
	return getCAPIResource("MachineDeployment", name, ctrlcommon.ClusterAPINamespace)
}

// newFakeDynamicClient returns a fake dynamic client that can list the Cluster API resources
// checked by hasFunctionalClusterAPI.
func newFakeDynamicClient(objects ...runtime.Object) *fakedynamic.FakeDynamicClient {
	return fakedynamic.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			capiMachineSetGVR:        "MachineSetList",
			capiMachineDeploymentGVR: "MachineDeploymentList",
		},
		objects...)
}

func failListReactor(err error) k8stesting.ReactionFunc {
	return func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, err
	}
}

// stallingDynamicClient wraps a dynamic client so that its first list call blocks until the call's
// context is done, as when the API server does not respond. Unlike the fake client it wraps, it also
// fails list calls whose context is already done, as a real client would.
type stallingDynamicClient struct {
	dynamic.Interface
	// stall holds a single token: the list call that takes it stalls
	stall chan struct{}
	// stalled receives the stalled call
	stalled chan stalledList
}

// stalledList describes the list call that stalled
type stalledList struct {
	resource    string
	hadDeadline bool
}

func newStallingDynamicClient(client dynamic.Interface) *stallingDynamicClient {
	c := &stallingDynamicClient{Interface: client, stall: make(chan struct{}, 1), stalled: make(chan stalledList, 1)}
	c.stall <- struct{}{}
	return c
}

func (c *stallingDynamicClient) Resource(gvr schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	return stallingResource{NamespaceableResourceInterface: c.Interface.Resource(gvr), resource: gvr.Resource, client: c}
}

type stallingResource struct {
	dynamic.NamespaceableResourceInterface
	resource string
	client   *stallingDynamicClient
}

func (r stallingResource) Namespace(namespace string) dynamic.ResourceInterface {
	return stallingNamespacedResource{ResourceInterface: r.NamespaceableResourceInterface.Namespace(namespace), resource: r.resource, client: r.client}
}

type stallingNamespacedResource struct {
	dynamic.ResourceInterface
	resource string
	client   *stallingDynamicClient
}

func (r stallingNamespacedResource) List(ctx context.Context, opts metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	select {
	case <-r.client.stall:
		_, hasDeadline := ctx.Deadline()
		r.client.stalled <- stalledList{resource: r.resource, hadDeadline: hasDeadline}
		<-ctx.Done()
		return nil, ctx.Err()
	default:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return r.ResourceInterface.List(ctx, opts)
	}
}

// testListTimeout is a list timeout that does not expire during tests
const testListTimeout = time.Minute

func TestHasFunctionalClusterAPI(t *testing.T) {

	tests := []struct {
		name string
		// objects are the Cluster API objects known to the fake dynamic client
		objects []runtime.Object
		// listErrors makes listing the given resource fail with the given error
		listErrors map[string]error
		expected   bool
	}{
		{
			name:     "no Cluster API resources",
			expected: false,
		},
		{
			name:     "MachineSet in the Cluster API namespace",
			objects:  []runtime.Object{getCAPIMachineSet("worker-a")},
			expected: true,
		},
		{
			name:     "only a MachineDeployment in the Cluster API namespace",
			objects:  []runtime.Object{getCAPIMachineDeployment("worker")},
			expected: true,
		},
		{
			name: "Cluster API resources only in other namespaces",
			objects: []runtime.Object{
				getCAPIResource("MachineSet", "worker-a", ctrlcommon.MachineAPINamespace),
				getCAPIResource("MachineDeployment", "worker", "openshift-cluster-api-guests"),
			},
			expected: false,
		},
		{
			name: "Cluster API CRDs not installed",
			listErrors: map[string]error{
				"machinesets":        k8serrors.NewNotFound(capiMachineSetGVR.GroupResource(), ""),
				"machinedeployments": k8serrors.NewNotFound(capiMachineDeploymentGVR.GroupResource(), ""),
			},
			expected: false,
		},
		{
			name:       "listing fails",
			objects:    []runtime.Object{getCAPIMachineSet("worker-a")},
			listErrors: map[string]error{"machinesets": fmt.Errorf("connection refused"), "machinedeployments": fmt.Errorf("connection refused")},
			expected:   false,
		},
		{
			name:       "MachineSet listing fails but a MachineDeployment exists",
			objects:    []runtime.Object{getCAPIMachineDeployment("worker")},
			listErrors: map[string]error{"machinesets": fmt.Errorf("connection refused")},
			expected:   true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			dynamicClient := newFakeDynamicClient(test.objects...)
			for resource, err := range test.listErrors {
				dynamicClient.PrependReactor("list", resource, failListReactor(err))
			}
			require.Equal(t, test.expected, hasFunctionalClusterAPI(context.TODO(), dynamicClient, testListTimeout))
		})
	}
}

func TestIsUserDataSecret(t *testing.T) {
	managedSecret := getGoodMAOSecret("worker-user-data-managed")
	managedSecret.Labels = map[string]string{ctrlcommon.MachineConfigServerCAManagedByConfigMapKey: ""}

	cloudConfigCAPISecret := getGoodCAPISecret("cloud-config-user-data")
	cloudConfigCAPISecret.Data[ctrlcommon.CAPIUserDataFormatKey] = []byte("cloud-config")

	noFormatCAPISecret := getGoodCAPISecret("no-format-user-data")
	delete(noFormatCAPISecret.Data, ctrlcommon.CAPIUserDataFormatKey)

	// Secrets that hold an ignition stub under the key used by the other API
	mapiStyleCAPISecret := getGoodMAOSecret("worker-user-data")
	mapiStyleCAPISecret.Namespace = ctrlcommon.ClusterAPINamespace
	capiStyleMAOSecret := getGoodCAPISecret("worker-user-data")
	capiStyleMAOSecret.Namespace = ctrlcommon.MachineAPINamespace

	otherNamespaceSecret := getGoodMAOSecret("worker-user-data")
	otherNamespaceSecret.Namespace = ctrlcommon.MCONamespace

	notAnIgnitionObject := getGoodMAOSecret("worker-user-data")
	notAnIgnitionObject.Data[ctrlcommon.UserDataKey] = []byte(`["not","an","object"]`)

	tests := []struct {
		name     string
		secret   *corev1.Secret
		expected bool
	}{
		{name: "Machine API user-data secret", secret: getGoodMAOSecret("worker-user-data"), expected: true},
		{name: "Machine API managed user-data secret", secret: managedSecret, expected: false},
		{name: "Machine API secret with invalid user data", secret: getBadMAOSecret("worker-user-data"), expected: false},
		{name: "Machine API secret with non-object user data", secret: notAnIgnitionObject, expected: false},
		{name: "Machine API secret with the Cluster API data key", secret: capiStyleMAOSecret, expected: false},
		{name: "Cluster API user-data secret", secret: getGoodCAPISecret("worker-user-data"), expected: true},
		{name: "Cluster API managed user-data secret written by the operator", secret: getManagedCAPISecret("worker-user-data-managed"), expected: false},
		{name: "Cluster API kubeconfig secret", secret: getCAPIKubeconfigSecret(), expected: false},
		{name: "Cluster API cloud-config bootstrap secret", secret: cloudConfigCAPISecret, expected: false},
		{name: "Cluster API secret without a format", secret: noFormatCAPISecret, expected: false},
		{name: "Cluster API secret with the Machine API data key", secret: mapiStyleCAPISecret, expected: false},
		{name: "user-data secret in another namespace", secret: otherNamespaceSecret, expected: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.expected, isUserDataSecret(*test.secret))
		})
	}
}

func TestHasFunctionalMachineAPI(t *testing.T) {
	tests := []struct {
		name     string
		objects  []runtime.Object
		listErr  error
		expected bool
	}{
		{
			name:     "no MachineSets",
			expected: false,
		},
		{
			name:     "MachineSet in the Machine API namespace",
			objects:  []runtime.Object{getMachineSet("worker-a")},
			expected: true,
		},
		{
			name:     "Machine API CRDs not installed",
			listErr:  k8serrors.NewNotFound(machinev1beta1.Resource("machinesets"), ""),
			expected: false,
		},
		{
			name:     "listing fails",
			objects:  []runtime.Object{getMachineSet("worker-a")},
			listErr:  fmt.Errorf("connection refused"),
			expected: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			machineClient := fakemachineclientset.NewSimpleClientset(test.objects...)
			if test.listErr != nil {
				machineClient.PrependReactor("list", "machinesets", failListReactor(test.listErr))
			}
			require.Equal(t, test.expected, hasFunctionalMachineAPI(context.TODO(), machineClient, testListTimeout))
		})
	}
}

func getAROCluster(apiIntIP string) *arov1alpha1.Cluster {
	return &arov1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "cluster",
		},
		Spec: arov1alpha1.ClusterSpec{
			APIIntIP: apiIntIP,
		},
	}
}

func getIRIClusterResource() *mcfgv1.InternalReleaseImage {
	return &mcfgv1.InternalReleaseImage{
		ObjectMeta: metav1.ObjectMeta{
			Name: ctrlcommon.InternalReleaseImageInstanceName,
		},
	}
}

// createIRISecret creates an empty IRI TLS secret, simulating what the IRI controller
// would create during cluster bootstrap.
func (f *fixture) createIRISecret(t *testing.T) {
	t.Helper()
	_, err := f.kubeClient.CoreV1().Secrets(ctrlcommon.MCONamespace).Create(context.TODO(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ctrlcommon.InternalReleaseImageTLSSecretName,
			Namespace: ctrlcommon.MCONamespace,
		},
		Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{
			corev1.TLSCertKey:       {},
			corev1.TLSPrivateKeyKey: {},
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
}
