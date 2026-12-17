package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coreos/go-semver/semver"
	ign2 "github.com/coreos/ignition/config/v2_2"
	ign3_1 "github.com/coreos/ignition/v2/config/v3_1"
	ign3_2 "github.com/coreos/ignition/v2/config/v3_2"
	ign3_3 "github.com/coreos/ignition/v2/config/v3_3"
	ign3_4 "github.com/coreos/ignition/v2/config/v3_4"
	ign3_5 "github.com/coreos/ignition/v2/config/v3_5"
	ign3_6 "github.com/coreos/ignition/v2/config/v3_6"
	ign3types "github.com/coreos/ignition/v2/config/v3_6/types"
	yaml "github.com/ghodss/yaml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	configv1 "github.com/openshift/api/config/v1"
	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	routev1 "github.com/openshift/api/route/v1"
	mcfgfake "github.com/openshift/client-go/machineconfiguration/clientset/versioned/fake"
	routefake "github.com/openshift/client-go/route/clientset/versioned/fake"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	daemonconsts "github.com/openshift/machine-config-operator/pkg/daemon/constants"
)

const (
	testPool   = "test-pool"
	testConfig = "test-config"
	testDir    = "./testdata"
)

func parseIgnitionByVersion(raw []byte, version *semver.Version) (string, error) {
	switch {
	case version.Major == 2:
		cfg, _, err := ign2.Parse(raw)
		return cfg.Ignition.Version, err
	case version.Equal(*semver.New("3.1.0")):
		cfg, _, err := ign3_1.Parse(raw)
		return cfg.Ignition.Version, err
	case version.Equal(*semver.New("3.2.0")):
		cfg, _, err := ign3_2.Parse(raw)
		return cfg.Ignition.Version, err
	case version.Equal(*semver.New("3.3.0")):
		cfg, _, err := ign3_3.Parse(raw)
		return cfg.Ignition.Version, err
	case version.Equal(*semver.New("3.4.0")):
		cfg, _, err := ign3_4.Parse(raw)
		return cfg.Ignition.Version, err
	case version.Equal(*semver.New("3.5.0")):
		cfg, _, err := ign3_5.Parse(raw)
		return cfg.Ignition.Version, err
	case version.Equal(*semver.New("3.6.0")):
		cfg, _, err := ign3_6.Parse(raw)
		return cfg.Ignition.Version, err
	default:
		return "", fmt.Errorf("unsupported test version %s", version)
	}
}

func TestStringEncode(t *testing.T) {
	inp := "Hello, world!"
	exp := "data:,Hello%2C%20world!"
	enc := getEncodedContent(inp)
	if exp != enc {
		t.Errorf("string encode failed. exp: %s, got: %s", exp, enc)
	}
}

func TestEncapsulated(t *testing.T) {
	mcPath := filepath.Join(testDir, "machine-configs", testConfig+".yaml")
	mcData, err := os.ReadFile(mcPath)
	assert.Nil(t, err)
	mc := new(mcfgv1.MachineConfig)
	err = yaml.Unmarshal([]byte(mcData), mc)
	assert.Nil(t, err)
	mcIgnCfg, err := ctrlcommon.ParseAndConvertConfig(mc.Spec.Config.Raw)
	if err != nil {
		t.Errorf("decoding Ignition Config failed: %s", err)
	}
	assert.Equal(t, 1, len(mcIgnCfg.Storage.Files))
	assert.Equal(t, mcIgnCfg.Storage.Files[0].Path, "/etc/coreos/update.conf")

	origMc := mc.DeepCopy()
	origIgnCfg, err := ctrlcommon.ParseAndConvertConfig(origMc.Spec.Config.Raw)
	if err != nil {
		t.Errorf("decoding Ignition Config failed: %s", err)
	}
	// Pass a nil config to test the fallback path
	err = appendEncapsulated(&mcIgnCfg, mc, nil)
	if err != nil {
		t.Errorf("converting MachineConfig to raw Ignition config failed: %s", err)
	}
	assert.Equal(t, 1, len(origIgnCfg.Storage.Files))
	assert.Equal(t, 2, len(mcIgnCfg.Storage.Files))
	assert.Equal(t, mcIgnCfg.Storage.Files[0].Path, "/etc/coreos/update.conf")
	assert.Equal(t, mcIgnCfg.Storage.Files[1].Path, daemonconsts.MachineConfigEncapsulatedPath)

	vers := []*semver.Version{
		semver.New("3.6.0"), semver.New("3.5.0"), semver.New("3.4.0"), semver.New("3.3.0"),
		semver.New("3.2.0"), semver.New("3.1.0"), semver.New("2.2.0"),
	}
	t.Logf("vers: %v\n", vers)
	for _, v := range vers {
		mcIgnCfg, err = ctrlcommon.ParseAndConvertConfig(mc.Spec.Config.Raw)
		assert.Nil(t, err)
		err = appendEncapsulated(&mcIgnCfg, mc, v)
		if err != nil {
			t.Errorf("converting MachineConfig to raw Ignition config failed: %s", err)
		}
		assert.Equal(t, 1, len(origIgnCfg.Storage.Files))
		assert.Equal(t, 2, len(mcIgnCfg.Storage.Files))
		assert.Equal(t, mcIgnCfg.Storage.Files[0].Path, "/etc/coreos/update.conf")
		encapF := &mcIgnCfg.Storage.Files[1]
		assert.Equal(t, encapF.Path, daemonconsts.MachineConfigEncapsulatedPath)
		encapSource := *encapF.Contents.Source
		dataPrefix := "data:,"
		assert.True(t, strings.HasPrefix(encapSource, dataPrefix))
		encapEncoded := encapSource[len(dataPrefix):]
		encapDataStr, err := url.PathUnescape(encapEncoded)
		assert.Nil(t, err)
		t.Logf("encapData: %s", encapDataStr)
		encapData := []byte(encapDataStr)
		var mc mcfgv1.MachineConfig
		err = json.Unmarshal(encapData, &mc)
		assert.Nil(t, err)
		parsedVersion, err := parseIgnitionByVersion(mc.Spec.Config.Raw, v)
		assert.Nil(t, err)
		assert.Equal(t, v.String(), parsedVersion)
	}
}

