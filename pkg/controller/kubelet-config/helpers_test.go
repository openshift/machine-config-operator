package kubeletconfig

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubeletconfigv1beta1 "k8s.io/kubelet/config/v1beta1"
	kubeletypes "k8s.io/kubernetes/pkg/kubelet/types"

	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	mcfgclientfake "github.com/openshift/client-go/machineconfiguration/clientset/versioned/fake"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	corev1 "k8s.io/api/core/v1"
)

func TestWrapErrorWithCondition(t *testing.T) {
	tests := []struct {
		name            string
		err             error
		args            []interface{}
		expectedType    mcfgv1.KubeletConfigStatusConditionType
		expectedStatus  corev1.ConditionStatus
		expectedMessage string
	}{
		{
			name:            "error without args produces KubeletConfigAccepted condition with status False",
			err:             fmt.Errorf("KubeletConfiguration: swapBehavior is not allowed to be set, but contains: LimitedSwap"),
			args:            nil,
			expectedType:    mcfgv1.KubeletConfigAccepted,
			expectedStatus:  corev1.ConditionFalse,
			expectedMessage: "Error: KubeletConfiguration: swapBehavior is not allowed to be set, but contains: LimitedSwap",
		},
		{
			name:            "error with formatted args produces KubeletConfigAccepted condition with status False",
			err:             fmt.Errorf("validation failed"),
			args:            []interface{}{"Failed to validate %s: %v", "kubelet config", "invalid field"},
			expectedType:    mcfgv1.KubeletConfigAccepted,
			expectedStatus:  corev1.ConditionFalse,
			expectedMessage: "Failed to validate kubelet config: invalid field",
		},
		{
			name:            "nil error produces KubeletConfigAccepted condition with status True",
			err:             nil,
			args:            nil,
			expectedType:    mcfgv1.KubeletConfigAccepted,
			expectedStatus:  corev1.ConditionTrue,
			expectedMessage: "Success",
		},
		{
			name:            "nil error with args still produces KubeletConfigAccepted condition with status True",
			err:             nil,
			args:            []interface{}{"Custom success message"},
			expectedType:    mcfgv1.KubeletConfigAccepted,
			expectedStatus:  corev1.ConditionTrue,
			expectedMessage: "Custom success message",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			condition := wrapErrorWithCondition(tt.err, tt.args...)

			if condition.Type != tt.expectedType {
				t.Errorf("expected condition type %v, got %v", tt.expectedType, condition.Type)
			}

			if condition.Status != tt.expectedStatus {
				t.Errorf("expected condition status %v, got %v", tt.expectedStatus, condition.Status)
			}

			if condition.Message != tt.expectedMessage {
				t.Errorf("expected message %q, got %q", tt.expectedMessage, condition.Message)
			}
		})
	}
}

func TestLegacyConditionFromAccepted(t *testing.T) {
	tests := []struct {
		name         string
		input        mcfgv1.KubeletConfigCondition
		expectedType mcfgv1.KubeletConfigStatusConditionType
		expectedMsg  string
	}{
		{
			name:         "accepted True maps to Success True",
			input:        mcfgv1.KubeletConfigCondition{Type: mcfgv1.KubeletConfigAccepted, Status: corev1.ConditionTrue, Message: "Success"},
			expectedType: mcfgv1.KubeletConfigSuccess,
			expectedMsg:  "Success",
		},
		{
			name:         "accepted False maps to Failure True",
			input:        mcfgv1.KubeletConfigCondition{Type: mcfgv1.KubeletConfigAccepted, Status: corev1.ConditionFalse, Message: "Error: validation failed"},
			expectedType: mcfgv1.KubeletConfigFailure,
			expectedMsg:  "Error: validation failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			legacy := legacyConditionFromAccepted(tt.input)
			require.Equal(t, tt.expectedType, legacy.Type)
			require.Equal(t, corev1.ConditionTrue, legacy.Status)
			require.Equal(t, tt.expectedMsg, legacy.Message)
		})
	}
}

