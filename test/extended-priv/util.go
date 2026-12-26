package extended

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/x509"
	b64 "encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	exutil "github.com/openshift/machine-config-operator/test/extended-priv/util"
	logger "github.com/openshift/machine-config-operator/test/extended-priv/util/logext"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/yaml"

	g "github.com/onsi/ginkgo/v2"
	o "github.com/onsi/gomega"
	e2e "k8s.io/kubernetes/test/e2e/framework"
)

// fixturesPath stores a local copy of the embedded resources
var (
	fixturesPath    = ""
	fixtureInitLock sync.Once
)

// PodDisruptionBudget struct is used to handle PodDisruptionBudget resources in OCP
type PodDisruptionBudget struct {
	name      string
	namespace string
	template  string
}

// ImageContentSourcePolicy struct is used to handle ImageContentSourcePolicy resources in OCP
type ImageContentSourcePolicy struct {
	name     string
	template string
}

// ImageDigestMirrorSet struct is used to handle ImageDigestMirrorSet resources in OCP
type ImageDigestMirrorSet struct {
	Resource
	Template
}

// NewImageDigestMirrorSet create a new ImageDigestMirrorSet struct
func NewImageDigestMirrorSet(oc *exutil.CLI, name string, t Template) *ImageDigestMirrorSet {
	return &ImageDigestMirrorSet{Resource: *NewResource(oc, "ImageDigestMirrorSet", name), Template: t}
}

// ImageTagMirrorSet struct is used to handle ImageTagMirrorSet resources in OCP
type ImageTagMirrorSet struct {
	Resource
	Template
}

// NewImageTagMirrorSet create a new ImageTagMirrorSet struct
func NewImageTagMirrorSet(oc *exutil.CLI, name string, t Template) *ImageTagMirrorSet {
	return &ImageTagMirrorSet{Resource: *NewResource(oc, "ImageTagMirrorSet", name), Template: t}
}

// TextToVerify is a helper struct to verify configurations using the `createMcAndVerifyMCValue` function
type TextToVerify struct {
	textToVerifyForMC   string
	textToVerifyForNode string
	needBash            bool
	needChroot          bool
}

func (pdb *PodDisruptionBudget) create(oc *exutil.CLI) {
	logger.Infof("Creating pod disruption budget: %s", pdb.name)
	exutil.CreateNsResourceFromTemplate(oc, pdb.namespace, "--ignore-unknown-parameters=true", "-f", pdb.template, "-p", "NAME="+pdb.name)
}

func (pdb *PodDisruptionBudget) delete(oc *exutil.CLI) {
	logger.Infof("Deleting pod disruption budget: %s", pdb.name)
	err := oc.AsAdmin().WithoutNamespace().Run("delete").Args("pdb", pdb.name, "-n", pdb.namespace, "--ignore-not-found=true").Execute()
	o.Expect(err).NotTo(o.HaveOccurred())
}

func (icsp *ImageContentSourcePolicy) create(oc *exutil.CLI) {
	exutil.CreateClusterResourceFromTemplate(oc, "--ignore-unknown-parameters=true", "-f", icsp.template, "-p", "NAME="+icsp.name)
	mcp := NewMachineConfigPool(oc.AsAdmin(), "worker")
	mcp.waitForComplete()
	mcp.name = "master"
	mcp.waitForComplete()
}

func (icsp *ImageContentSourcePolicy) delete(oc *exutil.CLI) {
	logger.Infof("deleting icsp config: %s", icsp.name)
	err := oc.AsAdmin().WithoutNamespace().Run("delete").Args("imagecontentsourcepolicy", icsp.name, "--ignore-not-found=true").Execute()
	o.Expect(err).NotTo(o.HaveOccurred())
	mcp := NewMachineConfigPool(oc.AsAdmin(), "worker")
	mcp.waitForComplete()
	mcp.name = "master"
	mcp.waitForComplete()
}

func getPullSecret(oc *exutil.CLI) (string, error) {
	return oc.AsAdmin().WithoutNamespace().Run("get").Args("secret/pull-secret", "-n", "openshift-config", `--template={{index .data ".dockerconfigjson" | base64decode}}`).OutputToFile("auth.dockerconfigjson")
}

func setDataForPullSecret(oc *exutil.CLI, configFile string) (string, error) {
	return oc.AsAdmin().WithoutNamespace().Run("set").Args("data", "secret/pull-secret", "-n", "openshift-config", "--from-file=.dockerconfigjson="+configFile).Output()
}

func getCommitID(oc *exutil.CLI, component, clusterVersion string) (string, error) {
	secretFile, secretErr := getPullSecret(oc)
	if secretErr != nil {
		return "", secretErr
	}
	outFilePath, ocErr := oc.AsAdmin().WithoutNamespace().Run("adm").Args("release", "info", "--registry-config="+secretFile, "--commits", clusterVersion, "--insecure=true").OutputToFile("commitIdLogs.txt")
	if ocErr != nil {
		return "", ocErr
	}
	rawBytes, cmdErr := os.ReadFile(outFilePath)
	if cmdErr != nil {
		return "", cmdErr
	}
	for _, line := range strings.Split(string(rawBytes), "\n") {
		if strings.Contains(line, component) {
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				return fields[2], nil
			}
			return "", nil
		}
	}
	return "", nil
}

func getGoVersion(component, commitID string) (float64, error) {
	url := fmt.Sprintf("https://raw.githubusercontent.com/openshift/%s/%s/go.mod", component, commitID)
	resp, err := http.Get(url)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("unexpected HTTP status %d fetching go.mod for %s@%s", resp.StatusCode, component, commitID)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(body), "\n") {
		if !strings.HasPrefix(line, "go ") {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 2 {
			return 0, fmt.Errorf("malformed go directive: %q", line)
		}
		segs := strings.SplitN(parts[1], ".", 3)
		if len(segs) < 2 {
			return 0, fmt.Errorf("wrong go version string %q", parts[1])
		}
		return strconv.ParseFloat(segs[0]+"."+segs[1], 64)
	}
	return 0, fmt.Errorf("go directive not found in go.mod for %s@%s", component, commitID)
}

func getMachineConfigDetails(oc *exutil.CLI, mcName string) (string, error) {
	return oc.AsAdmin().WithoutNamespace().Run("get").Args("mc", mcName, "-o", "yaml").Output()
}

// containsMultipleStrings checks if sourceString contains all expectedStrings
func containsMultipleStrings(sourceString string, expectedStrings []string) bool {
	o.Expect(sourceString).NotTo(o.BeEmpty())
	o.Expect(expectedStrings).NotTo(o.BeEmpty())

	var count int
	for _, element := range expectedStrings {
		if strings.Contains(sourceString, element) {
			count++
		}
	}
	return len(expectedStrings) == count
}

// generateTemplateAbsolutePath manipulates absolute path of test file by
// cached fixture test data dir and file name
// because exutil.FixturePath will copy all test files to fixture path (tmp dir with prefix fixture-testdata-dir)
// this operation is very expensive, we don't want to call it for every case
func generateTemplateAbsolutePath(fileName string) string {
	fixtureInitLock.Do(func() {
		logger.Infof("mco fixture dir is not initialized, start to create")
		fixturesPath = exutil.FixturePath(".")
		logger.Infof("mco fixture dir is initialized: %s", fixturesPath)
	})
	return filepath.Join(fixturesPath, fileName)
}