// TestBootstrapServer tests the behavior of the machine config server
// when it's running in bootstrap mode.
// The test does the following:
//
//  1. Fetch the MachineConfigPool from the testdata.
//  2. Fetch the MachineConfig from the testdata.
//  3. Manually update the ignition config from Step 2 by adding
//     the NodeAnnotations file, the kubeconfig file (which is read
//     from the testdata). This Ignition config is then
//     labeled as expected Ignition config.
//  4. Call the Bootstrap GetConfig method by passing the reference to the
//     MachineConfigPool present in the testdata folder.
//  5. Compare the Ignition configs from Step 3 and Step 4.
func TestBootstrapServer(t *testing.T) {
	mp, err := getTestMachineConfigPool()
	if err != nil {
		t.Fatal(err)
	}

	mcPath := filepath.Join(testDir, "machine-configs", testConfig+".yaml")
	mcData, err := os.ReadFile(mcPath)
	if err != nil {
		t.Fatalf("unexpected error while reading machine-config: %s, err: %v", mcPath, err)
	}

	mc := new(mcfgv1.MachineConfig)
	err = yaml.Unmarshal([]byte(mcData), mc)
	if err != nil {
		t.Fatalf("unexpected error while unmarshaling machine-config: %s, err: %v", mcPath, err)
	}
	mcIgnCfg, err := ctrlcommon.ParseAndConvertConfig(mc.Spec.Config.Raw)
	if err != nil {
		t.Errorf("decoding Ignition Config failed: %s", err)
	}

	// add new files, units in the expected Ignition.
	kc, _, err := getKubeConfigContent()
	if err != nil {
		t.Fatal(err)
	}
	err = appendFileToIgnition(&mcIgnCfg, defaultMachineKubeConfPath, string(kc))
	if err != nil {
		t.Fatalf("unexpected error while appending file to ignition: %v", err)
	}
	anno, err := getNodeAnnotation(mp.Status.Configuration.Name, "", mc)
	if err != nil {
		t.Fatalf("unexpected error while creating annotations err: %v", err)
	}
	err = appendFileToIgnition(&mcIgnCfg, daemonconsts.InitialNodeAnnotationsFilePath, anno)
	if err != nil {
		t.Fatalf("unexpected error while appending file to ignition: %v", err)
	}

	bytes := []byte("testing")
	err = os.WriteFile(filepath.Join(testDir, "bar.crt"), bytes, 0o664)
	require.NoError(t, err)
	// initialize bootstrap server and get config.
	bs := &bootstrapServer{
		serverBaseDir:  testDir,
		kubeconfigFunc: func() ([]byte, []byte, error) { return getKubeConfigContent() },
		certs:          []string{"foo=bar.crt"},
	}
	if err != nil {
		t.Fatal(err)
	}
	res, err := bs.GetConfig(poolRequest{
		machineConfigPool: "master",
	})
	if err != nil {
		t.Fatalf("expected err to be nil, received: %v", err)
	}

	// assert on the output.
	ignCfg, err := ctrlcommon.ParseAndConvertConfig(mc.Spec.Config.Raw)
	if err != nil {
		t.Fatal(err)
	}
	resCfg, err := ctrlcommon.ParseAndConvertConfig(res.Raw)
	if err != nil {
		t.Fatal(err)
	}
	foundCertFiles := false
	for _, file := range resCfg.Storage.Files {
		if strings.Contains(file.Path, filepath.Join("/etc/docker/certs.d", "foo")) {
			foundCertFiles = true
		}
	}
	require.True(t, foundCertFiles)
	validateIgnitionFiles(t, ignCfg.Storage.Files, resCfg.Storage.Files)
	validateIgnitionSystemd(t, ignCfg.Systemd.Units, resCfg.Systemd.Units)

	// Verify bootstrap server does not write the MCS connection info file
	var foundAnnotations, foundMCSConnInfo bool
	for _, file := range resCfg.Storage.Files {
		if file.Path == daemonconsts.FirstbootMCSConnectionInfoFilePath {
			foundMCSConnInfo = true
		}
		if file.Path == daemonconsts.InitialNodeAnnotationsFilePath {
			foundAnnotations = true
		}
	}
	assert.True(t, foundAnnotations, "node annotations file should be present")
	assert.False(t, foundMCSConnInfo, "bootstrap server should not write the MCS connection info file")

	// Verify bootstrap server does not write the MCS root CA bundle either. It
	// is only useful alongside the connection info asserted above, so on its
	// own it would be a cert no code path can read.
	var foundMCSCA bool
	for _, f := range resCfg.Storage.Files {
		if f.Path == daemonconsts.FirstbootMCSRootCABundlePath {
			foundMCSCA = true
			break
		}
	}
	assert.False(t, foundMCSCA, "bootstrap server should not write the MCS root CA bundle")

	// verify bootstrap cannot serve ignition to other pool than master
	res, err = bs.GetConfig(poolRequest{
		machineConfigPool: testPool,
	})
	if err == nil {
		t.Fatalf("expected bootstrap server to not serve ignition to non-master pools")
	}
}

type mockMCPLister struct {
	pools []*mcfgv1.MachineConfigPool
}

func (mcpl *mockMCPLister) List(selector labels.Selector) (ret []*mcfgv1.MachineConfigPool, err error) {
	return mcpl.pools, nil
}

func (mcpl *mockMCPLister) Get(name string) (ret *mcfgv1.MachineConfigPool, err error) {
	if mcpl.pools == nil {
		return nil, nil
	}
	for _, pool := range mcpl.pools {
		if pool.Name == name {
			return pool, nil
		}
	}
	return nil, nil
}

type mockMCLister struct {
	configs []*mcfgv1.MachineConfig
}

func (mcpl *mockMCLister) List(selector labels.Selector) (ret []*mcfgv1.MachineConfig, err error) {
	return mcpl.configs, nil
}

func (mcpl *mockMCLister) Get(name string) (ret *mcfgv1.MachineConfig, err error) {
	if mcpl.configs == nil {
		return nil, nil
	}
	for _, pool := range mcpl.configs {
		if pool.Name == name {
			return pool, nil
		}
	}
	return nil, nil
}

type mockCCLister struct {
	configs []*mcfgv1.ControllerConfig
}

func (mcpl *mockCCLister) List(selector labels.Selector) (ret []*mcfgv1.ControllerConfig, err error) {
	return mcpl.configs, nil
}

func (mcpl *mockCCLister) Get(name string) (ret *mcfgv1.ControllerConfig, err error) {
	if mcpl.configs == nil {
		return nil, nil
	}
	for _, config := range mcpl.configs {
		if config.Name == name {
			return config, nil
		}
	}
	return nil, nil
}