// TestReserveSystemCPUs tests that when reservedSystemCPUs is set,
// the systemReservedCgroup is cleared and system-reserved enforcement keys are removed
// from enforceNodeAllocatable while preserving other user-provided values.
func TestReserveSystemCPUs(t *testing.T) {
	testCases := []struct {
		name                              string
		reservedSystemCPUs                string
		initialSystemReservedCgroup       string
		initialEnforceNodeAllocatable     []string
		expectedSystemReservedCgroup      string
		expectedEnforceNodeAllocatable    []string
		shouldDisableSystemReservedCgroup bool
	}{
		{
			name:                              "reservedSystemCPUs set - should disable systemReservedCgroup",
			reservedSystemCPUs:                "0-1",
			initialSystemReservedCgroup:       "/system.slice",
			initialEnforceNodeAllocatable:     []string{kubeletypes.NodeAllocatableEnforcementKey, kubeletypes.SystemReservedCompressibleEnforcementKey},
			expectedSystemReservedCgroup:      "",
			expectedEnforceNodeAllocatable:    []string{kubeletypes.NodeAllocatableEnforcementKey},
			shouldDisableSystemReservedCgroup: true,
		},
		{
			name:                              "reservedSystemCPUs not set - should preserve systemReservedCgroup",
			reservedSystemCPUs:                "",
			initialSystemReservedCgroup:       "/system.slice",
			initialEnforceNodeAllocatable:     []string{kubeletypes.NodeAllocatableEnforcementKey, kubeletypes.SystemReservedCompressibleEnforcementKey},
			expectedSystemReservedCgroup:      "/system.slice",
			expectedEnforceNodeAllocatable:    []string{kubeletypes.NodeAllocatableEnforcementKey, kubeletypes.SystemReservedCompressibleEnforcementKey},
			shouldDisableSystemReservedCgroup: false,
		},
		{
			name:                              "reservedSystemCPUs set with empty systemReservedCgroup",
			reservedSystemCPUs:                "0-3",
			initialSystemReservedCgroup:       "",
			initialEnforceNodeAllocatable:     []string{kubeletypes.NodeAllocatableEnforcementKey},
			expectedSystemReservedCgroup:      "",
			expectedEnforceNodeAllocatable:    []string{kubeletypes.NodeAllocatableEnforcementKey},
			shouldDisableSystemReservedCgroup: true,
		},
		{
			name:                              "reservedSystemCPUs set with kube-reserved - should preserve kube-reserved",
			reservedSystemCPUs:                "0-1",
			initialSystemReservedCgroup:       "/system.slice",
			initialEnforceNodeAllocatable:     []string{kubeletypes.NodeAllocatableEnforcementKey, kubeletypes.KubeReservedEnforcementKey},
			expectedSystemReservedCgroup:      "",
			expectedEnforceNodeAllocatable:    []string{kubeletypes.NodeAllocatableEnforcementKey, kubeletypes.KubeReservedEnforcementKey},
			shouldDisableSystemReservedCgroup: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Setup: Create a base kubelet configuration with the initial values
			originalKubeConfig := &kubeletconfigv1beta1.KubeletConfiguration{
				ReservedSystemCPUs:     tc.reservedSystemCPUs,
				SystemReservedCgroup:   tc.initialSystemReservedCgroup,
				EnforceNodeAllocatable: tc.initialEnforceNodeAllocatable,
			}

			// Create a KubeletConfig CR (can be nil for this test)
			kubeletConfig := &mcfgv1.KubeletConfig{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-kubelet-config",
				},
				Spec: mcfgv1.KubeletConfigSpec{},
			}

			kubeletIgnition, _, _, _, err := generateKubeletIgnFiles(kubeletConfig, originalKubeConfig, "", false)
			require.NoError(t, err, "generateKubeletIgnFiles should not return an error")
			require.NotNil(t, kubeletIgnition, "kubelet ignition file should not be nil")

			contents, err := ctrlcommon.DecodeIgnitionFileContents(kubeletIgnition.Contents.Source, kubeletIgnition.Contents.Compression)
			require.NoError(t, err, "decoding ignition file contents should succeed")

			decodedConfig, err := DecodeKubeletConfig(contents)
			require.NoError(t, err, "decoding kubelet config should succeed")

			require.Equal(t, tc.expectedSystemReservedCgroup, decodedConfig.SystemReservedCgroup,
				"systemReservedCgroup should be %q but got %q", tc.expectedSystemReservedCgroup, decodedConfig.SystemReservedCgroup)

			require.Equal(t, tc.expectedEnforceNodeAllocatable, decodedConfig.EnforceNodeAllocatable,
				"enforceNodeAllocatable should be %v but got %v", tc.expectedEnforceNodeAllocatable, decodedConfig.EnforceNodeAllocatable)

			require.Equal(t, tc.reservedSystemCPUs, decodedConfig.ReservedSystemCPUs,
				"reservedSystemCPUs should be %q but got %q", tc.reservedSystemCPUs, decodedConfig.ReservedSystemCPUs)
		})
	}
}

