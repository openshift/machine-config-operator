package node

import (
	"testing"
	"time"

	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	mcfglistersv1 "github.com/openshift/client-go/machineconfiguration/listers/machineconfiguration/v1"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	"github.com/openshift/machine-config-operator/test/helpers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
)

func TestCertExpirysFromControllerConfig(t *testing.T) {
	t.Parallel()
	first := metav1.NewTime(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC))
	second := metav1.NewTime(first.Add(time.Hour))

	got := certExpirysFromControllerConfig(&mcfgv1.ControllerConfig{
		Status: mcfgv1.ControllerConfigStatus{
			ControllerCertificates: []mcfgv1.ControllerCertificate{
				{BundleFile: kubeAPIServerServingCABundleFile, Subject: "first", Signer: "ignored", NotAfter: &first},
				{BundleFile: "RootCAData", Subject: "root", NotAfter: &second},
				{BundleFile: kubeAPIServerServingCABundleFile, Subject: "second", NotAfter: &second},
			},
		},
	})

	require.Equal(t, []mcfgv1.CertExpiry{
		{Bundle: kubeAPIServerServingCABundleFile, Subject: "first", Expiry: &first},
		{Bundle: kubeAPIServerServingCABundleFile, Subject: "second", Expiry: &second},
	}, got)

	empty := certExpirysFromControllerConfig(nil)
	require.NotNil(t, empty)
	require.Empty(t, empty)
}

func TestControllerConfigEventsEnqueuePoolsForCertExpiry(t *testing.T) {
	t.Parallel()
	expiry := metav1.NewTime(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC))
	sameExpiry := metav1.NewTime(expiry.Time)
	rotated := metav1.NewTime(expiry.Add(24 * time.Hour))

	serving := func(subject string, notAfter *metav1.Time) mcfgv1.ControllerCertificate {
		return mcfgv1.ControllerCertificate{
			BundleFile: kubeAPIServerServingCABundleFile,
			Subject:    subject,
			Signer:     "signer",
			NotAfter:   notAfter,
		}
	}

	tests := []struct {
		name string
		fire func(*Controller)
		want []string
	}{
		{
			name: "add cluster config enqueues every pool",
			fire: func(ctrl *Controller) {
				ctrl.addControllerConfig(controllerConfigWithCerts(ctrlcommon.ControllerConfigName, serving("apiserver", &expiry)))
			},
			want: []string{"master", "worker"},
		},
		{
			name: "add of another config is ignored",
			fire: func(ctrl *Controller) {
				ctrl.addControllerConfig(controllerConfigWithCerts("other", serving("apiserver", &expiry)))
			},
		},
		{
			name: "unexpected object is ignored",
			fire: func(ctrl *Controller) {
				ctrl.addControllerConfig(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: ctrlcommon.ControllerConfigName}})
				ctrl.updateControllerConfig(&corev1.ConfigMap{}, &corev1.ConfigMap{})
			},
		},
		{
			name: "serving cert rotation enqueues every pool",
			fire: func(ctrl *Controller) {
				ctrl.updateControllerConfig(
					controllerConfigWithCerts(ctrlcommon.ControllerConfigName, serving("apiserver", &expiry)),
					controllerConfigWithCerts(ctrlcommon.ControllerConfigName, serving("apiserver", &rotated)),
				)
			},
			want: []string{"master", "worker"},
		},
		{
			name: "serving cert subject change enqueues every pool",
			fire: func(ctrl *Controller) {
				ctrl.updateControllerConfig(
					controllerConfigWithCerts(ctrlcommon.ControllerConfigName, serving("old", &expiry)),
					controllerConfigWithCerts(ctrlcommon.ControllerConfigName, serving("new", &expiry)),
				)
			},
			want: []string{"master", "worker"},
		},
		{
			name: "serving cert removal enqueues every pool",
			fire: func(ctrl *Controller) {
				ctrl.updateControllerConfig(
					controllerConfigWithCerts(ctrlcommon.ControllerConfigName, serving("apiserver", &expiry)),
					controllerConfigWithCerts(ctrlcommon.ControllerConfigName),
				)
			},
			want: []string{"master", "worker"},
		},
		{
			name: "identical serving certs do not enqueue",
			fire: func(ctrl *Controller) {
				oldCC := controllerConfigWithCerts(ctrlcommon.ControllerConfigName, serving("apiserver", &expiry))
				oldCC.Status.ObservedGeneration = 1
				newCC := controllerConfigWithCerts(ctrlcommon.ControllerConfigName, serving("apiserver", &sameExpiry))
				newCC.Status.ObservedGeneration = 2
				newCC.Status.Conditions = []mcfgv1.ControllerConfigStatusCondition{{
					Type:    mcfgv1.TemplateControllerCompleted,
					Status:  corev1.ConditionTrue,
					Message: "sync completed",
				}}
				ctrl.updateControllerConfig(oldCC, newCC)
			},
		},
		{
			name: "unrelated bundle change does not enqueue",
			fire: func(ctrl *Controller) {
				ctrl.updateControllerConfig(
					controllerConfigWithCerts(ctrlcommon.ControllerConfigName,
						serving("apiserver", &expiry),
						mcfgv1.ControllerCertificate{BundleFile: "RootCAData", Subject: "old-root", NotAfter: &expiry},
					),
					controllerConfigWithCerts(ctrlcommon.ControllerConfigName,
						serving("apiserver", &sameExpiry),
						mcfgv1.ControllerCertificate{BundleFile: "RootCAData", Subject: "new-root", NotAfter: &rotated},
					),
				)
			},
		},
		{
			name: "signer-only change does not enqueue",
			fire: func(ctrl *Controller) {
				oldCert := serving("apiserver", &expiry)
				newCert := serving("apiserver", &sameExpiry)
				newCert.Signer = "other-signer"
				ctrl.updateControllerConfig(
					controllerConfigWithCerts(ctrlcommon.ControllerConfigName, oldCert),
					controllerConfigWithCerts(ctrlcommon.ControllerConfigName, newCert),
				)
			},
		},
		{
			name: "other controllerconfig update is ignored",
			fire: func(ctrl *Controller) {
				ctrl.updateControllerConfig(
					controllerConfigWithCerts("other", serving("apiserver", &expiry)),
					controllerConfigWithCerts("other", serving("apiserver", &rotated)),
				)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctrl, enqueued := newControllerForCertExpiryEvents(t)
			tc.fire(ctrl)
			assert.ElementsMatch(t, tc.want, *enqueued)
		})
	}
}

func newControllerForCertExpiryEvents(t *testing.T) (*Controller, *[]string) {
	t.Helper()
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	for _, pool := range []*mcfgv1.MachineConfigPool{
		helpers.NewMachineConfigPool("master", nil, helpers.MasterSelector, "v1"),
		helpers.NewMachineConfigPool("worker", nil, helpers.WorkerSelector, "v1"),
	} {
		require.NoError(t, indexer.Add(pool))
	}

	enqueued := &[]string{}
	ctrl := &Controller{
		mcpLister: mcfglistersv1.NewMachineConfigPoolLister(indexer),
		enqueueMachineConfigPool: func(pool *mcfgv1.MachineConfigPool) {
			*enqueued = append(*enqueued, pool.Name)
		},
	}
	return ctrl, enqueued
}

func controllerConfigWithCerts(name string, certs ...mcfgv1.ControllerCertificate) *mcfgv1.ControllerConfig {
	return &mcfgv1.ControllerConfig{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: mcfgv1.ControllerConfigStatus{
			ControllerCertificates: certs,
		},
	}
}