// TestClusterServer tests the behavior of the machine config server
// when it's running within the cluster.
// The test does the following:
//
//  1. Fetch the MachineConfigPool from the testdata.
//  2. Fetch the MachineConfig from the testdata, call this origMC.
//  3. Manually update the ignition config from Step 2 by adding
//     the NodeAnnotations file, the kubeconfig file (which is read
//     from the testdata). This Ignition config is then
//     labeled as expected Ignition config (mc).
//  4. Use the Kubernetes fake client to Create the MachineConfigPool
//     and the MachineConfig objects from Step 1, 2 inside the cluster.
//  5. Call the Cluster GetConfig method.
//  6. Compare the Ignition configs from Step 3 and Step 5.
func TestClusterServer(t *testing.T) {
	mp, err := getTestMachineConfigPool()
	if err != nil {
		t.Fatal(err)
	}

	mcPath := filepath.Join(testDir, "machine-configs", testConfig+".yaml")
	mcData, err := os.ReadFile(mcPath)
	if err != nil {
		t.Fatalf("unexpected error while reading machine-config: %s, err: %v", mcPath, err)
	}
	origMC := new(mcfgv1.MachineConfig)
	err = yaml.Unmarshal([]byte(mcData), origMC)
	if err != nil {
		t.Fatalf("unexpected error while unmarshaling machine-config: %s, err: %v", mcPath, err)
	}

	controllerConfig := getTestControllerConfig()

	mcpLister := &mockMCPLister{
		pools: []*mcfgv1.MachineConfigPool{
			mp,
		},
	}

	mcLister := &mockMCLister{
		configs: []*mcfgv1.MachineConfig{
			origMC,
		},
	}

	ccLister := &mockCCLister{
		configs: []*mcfgv1.ControllerConfig{
			controllerConfig,
		},
	}

	// machineClient:  cs.MachineconfigurationV1(),
	csc := &clusterServer{
		machineConfigPoolLister: mcpLister,
		machineConfigLister:     mcLister,
		controllerConfigLister:  ccLister,
		kubeconfigFunc: func() ([]byte, []byte, error) {
			return getKubeConfigContent()
		},
		mcsURL:           "https://api-int.test.example.com:22623",
		mcsTLSMinVersion: "VersionTLS13",
	}

	mc := new(mcfgv1.MachineConfig)
	err = yaml.Unmarshal([]byte(mcData), mc)
	if err != nil {
		t.Fatalf("unexpected error while unmarshaling machine-config: %s, err: %v", mcPath, err)
	}
	mcIgnCfg, err := ctrlcommon.ParseAndConvertConfig(mc.Spec.Config.Raw)
	if err != nil {
		t.Errorf("decoding Ignition Config failed: %s", err)
	}

	kc, _, err := getKubeConfigContent()
	if err != nil {
		t.Fatal(err)
	}
	err = appendFileToIgnition(&mcIgnCfg, defaultMachineKubeConfPath, string(kc))
	if err != nil {
		t.Fatalf("unexpected error while appending file to ignition: %v", err)
	}
	anno, err := getNodeAnnotation(mp.Status.Configuration.Name, "", mc)
	if err != nil {
		t.Fatalf("unexpected error while creating annotations err: %v", err)
	}
	err = appendFileToIgnition(&mcIgnCfg, daemonconsts.InitialNodeAnnotationsFilePath, anno)
	if err != nil {
		t.Fatalf("unexpected error while appending file to ignition: %v", err)
	}

	res, err := csc.GetConfig(poolRequest{
		machineConfigPool: testPool,
	})
	if err != nil {
		t.Fatalf("expected err to be nil, received: %v", err)
	}

	ignCfg, err := ctrlcommon.ParseAndConvertConfig(mc.Spec.Config.Raw)
	if err != nil {
		t.Fatal(err)
	}
	resCfg, err := ctrlcommon.ParseAndConvertConfig(res.Raw)
	if err != nil {
		t.Fatal(err)
	}
	validateIgnitionFiles(t, ignCfg.Storage.Files, resCfg.Storage.Files)
	validateIgnitionSystemd(t, ignCfg.Systemd.Units, resCfg.Systemd.Units)

	// Verify cluster server writes the MCS connection info to a file rather than a node annotation
	var foundAnnotations, foundMCSConnInfo bool
	for _, file := range resCfg.Storage.Files {
		switch file.Path {
		case daemonconsts.InitialNodeAnnotationsFilePath:
			foundAnnotations = true

			contents, err := ctrlcommon.DecodeIgnitionFileContents(file.Contents.Source, file.Contents.Compression)
			require.NoError(t, err)

			var annotations map[string]string
			err = json.Unmarshal([]byte(contents), &annotations)
			require.NoError(t, err)

			// The MCS URL must not leak onto the in-cluster Node object
			for k := range annotations {
				assert.NotContains(t, k, "machineConfigServerURL", "MCS URL should not be a node annotation")
			}
		case daemonconsts.FirstbootMCSConnectionInfoFilePath:
			foundMCSConnInfo = true

			contents, err := ctrlcommon.DecodeIgnitionFileContents(file.Contents.Source, file.Contents.Compression)
			require.NoError(t, err)

			var connInfo ctrlcommon.MCSConnectionInfo
			err = json.Unmarshal([]byte(contents), &connInfo)
			require.NoError(t, err)
			assert.Equal(t, "https://api-int.test.example.com:22623", connInfo.URL)
			// The cluster's security profile floor must reach the node, so a
			// reporting client does not negotiate below what the MCS enforces
			assert.Equal(t, "VersionTLS13", connInfo.TLSMinVersion)
		}
	}
	assert.True(t, foundAnnotations, "node annotations file should be present")
	assert.True(t, foundMCSConnInfo, "cluster server should write the MCS connection info file")

	foundEncapsulated := false
	for _, f := range resCfg.Storage.Files {
		if f.Path != daemonconsts.MachineConfigEncapsulatedPath {
			continue
		}
		foundEncapsulated = true
		encapMc := new(mcfgv1.MachineConfig)
		contents, err := ctrlcommon.DecodeIgnitionFileContents(f.Contents.Source, f.Contents.Compression)
		assert.Nil(t, err)
		err = yaml.Unmarshal([]byte(contents), encapMc)
		assert.Nil(t, err)
		assert.Equal(t, encapMc.Spec.KernelArguments, mc.Spec.KernelArguments)
		assert.Equal(t, encapMc.Spec.OSImageURL, mc.Spec.OSImageURL)
	}
	if !foundEncapsulated {
		t.Errorf("missing %s", daemonconsts.MachineConfigEncapsulatedPath)
	}

	// Verify MCS root CA bundle is present in ignition config
	var foundMCSCA bool
	for _, f := range resCfg.Storage.Files {
		if f.Path == daemonconsts.FirstbootMCSRootCABundlePath {
			foundMCSCA = true
			contents, err := ctrlcommon.DecodeIgnitionFileContents(f.Contents.Source, f.Contents.Compression)
			require.NoError(t, err)
			assert.Equal(t, []byte("MCS-Root-CA-Testdata"), contents)
			break
		}
	}
	assert.True(t, foundMCSCA, "MCS root CA bundle should be present in ignition config")
}

func getKubeConfigContent() ([]byte, []byte, error) {
	return []byte("dummy-kubeconfig"), []byte("dummy-root-ca"), nil
}