// TestCGroupKubeletConfigSpec tests that generateKubeletIgnFiles
// properly merges user-provided kubelet configuration with the original config.
func TestCGroupKubeletConfigSpec(t *testing.T) {
	// Setup: Create a base kubelet configuration
	originalKubeConfig := &kubeletconfigv1beta1.KubeletConfiguration{
		MaxPods:                110,
		ReservedSystemCPUs:     "0-1",
		SystemReservedCgroup:   "/system.slice",
		EnforceNodeAllocatable: []string{kubeletypes.NodeAllocatableEnforcementKey, kubeletypes.SystemReservedCompressibleEnforcementKey},
	}

	// Setup: Create user-provided kubelet configuration with reservedSystemCPUs
	userKubeletConfig := &kubeletconfigv1beta1.KubeletConfiguration{
		MaxPods:            250,
		ReservedSystemCPUs: "0-3", // User wants to reserve more CPUs
	}

	// Encode the user config
	userKubeletConfigRaw, err := EncodeKubeletConfig(userKubeletConfig, kubeletconfigv1beta1.SchemeGroupVersion, runtime.ContentTypeYAML)
	require.NoError(t, err)

	// Create a KubeletConfig CR with user config
	kubeletConfig := &mcfgv1.KubeletConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-kubelet-config",
		},
		Spec: mcfgv1.KubeletConfigSpec{
			KubeletConfig: &runtime.RawExtension{
				Raw: userKubeletConfigRaw,
			},
		},
	}

	// Execute: Generate the kubelet ignition files
	kubeletIgnition, _, _, _, err := generateKubeletIgnFiles(kubeletConfig, originalKubeConfig, "", false)
	require.NoError(t, err, "generateKubeletIgnFiles should not return an error")
	require.NotNil(t, kubeletIgnition, "kubelet ignition file should not be nil")

	// Verify: Decode the generated kubelet configuration from the ignition file
	contents, err := ctrlcommon.DecodeIgnitionFileContents(kubeletIgnition.Contents.Source, kubeletIgnition.Contents.Compression)
	require.NoError(t, err, "decoding ignition file contents should succeed")

	// Parse the YAML contents back into a KubeletConfiguration
	decodedConfig, err := DecodeKubeletConfig(contents)
	require.NoError(t, err, "decoding kubelet config should succeed")

	// Verify: Check that user config was merged (MaxPods should be from user config)
	require.Equal(t, int32(250), decodedConfig.MaxPods,
		"MaxPods should be 250 from user config but got %d", decodedConfig.MaxPods)

	// Verify: Check that reservedSystemCPUs was merged from user config
	require.Equal(t, "0-3", decodedConfig.ReservedSystemCPUs,
		"reservedSystemCPUs should be 0-3 from user config but got %q", decodedConfig.ReservedSystemCPUs)

	// Verify: Check that systemReservedCgroup was cleared (since reservedSystemCPUs is set)
	require.Equal(t, "", decodedConfig.SystemReservedCgroup,
		"systemReservedCgroup should be empty when reservedSystemCPUs is set but got %q", decodedConfig.SystemReservedCgroup)

	// Verify: Check that enforceNodeAllocatable was set to only ["pods"]
	require.Equal(t, []string{kubeletypes.NodeAllocatableEnforcementKey}, decodedConfig.EnforceNodeAllocatable,
		"enforceNodeAllocatable should be [pods] when reservedSystemCPUs is set but got %v", decodedConfig.EnforceNodeAllocatable)
}