func sortNodeList(nodes []*Node) []*Node {
	sort.Slice(nodes, func(l, r int) bool {
		lMetadata := JSON(nodes[l].GetOrFail("{.metadata}"))
		rMetadata := JSON(nodes[r].GetOrFail("{.metadata}"))

		lLabels := &JSONData{nil}
		if lMetadata.Get("labels").Exists() {
			lLabels = lMetadata.Get("labels")
		}
		rLabels := &JSONData{nil}
		if rMetadata.Get("labels").Exists() {
			rLabels = rMetadata.Get("labels")
		}

		lZone := lLabels.Get("topology.kubernetes.io/zone")
		rZone := rLabels.Get("topology.kubernetes.io/zone")
		// if both nodes have zone label, sort by zone, push nodes without label to end of list
		if lZone.Exists() && rZone.Exists() { //nolint:all
			if lZone.ToString() != rZone.ToString() {
				return lZone.ToString() < rZone.ToString()
			}
		} else if rZone.Exists() {
			return false
		} else if lZone.Exists() {
			return true
		}

		// if nodes are in the same zone or they have no labels sortby creationTime oldest to newest
		dateLayout := "2006-01-02T15:04:05Z"
		lDate, err := time.Parse(dateLayout, lMetadata.Get("creationTimestamp").ToString())
		if err != nil {
			e2e.Failf("Cannot parse creationTimestamp %s in node %s", lMetadata.Get("creationTimestamp").ToString(), nodes[l].GetName())
		}
		rDate, err := time.Parse(dateLayout, rMetadata.Get("creationTimestamp").ToString())
		if err != nil {
			e2e.Failf("Cannot parse creationTimestamp %s in node %s", rMetadata.Get("creationTimestamp").ToString(), nodes[r].GetName())
		}
		if !lDate.Equal(rDate) {
			return lDate.Before(rDate)
		}
		// Stable tie-breaker when zone and creationTimestamp match (sort.Slice is unstable).
		return nodes[l].GetName() < nodes[r].GetName()
	})
	return nodes
}

// sortMasterNodeList returns the list of nodes sorted by the order used to updated them in MCO master pool.
//
//	Master pool will use the same order as the rest of the pools, but the node running the operator pod will be the last one to be updated.
func sortMasterNodeList(oc *exutil.CLI, nodes []*Node) ([]*Node, error) {
	masterSortedNodes := []*Node{}
	operatorNode, err := GetOperatorNode(oc)
	if err != nil {
		return nil, err
	}

	logger.Infof("MCO operator pod running in node: %s", operatorNode)

	var latestNode *Node
	for _, item := range sortNodeList(nodes) {
		node := item
		if node.GetName() == operatorNode.GetName() {
			latestNode = node
			continue
		}
		masterSortedNodes = append(masterSortedNodes, node)
	}

	masterSortedNodes = append(masterSortedNodes, latestNode)

	logger.Infof("Sorted master nodes: %s", masterSortedNodes)

	return masterSortedNodes, nil
}

// PreChecks executes some basic checks to make sure the the cluster is healthy enough to run MCO test cases
func PreChecks(oc *exutil.CLI) {
	exutil.By("MCO Preconditions Checks")

	allMCPs, err := NewMachineConfigPoolList(oc.AsAdmin()).GetAll()
	o.Expect(err).NotTo(o.HaveOccurred(), "Cannot get the list of MachineConfigPools")

	for _, pool := range allMCPs {
		logger.Infof("Check that %s pool is ready for testing", pool.GetName())
		if err := pool.SanityCheck(); err != nil { // Check that it is not degraded nor updating
			logger.Errorf("MCP is not ready for testing (it is updating or degraded):\n%s", pool.PrettyString())
			g.Skip(fmt.Sprintf("%s pool is not ready for testing. %s", pool.GetName(), err))
		}

	}

	logger.Infof("Wait for MCC to get the leader lease")
	o.Eventually(NewController(oc.AsAdmin()).HasAcquiredLease, "6m", "20s").Should(o.BeTrue(),
		"The controller pod didn't acquire the lease properly. Cannot execute any test case if the controller is not active")

	logger.Infof("End of MCO Preconditions\n")
}

// create a temp dir with e2e namespace for every test in JustBeforeEach
// fail the test, if dir creation is failed
func createTmpDir() string {
	// according to review comment, dir name should not depend on temp ns
	// it is empty when initialized by `NewCLIWithoutNamespace`
	tmpdir := filepath.Join(e2e.TestContext.OutputDir, fmt.Sprintf("mco-test-%s", exutil.GetRandomString()))
	err := os.MkdirAll(tmpdir, 0o755)
	o.Expect(err).NotTo(o.HaveOccurred())
	logger.Infof("create test dir %s", tmpdir)
	return tmpdir
}

func IsTrue(s string) bool {
	return strings.EqualFold(s, TrueString)
}

// SafeCleanup executes the given cleanup function ensuring all statements run even if some assertions fail.
// It collects all gomega failures and reports them at the end, failing the test if any occurred.
// Use this in defer blocks instead of raw o.Expect calls to prevent cleanup from being interrupted.
func SafeCleanup(cleanup func()) {
	errors := o.InterceptGomegaFailures(cleanup)
	for _, e := range errors {
		logger.Errorf("Cleanup error: %s", e)
	}
	o.Expect(len(errors)).To(o.BeZero(),
		"There were %d errors during cleanup:\n%s", len(errors), strings.Join(errors, "\n"))
}

// IsSNOSafe returns true if the cluster is a SNO cluster. Instead of failing, it returns an error if we can't know if the cluster is SNO or not
func IsSNOSafe(oc *exutil.CLI) (bool, error) {
	allNodes, err := NewNodeList(oc.AsAdmin()).GetAll()
	if err != nil {
		return false, err
	}
	return len(allNodes) == 1, nil
}

// Retry function that retries a given function f, with a specified number of attempts and a delay between attempts
func Retry(attempts int, delay time.Duration, f func() error) error {
	var err error
	for i := 0; i < attempts; i++ {
		err = f()
		if err == nil {
			return nil
		}
		logger.Errorf("Attempt %d failed: %v\n", i+1, err)

		if i < attempts-1 {
			time.Sleep(delay)
		}
	}
	return err
}

// GetLastNLines returns the last N lines from a string
func GetLastNLines(s string, n int) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	lenLines := len(lines)
	if lenLines > n {
		return strings.Join(lines[lenLines-n:], "\n")
	}
	return strings.Join(lines, "\n")
}

// GetClonedResourceJSONString takes the json data of a given resource and clone it using a new name and namespace, removing unnecessary fields
// Sometimes we need to apply extra changes, in order to do so we can provide an function using the extraModifications parameter
func GetClonedResourceJSONString(res ResourceInterface, newName, newNamespace string, extraModifications func(string) (string, error)) (string, error) {
	jsonRes, err := res.GetCleanJSON()
	if err != nil {
		return "", err
	}

	jsonRes, err = sjson.Delete(jsonRes, "status")
	if err != nil {
		return "", err
	}

	jsonRes, err = sjson.Delete(jsonRes, "metadata.creationTimestamp")
	if err != nil {
		return "", err
	}
	jsonRes, err = sjson.Delete(jsonRes, "metadata.resourceVersion")
	if err != nil {
		return "", err
	}
	jsonRes, err = sjson.Delete(jsonRes, "metadata.uid")
	if err != nil {
		return "", err
	}

	jsonRes, err = sjson.Delete(jsonRes, "metadata.generation")
	if err != nil {
		return "", err
	}

	jsonRes, err = sjson.Set(jsonRes, "metadata.name", newName)
	if err != nil {
		return "", err
	}

	if newNamespace != "" {
		jsonRes, err = sjson.Set(jsonRes, "metadata.namespace", newNamespace)
		if err != nil {
			return "", err
		}
	}

	if extraModifications != nil {
		logger.Infof("Executing extra modifications")
		return extraModifications(jsonRes)
	}

	return jsonRes, nil
}

// CreateResourceFromJSON creates a resource from a JSON string
func CreateResourceFromJSON(oc *exutil.CLI, kind, name, namespace, jsonRes string) (*Resource, error) {
	filename := "created-" + kind + "-" + name + "-" + uuid.NewString()
	if namespace != "" {
		filename += "-namespace"
	}
	filename += ".json"

	tmpFile := generateTmpFile(oc, filename)

	wErr := os.WriteFile(tmpFile, []byte(jsonRes), 0o644)
	if wErr != nil {
		return nil, wErr
	}

	logger.Infof("New resource created using definition file %s", tmpFile)

	_, cErr := oc.AsAdmin().WithoutNamespace().Run("create").Args("-f", tmpFile).Output()
	if cErr != nil {
		return nil, cErr
	}

	return NewNamespacedResource(oc, kind, namespace, name), nil
}