func validateIgnitionFiles(t *testing.T, exp, got []ign3types.File) {
	expMap := createFileMap(exp)
	gotMap := createFileMap(got)

	encapsulatedKey := "root" + daemonconsts.MachineConfigEncapsulatedPath
	for k, v := range expMap {
		// This special value is injected
		if k == encapsulatedKey {
			continue
		}
		f, ok := gotMap[k]
		if !ok {
			t.Errorf("could not find file: %s", k)
			continue
		}
		assert.Equal(t, v, f)
	}
}

func validateIgnitionSystemd(t *testing.T, exp, got []ign3types.Unit) {
	expMap := createUnitMap(exp)
	gotMap := createUnitMap(got)

	for k, v := range expMap {
		f, ok := gotMap[k]
		if !ok {
			t.Errorf("could not find unit: %s", k)
			continue
		}
		assert.Equal(t, v, f)
	}
}

func createUnitMap(units []ign3types.Unit) map[string]ign3types.Unit {
	m := make(map[string]ign3types.Unit)
	for i := range units {
		m[units[i].Name] = units[i]
	}
	return m
}

func createFileMap(files []ign3types.File) map[string]ign3types.File {
	m := make(map[string]ign3types.File)
	for i := range files {
		file := files[i].Path
		m[file] = files[i]
	}
	return m
}

func getTestMachineConfigPool() (*mcfgv1.MachineConfigPool, error) {
	mpPath := path.Join(testDir, "machine-pools", testPool+".yaml")
	mpData, err := os.ReadFile(mpPath)
	if err != nil {
		return nil, fmt.Errorf("unexpected error while reading machine-pool: %s, err: %w", mpPath, err)
	}
	mp := new(mcfgv1.MachineConfigPool)
	err = yaml.Unmarshal(mpData, mp)
	if err != nil {
		return nil, fmt.Errorf("unexpected error while unmarshaling machine-pool: %s, err: %w", mpPath, err)
	}
	return mp, nil
}

func getTestControllerConfig() *mcfgv1.ControllerConfig {
	return &mcfgv1.ControllerConfig{
		ObjectMeta: metav1.ObjectMeta{Generation: 1, Name: "machine-config-controller"},
		Spec: mcfgv1.ControllerConfigSpec{
			KubeAPIServerServingCAData: []byte("Testdata"),
			RootCAData:                 []byte("MCS-Root-CA-Testdata"),
		},
	}
}

func TestKubeconfigFromSecret(t *testing.T) {
	tests := []struct {
		SecretPath string
		TestURL    string
		Error      bool
	}{{
		SecretPath: testDir,
		TestURL:    "api.tt.testing",
	}, {
		SecretPath: "BADPATH",
		TestURL:    "api.tt.testing",
		Error:      true,
	}, {
		SecretPath: testDir,
		Error:      true,
	}}
	for idx, test := range tests {
		t.Run(fmt.Sprintf("case#%d", idx), func(t *testing.T) {
			desc := fmt.Sprintf("SecretPath(%#v), TestAPIUrl(%#v)", test.SecretPath, test.TestURL)
			kc, ca, err := kubeconfigFromSecret(test.SecretPath, test.TestURL, nil)
			if err != nil {
				if !test.Error {
					t.Fatalf("%s failed %s", desc, err.Error())
				} else {
					return
				}
			}

			if kc == nil {
				t.Fatalf("Generated kubeconfig is nil")
			}

			if ca == nil {
				t.Fatalf("Certificate data is nil")
			}

			str := fmt.Sprintf("%s", kc)
			if str == "" || len(str) == 0 {
				t.Fatalf("Error converting kubeconfig yaml to string")
			}

			mockCAData, err := os.ReadFile(test.SecretPath + "/" + corev1.ServiceAccountRootCAKey)
			if err != nil {
				t.Fatalf("Error reading test certificate file: %s", err.Error())
			}

			if !strings.Contains(str, base64.StdEncoding.EncodeToString(mockCAData)) {
				t.Fatalf("Kubeconfig does not contain b64 encoded ca data")
			}

			if !strings.Contains(str, test.TestURL) {
				t.Fatalf("Kubeconfig does not contain server API URL")
			}
		})
	}
}