// TestEmptyStringOverride tests that when a user explicitly
// sets systemReservedCgroup to an empty string
func TestEmptyStringOverride(t *testing.T) {
	originalKubeConfig := &kubeletconfigv1beta1.KubeletConfiguration{
		MaxPods:                110,
		SystemReservedCgroup:   "/system.slice",
		EnforceNodeAllocatable: []string{kubeletypes.NodeAllocatableEnforcementKey, kubeletypes.SystemReservedCompressibleEnforcementKey},
	}

	userKubeletConfig := &kubeletconfigv1beta1.KubeletConfiguration{
		MaxPods:                100,
		SystemReservedCgroup:   "",                                                  // User explicitly wants to clear this
		EnforceNodeAllocatable: []string{kubeletypes.NodeAllocatableEnforcementKey}, // User only wants pods enforcement
	}

	userKubeletConfigRaw, err := EncodeKubeletConfig(userKubeletConfig, kubeletconfigv1beta1.SchemeGroupVersion, runtime.ContentTypeYAML)
	require.NoError(t, err)

	kubeletConfig := &mcfgv1.KubeletConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-empty-override",
		},
		Spec: mcfgv1.KubeletConfigSpec{
			KubeletConfig: &runtime.RawExtension{
				Raw: userKubeletConfigRaw,
			},
		},
	}

	kubeletIgnition, _, _, _, err := generateKubeletIgnFiles(kubeletConfig, originalKubeConfig, "", false)
	require.NoError(t, err, "generateKubeletIgnFiles should not return an error")
	require.NotNil(t, kubeletIgnition, "kubelet ignition file should not be nil")

	contents, err := ctrlcommon.DecodeIgnitionFileContents(kubeletIgnition.Contents.Source, kubeletIgnition.Contents.Compression)
	require.NoError(t, err, "decoding ignition file contents should succeed")

	decodedConfig, err := DecodeKubeletConfig(contents)
	require.NoError(t, err, "decoding kubelet config should succeed")

	require.Equal(t, int32(100), decodedConfig.MaxPods,
		"MaxPods should be 100 from user config but got %d", decodedConfig.MaxPods)

	// Verify: Check that systemReservedCgroup was set to empty string (not ignored)
	// This is the critical test - the empty string should override the default "/system.slice"
	require.Equal(t, "", decodedConfig.SystemReservedCgroup,
		"systemReservedCgroup should be empty string (overriding default) but got %q", decodedConfig.SystemReservedCgroup)

	require.Equal(t, []string{kubeletypes.NodeAllocatableEnforcementKey}, decodedConfig.EnforceNodeAllocatable,
		"enforceNodeAllocatable should be [pods] from user config but got %v", decodedConfig.EnforceNodeAllocatable)
}