// CloneResource will clone the given resource with the new name and the new namespace. If new namespace is an empty strng, it is ignored and the namespace will not be changed.
// Sometimes we need to apply extra changes to the cloned resource before it is created, in order to do so we can provide an function using the extraModifications parameter
func CloneResource(res ResourceInterface, newName, newNamespace string, extraModifications func(string) (string, error)) (*Resource, error) {
	logger.Infof("Cloning resource %s with name %s and namespace %s", res, newName, newNamespace)

	jsonRes, err := GetClonedResourceJSONString(res, newName, newNamespace, extraModifications)
	if err != nil {
		return nil, err
	}

	if newNamespace == "" {
		newNamespace = res.GetNamespace()
	}

	return CreateResourceFromJSON(res.GetOC(), res.GetKind(), newName, newNamespace, jsonRes)
}

// DEPRECATED, use generateTempFilePath instead
func generateTmpFile(oc *exutil.CLI, fileName string) string {
	return filepath.Join(e2e.TestContext.OutputDir, oc.Namespace()+"-"+fileName)
}

// MergeDockerConfigs accepts two docker configs strings as parameter and merge them
func MergeDockerConfigs(dockerConfig1, dockerConfig2 string) (string, error) {
	type DockerConfig struct {
		Auths map[string]interface{} `json:"auths"`
	}

	var config1, config2 DockerConfig
	err := json.Unmarshal([]byte(dockerConfig1), &config1)
	if err != nil {
		logger.Errorf("Error unmarshalling dockerConfig1")
		return "", err
	}
	err = json.Unmarshal([]byte(dockerConfig2), &config2)
	if err != nil {
		logger.Errorf("Error unmarshalling dockerConfig2")
		return "", err
	}

	for k, v := range config2.Auths {
		config1.Auths[k] = v
	}

	mergedConfig, err := json.Marshal(config1)
	if err != nil {
		logger.Errorf("Cannot marshal the merged docker config")
		return "", err
	}

	return string(mergedConfig), err
}

// getEnabledCapabilities get enabled capability list, the invoker can check expected capability is enabled or not
func getEnabledCapabilities(oc *exutil.CLI) []interface{} {
	jsonStr := NewResource(oc.AsAdmin(), "clusterversion", "version").GetOrFail(`{.status.capabilities.enabledCapabilities}`)
	logger.Infof("enabled capabilities: %s", jsonStr)
	enabledCapabilities := make([]interface{}, 0)
	jsonData := JSON(jsonStr)
	if jsonData.Exists() {
		enabledCapabilities = jsonData.ToList()
	}

	return enabledCapabilities
}

// IsCapabilityEnabled check whether capability is in enabledCapabilities
func IsCapabilityEnabled(oc *exutil.CLI, capability string) bool {
	enabledCapabilities := getEnabledCapabilities(oc)
	enabled := false
	for _, ec := range enabledCapabilities {
		if ec == capability {
			enabled = true
			break
		}
	}
	logger.Infof("Capability [%s] is enabled: %v", capability, enabled)

	return enabled
}

// GetCurrentTestPolarionIDNumber inspects the name of the test case and return the number of the polarion ID linked to this automated test case. It returns an empty string if no ID found.
func GetCurrentTestPolarionIDNumber() string {
	name := g.CurrentSpecReport().FullText()

	r := regexp.MustCompile(`\[PolarionID:(?P<id>\d+)\]`)

	matches := r.FindStringSubmatch(name)
	number := r.SubexpIndex("id")
	if len(matches) < number+1 {
		logger.Errorf("Could not get the test case ID")
		return ""
	}

	return matches[number]
}

// IsCompactOrSNOCluster returns true if the current cluster is a Compact cluster or a SNO cluster
func IsCompactOrSNOCluster(oc *exutil.CLI) bool {
	var (
		wMcp    = NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolWorker)
		mcpList = NewMachineConfigPoolList(oc.AsAdmin())
	)

	return wMcp.IsEmpty() && len(mcpList.GetAllOrFail()) == 2
}