// TestResolveDesiredImageForPool tests the 1-reboot vs 2-reboot behavior for layered images.
// This verifies that:
// - External registry images are served during bootstrap only if UpdatedMachineCount > 0 (1 reboot optimization)
// - Internal registry images are NOT served during bootstrap (2 reboots - safe fallback)
// - Images are NOT served if no nodes have completed the update yet (UpdatedMachineCount == 0) for safety
// - Registry detection failures default to safe fallback (2 reboots)
func TestResolveDesiredImageForPool(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name                string
		poolName            string
		moscExists          bool
		moscDeletedFromAPI  bool
		mosbExists          bool
		mosbSuccessful      bool
		registryInternal    bool
		updatedMachineCount int32
		expectedImageURL    string
		expectedRebootPath  string
	}{
		{
			name:                "External registry image - 1 reboot path",
			poolName:            "worker",
			moscExists:          true,
			mosbExists:          true,
			mosbSuccessful:      true,
			registryInternal:    false,
			updatedMachineCount: 1,
			expectedImageURL:    "quay.io/openshift/custom-layered-image@sha256:abc123",
			expectedRebootPath:  "1-reboot (layered image served during bootstrap)",
		},
		{
			name:                "Internal registry image - 2 reboot path",
			poolName:            "worker",
			moscExists:          true,
			mosbExists:          true,
			mosbSuccessful:      true,
			registryInternal:    true,
			updatedMachineCount: 1,
			expectedImageURL:    "",
			expectedRebootPath:  "2-reboot (base image served, then update to layered after joining cluster)",
		},
		{
			name:               "No MOSC - no layering",
			poolName:           "worker",
			moscExists:         false,
			expectedImageURL:   "",
			expectedRebootPath: "Base image only (pool not using layering)",
		},
		{
			name:                "MOSB not successful - wait for build",
			poolName:            "worker",
			moscExists:          true,
			mosbExists:          true,
			mosbSuccessful:      false,
			updatedMachineCount: 1,
			expectedImageURL:    "",
			expectedRebootPath:  "Base image (wait for build to complete)",
		},
		{
			name:                "External registry image but no nodes updated yet - 2 reboot path",
			poolName:            "worker",
			moscExists:          true,
			mosbExists:          true,
			mosbSuccessful:      true,
			registryInternal:    false,
			updatedMachineCount: 0,
			expectedImageURL:    "",
			expectedRebootPath:  "2-reboot (no nodes have validated the new build yet)",
		},
		{
			name:                "MOSC deleted but still in stale cache - no layered image",
			poolName:            "worker",
			moscExists:          true,
			moscDeletedFromAPI:  true,
			mosbExists:          true,
			mosbSuccessful:      true,
			registryInternal:    false,
			updatedMachineCount: 1,
			expectedImageURL:    "",
			expectedRebootPath:  "Base image (MOSC deleted, stale cache should be caught by API verification)",
		},
	}

	for _, tc := range testCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Create test pool
			pool := &mcfgv1.MachineConfigPool{
				ObjectMeta: metav1.ObjectMeta{
					Name: tc.poolName,
				},
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-new",
						},
					},
				},
				Status: mcfgv1.MachineConfigPoolStatus{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-old",
						},
					},
					UpdatedMachineCount: tc.updatedMachineCount,
				},
			}

			// Create mock listers
			var moscList []*mcfgv1.MachineOSConfig
			var mosbList []*mcfgv1.MachineOSBuild

			if tc.moscExists {
				mosc := &mcfgv1.MachineOSConfig{
					ObjectMeta: metav1.ObjectMeta{
						Name: tc.poolName,
					},
					Spec: mcfgv1.MachineOSConfigSpec{
						MachineConfigPool: mcfgv1.MachineConfigPoolReference{
							Name: tc.poolName,
						},
					},
					Status: mcfgv1.MachineOSConfigStatus{
						CurrentImagePullSpec: mcfgv1.ImageDigestFormat("quay.io/openshift/custom-layered-image@sha256:abc123"),
					},
				}

				if tc.registryInternal {
					mosc.Status.CurrentImagePullSpec = mcfgv1.ImageDigestFormat("image-registry.openshift-image-registry.svc:5000/openshift/custom-layered-image@sha256:abc123")
				}

				moscList = append(moscList, mosc)
			}

			if tc.mosbExists {
				// Determine which config the MOSB should be for based on UpdatedMachineCount
				var configName string
				if tc.updatedMachineCount > 0 {
					configName = pool.Spec.Configuration.ObjectReference.Name
				} else {
					configName = pool.Status.Configuration.ObjectReference.Name
				}

				mosb := &mcfgv1.MachineOSBuild{
					ObjectMeta: metav1.ObjectMeta{
						Name: tc.poolName + "-" + configName,
					},
					Spec: mcfgv1.MachineOSBuildSpec{
						MachineOSConfig: mcfgv1.MachineOSConfigReference{
							Name: tc.poolName,
						},
						MachineConfig: mcfgv1.MachineConfigReference{
							Name: configName,
						},
					},
					Status: mcfgv1.MachineOSBuildStatus{},
				}

				if tc.mosbSuccessful {
					// Set conditions to indicate build success
					mosb.Status.Conditions = []metav1.Condition{
						{
							Type:   "Succeeded",
							Status: metav1.ConditionTrue,
						},
					}

					if tc.registryInternal {
						mosb.Status.DigestedImagePushSpec = mcfgv1.ImageDigestFormat("image-registry.openshift-image-registry.svc:5000/openshift/custom-layered-image@sha256:abc123")
					} else {
						mosb.Status.DigestedImagePushSpec = mcfgv1.ImageDigestFormat("quay.io/openshift/custom-layered-image@sha256:abc123")
					}
				}

				mosbList = append(mosbList, mosb)
			}

			moscLister := &mockMOSCLister{configs: moscList}
			mosbLister := &mockMOSBLister{builds: mosbList}

			// Create fake k8s clients for registry detection
			kubeclient, routeclient := createFakeRegistryClients(tc.registryInternal)

			// Create fake MCO client with MOSCs present in the API (unless testing stale cache)
			var mcfgObjs []runtime.Object
			if !tc.moscDeletedFromAPI {
				for _, m := range moscList {
					mcfgObjs = append(mcfgObjs, m)
				}
			}
			mcfgclient := mcfgfake.NewSimpleClientset(mcfgObjs...)

			// Create cluster server
			cs := &clusterServer{
				machineOSConfigLister: moscLister,
				machineOSBuildLister:  mosbLister,
				mcfgclient:            mcfgclient,
				kubeclient:            kubeclient,
				routeclient:           routeclient,
			}

			// Call resolveDesiredImageForPool
			result := cs.resolveDesiredImageForPool(pool)

			// Verify result
			assert.Equal(t, tc.expectedImageURL, result, "Image URL should match expected for %s", tc.expectedRebootPath)

			// Log the reboot path for clarity
			t.Logf("✓ Verified %s", tc.expectedRebootPath)
		})
	}
}

// Mock listers for MachineOSConfig and MachineOSBuild
type mockMOSCLister struct {
	configs []*mcfgv1.MachineOSConfig
}

func (m *mockMOSCLister) List(selector labels.Selector) ([]*mcfgv1.MachineOSConfig, error) {
	return m.configs, nil
}

func (m *mockMOSCLister) Get(name string) (*mcfgv1.MachineOSConfig, error) {
	for _, config := range m.configs {
		if config.Name == name {
			return config, nil
		}
	}
	return nil, fmt.Errorf("MachineOSConfig %s not found", name)
}

type mockMOSBLister struct {
	builds []*mcfgv1.MachineOSBuild
}

func (m *mockMOSBLister) List(selector labels.Selector) ([]*mcfgv1.MachineOSBuild, error) {
	return m.builds, nil
}

func (m *mockMOSBLister) Get(name string) (*mcfgv1.MachineOSBuild, error) {
	for _, build := range m.builds {
		if build.Name == name {
			return build, nil
		}
	}
	return nil, fmt.Errorf("MachineOSBuild %s not found", name)
}

// Helper function to create fake clients with or without internal registry
func createFakeRegistryClients(withInternalRegistry bool) (*fake.Clientset, *routefake.Clientset) {
	var services []runtime.Object
	var routes []runtime.Object

	if withInternalRegistry {
		// Create fake internal registry service
		services = append(services, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "image-registry",
				Namespace: "openshift-image-registry",
			},
			Spec: corev1.ServiceSpec{
				Ports: []corev1.ServicePort{
					{Port: 5000},
				},
			},
		})

		// Create fake internal registry route
		routes = append(routes, &routev1.Route{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "default-route",
				Namespace: "openshift-image-registry",
			},
			Spec: routev1.RouteSpec{
				Host: "default-route-openshift-image-registry.apps.example.com",
			},
		})
	}

	kubeclient := fake.NewSimpleClientset(services...)
	routeclient := routefake.NewSimpleClientset(routes...)

	return kubeclient, routeclient
}

