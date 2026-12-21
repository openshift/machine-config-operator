package globalpullsecret

import (
	"context"
	"testing"
	"time"

	configv1 "github.com/openshift/api/config/v1"
	configv1alpha1 "github.com/openshift/api/config/v1alpha1"
	"github.com/openshift/client-go/config/clientset/versioned/fake"
	configinformers "github.com/openshift/client-go/config/informers/externalversions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/informers"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"

	"github.com/openshift/machine-config-operator/pkg/controller/common"
)

type stubFeatureGateHandler struct{ enabled bool }

func (s *stubFeatureGateHandler) Connect(context.Context) error { return nil }

func (s *stubFeatureGateHandler) Enabled(configv1.FeatureGateName) bool     { return s.enabled }
func (s *stubFeatureGateHandler) Exists(configv1.FeatureGateName) bool      { return true }
func (s *stubFeatureGateHandler) KnownFeatures() []configv1.FeatureGateName { return nil }

func basePullSecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      common.GlobalPullSecretName,
			Namespace: common.OpenshiftConfigNamespace,
		},
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{
			corev1.DockerConfigJsonKey: []byte(`{"auths":{"registry.redhat.io":{"auth":"baseline-rh"}}}`),
		},
	}
}

func emptyMergedSecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      common.GlobalPullSecretMergedName,
			Namespace: common.OpenshiftConfigNamespace,
		},
		Type: corev1.SecretTypeDockerConfigJson,
	}
}

func globalPullCredential(name, hostname, username, password string) *configv1alpha1.GlobalPullCredential {
	return &configv1alpha1.GlobalPullCredential{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Generation: 1,
		},
		Spec: configv1alpha1.GlobalPullCredentialSpec{
			Hostname: hostname,
			Auth: configv1alpha1.RegistryAuth{
				Username: []byte(username),
				Password: []byte(password),
			},
		},
	}
}

func setupController(t *testing.T, enabled bool, kubeObjects []runtime.Object, credentials ...runtime.Object) (*Controller, *k8sfake.Clientset, *fake.Clientset) {
	t.Helper()

	kubeClient := k8sfake.NewSimpleClientset(kubeObjects...)
	secretFactory := informers.NewSharedInformerFactoryWithOptions(kubeClient, 0, informers.WithNamespace(common.OpenshiftConfigNamespace))

	configClient := fake.NewSimpleClientset(credentials...)
	configFactory := configinformers.NewSharedInformerFactory(configClient, 0)

	ctrl := New(
		secretFactory.Core().V1().Secrets(),
		configFactory.Config().V1alpha1().GlobalPullCredentials(),
		kubeClient,
		configClient,
		&stubFeatureGateHandler{enabled: enabled},
	)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	secretFactory.Start(ctx.Done())
	if enabled {
		configFactory.Start(ctx.Done())
		require.True(t, cache.WaitForCacheSync(ctx.Done(), ctrl.secretListerSynced, ctrl.credentialListerSynced))
	} else {
		require.True(t, cache.WaitForCacheSync(ctx.Done(), ctrl.secretListerSynced))
	}

	return ctrl, kubeClient, configClient
}

func getSecret(t *testing.T, client *k8sfake.Clientset, name string) *corev1.Secret {
	t.Helper()
	secret, err := client.CoreV1().Secrets(common.OpenshiftConfigNamespace).Get(context.TODO(), name, metav1.GetOptions{})
	require.NoError(t, err)
	return secret
}

func getCredentialStatus(t *testing.T, client *fake.Clientset, name string) metav1.Condition {
	t.Helper()
	credential, err := client.ConfigV1alpha1().GlobalPullCredentials().Get(context.TODO(), name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, credential.Status.Conditions, 1)
	return credential.Status.Conditions[0]
}

func TestController_Sync_PullSecretMissing_NoMergedSecretCreated(t *testing.T) {
	ctrl, client, _ := setupController(t, true, nil)

	require.NoError(t, ctrl.sync(context.Background()))

	_, err := client.CoreV1().Secrets(common.OpenshiftConfigNamespace).Get(context.TODO(), common.GlobalPullSecretMergedName, metav1.GetOptions{})
	assert.True(t, apierrors.IsNotFound(err))
}