// IsAROCluster returns whether the current cluster is ARO.
// Returns (false, nil) only when the ARO resource is genuinely absent.
func IsAROCluster(oc *exutil.CLI) (bool, error) {
	r := NewResource(oc.AsAdmin(), "clusters.aro.openshift.io", "cluster")
	output, err := r.Get("{.}")
	if err != nil {
		// The CLI error only exposes the exit status; its diagnostic is in output.
		// Treat "not found"/"resource type doesn't exist" as non-ARO;
		// propagate all other errors
		if strings.Contains(output, "not found") ||
			strings.Contains(output, "the server doesn't have a resource type") {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// IsInstalledWithAssistedInstallerOrFail checks if the cluster was installed using assisted-installer
func IsInstalledWithAssistedInstallerOrFail(oc *exutil.CLI) bool {
	logger.Infof("Checking if the cluster was installed using assisted-installer")
	assistedInstallerNS := NewResource(oc, "ns", "assisted-installer")
	return assistedInstallerNS.Exists()
}

// IsOnPremPlatform returns true if the platform is an on-prem platform
func IsOnPremPlatform(platform string) bool {
	switch platform {
	case BaremetalPlatform, OvirtPlatform, OpenstackPlatform, VspherePlatform, NutanixPlatform:
		return true
	default:
		return false
	}
}

// SkipIfNotOnPremPlatform skips the test if the current platform is not an on-prem platform
func SkipIfNotOnPremPlatform(oc *exutil.CLI) {
	platform := exutil.CheckPlatform(oc)
	if !IsOnPremPlatform(platform) {
		g.Skip(fmt.Sprintf("Current platform: %s. This test can only be execute in OnPrem platforms.", platform))
	}
}

// SkipIfCompactOrSNO skips the test if the cluster is SNO/Compact
func SkipIfCompactOrSNO(oc *exutil.CLI) {
	if IsCompactOrSNOCluster(oc) {
		g.Skip("The cluster is SNO/Compact. This test cannot be executed in SNO/Compact clusters")
	}
}

// MarshalOrFail marshals the input to JSON and fails the test if there is an error
func MarshalOrFail(input interface{}) []byte {
	inputJSON, err := json.Marshal(input)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error marshaling input to JSON")
	return inputJSON
}

// OCCreate creates a resource from a file using oc create -f
func OCCreate(oc *exutil.CLI, fileName string) error {
	return oc.Run("create").Args("-f", fileName).Execute()
}

// OrFail function will process another function's return values and fail if the returned error is not nil and returns the first value
// example: if we have: func getValue() (string, error)
//
//	we can do:  value := OrFail(getValue())
func OrFail[T any](val T, err error) T {
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred())
	return val
}

// QuoteIfNotJSON quotes a string if it's not valid JSON
func QuoteIfNotJSON(s string) string {
	var js interface{}
	if json.Unmarshal([]byte(s), &js) == nil {
		// It's valid JSON → return as is
		return s
	}
	// Not valid JSON → return quoted JSON string
	b, err := json.Marshal(s)
	if err != nil {
		e2e.Failf("The provided string cannot be JSON encoded: %s", s)
	}
	return string(b)
}

// WorkersCanBeScaled returns true if worker nodes can be scaled using machinesets
func WorkersCanBeScaled(oc *exutil.CLI, apiTypes ...MachineAPIType) (bool, error) {
	platform := exutil.CheckPlatform(oc)
	logger.Infof("Checking if in this cluster workers can be scaled using machinesets")

	// Baremetal and None platforms cannot scale workers
	if platform == BaremetalPlatform || platform == NonePlatform || platform == "" {
		logger.Infof("Baremetal/None platform. Can't scale up nodes in Baremetal test environments. Nodes cannot be scaled")
		return false, nil
	}

	// Check if MachineAPI capability is enabled
	if !IsCapabilityEnabled(oc.AsAdmin(), "MachineAPI") {
		logger.Infof("MachineAPI capability is disabled. Nodes cannot be scaled")
		return false, nil
	}

	// Get all managed machine resources
	allMs, err := GetAllManagedMachineResources(oc, apiTypes...)
	if err != nil {
		logger.Errorf("Error getting a list of ManagedMachineResources")
		return false, err
	}

	// If there are no managed machine resources then clearly we can't use them to scale the workers
	if len(allMs) == 0 {
		logger.Infof("No machineset configured. Nodes cannot be scaled")
		return false, nil
	}

	totalworkers := 0
	for _, ms := range allMs {
		replicas, err := ms.GetReplicaOfSpec()
		if err != nil {
			logger.Errorf("Error getting the number of replicas in %s", ms)
			return false, err
		}
		if replicas != "" {
			intReplicas, err := strconv.Atoi(replicas)
			if err == nil {
				totalworkers += intReplicas
			}
		}
	}

	// In some UPI/SNO/Compact clusters machineset resources exist, but they are all configured with 0 replicas
	// If all machinesets have 0 replicas, then it means that we need to skip the test case
	if totalworkers == 0 {
		logger.Infof("All machinesets have 0 worker nodes. Nodes cannot be scaled")
		return false, nil
	}

	return true, nil
}

// SkipTestIfWorkersCannotBeScaled skips the current test if the worker pool cannot be scaled via machineset
func SkipTestIfWorkersCannotBeScaled(oc *exutil.CLI, apiTypes ...MachineAPIType) {
	canBeScaled, err := WorkersCanBeScaled(oc, apiTypes...)
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error deciding if worker nodes can be scaled using machinesets")

	if !canBeScaled {
		g.Skip("Worker nodes cannot be scaled using machinesets. This test cannot be execute if workers cannot be scaled via machineset, IPI clusters.")
	}
}

// getEnabledFeatureGates returns the list of enabled feature gates
func getEnabledFeatureGates(oc *exutil.CLI) ([]string, error) {
	enabledFeatureGates, err := NewResource(oc.AsAdmin(), "featuregate", "cluster").Get(`{.status.featureGates[0].enabled[*].name}`)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(enabledFeatureGates) == "" {
		return []string{}, nil
	}

	return strings.Split(enabledFeatureGates, " "), nil
}

// IsFeaturegateEnabled checks whether a featuregate is enabled or not
func IsFeaturegateEnabled(oc *exutil.CLI, featuregate string) (bool, error) {
	enabledFeatureGates, err := getEnabledFeatureGates(oc)
	if err != nil {
		return false, err
	}
	for _, f := range enabledFeatureGates {
		if f == featuregate {
			return true, nil
		}
	}
	return false, nil
}

// SkipIfNoFeatureGate skips the test if the specified feature gate is not enabled
func SkipIfNoFeatureGate(oc *exutil.CLI, featuregate string) {
	enabled, err := IsFeaturegateEnabled(oc, featuregate)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error getting enabled featuregates")

	if !enabled {
		g.Skip(fmt.Sprintf("Featuregate %s is not enabled in this cluster", featuregate))
	}
}

// skipTestIfSupportedPlatformNotMatched skips the test if the current platform is not in the supported list
func skipTestIfSupportedPlatformNotMatched(oc *exutil.CLI, supported ...string) {
	var match bool
	p := exutil.CheckPlatform(oc)
	for _, sp := range supported {
		if strings.EqualFold(sp, p) {
			match = true
			break
		}
	}

	if !match {
		g.Skip(fmt.Sprintf("skip test because current platform %s is not in supported list %v", p, supported))
	}
}

// RemoveDuplicates removes duplicate items from a list
func RemoveDuplicates[T comparable](list []T) []T {
	allKeys := make(map[T]bool)
	fileterdList := []T{}
	for _, item := range list {
		if !allKeys[item] {
			allKeys[item] = true
			fileterdList = append(fileterdList, item)
		}
	}
	return fileterdList
}

// isFIPSEnabledInClusterConfig checks if FIPS is enabled in the cluster configuration
func isFIPSEnabledInClusterConfig(oc *exutil.CLI) bool {
	cc := NewNamespacedResource(oc.AsAdmin(), "cm", "kube-system", "cluster-config-v1")
	ic := cc.GetOrFail("{.data.install-config}")
	return strings.Contains(ic, "fips: true")
}

// skipTestIfFIPSIsNotEnabled skip the test if fips is not enabled
func skipTestIfFIPSIsNotEnabled(oc *exutil.CLI) {
	if !isFIPSEnabledInClusterConfig(oc) {
		g.Skip("fips is not enabled, skip this test")
	}
}

// skipTestIfFIPSIstEnabled skip the test if fips is not enabled
func skipTestIfFIPSIsEnabled(oc *exutil.CLI) {
	if isFIPSEnabledInClusterConfig(oc) {
		g.Skip("fips is enabled, skip this test")
	}
}

// getURLEncodedFileConfig returns a file configuration with URL-encoded content
//
//nolint:unparam
func getURLEncodedFileConfig(destinationPath, content, mode string) string {
	encodedContent := url.PathEscape(content)

	return getFileConfig(destinationPath, "data:,"+encodedContent, mode)
}

// getFileConfig returns a file configuration JSON string
func getFileConfig(destinationPath, source, mode string) string {
	decimalMode := mode
	// if octal number we convert it to decimal. Json templates do not accept numbers with a leading zero (octal).
	// if we don't do this conversion the 'oc process' command will not be able to render the template because {"mode": 0666}
	//   is not a valid json. Numbers in json cannot start with a leading 0
	if mode != "" && mode[0] == '0' {
		// parse the octal string and conver to unsigned integer(file modes are always positive)
		iMode, err := strconv.ParseUint(mode, 8, 64)
		// get a string with the decimal numeric representation of the mode
		decimalMode = fmt.Sprintf("%d", iMode)
		if err != nil {
			e2e.Failf("Filer permissions %s cannot be converted to integer", mode)
		}
	}

	var fileConfig string
	if mode == "" {
		fileConfig = fmt.Sprintf(`{"contents": {"source": "%s"}, "path": "%s"}`, source, destinationPath)
	} else {
		fileConfig = fmt.Sprintf(`{"contents": {"source": "%s"}, "path": "%s", "mode": %s}`, source, destinationPath, decimalMode)
	}

	return fileConfig
}

func getBase64EncodedFileConfig(destinationPath, content, mode string) string {
	return getFileConfig(destinationPath, GetBase64EncodedFileSourceContent(content), mode)
}

func gZipData(data []byte) (compressedData []byte, err error) {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	defer func() {
		_ = gz.Close()
	}()

	_, err = gz.Write(data)
	if err != nil {
		return nil, err
	}

	if err := gz.Flush(); err != nil {
		return nil, err
	}

	if err := gz.Close(); err != nil {
		return nil, err
	}

	compressedData = b.Bytes()

	return compressedData, nil
}

func getGzipFileJSONConfig(destinationPath, fileContent string) string {
	compressedContent, err := gZipData([]byte(fileContent))
	o.Expect(err).NotTo(o.HaveOccurred())
	encodedContent := b64.StdEncoding.EncodeToString(compressedContent)
	fileConfig := fmt.Sprintf(`{"contents": {"compression": "gzip", "source": "data:;base64,%s"}, "path": "%s"}`, encodedContent, destinationPath)
	return fileConfig
}

// GetMCSPodNames returns the names of machine-config-server pods
func GetMCSPodNames(oc *exutil.CLI) ([]string, error) {
	output, err := oc.AsAdmin().WithoutNamespace().Run("get").Args("pods", "-n", MachineConfigNamespace,
		"-l", "k8s-app=machine-config-server", "-o", "jsonpath={.items[*].metadata.name }").Output()
	if err != nil {
		return nil, err
	}

	if strings.Trim(output, " \n") == "" {
		return []string{}, nil
	}

	return strings.Split(output, " "), nil
}

// RotateMCSCertificates it executes the "oc adm ocp-certificates regenerate-machine-config-server-serving-cert" command in a master node
// When we execute the command in the master node we make sure that in FIPS clusters we are running the command from a FIPS enabled machine.
func RotateMCSCertificates(oc *exutil.CLI) error {
	wMcp := NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolWorker)
	master := wMcp.GetNodesOrFail()[0]

	remoteAdminKubeConfig := fmt.Sprintf("/root/remoteKubeConfig-%s", uuid.New().String())
	adminKubeConfig := exutil.KubeConfigPath()

	defer master.RemoveFile(remoteAdminKubeConfig)
	err := master.CopyFromLocal(adminKubeConfig, remoteAdminKubeConfig)
	if err != nil {
		return err
	}

	command := fmt.Sprintf("oc --kubeconfig=%s --insecure-skip-tls-verify adm ocp-certificates regenerate-machine-config-server-serving-cert",
		remoteAdminKubeConfig)

	logger.Infof("RUN: %s", command)
	stdout, err := master.DebugNodeWithChroot(strings.Split(command, " ")...)

	logger.Infof("%s", stdout)

	return err
}

// skipIfNoTechPreview skips the test if TechPreviewNoUpgrade is not enabled
func skipIfNoTechPreview(oc *exutil.CLI) {
	if !exutil.IsTechPreviewNoUpgrade(oc) {
		g.Skip("featureSet: TechPreviewNoUpgrade is required for this test")
	}
}

func jsonEncode(s string) string {
	e, err := json.Marshal(s)
	if err != nil {
		e2e.Failf("Error json encoding the string: %s", s)
	}
	return string(e)
}

func generateTempFilePath(dir, pattern string) string {
	return filepath.Join(dir, strings.ReplaceAll(pattern, "*", exutil.GetRandomString()))
}

func getDropinFileConfig(unitName string, enabled bool, fileName, fileContent string) string {
	// Escape not valid characters in json from the file content
	escapedContent := jsonEncode(fileContent)
	return fmt.Sprintf(`{"name": "%s", "enabled": %t, "dropins": [{"name": "%s", "contents": %s}]}`, unitName, enabled, fileName, escapedContent)
}

func getSingleUnitConfig(unitName string, unitEnabled bool, unitContents string) string {
	// Escape not valid characters in json from the file content
	escapedContent := jsonEncode(unitContents)
	return fmt.Sprintf(`{"name": "%s", "enabled": %t, "contents": %s}`, unitName, unitEnabled, escapedContent)
}

func getMaskServiceWithContentsConfig(name string, mask bool, unitContents string) string {
	// Escape not valid characters in json from the file content
	escapedContent := jsonEncode(unitContents)
	return fmt.Sprintf(`{"name": "%s", "mask": %t, "contents": %s}`, name, mask, escapedContent)
}

func getMaskServiceConfig(name string, mask bool) string {
	return fmt.Sprintf(`{"name": "%s", "mask": %t}`, name, mask)
}

// GetCertificatesInfoFromPemBundle extracts certificate information from a PEM bundle
func GetCertificatesInfoFromPemBundle(bundleName string, pemBundle []byte) ([]CertificateInfo, error) {
	var certificatesInfo []CertificateInfo

	if pemBundle == nil {
		return nil, fmt.Errorf("provided pem bundle is nil")
	}

	if len(pemBundle) == 0 {
		logger.Infof("Empty pem bundle")
		return certificatesInfo, nil
	}

	for {
		block, rest := pem.Decode(pemBundle)
		if block == nil {
			return nil, fmt.Errorf("failed to parse certificate PEM:\n%s", string(pemBundle))
		}

		logger.Infof("FOUND: %s", block.Type)
		if block.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("only CERTIFICATES are expected in the bundle, but a type %s was found in it", block.Type)
		}

		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}

		certificatesInfo = append(
			certificatesInfo,
			CertificateInfo{
				BundleFile: bundleName,
				NotAfter:   cert.NotAfter.Format(time.RFC3339),
				NotBefore:  cert.NotBefore.Format(time.RFC3339),
				Signer:     cert.Issuer.String(),
				Subject:    cert.Subject.String(),
			},
		)

		pemBundle = rest
		if len(rest) == 0 {
			break
		}

	}
	return certificatesInfo, nil
}