// TestLayeredImageServingDuringScaleUp tests the scenario where a MOSC is applied
// and a new node scales up simultaneously. This verifies the safety behavior:
// - New nodes get base image during bootstrap if UpdatedMachineCount == 0 (2 reboots)
// - New nodes get layered image during bootstrap if UpdatedMachineCount > 0 (1 reboot)
// - Internal registry images are NOT served during bootstrap (2 reboots)
func TestLayeredImageServingDuringScaleUp(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name                string
		poolName            string
		moscExists          bool
		mosbExists          bool
		mosbSuccessful      bool
		registryInternal    bool
		updatedMachineCount int32
		expectedImageURL    string
		expectedRebootPath  string
	}{
		{
			name:                "Scale up with no nodes updated yet - 2 reboot path (safety)",
			poolName:            "worker",
			moscExists:          true,
			mosbExists:          true,
			mosbSuccessful:      true,
			registryInternal:    false,
			updatedMachineCount: 0,
			expectedImageURL:    "",
			expectedRebootPath:  "2-reboot (no nodes have validated the new build yet)",
		},
		{
			name:                "Scale up after first node updated - 1 reboot path (external registry)",
			poolName:            "worker",
			moscExists:          true,
			mosbExists:          true,
			mosbSuccessful:      true,
			registryInternal:    false,
			updatedMachineCount: 1,
			expectedImageURL:    "quay.io/openshift/custom-layered-image@sha256:abc123",
			expectedRebootPath:  "1-reboot (layered image served during bootstrap)",
		},
		{
			name:                "Scale up with internal registry - 2 reboot path (DNS not available)",
			poolName:            "worker",
			moscExists:          true,
			mosbExists:          true,
			mosbSuccessful:      true,
			registryInternal:    true,
			updatedMachineCount: 1,
			expectedImageURL:    "",
			expectedRebootPath:  "2-reboot (base image served, then update to layered after joining cluster)",
		},
		{
			name:                "Scale up while build in progress - 2 reboot path (wait for build)",
			poolName:            "worker",
			moscExists:          true,
			mosbExists:          true,
			mosbSuccessful:      false,
			registryInternal:    false,
			updatedMachineCount: 0,
			expectedImageURL:    "",
			expectedRebootPath:  "Base image (wait for build to complete)",
		},
		{
			name:                "Scale up without MOSC - base image only",
			poolName:            "worker",
			moscExists:          false,
			mosbExists:          false,
			mosbSuccessful:      false,
			registryInternal:    false,
			updatedMachineCount: 0,
			expectedImageURL:    "",
			expectedRebootPath:  "Base image only (pool not using layering)",
		},
	}

	for _, tc := range testCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Create test pool
			pool := &mcfgv1.MachineConfigPool{
				ObjectMeta: metav1.ObjectMeta{
					Name: tc.poolName,
				},
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-new",
						},
					},
				},
				Status: mcfgv1.MachineConfigPoolStatus{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-old",
						},
					},
					UpdatedMachineCount: tc.updatedMachineCount,
				},
			}

			// Create mock listers
			var moscList []*mcfgv1.MachineOSConfig
			var mosbList []*mcfgv1.MachineOSBuild

			if tc.moscExists {
				mosc := &mcfgv1.MachineOSConfig{
					ObjectMeta: metav1.ObjectMeta{
						Name: tc.poolName,
					},
					Spec: mcfgv1.MachineOSConfigSpec{
						MachineConfigPool: mcfgv1.MachineConfigPoolReference{
							Name: tc.poolName,
						},
					},
					Status: mcfgv1.MachineOSConfigStatus{
						CurrentImagePullSpec: mcfgv1.ImageDigestFormat("quay.io/openshift/custom-layered-image@sha256:abc123"),
					},
				}

				if tc.registryInternal {
					mosc.Status.CurrentImagePullSpec = mcfgv1.ImageDigestFormat("image-registry.openshift-image-registry.svc:5000/openshift/custom-layered-image@sha256:abc123")
				}

				moscList = append(moscList, mosc)
			}

			if tc.mosbExists {
				// Determine which config the MOSB should be for based on UpdatedMachineCount
				var configName string
				if tc.updatedMachineCount > 0 {
					configName = pool.Spec.Configuration.ObjectReference.Name
				} else {
					configName = pool.Status.Configuration.ObjectReference.Name
				}

				mosb := &mcfgv1.MachineOSBuild{
					ObjectMeta: metav1.ObjectMeta{
						Name: tc.poolName + "-" + configName,
					},
					Spec: mcfgv1.MachineOSBuildSpec{
						MachineOSConfig: mcfgv1.MachineOSConfigReference{
							Name: tc.poolName,
						},
						MachineConfig: mcfgv1.MachineConfigReference{
							Name: configName,
						},
					},
					Status: mcfgv1.MachineOSBuildStatus{},
				}

				if tc.mosbSuccessful {
					// Set conditions to indicate build success
					mosb.Status.Conditions = []metav1.Condition{
						{
							Type:   "Succeeded",
							Status: metav1.ConditionTrue,
						},
					}

					if tc.registryInternal {
						mosb.Status.DigestedImagePushSpec = mcfgv1.ImageDigestFormat("image-registry.openshift-image-registry.svc:5000/openshift/custom-layered-image@sha256:abc123")
					} else {
						mosb.Status.DigestedImagePushSpec = mcfgv1.ImageDigestFormat("quay.io/openshift/custom-layered-image@sha256:abc123")
					}
				}

				mosbList = append(mosbList, mosb)
			}

			moscLister := &mockMOSCLister{configs: moscList}
			mosbLister := &mockMOSBLister{builds: mosbList}

			// Create fake k8s clients for registry detection
			kubeclient, routeclient := createFakeRegistryClients(tc.registryInternal)

			// Create fake MCO client with MOSCs present in the API
			var mcfgObjs []runtime.Object
			for _, m := range moscList {
				mcfgObjs = append(mcfgObjs, m)
			}
			mcfgclient := mcfgfake.NewSimpleClientset(mcfgObjs...)

			// Create cluster server
			cs := &clusterServer{
				machineOSConfigLister: moscLister,
				machineOSBuildLister:  mosbLister,
				mcfgclient:            mcfgclient,
				kubeclient:            kubeclient,
				routeclient:           routeclient,
			}

			// Call resolveDesiredImageForPool
			result := cs.resolveDesiredImageForPool(pool)

			// Verify result
			assert.Equal(t, tc.expectedImageURL, result, "Image URL should match expected for %s", tc.expectedRebootPath)

			// Log the reboot path for clarity
			t.Logf("✓ Verified %s", tc.expectedRebootPath)
		})
	}
}