// TestPartialUserConfig tests the bug scenario where:
// - Base config has systemReservedCgroup="/system.slice" and enforceNodeAllocatable with system-reserved-compressible
// - User provides custom config that doesn't mention systemReservedCgroup at all (e.g., only sets maxPods)
// - Expected: systemReservedCgroup should be preserved from base config (not cleared)
// This prevents validation error: "systemReservedCgroup must be specified when system-reserved is in enforceNodeAllocatable"
func TestPartialUserConfig(t *testing.T) {
	originalKubeConfig := &kubeletconfigv1beta1.KubeletConfiguration{
		MaxPods:                110,
		SystemReservedCgroup:   "/system.slice",
		EnforceNodeAllocatable: []string{kubeletypes.NodeAllocatableEnforcementKey, kubeletypes.SystemReservedCompressibleEnforcementKey},
	}

	// User only sets maxPods, doesn't mention systemReservedCgroup or enforceNodeAllocatable
	userKubeletConfig := &kubeletconfigv1beta1.KubeletConfiguration{
		MaxPods: 200,
	}

	userKubeletConfigRaw, err := EncodeKubeletConfig(userKubeletConfig, kubeletconfigv1beta1.SchemeGroupVersion, runtime.ContentTypeYAML)
	require.NoError(t, err)

	kubeletConfig := &mcfgv1.KubeletConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-partial-config",
		},
		Spec: mcfgv1.KubeletConfigSpec{
			KubeletConfig: &runtime.RawExtension{
				Raw: userKubeletConfigRaw,
			},
		},
	}

	kubeletIgnition, _, _, _, err := generateKubeletIgnFiles(kubeletConfig, originalKubeConfig, "", false)
	require.NoError(t, err, "generateKubeletIgnFiles should not return an error")
	require.NotNil(t, kubeletIgnition, "kubelet ignition file should not be nil")

	contents, err := ctrlcommon.DecodeIgnitionFileContents(kubeletIgnition.Contents.Source, kubeletIgnition.Contents.Compression)
	require.NoError(t, err, "decoding ignition file contents should succeed")

	decodedConfig, err := DecodeKubeletConfig(contents)
	require.NoError(t, err, "decoding kubelet config should succeed")

	// Verify: maxPods was updated
	require.Equal(t, int32(200), decodedConfig.MaxPods,
		"MaxPods should be 200 from user config but got %d", decodedConfig.MaxPods)

	// Verify: systemReservedCgroup was preserved from base config (not cleared)
	require.Equal(t, "/system.slice", decodedConfig.SystemReservedCgroup,
		"systemReservedCgroup should be preserved as /system.slice from base config but got %q", decodedConfig.SystemReservedCgroup)

	// Verify: enforceNodeAllocatable was preserved from base config
	require.Equal(t, []string{kubeletypes.NodeAllocatableEnforcementKey, kubeletypes.SystemReservedCompressibleEnforcementKey}, decodedConfig.EnforceNodeAllocatable,
		"enforceNodeAllocatable should be preserved from base config but got %v", decodedConfig.EnforceNodeAllocatable)
}

func TestSystemCgroupsMismatch(t *testing.T) {
	originalKubeConfig := &kubeletconfigv1beta1.KubeletConfiguration{
		MaxPods:                110,
		SystemReservedCgroup:   "/system.slice",
		EnforceNodeAllocatable: []string{kubeletypes.NodeAllocatableEnforcementKey, kubeletypes.SystemReservedCompressibleEnforcementKey},
	}

	userKubeletConfig := &kubeletconfigv1beta1.KubeletConfiguration{
		SystemCgroups: "/foo.slice",
	}

	userKubeletConfigRaw, err := EncodeKubeletConfig(userKubeletConfig, kubeletconfigv1beta1.SchemeGroupVersion, runtime.ContentTypeYAML)
	require.NoError(t, err)

	kubeletConfig := &mcfgv1.KubeletConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-systemcgroups-mismatch",
		},
		Spec: mcfgv1.KubeletConfigSpec{
			KubeletConfig: &runtime.RawExtension{
				Raw: userKubeletConfigRaw,
			},
		},
	}

	_, _, _, _, err = generateKubeletIgnFiles(kubeletConfig, originalKubeConfig, "", false)
	require.Error(t, err, "generateKubeletIgnFiles should return an error for mismatched cgroups")
	require.Contains(t, err.Error(), "systemReservedCgroup (/system.slice) must match systemCgroups (/foo.slice)",
		"error message should indicate cgroup mismatch")
}

func TestSystemGomaxprocsBehaviorEnvFile(t *testing.T) {
	tests := []struct {
		name     string
		behavior mcfgv1.GomaxprocsBehaviorType
		expected string
	}{
		{
			name:     "Autosize behavior sets env var",
			behavior: mcfgv1.GomaxprocsBehaviorAutosize,
			expected: "SYSTEM_GOMAXPROCS_BEHAVIOR=Autosize",
		},
		{
			name:     "Disabled behavior sets env var",
			behavior: mcfgv1.GomaxprocsBehaviorDisabled,
			expected: "SYSTEM_GOMAXPROCS_BEHAVIOR=Disabled",
		},
		{
			name:     "Empty behavior does not create env file",
			behavior: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ignFile := createSystemGomaxprocsIgnition(tt.behavior)
			if tt.expected == "" {
				require.Nil(t, ignFile)
				return
			}
			require.NotNil(t, ignFile)

			contents, err := ctrlcommon.DecodeIgnitionFileContents(ignFile.Contents.Source, ignFile.Contents.Compression)
			require.NoError(t, err)
			require.Equal(t, tt.expected+"\n", string(contents))
		})
	}
}