// createCA creates a new CA certificate and private key
//
//nolint:unparam
func createCA(tmpDir, caFileName string) (keyPath, caPath string, err error) {
	keyFileName := "privateKey.pem"
	caPath = filepath.Join(tmpDir, caFileName)
	keyPath = filepath.Join(tmpDir, keyFileName)

	logger.Infof("Creating CA in directory %s", tmpDir)
	logger.Infof("Create key")
	keyArgs := []string{"genrsa", "-out", keyFileName, "4096"}
	cmd := exec.Command("openssl", keyArgs...)
	cmd.Dir = tmpDir

	output, err := cmd.CombinedOutput()
	if err != nil {
		logger.Errorf("%s", string(output))
		return "", "", err
	}

	logger.Infof("Create CA")

	caArgs := []string{"req", "-new", "-x509", "-nodes", "-days", "3600", "-key", "privateKey.pem", "-out", caFileName, "-subj", "/OU=MCO QE/CN=example.com"}

	cmd = exec.Command("openssl", caArgs...)
	cmd.Dir = tmpDir

	output, err = cmd.CombinedOutput()
	if err != nil {
		logger.Errorf("%s", string(output))
		return "", "", err
	}

	return keyPath, caPath, nil
}

// ToJSON converts the given string in to JSON format
func ToJSON(content string) (string, error) {
	var js json.RawMessage
	if json.Unmarshal([]byte(content), &js) == nil {
		// the string is already JSON, no need to manipulate it
		return content, nil
	}

	bytes, err := yaml.YAMLToJSON([]byte(content))
	return string(bytes), err
}

// getCertsFromKubeconfig extracts the CA certificate from a kubeconfig file
func getCertsFromKubeconfig(kubeconfig string) (string, error) {
	// We don't know if the kubeconfig file will be in YAML or in JSON format
	// We will transform it into JSON
	JSONstring, err := ToJSON(kubeconfig)
	if err != nil {
		return "", err
	}

	currentCtx := gjson.Get(JSONstring, "current-context")
	logger.Debugf("Context: %s\n", currentCtx)
	if !currentCtx.Exists() || currentCtx.String() == "" {
		return "", fmt.Errorf("no current-contenxt in the provided kubeconfig")
	}

	logger.Debugf("Current context: %s", currentCtx.String())

	cluster := gjson.Get(JSONstring, `contexts.#(name=="`+currentCtx.String()+`").context.cluster`)
	if !cluster.Exists() || cluster.String() == "" {
		return "", fmt.Errorf("no current cluster information for context %s in the provided kubeconfig", currentCtx.String())
	}

	logger.Debugf("Cluster: %s\n", cluster.String())

	cert64 := gjson.Get(JSONstring, `clusters.#(name=="`+cluster.String()+`").cluster.certificate-authority-data`)
	if !cert64.Exists() || cert64.String() == "" {
		return "", fmt.Errorf("no current certificate-authority-data information for context %s and cluster %s in the provided kubeconfig", currentCtx.String(), cluster.String())
	}

	cert, err := b64.StdEncoding.DecodeString(cert64.String())
	if err != nil {
		logger.Errorf("The certiifcate provided in the kubeconfig is not base64 encoded")
		return "", err
	}

	logger.Infof("Certificate successfully extracted from kubeconfig data")
	logger.Debugf("Cert: %s\n", string(cert))
	return string(cert), nil
}

// GetBase64EncodedFileSourceContent encodes file content as a base64 data URI
func GetBase64EncodedFileSourceContent(fileContent string) string {
	encodedContent := b64.StdEncoding.EncodeToString([]byte(fileContent))

	return "data:text/plain;charset=utf-8;base64," + encodedContent
}

// PtrTo returns a pointer to the given value
func PtrTo[T any](v T) *T {
	return &v
}

// PtrInt returns the pointer to an integer
func PtrInt(a int) *int {
	return &a
}

func ConvertOctalPermissionsToDecimalOrFail(octalPerm string) int {
	o.ExpectWithOffset(1, octalPerm).To(o.And(
		o.Not(o.BeEmpty()),
		o.HavePrefix("0"),
	),
		"Error the octal permissions %s should not be empty and should start with a '0' character")

	// parse the octal string and conver to integer
	iMode, err := strconv.ParseInt(octalPerm, 8, 64)
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error parsing string %s to ocatl", octalPerm)

	return int(iMode)
}

// ConvertDecimalToOctalPermissions returns a numeric file mode as the 4 digit octal string that RemoteFile reports (0644, 4755)
func ConvertDecimalToOctalPermissions(mode int) string {
	return fmt.Sprintf("%04o", mode)
}

// newIgn32File returns a file definition with the given content, mode and numeric owner ids
func newIgn32File(path, content string, mode, uid, gid int) ign32File {
	return ign32File{
		Path:     path,
		Contents: ign32Contents{Source: GetBase64EncodedFileSourceContent(content)},
		Mode:     PtrInt(mode),
		User:     &ign32FileUser{ID: PtrInt(uid)},
		Group:    &ign32FileGroup{ID: PtrInt(gid)},
	}
}