// TestGetConfigWithLayeredImage tests the complete flow of GetConfig with layered images
// This ensures that the node annotations include the correct image URL
func TestGetConfigWithLayeredImage(t *testing.T) {
	t.Parallel()

	const renderedConfigNew = "rendered-worker-new"

	testCases := []struct {
		name                string
		moscExists          bool
		mosbSuccessful      bool
		registryInternal    bool
		updatedMachineCount int32
		expectedImageInAnno string
	}{
		{
			name:                "External registry with nodes updated - image in annotations",
			moscExists:          true,
			mosbSuccessful:      true,
			registryInternal:    false,
			updatedMachineCount: 1,
			expectedImageInAnno: "quay.io/openshift/custom-layered-image@sha256:abc123",
		},
		{
			name:                "Internal registry - no image in annotations",
			moscExists:          true,
			mosbSuccessful:      true,
			registryInternal:    true,
			updatedMachineCount: 1,
			expectedImageInAnno: "",
		},
		{
			name:                "No nodes updated yet - no image in annotations",
			moscExists:          true,
			mosbSuccessful:      true,
			registryInternal:    false,
			updatedMachineCount: 0,
			expectedImageInAnno: "",
		},
	}

	for _, tc := range testCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Load test MachineConfig
			mcPath := filepath.Join(testDir, "machine-configs", testConfig+".yaml")
			mcData, err := os.ReadFile(mcPath)
			require.NoError(t, err)

			mc := new(mcfgv1.MachineConfig)
			err = yaml.Unmarshal(mcData, mc)
			require.NoError(t, err)
			mc.Name = renderedConfigNew

			// Also need to create the old config for the lister
			oldMC := new(mcfgv1.MachineConfig)
			err = yaml.Unmarshal(mcData, oldMC)
			require.NoError(t, err)
			oldMC.Name = "rendered-worker-old"

			pool := &mcfgv1.MachineConfigPool{
				ObjectMeta: metav1.ObjectMeta{
					Name: "worker",
				},
				Spec: mcfgv1.MachineConfigPoolSpec{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: renderedConfigNew,
						},
					},
				},
				Status: mcfgv1.MachineConfigPoolStatus{
					Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
						ObjectReference: corev1.ObjectReference{
							Name: "rendered-worker-old",
						},
					},
					UpdatedMachineCount: tc.updatedMachineCount,
				},
			}

			var moscList []*mcfgv1.MachineOSConfig
			var mosbList []*mcfgv1.MachineOSBuild

			if tc.moscExists {
				mosc := &mcfgv1.MachineOSConfig{
					ObjectMeta: metav1.ObjectMeta{
						Name: "worker",
					},
					Spec: mcfgv1.MachineOSConfigSpec{
						MachineConfigPool: mcfgv1.MachineConfigPoolReference{
							Name: "worker",
						},
					},
					Status: mcfgv1.MachineOSConfigStatus{
						CurrentImagePullSpec: mcfgv1.ImageDigestFormat("quay.io/openshift/custom-layered-image@sha256:abc123"),
					},
				}

				if tc.registryInternal {
					mosc.Status.CurrentImagePullSpec = mcfgv1.ImageDigestFormat("image-registry.openshift-image-registry.svc:5000/openshift/custom-layered-image@sha256:abc123")
				}

				moscList = append(moscList, mosc)

				// Determine which config the MOSB should be for based on UpdatedMachineCount
				var configName string
				if tc.updatedMachineCount > 0 {
					configName = pool.Spec.Configuration.ObjectReference.Name
				} else {
					configName = pool.Status.Configuration.ObjectReference.Name
				}

				if tc.mosbSuccessful {
					mosb := &mcfgv1.MachineOSBuild{
						ObjectMeta: metav1.ObjectMeta{
							Name: "worker-" + configName,
						},
						Spec: mcfgv1.MachineOSBuildSpec{
							MachineOSConfig: mcfgv1.MachineOSConfigReference{
								Name: "worker",
							},
							MachineConfig: mcfgv1.MachineConfigReference{
								Name: configName,
							},
						},
						Status: mcfgv1.MachineOSBuildStatus{
							Conditions: []metav1.Condition{
								{
									Type:   "Succeeded",
									Status: metav1.ConditionTrue,
								},
							},
						},
					}

					if tc.registryInternal {
						mosb.Status.DigestedImagePushSpec = mcfgv1.ImageDigestFormat("image-registry.openshift-image-registry.svc:5000/openshift/custom-layered-image@sha256:abc123")
					} else {
						mosb.Status.DigestedImagePushSpec = mcfgv1.ImageDigestFormat("quay.io/openshift/custom-layered-image@sha256:abc123")
					}

					mosbList = append(mosbList, mosb)
				}
			}

			controllerConfig := getTestControllerConfig()

			mcpLister := &mockMCPLister{pools: []*mcfgv1.MachineConfigPool{pool}}
			mcLister := &mockMCLister{configs: []*mcfgv1.MachineConfig{mc, oldMC}}
			ccLister := &mockCCLister{configs: []*mcfgv1.ControllerConfig{controllerConfig}}
			moscLister := &mockMOSCLister{configs: moscList}
			mosbLister := &mockMOSBLister{builds: mosbList}

			kubeclient, routeclient := createFakeRegistryClients(tc.registryInternal)

			var mcfgObjs []runtime.Object
			for _, m := range moscList {
				mcfgObjs = append(mcfgObjs, m)
			}
			mcfgclient := mcfgfake.NewSimpleClientset(mcfgObjs...)

			csc := &clusterServer{
				machineConfigPoolLister: mcpLister,
				machineConfigLister:     mcLister,
				controllerConfigLister:  ccLister,
				machineOSConfigLister:   moscLister,
				machineOSBuildLister:    mosbLister,
				mcfgclient:              mcfgclient,
				kubeclient:              kubeclient,
				routeclient:             routeclient,
				kubeconfigFunc: func() ([]byte, []byte, error) {
					return getKubeConfigContent()
				},
			}

			res, err := csc.GetConfig(poolRequest{
				machineConfigPool: "worker",
			})
			require.NoError(t, err)

			resCfg, err := ctrlcommon.ParseAndConvertConfig(res.Raw)
			require.NoError(t, err)

			// Find the node annotations file
			var annoFile *ign3types.File
			for i := range resCfg.Storage.Files {
				if resCfg.Storage.Files[i].Path == daemonconsts.InitialNodeAnnotationsFilePath {
					annoFile = &resCfg.Storage.Files[i]
					break
				}
			}

			require.NotNil(t, annoFile, "Node annotations file should be present")

			// Decode the annotations
			contents, err := ctrlcommon.DecodeIgnitionFileContents(annoFile.Contents.Source, annoFile.Contents.Compression)
			require.NoError(t, err)

			var annotations map[string]string
			err = json.Unmarshal([]byte(contents), &annotations)
			require.NoError(t, err)

			// Verify the image annotations
			if tc.expectedImageInAnno != "" {
				assert.Equal(t, tc.expectedImageInAnno, annotations[daemonconsts.CurrentImageAnnotationKey],
					"Current image annotation should match expected")
				assert.Equal(t, tc.expectedImageInAnno, annotations[daemonconsts.DesiredImageAnnotationKey],
					"Desired image annotation should match expected")
			} else {
				// When no image is expected, the annotations should either be empty or not present
				currentImage := annotations[daemonconsts.CurrentImageAnnotationKey]
				desiredImage := annotations[daemonconsts.DesiredImageAnnotationKey]
				assert.Empty(t, currentImage, "Current image annotation should be empty")
				assert.Empty(t, desiredImage, "Desired image annotation should be empty")
			}

			// Verify the config name annotation
			// When UpdatedMachineCount == 0, MCS serves the old config to avoid deadlocks
			expectedConfig := renderedConfigNew
			if tc.updatedMachineCount == 0 {
				expectedConfig = "rendered-worker-old"
			}
			assert.Equal(t, expectedConfig, annotations[daemonconsts.CurrentMachineConfigAnnotationKey],
				"Current config annotation should match expected")
			assert.Equal(t, expectedConfig, annotations[daemonconsts.DesiredMachineConfigAnnotationKey],
				"Desired config annotation should match expected")
		})
	}
}