func TestSystemGomaxprocsGenerateKubeletIgnFiles(t *testing.T) {
	originalKubeConfig := &kubeletconfigv1beta1.KubeletConfiguration{
		MaxPods: 110,
	}
	kubeletConfig := &mcfgv1.KubeletConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-gomaxprocs",
		},
		Spec: mcfgv1.KubeletConfigSpec{},
	}

	// systemGomaxprocsBehavior must not override the pool's node-sizing settings.
	_, _, nodeSizingIgn, systemGomaxprocsIgn, err := generateKubeletIgnFiles(kubeletConfig, originalKubeConfig, mcfgv1.GomaxprocsBehaviorAutosize, false)
	require.NoError(t, err)
	require.Nil(t, nodeSizingIgn)
	require.NotNil(t, systemGomaxprocsIgn)

	contents, err := ctrlcommon.DecodeIgnitionFileContents(systemGomaxprocsIgn.Contents.Source, systemGomaxprocsIgn.Contents.Compression)
	require.NoError(t, err)
	require.Equal(t, "SYSTEM_GOMAXPROCS_BEHAVIOR=Autosize\n", string(contents))

	// Without systemGomaxprocsBehavior and no autoSizingReserved, no env files are generated.
	_, _, nodeSizingIgn, systemGomaxprocsIgn, err = generateKubeletIgnFiles(kubeletConfig, originalKubeConfig, "", false)
	require.NoError(t, err)
	require.Nil(t, nodeSizingIgn)
	require.Nil(t, systemGomaxprocsIgn)

	// autoSizingReserved + systemGomaxprocsBehavior both set
	autoSize := true
	kubeletConfigBoth := &mcfgv1.KubeletConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-gomaxprocs-with-autosizing",
		},
		Spec: mcfgv1.KubeletConfigSpec{
			AutoSizingReserved: &autoSize,
		},
	}
	_, _, nodeSizingIgn, systemGomaxprocsIgn, err = generateKubeletIgnFiles(kubeletConfigBoth, originalKubeConfig, mcfgv1.GomaxprocsBehaviorAutosize, false)
	require.NoError(t, err)
	require.NotNil(t, nodeSizingIgn)
	require.NotNil(t, systemGomaxprocsIgn)

	bothContents, err := ctrlcommon.DecodeIgnitionFileContents(nodeSizingIgn.Contents.Source, nodeSizingIgn.Contents.Compression)
	require.NoError(t, err)
	bothStr := string(bothContents)
	require.Contains(t, bothStr, "NODE_SIZING_ENABLED=true")
	require.Contains(t, bothStr, "SYSTEM_RESERVED_MEMORY=")
	require.Contains(t, bothStr, "SYSTEM_RESERVED_CPU=")
	require.Contains(t, bothStr, "SYSTEM_RESERVED_ES=")

	systemGomaxprocsContents, err := ctrlcommon.DecodeIgnitionFileContents(systemGomaxprocsIgn.Contents.Source, systemGomaxprocsIgn.Contents.Compression)
	require.NoError(t, err)
	require.Equal(t, "SYSTEM_GOMAXPROCS_BEHAVIOR=Autosize\n", string(systemGomaxprocsContents))
}