// RemoveAllMCDPods removes all MCD pods in openshift-machine-config-operator namespace
func RemoveAllMCDPods(oc *exutil.CLI) error {
	return removeMCOPods(oc, "-l", "k8s-app=machine-config-daemon")
}

// removeAllMCOPods removes all MCO pods in openshift-machine-config-operator namespace matching the given selector args
func removeMCOPods(oc *exutil.CLI, argsSelector ...string) error {
	args := append([]string{"pods", "-n", MachineConfigNamespace}, argsSelector...)
	err := oc.AsAdmin().WithoutNamespace().Run("delete").Args(args...).Execute()
	if err != nil {
		logger.Errorf("Cannot delete the pods in %s namespace", MachineConfigNamespace)
		return err
	}

	return nil
}

// waitForAllMCOPodsReady waits for all MCO pods to be running and ready
func waitForAllMCOPodsReady(oc *exutil.CLI, timeout time.Duration) error {
	logger.Infof("Waiting for MCO pods to be runnging and ready in namespace %s", MachineConfigNamespace)
	mcoPodsList := NewNamespacedResourceList(oc.AsAdmin(), "pod", MachineConfigNamespace)
	mcoPodsList.PrintDebugCommand()
	immediate := false
	// Returns the "ready" status value unless the pod is in "Completed" status, which is ignored
	template := `'{{- range .items -}}{{- range .status.conditions -}}{{- if ne .reason "PodCompleted" -}}{{- if eq .type "Ready" -}}{{- .status}} {{" "}}{{- end -}}{{- end -}}{{- end -}}{{- end -}}'`
	waitErr := wait.PollUntilContextTimeout(context.TODO(), 10*time.Second, timeout, immediate,
		func(_ context.Context) (bool, error) {
			status, err := mcoPodsList.GetTemplate(template)
			if err != nil {
				logger.Errorf("Problems getting pods info. Trying again")
				return false, nil
			}

			if strings.Contains(status, FalseString) {
				return false, nil
			}

			return strings.Contains(status, TrueString), nil
		})

	if waitErr != nil {
		_ = oc.AsAdmin().WithoutNamespace().Run("get").Args("pods", "-n", MachineConfigNamespace).Execute()
		return fmt.Errorf("mco pods were deleted in namespace %s, but they did not become ready", MachineConfigNamespace)
	}

	return nil
}

// checkAllOperatorsHealthy fails the test if any ClusterOperator resource is degraded
func checkAllOperatorsHealthy(oc *exutil.CLI, timeout, poll string) {
	o.Eventually(func(gm o.Gomega) { // Passing o.Gomega as parameter we can use assertions inside the Eventually function without breaking the retries.
		ops, err := NewResourceList(oc.AsAdmin(), "co").GetAll()
		gm.Expect(err).NotTo(o.HaveOccurred(), "Could not get a list with all the clusteroperator resources")

		for _, op := range ops {
			gm.Expect(&op).NotTo(BeDegraded(), "%s is Degraded!. \n%s", op.PrettyString())
		}
	}, timeout, poll).
		Should(o.Succeed(),
			"There are degraded ClusterOperators!")
}

// WaitForStableCluster waits for the cluster to be stable for a minimum period
func WaitForStableCluster(oc *exutil.CLI, minimumStable, timeout string) error {
	err := oc.AsAdmin().Run("adm").Args("wait-for-stable-cluster", "--minimum-stable-period", minimumStable, "--timeout", timeout).Execute()
	if err != nil {
		oc.Run("get").Args("co").Execute()
	}
	return err
}

// GetAPIServerInternalURI returns the API server internal URI
func GetAPIServerInternalURI(oc *exutil.CLI) (string, error) {
	infra := NewResource(oc, "infrastructure", "cluster")
	apiServerInternalURI, err := infra.Get(`{.status.apiServerInternalURI}`)
	if err != nil {
		return "", err
	}

	return regexp.MustCompile(`^https*:\/\/(.*):\d+$`).ReplaceAllString(strings.TrimSpace(apiServerInternalURI), `$1`), nil
}

// splitCommandString splits a string taking into account double quotes and single quotes, unscaping the quotes if necessary
func splitCommandString(strCommand string) []string {
	command := []string{}
	insideDoubleQuote := false
	insideSingleQuote := false

	isSingleQuote := func(b byte) bool {
		return b == '\'' && !insideDoubleQuote
	}

	isDoubleQuote := func(b byte) bool {
		return b == '"' && !insideSingleQuote
	}

	arg := []byte{}
	for _, char := range []byte(strings.TrimSpace(strCommand)) {
		if isDoubleQuote(char) {

			// skip the first character of the quote
			if !insideDoubleQuote {
				insideDoubleQuote = true
				continue
			}
			// we are inside a quote
			// if the new double quote is scaped we unscape it and continue inside a quote
			if arg[len(arg)-1] == '\\' {
				arg[len(arg)-1] = '"'
				continue
			}

			// If there is no scaped char the we get out of the quote state ignoring the last character of the quote
			insideDoubleQuote = false
			continue

		}

		if isSingleQuote(char) {
			// skip the first character of the quote
			if !insideSingleQuote {
				insideSingleQuote = true
				continue
			}
			// we are inside a quote
			// if the new single quote is scaped we unscape it and continue inside a quote
			if arg[len(arg)-1] == '\\' {
				arg[len(arg)-1] = '\''
				continue
			}

			// If there is no scaped char the we get out of the quote state ignoring the last character of the quote
			insideSingleQuote = false
			continue

		}

		if char == ' ' && !insideDoubleQuote && !insideSingleQuote {
			command = append(command, string(arg))
			arg = []byte{}
			continue
		}

		arg = append(arg, char)
	}
	if len(arg) > 0 {
		command = append(command, string(arg))
	}

	return command
}

func getMachineConfigControllerPod(oc *exutil.CLI) (string, error) {
	pod, err := oc.AsAdmin().WithoutNamespace().Run("get").Args("pod", "-n", MachineConfigNamespace, "-l", ControllerLabel+"="+ControllerLabelValue, "-o", `jsonpath={.items[?(@.status.phase=="Running")].metadata.name}`).Output()
	logger.Infof("machine-config-controller pod name is %s", pod)
	return pod, err
}

// skipTestIfNotIPI skips the test if the cluster is not IPI
func skipTestIfNotIPI(oc *exutil.CLI) {
	// We assume that if nodes cannot be scaled then the cluster is UPI
	SkipTestIfWorkersCannotBeScaled(oc)
}

// getAllKubeProxyPod returns the kube-rbac-proxy- pod for given namespace
func getAllKubeProxyPod(oc *exutil.CLI, namespace string) ([]string, error) {
	var kubeRabcProxyPodList []string
	getKubeProxyPod, err := exutil.GetAllPods(oc.AsAdmin(), namespace)
	for i := range getKubeProxyPod {
		if strings.Contains(getKubeProxyPod[i], "kube-rbac-proxy-crio-") {
			kubeRabcProxyPodList = append(kubeRabcProxyPodList, getKubeProxyPod[i])
		}
	}
	if len(kubeRabcProxyPodList) == 0 {
		logger.Infof("Empty kube-rbac-proxy-crio- pod list")
		return kubeRabcProxyPodList, err
	}
	logger.Infof("Get all Kube proxy pod list: %s", kubeRabcProxyPodList)
	return kubeRabcProxyPodList, err
}

func validateMcpNodeDegraded(mc *MachineConfig, mcp *MachineConfigPool, expectedNDMessage, expectedNDReason string, checkCODegraded bool) {
	defer func() {
		o.Expect(mcp.RecoverFromDegraded()).To(o.Succeed(), "The MCP could not be recovered from Degraded status")
	}()
	defer o.Eventually(mc.Delete).Should(o.Succeed(), "Could not delete the offending MC")
	mc.create()
	logger.Infof("OK!\n")

	checkDegraded(mcp, expectedNDMessage, expectedNDReason, "NodeDegraded", checkCODegraded, 2)
}