// TestGetConfigDoesNotMutateInformerCache verifies that calling GetConfig does not
// permanently mutate the shared informer cache. This is a regression test for the
// bug where appendDesiredOSImage set mc.Spec.OSImageURL on the cached MC object,
// causing subsequent calls (after MOSC deletion) to still serve the stale layered image.
func TestGetConfigDoesNotMutateInformerCache(t *testing.T) {
	t.Parallel()

	mcPath := filepath.Join(testDir, "machine-configs", testConfig+".yaml")
	mcData, err := os.ReadFile(mcPath)
	require.NoError(t, err)

	mc := new(mcfgv1.MachineConfig)
	err = yaml.Unmarshal(mcData, mc)
	require.NoError(t, err)
	mc.Name = "rendered-worker-new"

	pool := &mcfgv1.MachineConfigPool{
		ObjectMeta: metav1.ObjectMeta{Name: "worker"},
		Spec: mcfgv1.MachineConfigPoolSpec{
			Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
				ObjectReference: corev1.ObjectReference{Name: "rendered-worker-new"},
			},
		},
		Status: mcfgv1.MachineConfigPoolStatus{
			Configuration: mcfgv1.MachineConfigPoolStatusConfiguration{
				ObjectReference: corev1.ObjectReference{Name: "rendered-worker-new"},
			},
			UpdatedMachineCount: 1,
		},
	}

	mosc := &mcfgv1.MachineOSConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "worker"},
		Spec: mcfgv1.MachineOSConfigSpec{
			MachineConfigPool: mcfgv1.MachineConfigPoolReference{Name: "worker"},
		},
		Status: mcfgv1.MachineOSConfigStatus{
			CurrentImagePullSpec: mcfgv1.ImageDigestFormat("quay.io/openshift/custom-layered-image@sha256:abc123"),
		},
	}

	mosb := &mcfgv1.MachineOSBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "worker-rendered-worker-new"},
		Spec: mcfgv1.MachineOSBuildSpec{
			MachineOSConfig: mcfgv1.MachineOSConfigReference{Name: "worker"},
			MachineConfig:   mcfgv1.MachineConfigReference{Name: "rendered-worker-new"},
		},
		Status: mcfgv1.MachineOSBuildStatus{
			Conditions:            []metav1.Condition{{Type: "Succeeded", Status: metav1.ConditionTrue}},
			DigestedImagePushSpec: mcfgv1.ImageDigestFormat("quay.io/openshift/custom-layered-image@sha256:abc123"),
		},
	}

	controllerConfig := getTestControllerConfig()
	mcpLister := &mockMCPLister{pools: []*mcfgv1.MachineConfigPool{pool}}
	mcLister := &mockMCLister{configs: []*mcfgv1.MachineConfig{mc}}
	ccLister := &mockCCLister{configs: []*mcfgv1.ControllerConfig{controllerConfig}}
	moscLister := &mockMOSCLister{configs: []*mcfgv1.MachineOSConfig{mosc}}
	mosbLister := &mockMOSBLister{builds: []*mcfgv1.MachineOSBuild{mosb}}
	kubeclient, routeclient := createFakeRegistryClients(false)
	mcfgclient := mcfgfake.NewSimpleClientset(mosc)

	csc := &clusterServer{
		machineConfigPoolLister: mcpLister,
		machineConfigLister:     mcLister,
		controllerConfigLister:  ccLister,
		machineOSConfigLister:   moscLister,
		machineOSBuildLister:    mosbLister,
		mcfgclient:              mcfgclient,
		kubeclient:              kubeclient,
		routeclient:             routeclient,
		kubeconfigFunc:          func() ([]byte, []byte, error) { return getKubeConfigContent() },
	}

	layeredImage := "quay.io/openshift/custom-layered-image@sha256:abc123"
	originalOSImageURL := mc.Spec.OSImageURL

	// First call: MOSC exists, should serve layered image and set OSImageURL on the copy
	_, err = csc.GetConfig(poolRequest{machineConfigPool: "worker"})
	require.NoError(t, err)

	// Verify the cached MC was NOT mutated to the layered image
	assert.Equal(t, originalOSImageURL, mc.Spec.OSImageURL,
		"Shared informer cache MC should not have OSImageURL mutated after GetConfig")

	// Now simulate MOSC deletion: remove from API client but keep in lister (stale cache)
	mcfgclient = mcfgfake.NewSimpleClientset()
	csc.mcfgclient = mcfgclient

	// Second call: MOSC deleted from API, stale cache still has it
	res, err := csc.GetConfig(poolRequest{machineConfigPool: "worker"})
	require.NoError(t, err)

	resCfg, err := ctrlcommon.ParseAndConvertConfig(res.Raw)
	require.NoError(t, err)

	// Find the encapsulated MC content file
	var encapsulatedFile *ign3types.File
	for i := range resCfg.Storage.Files {
		if resCfg.Storage.Files[i].Path == "/etc/mcs-machine-config-content.json" {
			encapsulatedFile = &resCfg.Storage.Files[i]
			break
		}
	}
	require.NotNil(t, encapsulatedFile, "Encapsulated MC file should be present")

	contents, err := ctrlcommon.DecodeIgnitionFileContents(encapsulatedFile.Contents.Source, encapsulatedFile.Contents.Compression)
	require.NoError(t, err)

	var encapsulatedMC mcfgv1.MachineConfig
	err = json.Unmarshal([]byte(contents), &encapsulatedMC)
	require.NoError(t, err)

	assert.NotEqual(t, layeredImage, encapsulatedMC.Spec.OSImageURL,
		"After MOSC deletion, encapsulated MC should not contain stale layered image URL")
}

func TestGetIgnitionHostIPv6Fallback(t *testing.T) {
	infraStatus := &configv1.InfrastructureStatus{
		APIServerInternalURL: "https://[2001:db8::10]:6443",
		PlatformStatus:       nil,
	}

	host, err := GetIgnitionHost(infraStatus)
	require.NoError(t, err)
	assert.Equal(t, "[2001:db8::10]:22623", host)
}