func TestConflictingKubeletConfig(t *testing.T) {
	pool := &mcfgv1.MachineConfigPool{
		ObjectMeta: metav1.ObjectMeta{
			Name: "worker",
			UID:  "worker-uid",
			Labels: map[string]string{
				"pools.operator.machineconfiguration.openshift.io/worker": "",
			},
		},
	}
	older := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	newer := older.Add(time.Hour)
	empty := ""
	one := "1"
	baseKey := "99-worker-generated-kubelet"

	owner := kubeletConfigForConflictTest("set-pids-limit", older, &empty, baseKey)
	later := kubeletConfigForConflictTest("auto-sizing-reserved", newer, &empty)
	client := mcfgclientfake.NewSimpleClientset(owner, later)

	got, err := conflictingKubeletConfig(pool, client, later, baseKey)
	require.NoError(t, err)
	require.Equal(t, "set-pids-limit", got)

	got, err = conflictingKubeletConfig(pool, client, owner, baseKey)
	require.NoError(t, err)
	require.Empty(t, got)

	distinct := kubeletConfigForConflictTest("extra-max-pods", newer, &one)
	client = mcfgclientfake.NewSimpleClientset(owner, distinct)
	got, err = conflictingKubeletConfig(pool, client, distinct, "99-worker-generated-kubelet-1")
	require.NoError(t, err)
	require.Empty(t, got)

	finalizerOwner := kubeletConfigForConflictTest("set-pids-limit", older, nil, baseKey)
	client = mcfgclientfake.NewSimpleClientset(finalizerOwner, later)
	got, err = conflictingKubeletConfig(pool, client, later, baseKey)
	require.NoError(t, err)
	require.Equal(t, "set-pids-limit", got)

	otherPool := kubeletConfigForConflictTest("master-only", older, &empty, "99-master-generated-kubelet")
	otherPool.Spec.MachineConfigPoolSelector = &metav1.LabelSelector{
		MatchLabels: map[string]string{
			"pools.operator.machineconfiguration.openshift.io/master": "",
		},
	}
	client = mcfgclientfake.NewSimpleClientset(otherPool, later)
	got, err = conflictingKubeletConfig(pool, client, later, baseKey)
	require.NoError(t, err)
	require.Empty(t, got)

	sameTimeA := kubeletConfigForConflictTest("a-config", older, &empty, baseKey)
	sameTimeB := kubeletConfigForConflictTest("b-config", older, &empty, baseKey)
	client = mcfgclientfake.NewSimpleClientset(sameTimeA, sameTimeB)
	got, err = conflictingKubeletConfig(pool, client, sameTimeB, baseKey)
	require.NoError(t, err)
	require.Equal(t, "a-config", got)
	got, err = conflictingKubeletConfig(pool, client, sameTimeA, baseKey)
	require.NoError(t, err)
	require.Empty(t, got)

	deprecatedKey := getManagedKubeletConfigKeyDeprecated(pool)
	client = mcfgclientfake.NewSimpleClientset(owner, later)
	got, err = conflictingKubeletConfig(pool, client, later, deprecatedKey)
	require.NoError(t, err)
	require.Equal(t, "set-pids-limit", got)

	invalid := kubeletConfigForConflictTest("invalid-selector", newer, &empty)
	invalid.Spec.MachineConfigPoolSelector = &metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{{
			Key:      "pools.operator.machineconfiguration.openshift.io/worker",
			Operator: "BadOperator",
		}},
	}
	client = mcfgclientfake.NewSimpleClientset(owner, invalid)
	_, err = conflictingKubeletConfig(pool, client, invalid, baseKey)
	require.Error(t, err)

	require.Equal(t,
		`KubeletConfig "auto-sizing-reserved" conflicts with KubeletConfig "set-pids-limit" in pool "worker": both resolve to MachineConfig "99-worker-generated-kubelet". A KubeletConfig should target a single pool; narrow the selector or merge the settings into one KubeletConfig.`,
		kubeletConfigConflictMessage("auto-sizing-reserved", "set-pids-limit", "worker", baseKey),
	)
}

func kubeletConfigForConflictTest(name string, created time.Time, suffix *string, finalizers ...string) *mcfgv1.KubeletConfig {
	kc := &mcfgv1.KubeletConfig{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			CreationTimestamp: metav1.NewTime(created),
			Finalizers:        finalizers,
		},
		Spec: mcfgv1.KubeletConfigSpec{
			MachineConfigPoolSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					"pools.operator.machineconfiguration.openshift.io/worker": "",
				},
			},
		},
	}
	if suffix != nil {
		kc.Annotations = map[string]string{ctrlcommon.MCNameSuffixAnnotationKey: *suffix}
	}
	return kc
}