// validate that the machine config 'mc' degrades machineconfigpool 'mcp', due to RenderDegraded error matching expectedNDMessage, expectedNDReason
func validateMcpRenderDegraded(mc *MachineConfig, mcp *MachineConfigPool, expectedRDMessage, expectedRDReason string) { //nolint:unparam
	defer o.Eventually(mcp, "5m", "20s").ShouldNot(BeDegraded(), "The MCP was not recovered from Degraded status after deleting the offending MC")
	defer o.Eventually(mc.Delete).Should(o.Succeed(), "Could not delete the offending MC")
	mc.create()
	logger.Infof("OK!\n")

	checkDegraded(mcp, expectedRDMessage, expectedRDReason, "RenderDegraded", false, 2)
}

// skipTestIfNotSupportedPlatform skips the test if the current platform matches one of the provided not supported platforms
func skipTestIfNotSupportedPlatform(oc *exutil.CLI, notsupported ...string) {
	p := exutil.CheckPlatform(oc)
	for _, nsp := range notsupported {
		if strings.EqualFold(nsp, p) {
			g.Skip("Skip this test scenario because it is not supported on the " + p + " platform")
		}
	}
}

func getAlertsByName(oc *exutil.CLI, alertName string) ([]map[string]interface{}, error) {
	mon, monErr := exutil.NewMonitor(oc.AsAdmin())
	if monErr != nil {
		return nil, monErr
	}

	allAlerts, allAlertsErr := mon.GetAlerts()

	if allAlertsErr != nil {
		return nil, allAlertsErr
	}

	logger.Infof("get all alerts: %s\n", allAlerts)

	// Validate JSON
	if !gjson.Valid(allAlerts) {
		return nil, fmt.Errorf("cannot parse json string: %s", allAlerts)
	}

	// Use gjson to filter alerts by name - translate JSONPath to gjson syntax
	// Original JSONPath: {.data.alerts[?(@.labels.alertname=="%s")]}
	// gjson syntax: data.alerts.#(labels.alertname=="%s")#
	gjsonPath := fmt.Sprintf(`data.alerts.#(labels.alertname=="%s")#`, alertName)
	filteredAlertsResult := gjson.Get(allAlerts, gjsonPath)

	if !filteredAlertsResult.IsArray() {
		return nil, fmt.Errorf("expected filtered alerts to be an array, but got: %s", filteredAlertsResult.String())
	}

	// Convert gjson.Result array to []map[string]interface{} using Value()
	filteredAlerts := []map[string]interface{}{}
	for _, alert := range filteredAlertsResult.Array() {
		alertMap, ok := alert.Value().(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("error converting alert to map: %v", alert)
		}
		filteredAlerts = append(filteredAlerts, alertMap)
	}

	return filteredAlerts, nil
}

// skipTestIfRTKernel skips the current test if the cluster is using real time kernel
func skipTestIfRTKernel(oc *exutil.CLI) {
	wMcp := NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolWorker)
	mMcp := NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolMaster)

	isWorkerRT, err := wMcp.IsRealTimeKernel()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error trying to know if realtime kernel is active worker pool")

	isMasterRT, err := mMcp.IsRealTimeKernel()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error trying to know if realtime kernel is active master pool")

	if isWorkerRT || isMasterRT {
		g.Skip("Pools are using real time kernel configuration. This test cannot be executed if the cluster is using RT kernel.")
	}
}

// skipTestIfOsIsNotCoreOs it will either skip the test case in case of worker node is not CoreOS or will return the CoreOS worker node
func skipTestIfOsIsNotCoreOs(oc *exutil.CLI) *Node {
	allCoreOs := NewNodeList(oc.AsAdmin()).GetAllCoreOsWokerNodesOrFail()
	if len(allCoreOs) == 0 {
		g.Skip("CoreOs is required to execute this test case!")
	}
	return allCoreOs[0]
}

// IsSNO returns true if the cluster is a SNO cluster
func IsSNO(oc *exutil.CLI) bool {
	return len(OrFail(NewNodeList(oc.AsAdmin()).GetAll())) == 1
}

// IsExecShellError returns true if the error is due to a failure in the command execution, and not a failue elsewhere (for example, a system failure previous to the shell command execution)
func IsExecShellError(err error) bool {
	if unwrapped := errors.Unwrap(err); unwrapped != nil {
		_, ok := unwrapped.(*exec.ExitError)
		return ok
	}
	_, ok := err.(*exec.ExitError)
	return ok
}

// UnwrapExecCode unwraps the error and extracts the stderr string if possible
func UnwrapExecCode(err error) (int, error) {
	if unwrapped := errors.Unwrap(err); unwrapped != nil {
		exitError, ok := unwrapped.(*exec.ExitError)
		if ok {
			return exitError.ExitCode(), nil
		}
	}
	return -1, fmt.Errorf("no exit code available in the provided error %s", err)
}

func getTimeDifferenceInMinute(oldTimestamp, newTimestamp string) float64 {
	// Parse timestamps using time.Parse with proper layout
	// Layout matches format: HH:MM:SS.ffffff (1-6 digit fractional seconds)
	y, m, d := time.Now().Date()
	datePrefix := fmt.Sprintf("%04d-%02d-%02d ", y, m, d)

	// Parse old timestamp
	oldTime, err := time.Parse("2006-01-02 15:04:05.999999999", datePrefix+oldTimestamp)
	if err != nil {
		// Fallback: try parsing without fractional seconds
		oldTime, err = time.Parse("2006-01-02 15:04:05", datePrefix+strings.Split(oldTimestamp, ".")[0])
		if err != nil {
			logger.Errorf("Failed to parse old timestamp '%s': %v", oldTimestamp, err)
			return 0
		}
	}

	// Parse new timestamp
	newTime, err := time.Parse("2006-01-02 15:04:05.999999999", datePrefix+newTimestamp)
	if err != nil {
		// Fallback: try parsing without fractional seconds
		newTime, err = time.Parse("2006-01-02 15:04:05", datePrefix+strings.Split(newTimestamp, ".")[0])
		if err != nil {
			logger.Errorf("Failed to parse new timestamp '%s': %v", newTimestamp, err)
			return 0
		}
	}

	return newTime.Sub(oldTime).Minutes()
}

func filterTimestampFromLogs(logs string, numberOfTimestamp int) []string {
	return regexp.MustCompile(`(?m)\b[0-9]{1,2}:[0-9]{1,2}:[0-9]{1,2}\.[0-9]{1,6}\b`).FindAllString(logs, numberOfTimestamp)
}

// AddToAllMachineSets adds a delta to all ManagedMachineResources replicas and wait for them to be ready
func AddToAllMachineSets(oc *exutil.CLI, delta int) error {
	allMs := OrFail(GetAllManagedMachineResources(oc))

	var addErr error
	modifiedMSs := []ManagedMachineResource{}
	for _, ms := range allMs {
		addErr = ms.AddToScale(delta)
		if addErr == nil {
			modifiedMSs = append(modifiedMSs, ms)
		} else {
			break
		}
	}

	if addErr != nil {
		logger.Infof("Error reconfiguring MachineSets. Restoring original replicas.")
		for _, ms := range modifiedMSs {
			_ = ms.AddToScale(-1 * delta)
		}

		return addErr
	}

	var waitErr error
	for _, ms := range allMs {
		immediate := true
		waitErr = wait.PollUntilContextTimeout(context.TODO(), 30*time.Second, 20*time.Minute, immediate, func(_ context.Context) (bool, error) { return ms.GetIsReady(), nil })
		if waitErr != nil {
			logger.Errorf("MachineSet %s is not ready. Restoring original replicas.", ms.GetName())
			for _, ms := range modifiedMSs {
				_ = ms.AddToScale(-1 * delta)
			}
			break
		}
	}

	return waitErr
}