func TestController_Sync_CreatesMergedCopyOfBaseline(t *testing.T) {
	ctrl, client, _ := setupController(t, true, []runtime.Object{basePullSecret(), emptyMergedSecret()})

	require.NoError(t, ctrl.sync(context.Background()))

	merged := getSecret(t, client, common.GlobalPullSecretMergedName)
	assert.Equal(t, corev1.SecretTypeDockerConfigJson, merged.Type)
	assert.Equal(t, managedByValue, merged.Labels[managedByLabel])
	assert.JSONEq(t, `{"auths":{"registry.redhat.io":{"auth":"baseline-rh"}}}`, string(merged.Data[corev1.DockerConfigJsonKey]))

	var applyAction k8stesting.PatchActionImpl
	for _, action := range client.Actions() {
		patch, ok := action.(k8stesting.PatchActionImpl)
		if ok && patch.GetNamespace() == common.OpenshiftConfigNamespace && patch.GetName() == common.GlobalPullSecretMergedName {
			applyAction = patch
			break
		}
	}
	require.NotNil(t, applyAction)
	assert.Equal(t, types.ApplyPatchType, applyAction.GetPatchType())
	assert.Equal(t, fieldManager, applyAction.PatchOptions.FieldManager)
	require.NotNil(t, applyAction.PatchOptions.Force)
	assert.True(t, *applyAction.PatchOptions.Force)

	baseline := getSecret(t, client, common.GlobalPullSecretName)
	assert.JSONEq(t, `{"auths":{"registry.redhat.io":{"auth":"baseline-rh"}}}`, string(baseline.Data[corev1.DockerConfigJsonKey]))
}

func TestController_Sync_MergesCredentialAndUpdatesStatus(t *testing.T) {
	credential := globalPullCredential("quay", "quay.io", "user", "pass")
	ctrl, client, configClient := setupController(t, true, []runtime.Object{basePullSecret(), emptyMergedSecret()}, credential)

	require.NoError(t, ctrl.sync(context.Background()))

	merged := getSecret(t, client, common.GlobalPullSecretMergedName)
	assert.Contains(t, string(merged.Data[corev1.DockerConfigJsonKey]), `"quay.io"`)

	condition := getCredentialStatus(t, configClient, "quay")
	assert.Equal(t, "Applied", condition.Type)
	assert.Equal(t, metav1.ConditionTrue, condition.Status)
	assert.Equal(t, "Merged", condition.Reason)
	assert.Equal(t, int64(1), condition.ObservedGeneration)
	assert.Contains(t, condition.Message, "merged into pull-secret-merged")
}

func TestController_Sync_BaselineWinsAndUpdatesStatus(t *testing.T) {
	credential := globalPullCredential("rh", "registry.redhat.io", "user", "pass")
	ctrl, client, configClient := setupController(t, true, []runtime.Object{basePullSecret(), emptyMergedSecret()}, credential)

	require.NoError(t, ctrl.sync(context.Background()))

	merged := getSecret(t, client, common.GlobalPullSecretMergedName)
	assert.JSONEq(t, `{"auths":{"registry.redhat.io":{"auth":"baseline-rh"}}}`, string(merged.Data[corev1.DockerConfigJsonKey]))

	condition := getCredentialStatus(t, configClient, "rh")
	assert.Equal(t, metav1.ConditionFalse, condition.Status)
	assert.Equal(t, "BaselinePrecedence", condition.Reason)
	assert.Contains(t, condition.Message, "baseline pull-secret credential")
}

func TestController_Sync_DecodedUsernameWithColon_Fails(t *testing.T) {
	credential := globalPullCredential("colon", "quay.io", "user:name", "pass")
	ctrl, _, configClient := setupController(t, true, []runtime.Object{basePullSecret(), emptyMergedSecret()}, credential)

	err := ctrl.sync(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "username must not contain a colon")

	condition := getCredentialStatus(t, configClient, "colon")
	assert.Equal(t, metav1.ConditionFalse, condition.Status)
	assert.Equal(t, "ReconcileError", condition.Reason)
}

func TestController_Sync_DuplicateHostname_FirstNameWins(t *testing.T) {
	credentials := []runtime.Object{
		globalPullCredential("second", "quay.io", "other", "secret"),
		globalPullCredential("first", "quay.io", "user", "pass"),
	}
	ctrl, client, configClient := setupController(t, true, []runtime.Object{basePullSecret(), emptyMergedSecret()}, credentials...)

	require.NoError(t, ctrl.sync(context.Background()))

	merged := getSecret(t, client, common.GlobalPullSecretMergedName)
	assert.JSONEq(t, `{"auths":{"quay.io":{"auth":"dXNlcjpwYXNz"},"registry.redhat.io":{"auth":"baseline-rh"}}}`, string(merged.Data[corev1.DockerConfigJsonKey]))

	first := getCredentialStatus(t, configClient, "first")
	assert.Equal(t, metav1.ConditionTrue, first.Status)
	assert.Equal(t, "Merged", first.Reason)

	second := getCredentialStatus(t, configClient, "second")
	assert.Equal(t, metav1.ConditionFalse, second.Status)
	assert.Equal(t, "DuplicateHostname", second.Reason)
}

func TestController_Run_FeatureGateDisabled_DoesNotStart(t *testing.T) {
	ctrl, client, _ := setupController(t, false, []runtime.Object{basePullSecret()})

	done := make(chan struct{})
	go func() {
		ctrl.Run(context.Background(), 1)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return when the feature gate is disabled")
	}

	_, err := client.CoreV1().Secrets(common.OpenshiftConfigNamespace).Get(context.TODO(), common.GlobalPullSecretMergedName, metav1.GetOptions{})
	assert.True(t, apierrors.IsNotFound(err))
}