// checkUpdatedLists Compares that 2 lists are ordered in steps.
// when we update nodes with maxUnavailable>1, since we are polling, we cannot make sure
// that the sorted lists have the same order one by one. We can only make sure that the steps
// defined by maxUnavailable have the right order.
// If step=1, it is the same as comparing that both lists are equal.
func checkUpdatedLists(l, r []*Node, step int) bool {
	if len(l) != len(r) {
		logger.Errorf("Compared lists have different size")
		return false
	}

	indexStart := 0
	for i := 0; i < len(l); i += step {
		indexEnd := i + step
		if (i + step) > (len(l)) {
			indexEnd = len(l)
		}

		// Create 2 sublists with the size of the step
		stepL := l[indexStart:indexEnd]
		stepR := r[indexStart:indexEnd]
		indexStart += step

		// All elements in one sublist should exist in the other one
		// but they dont have to be in the same order.
		for _, nl := range stepL {
			found := false
			for _, nr := range stepR {
				if nl.GetName() == nr.GetName() {
					found = true
					break
				}

			}
			if !found {
				logger.Errorf("Nodes were not updated in the right order. Comparing steps %s and %s\n", stepL, stepR)
				return false
			}
		}

	}
	return true

}

// getSATokenFromContainer gets the service account token from a container
func getSATokenFromContainer(oc *exutil.CLI, podName, podNamespace, container string) string {
	podOut, err := exutil.RemoteShContainer(oc, podNamespace, podName, container, "cat", "/var/run/secrets/kubernetes.io/serviceaccount/token")
	o.Expect(err).NotTo(o.HaveOccurred())

	return strings.TrimSpace(podOut)
}

// getHostFromRoute gets the host from a route
func getHostFromRoute(oc *exutil.CLI, routeName, routeNamespace string) string {
	stdout, err := oc.AsAdmin().WithoutNamespace().Run("get").Args("route", routeName, "-n", routeNamespace, "-o", "jsonpath={.spec.host}").Output()
	o.Expect(err).NotTo(o.HaveOccurred())

	return stdout
}

// getPrometheusQueryResults executes a Prometheus query and returns the results
func getPrometheusQueryResults(oc *exutil.CLI, query string) string {
	token := getSATokenFromContainer(oc, "prometheus-k8s-0", "openshift-monitoring", "prometheus")

	routeHost := getHostFromRoute(oc, "prometheus-k8s", "openshift-monitoring")
	url := fmt.Sprintf("https://%s/api/v1/query?query=%s", routeHost, query)
	headers := fmt.Sprintf("Authorization: Bearer %s", token)

	curlCmd := fmt.Sprintf("curl -ks -H '%s' %s", headers, url)
	logger.Infof("curl cmd:\n %s", curlCmd)

	curlOutput, cmdErr := exec.Command("bash", "-c", curlCmd).Output()
	o.Expect(cmdErr).NotTo(o.HaveOccurred())

	return string(curlOutput)
}

// getMachineConfigOperatorPod gets the machine-config-operator pod name
func getMachineConfigOperatorPod(oc *exutil.CLI) (string, error) {
	pods, err := exutil.GetAllPodsWithLabel(oc.AsAdmin(), MachineConfigNamespace, "k8s-app=machine-config-operator")
	if err != nil {
		return "", err
	}
	if len(pods) == 0 {
		return "", fmt.Errorf("no machine-config-operator pod found")
	}
	logger.Infof("machine-config-operator pod name is %s", pods[0])
	return pods[0], nil
}

// IsDisconnectedCluster returns true if the cluster has no external network
// access by attempting to reach an external endpoint from a node.
// The cluster proxy settings, if any, are sourced from the node's
// /etc/mco/proxy.env so that connectivity is checked through the proxy.
func IsDisconnectedCluster(oc *exutil.CLI) bool {
	// Use a master node from the master pool, since oc debug is not supported in Windows nodes
	masterPool := NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolMaster)
	node := masterPool.GetNodesOrFail()[0]
	output, _ := node.DebugNodeWithChroot("sh", "-c",
		"set -a; source /etc/mco/proxy.env; curl -s --connect-timeout 5 https://fedoraproject.org/static/hotspot.txt &>/dev/null && echo Connected || echo Disconnected")
	return !strings.Contains(output, "Connected")
}

// WrapWithBracketsIfIpv6 wraps IPv6 addresses with brackets for use in URLs
func WrapWithBracketsIfIpv6(ip string) (string, error) {
	parsedIP := net.ParseIP(ip)
	if parsedIP == nil {
		return "", fmt.Errorf("the string %s is not a valid IP", ip)
	}

	// If it is an IPV6 address, wrap it
	if parsedIP.To4() == nil {
		return "[" + ip + "]", nil
	}

	return ip, nil
}

// ToInterfaceSlice converts a gjson.Result array to a slice of interfaces
func ToInterfaceSlice(r gjson.Result) []interface{} {
	if !r.IsArray() {
		return nil
	}
	arr := r.Array()
	result := make([]interface{}, len(arr))
	for i, elem := range arr {
		result[i] = elem.Value()
	}
	return result
}

// skipTestIfExtensionsAreUsed skips the current test if any extension has been deployed in the nodes
func skipTestIfExtensionsAreUsed(oc *exutil.CLI) {
	wMcp := NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolWorker)
	mMcp := NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolMaster)

	wCurrentMC, err := wMcp.GetConfiguredMachineConfig()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error trying to get the current MC configured in worker pool")

	mCurrentMC, err := mMcp.GetConfiguredMachineConfig()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error trying to get the current MC configured in master pool")

	wExtensions, err := wCurrentMC.GetExtensions()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error trying to get the extensions configured in MC: %s", wCurrentMC.GetName())

	mExtensions, err := mCurrentMC.GetExtensions()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error trying to get the extensions configured in MC: %s", mCurrentMC.GetName())

	if wExtensions != "[]" || mExtensions != "[]" {
		g.Skip("Current cluster is using extensions. This test cannot be execute in a cluster using extensions")
	}

}

// GetImageRegistryCertificates returns a map with the image registry certificates content. Key=certificate file name, Value=certificate content
func GetImageRegistryCertificates(oc *exutil.CLI) (map[string]string, error) {
	return GetDataFromConfigMap(oc.AsAdmin(), "openshift-config-managed", "image-registry-ca")
}

// GetManagedMergedTrustedImageRegistryCertificates returns a map with the merged trusted image registry certificates content. Key=certificate file name, Value=certificate content
func GetManagedMergedTrustedImageRegistryCertificates(oc *exutil.CLI) (map[string]string, error) {
	return GetDataFromConfigMap(oc.AsAdmin(), "openshift-config-managed", "merged-trusted-image-registry-ca")
}

// GetDataFromConfigMap returns a map[string]string with the information of the ".data" section of a configmap
func GetDataFromConfigMap(oc *exutil.CLI, namespace, name string) (map[string]string, error) {
	data := map[string]string{}
	cm := NewNamespacedResource(oc.AsAdmin(), "ConfigMap", namespace, name)
	dataJSON, err := cm.Get(`{.data}`)
	if err != nil {
		return nil, err
	}

	if dataJSON == "" {
		return data, nil
	}

	if err := json.Unmarshal([]byte(dataJSON), &data); err != nil {
		return nil, err
	}

	return data, nil
}

// isReleasePayloadSigned checks whether the current cluster's release payload is signed.
// CI/nightly payloads are not signed, only official GA releases published to
// quay.io/openshift-release-dev/ocp-release are. We consider any image from
// that repository to be signed.
//
// If this check is not sufficient, the signature can be verified by sending an HTTP HEAD request
// to Red Hat's signature store. Signatures are stored at
// https://mirror.openshift.com/pub/openshift-v4/signatures/openshift-release-dev/ocp-release/<digest>/signature-1
// where <digest> is the image's sha256 digest with ":" replaced by "=". A 200 response means the payload is signed.
func isReleasePayloadSigned(oc *exutil.CLI) (bool, error) {
	cv := NewResource(oc, "clusterversion", "version")

	releaseImage, err := cv.Get(`{.status.desired.image}`)
	if err != nil {
		return false, fmt.Errorf("could not get release image from clusterversion: %w", err)
	}
	if releaseImage == "" {
		return false, fmt.Errorf("release image is empty in clusterversion")
	}

	if !strings.Contains(releaseImage, "quay.io/openshift-release-dev/ocp-release") {
		logger.Infof("Release image %s is not from quay.io/openshift-release-dev/ocp-release, payload is not signed", releaseImage)
		return false, nil
	}

	logger.Infof("Release image %s is from quay.io/openshift-release-dev/ocp-release, payload is signed", releaseImage)
	return true, nil
}
