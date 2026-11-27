package extended

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	g "github.com/onsi/ginkgo/v2"
	o "github.com/onsi/gomega"
	exutil "github.com/openshift/machine-config-operator/test/extended-priv/util"
	"github.com/openshift/machine-config-operator/test/extended-priv/util/architecture"
	logger "github.com/openshift/machine-config-operator/test/extended-priv/util/logext"
	"github.com/tidwall/gjson"
	"k8s.io/apimachinery/pkg/util/wait"
	e2e "k8s.io/kubernetes/test/e2e/framework"
)

// CertExprity describes the information that MCPs are reporting about a given certificate.
type CertExpiry struct {
	// Bundle where the cert is storaged
	Bundle string `json:"bundle"`
	// Date fields have been temporarily removed by devs:  https://github.com/openshift/machine-config-operator/pull/3866
	// Expiry expiration date for the certificate
	Expiry string `json:"expiry"`
	// Subject certificate's subject
	Subject string `json:"subject"`
}

// MachineConfigPool struct is used to handle MachineConfigPool resources in OCP
type MachineConfigPool struct {
	template string
	Resource
	MinutesWaitingPerNode int
}

// MachineConfigPoolList struct handles list of MCPs
type MachineConfigPoolList struct {
	ResourceList
}

// NewMachineConfigPool create a NewMachineConfigPool struct
func NewMachineConfigPool(oc *exutil.CLI, name string) *MachineConfigPool {
	return &MachineConfigPool{Resource: *NewResource(oc, "mcp", name), MinutesWaitingPerNode: DefaultMinutesWaitingPerNode}
}

// MachineConfigPoolList construct a new node list struct to handle all existing nodes
func NewMachineConfigPoolList(oc *exutil.CLI) *MachineConfigPoolList {
	return &MachineConfigPoolList{*NewResourceList(oc, "mcp")}
}

// String implements the Stringer interface

func (mcp *MachineConfigPool) create() {
	exutil.CreateClusterResourceFromTemplate(mcp.oc, "--ignore-unknown-parameters=true", "-f", mcp.template, "-p", "NAME="+mcp.name)
	mcp.waitForComplete()
}

func (mcp *MachineConfigPool) delete() {
	logger.Infof("deleting custom mcp: %s", mcp.name)
	err := mcp.oc.AsAdmin().WithoutNamespace().Run("delete").Args("mcp", mcp.name, "--ignore-not-found=true").Execute()
	o.Expect(err).NotTo(o.HaveOccurred())
}

func (mcp *MachineConfigPool) pause(enable bool) {
	logger.Infof("patch mcp %v, change spec.paused to %v", mcp.name, enable)
	err := mcp.Patch("merge", `{"spec":{"paused": `+strconv.FormatBool(enable)+`}}`)
	o.Expect(err).NotTo(o.HaveOccurred())
}

// IsPaused return true is mcp is paused
func (mcp *MachineConfigPool) IsPaused() bool {
	return IsTrue(mcp.GetOrFail(`{.spec.paused}`))
}

// IsCustom returns true if the pool is not the master pool nor the worker pool
func (mcp *MachineConfigPool) IsCustom() bool {
	return !mcp.IsMaster() && !mcp.IsWorker()
}

// IsMaster returns true if the pool is the master pool
func (mcp *MachineConfigPool) IsMaster() bool {
	return mcp.GetName() == MachineConfigPoolMaster
}

// IsWorker returns true if the pool is the worker pool
func (mcp *MachineConfigPool) IsWorker() bool {
	return mcp.GetName() == MachineConfigPoolWorker
}

// IsEmpty returns true if the pool has no nodes
func (mcp *MachineConfigPool) IsEmpty() bool {
	var (
		numNodes int
	)

	o.Eventually(func() (err error) {
		numNodes, err = mcp.GetMachineCountStatusAsInt()
		return err
	}, "2m", "10s").Should(o.Succeed(),
		"It was not possible to get the status.machineCount value for MPC %s", mcp.GetName())
	return numNodes == 0
}

// GetMaxUnavailable gets the value of maxUnavailable
func (mcp *MachineConfigPool) GetMaxUnavailableInt() (int, error) {
	maxUnavailableString, err := mcp.Get(`{.spec.maxUnavailable}`)
	if err != nil {
		return -1, err
	}

	if maxUnavailableString == "" {
		logger.Infof("maxUnavailable not configured in mcp %s, default value is 1", mcp.GetName())
		return 1, nil
	}

	maxUnavailableInt, convErr := strconv.Atoi(maxUnavailableString)

	if convErr != nil {
		logger.Errorf("Error converting maxUnavailableString to integer: %s", convErr)
		return -1, convErr
	}

	return maxUnavailableInt, nil
}

// SetMaxUnavailable sets the value for maxUnavailable
func (mcp *MachineConfigPool) SetMaxUnavailable(maxUnavailable int) {
	logger.Infof("patch mcp %v, change spec.maxUnavailable to %d", mcp.name, maxUnavailable)
	err := mcp.Patch("merge", fmt.Sprintf(`{"spec":{"maxUnavailable": %d}}`, maxUnavailable))
	o.Expect(err).NotTo(o.HaveOccurred())
}

// SetOsImageStream sets the osImageStream name for the MCP
func (mcp *MachineConfigPool) SetOsImageStream(streamName string) error {
	logger.Infof("patch mcp %v, change spec.osImageStream.name to %s", mcp.name, streamName)
	return mcp.Patch("merge", fmt.Sprintf(`{"spec":{"osImageStream":{"name":"%s"}}}`, streamName))
}

// GetOsImageStream returns the osImageStream name configured in spec
func (mcp *MachineConfigPool) GetOsImageStream() (string, error) {
	return mcp.Get(`{.spec.osImageStream.name}`)
}

// GetStatusOsImageStream returns the osImageStream from MCP status
func (mcp *MachineConfigPool) GetStatusOsImageStream() (string, error) {
	return mcp.Get(`{.status.osImageStream.name}`)
}

// RemoveMaxUnavailable removes spec.maxUnavailable attribute from the pool config
func (mcp *MachineConfigPool) RemoveMaxUnavailable() {
	logger.Infof("patch mcp %v, removing spec.maxUnavailable", mcp.name)
	err := mcp.Patch("json", `[{ "op": "remove", "path": "/spec/maxUnavailable" }]`)
	o.Expect(err).NotTo(o.HaveOccurred())
}

func (mcp *MachineConfigPool) getConfigNameOfSpec() (string, error) {
	output, err := mcp.Get(`{.spec.configuration.name}`)
	logger.Infof("spec.configuration.name of mcp/%v is %v", mcp.name, output)
	return output, err
}

func (mcp *MachineConfigPool) getConfigNameOfSpecOrFail() string {
	config, err := mcp.getConfigNameOfSpec()
	o.Expect(err).NotTo(o.HaveOccurred(), "Get config name of spec failed")
	return config
}

func (mcp *MachineConfigPool) getConfigNameOfStatus() (string, error) {
	output, err := mcp.Get(`{.status.configuration.name}`)
	logger.Infof("status.configuration.name of mcp/%v is %v", mcp.name, output)
	return output, err
}

func (mcp *MachineConfigPool) getConfigNameOfStatusOrFail() string {
	config, err := mcp.getConfigNameOfStatus()
	o.Expect(err).NotTo(o.HaveOccurred(), "Get config name of status failed")
	return config
}

func (mcp *MachineConfigPool) GetMachineCountStatusAsInt() (int, error) {
	machineCountStr, ocErr := mcp.Get(`{.status.machineCount}`)
	if ocErr != nil {
		logger.Infof("Error getting machineCount: %s", ocErr)
		return -1, ocErr
	}

	if machineCountStr == "" {
		return -1, fmt.Errorf(".status.machineCount value is not already set in MCP %s", mcp.GetName())
	}

	machineCount, convErr := strconv.Atoi(machineCountStr)

	if convErr != nil {
		logger.Errorf("Error converting machineCount to integer: %s", ocErr)
		return -1, convErr
	}

	return machineCount, nil
}

func (mcp *MachineConfigPool) getDegradedMachineCount() (int, error) {
	dmachineCountStr, ocErr := mcp.Get(`{.status.degradedMachineCount}`)
	if ocErr != nil {
		logger.Errorf("Error getting degradedmachineCount: %s", ocErr)
		return -1, ocErr
	}
	dmachineCount, convErr := strconv.Atoi(dmachineCountStr)

	if convErr != nil {
		logger.Errorf("Error converting degradedmachineCount to integer: %s", ocErr)
		return -1, convErr
	}

	return dmachineCount, nil
}

// getDegradedMachineCount returns the number of updated machines in the pool
func (mcp *MachineConfigPool) GetUpdatedMachineCountStatusAsInt() (int, error) {
	umachineCountStr, ocErr := mcp.Get(`{.status.updatedMachineCount}`)
	if ocErr != nil {
		logger.Errorf("Error getting updatedMachineCount: %s", ocErr)
		return -1, ocErr
	}
	umachineCount, convErr := strconv.Atoi(umachineCountStr)

	if convErr != nil {
		logger.Errorf("Error converting updatedMachineCount to integer: %s", ocErr)
		return -1, convErr
	}

	return umachineCount, nil
}

// GetMachineCountStatus returns the value of 'machineCount' in the MCP status as a string
func (mcp *MachineConfigPool) GetMachineCountStatus() (string, error) {
	return mcp.Get(`{.status.machineCount}`)
}

// GetReadyMachineCountStatus returns the value of 'readyMachineCount' in the MCP status as a string
func (mcp *MachineConfigPool) GetReadyMachineCountStatus() (string, error) {
	return mcp.Get(`{.status.readyMachineCount}`)
}

func (mcp *MachineConfigPool) GetReadyMachineCountStatusAsInt() (int, error) {
	readyMachineCountStr, ocErr := mcp.GetReadyMachineCountStatus()
	if ocErr != nil {
		return -1, ocErr
	}

	if readyMachineCountStr == "" {
		return -1, fmt.Errorf(".status.readyMachineCount value is not already set in MCP %s", mcp.GetName())
	}

	readyMachineCount, convErr := strconv.Atoi(readyMachineCountStr)
	if convErr != nil {
		return -1, convErr
	}

	return readyMachineCount, nil
}

// GetDegradedMachineCountStatus returns the value of 'degradedMachineCount' in the MCP status as a string
func (mcp *MachineConfigPool) GetDegradedMachineCountStatus() (string, error) {
	return mcp.Get(`{.status.degradedMachineCount}`)
}

func (mcp *MachineConfigPool) GetDegradedMachineCountStatusAsInt() (int, error) {
	degradedMachineCountStr, ocErr := mcp.GetDegradedMachineCountStatus()
	if ocErr != nil {
		return -1, ocErr
	}

	if degradedMachineCountStr == "" {
		return -1, fmt.Errorf(".status.degradedMachineCount value is not already set in MCP %s", mcp.GetName())
	}

	degradedMachineCount, convErr := strconv.Atoi(degradedMachineCountStr)
	if convErr != nil {
		return -1, convErr
	}

	return degradedMachineCount, nil
}

func (mcp *MachineConfigPool) WaitForPoolToBeSettled(expectedCount int) error {
	timeout := mcp.estimateWaitDuration()
	if timeout < 20*time.Minute {
		timeout = 20 * time.Minute
	}
	logger.Infof("Waiting %s for MCP %s to be settled with %d nodes", timeout, mcp.GetName(), expectedCount)
	var lastReadErr error
	pollErr := wait.PollUntilContextTimeout(context.TODO(), 20*time.Second, timeout, true, func(_ context.Context) (bool, error) {
		machineCount, err := mcp.GetMachineCountStatusAsInt()
		if err != nil {
			lastReadErr = fmt.Errorf("getting machineCount: %w", err)
			logger.Infof("MCP %s: %s", mcp.GetName(), lastReadErr)
			return false, nil
		}
		readyMachineCount, err := mcp.GetReadyMachineCountStatusAsInt()
		if err != nil {
			lastReadErr = fmt.Errorf("getting readyMachineCount: %w", err)
			logger.Infof("MCP %s: %s", mcp.GetName(), lastReadErr)
			return false, nil
		}
		updatedMachineCount, err := mcp.GetUpdatedMachineCountStatusAsInt()
		if err != nil {
			lastReadErr = fmt.Errorf("getting updatedMachineCount: %w", err)
			logger.Infof("MCP %s: %s", mcp.GetName(), lastReadErr)
			return false, nil
		}
		degradedMachineCount, err := mcp.GetDegradedMachineCountStatusAsInt()
		if err != nil {
			lastReadErr = fmt.Errorf("getting degradedMachineCount: %w", err)
			logger.Infof("MCP %s: %s", mcp.GetName(), lastReadErr)
			return false, nil
		}

		updatedStatus, err := mcp.GetUpdatedStatus()
		if err != nil {
			lastReadErr = fmt.Errorf("getting Updated condition: %w", err)
			logger.Infof("MCP %s: %s", mcp.GetName(), lastReadErr)
			return false, nil
		}
		updatingStatus, err := mcp.GetUpdatingStatus()
		if err != nil {
			lastReadErr = fmt.Errorf("getting Updating condition: %w", err)
			logger.Infof("MCP %s: %s", mcp.GetName(), lastReadErr)
			return false, nil
		}
		degradedStatus, err := mcp.GetDegradedStatus()
		if err != nil {
			lastReadErr = fmt.Errorf("getting Degraded condition: %w", err)
			logger.Infof("MCP %s: %s", mcp.GetName(), lastReadErr)
			return false, nil
		}

		lastReadErr = nil
		countsMatch := machineCount == expectedCount && readyMachineCount == expectedCount && updatedMachineCount == expectedCount && degradedMachineCount == 0
		conditionsMatch := updatedStatus == "True" && updatingStatus == "False" && degradedStatus == "False"

		if !countsMatch || !conditionsMatch {
			logger.Infof("MCP %s not settled: machineCount=%d readyMachineCount=%d updatedMachineCount=%d degradedMachineCount=%d expected=%d Updated=%s Updating=%s Degraded=%s",
				mcp.GetName(), machineCount, readyMachineCount, updatedMachineCount, degradedMachineCount, expectedCount, updatedStatus, updatingStatus, degradedStatus)
			return false, nil
		}
		return true, nil
	})
	if pollErr != nil && lastReadErr != nil {
		return fmt.Errorf("%w; last status-read error: %v", pollErr, lastReadErr)
	}
	return pollErr
}

// GetDegradedStatus returns the value of the 'Degraded' condition in the MCP
func (mcp *MachineConfigPool) GetDegradedStatus() (string, error) {
	return mcp.Get(`{.status.conditions[?(@.type=="Degraded")].status}`)
}

// GetUpdatedStatus returns the value of the 'Updated' condition in the MCP
func (mcp *MachineConfigPool) GetUpdatedStatus() (string, error) {
	return mcp.Get(`{.status.conditions[?(@.type=="Updated")].status}`)
}

// GetUpdatingStatus returns the value of 'Updating' condition in the MCP
func (mcp *MachineConfigPool) GetUpdatingStatus() (string, error) {
	return mcp.Get(`{.status.conditions[?(@.type=="Updating")].status}`)
}

func (mcp *MachineConfigPool) estimateWaitDuration() time.Duration {
	var (
		totalNodes           int
		guessedNodes         = 3 // the number of nodes that we will use if we cannot get the actual number of nodes in the cluster
		masterAdjust         = 1.0
		snoModifier          = 0.0
		emptyMCPWaitDuration = 2.0
		minutesDuration      = 1 * time.Minute
	)

	err := Retry(5, 3*time.Second, func() error {
		var err error
		totalNodes, err = mcp.GetMachineCountStatusAsInt()
		return err
	})

	if err != nil {
		logger.Errorf("Not able to get the number of nodes in the %s MCP. Making a guess of %d nodes. Err: %s", mcp.GetName(), guessedNodes, err)
		totalNodes = guessedNodes
	}

	logger.Infof("Num nodes: %d, wait time per node %d minutes", totalNodes, mcp.MinutesWaitingPerNode)

	// If the pool has no node configured, we wait at least 2.0 minute.
	// There are tests that create pools with 0 nodes and wait for the pools to be updated. They cant wait 0 minutes.
	// We wait 2.0 minutes and not 1 minute because many functions do not poll immediately and they wait a 1 minute interval before starting to poll.
	// If we wait less than this interval the wait function will always fail
	if totalNodes == 0 {
		logger.Infof("Defining waiting time for pool with no nodes")
		return time.Duration(emptyMCPWaitDuration * float64(minutesDuration))
	}

	if mcp.IsMaster() {
		logger.Infof("Increase waiting time because it is master pool")
		masterAdjust = 1.3 // if the pool is the master pool, we wait an extra 30% time
	}

	// Because of https://issues.redhat.com/browse/OCPBUGS-37501 in SNO MCPs can take up to 3 minutes more to be updated because the MCC is not taking the lease properly
	if totalNodes == 1 {
		var isSNO bool
		err = Retry(5, 3*time.Second, func() error {
			var snoErr error
			isSNO, snoErr = IsSNOSafe(mcp.GetOC())
			return snoErr
		})
		if err != nil {
			logger.Errorf("Not able to know if the cluster is SNO. We guess it is SNO. Err: %s", err)
		}
		if isSNO || err != nil {
			logger.Infof("Increase waiting time because it is SNO")
			snoModifier = 3
		}
	}
	return time.Duration(((float64(totalNodes*mcp.MinutesWaitingPerNode) * masterAdjust) + snoModifier) * float64(minutesDuration))
}

// SetWaitingTimeForKernelChange increases the time that the MCP will wait for the update to be executed
func (mcp *MachineConfigPool) SetWaitingTimeForKernelChange() {
	mcp.MinutesWaitingPerNode = DefaultMinutesWaitingPerNode + KernelChangeIncWait
}

// SetWaitingTimeForExtensionsChange increases the time that the MCP will wait for the update to be executed
func (mcp *MachineConfigPool) SetWaitingTimeForExtensionsChange() {
	mcp.MinutesWaitingPerNode = DefaultMinutesWaitingPerNode + ExtensionsChangeIncWait
}

// SetDefaultWaitingTime restore the default waiting time that the MCP will wait for the update to be executed
func (mcp *MachineConfigPool) SetDefaultWaitingTime() {
	mcp.MinutesWaitingPerNode = DefaultMinutesWaitingPerNode
}

// GetInternalIgnitionConfigURL return the internal URL used by the nodes in this pool to get the ignition config
func (mcp *MachineConfigPool) GetInternalIgnitionConfigURL(secure bool) (string, error) {
	var (
		// SecurePort is the tls secured port to serve ignition configs
		// InsecurePort is the port to serve ignition configs w/o tls
		port     = IgnitionSecurePort
		protocol = "https"
	)
	internalAPIServerURI, err := GetAPIServerInternalURI(mcp.oc)
	if err != nil {
		return "", err
	}
	if !secure {
		port = IgnitionInsecurePort
		protocol = "http"
	}

	return fmt.Sprintf("%s://%s:%d/config/%s", protocol, internalAPIServerURI, port, mcp.GetName()), nil
}

// GetMCSIgnitionConfig returns the ignition config that the MCS is serving for this pool
func (mcp *MachineConfigPool) GetMCSIgnitionConfig(secure bool, ignitionVersion string) (string, error) {
	var (
		// SecurePort is the tls secured port to serve ignition configs
		// InsecurePort is the port to serve ignition configs w/o tls
		port = IgnitionSecurePort
	)
	if !secure {
		port = IgnitionInsecurePort
	}

	url, err := mcp.GetInternalIgnitionConfigURL(secure)
	if err != nil {
		return "", err
	}

	// We will request the config from a master node
	mMcp := NewMachineConfigPool(mcp.oc.AsAdmin(), MachineConfigPoolMaster)
	masters, err := mMcp.GetNodes()
	if err != nil {
		return "", err
	}
	master := masters[0]

	logger.Infof("Remove the IPV4 iptables rules that block the ignition config")
	removedRules, err := master.RemoveIPTablesRulesByRegexp(fmt.Sprintf("%d", port))
	defer master.ExecIPTables(removedRules)
	if err != nil {
		return "", err
	}

	logger.Infof("Remove the IPV6 ip6tables rules that block the ignition config")
	removed6Rules, err := master.RemoveIP6TablesRulesByRegexp(fmt.Sprintf("%d", port))
	defer master.ExecIP6Tables(removed6Rules)
	if err != nil {
		return "", err
	}

	logger.Infof("Flush nftables rules that block the ignition config")
	savedNftRules, err := master.FlushNftablesMCSBlockingRules()
	defer master.RestoreNftablesMCSBlockingRules(savedNftRules)
	if err != nil {
		return "", err
	}

	// Use -sS so that, when the request fails, curl's error message ends up in stderr
	// (returned together with the error by the caller) instead of being swallowed.
	cmd := []string{"curl", "-sS"}
	if secure {
		cmd = append(cmd, "-k")
	}
	if ignitionVersion != "" {
		cmd = append(cmd, []string{"-H", fmt.Sprintf("Accept:application/vnd.coreos.ignition+json;version=%s", ignitionVersion)}...)
	}
	cmd = append(cmd, url)

	stdout, stderr, err := master.DebugNodeWithChrootStd(cmd...)
	if err != nil {
		return stdout + stderr, err
	}
	return stdout, nil
}

// getSelectedNodes returns a list with the nodes that match the .spec.nodeSelector.matchLabels criteria plus the provided extraLabels
func (mcp *MachineConfigPool) getSelectedNodes(extraLabels string) ([]*Node, error) {
	mcp.oc.NotShowInfo()
	defer mcp.oc.SetShowInfo()

	labelsString, err := mcp.Get(`{.spec.nodeSelector.matchLabels}`)
	if err != nil {
		return nil, err
	}
	labels := JSON(labelsString)
	o.Expect(labels.Exists()).Should(o.BeTrue(), fmt.Sprintf("The pool has no matchLabels value defined: %s", mcp.PrettyString()))

	nodeList := NewNodeList(mcp.oc)
	// Never select windows nodes
	requiredLabel := "kubernetes.io/os!=windows"
	if extraLabels != "" {
		requiredLabel += ","
		requiredLabel += extraLabels
	}
	for k, v := range labels.ToMap() {
		requiredLabel += fmt.Sprintf(",%s=%s", k, v.(string))
	}
	nodeList.ByLabel(requiredLabel)

	return nodeList.GetAll()
}

// GetNodesByLabel returns a list with the nodes that belong to the machine config pool and contain the given labels
func (mcp *MachineConfigPool) GetNodesByLabel(labels string) ([]*Node, error) {
	mcp.oc.NotShowInfo()
	defer mcp.oc.SetShowInfo()

	nodes, err := mcp.getSelectedNodes(labels)
	if err != nil {
		return nil, err
	}

	returnNodes := []*Node{}

	for _, item := range nodes {
		node := item
		primaryPool, err := node.GetPrimaryPool()
		if err != nil {
			return nil, err
		}

		if primaryPool.GetName() == mcp.GetName() {
			returnNodes = append(returnNodes, node)
		}
	}

	return returnNodes, nil
}

// GetNodes returns a list with the nodes that belong to the machine config pool, by default, windows nodes will be excluded
func (mcp *MachineConfigPool) GetNodes() ([]*Node, error) {
	return mcp.GetNodesByLabel("")
}

// GetNodesByArchitecture returns a list of nodes that belong to this pool and use the given architecture
func (mcp *MachineConfigPool) GetNodesByArchitecture(arch architecture.Architecture, archs ...architecture.Architecture) ([]*Node, error) {
	archsList := arch.String()
	for _, itemArch := range archs {
		archsList = archsList + "," + itemArch.String()
	}
	return mcp.GetNodesByLabel(fmt.Sprintf(`%s in (%s)`, architecture.NodeArchitectureLabel, archsList))
}

// GetNodesByArchitectureOrFail returns a list of nodes that belong to this pool and use the given architecture. It fails the test if any error happens
func (mcp *MachineConfigPool) GetNodesByArchitectureOrFail(arch architecture.Architecture, archs ...architecture.Architecture) []*Node {
	nodes, err := mcp.GetNodesByArchitecture(arch)
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "In MCP %s. Cannot get the nodes using architectures %s", mcp.GetName(), append(archs, arch))
	return nodes
}

// GetNodesOrFail returns a list with the nodes that belong to the machine config pool and fail the test if any error happened
func (mcp *MachineConfigPool) GetNodesOrFail() []*Node {
	ns, err := mcp.GetNodes()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Cannot get the nodes in %s MCP", mcp.GetName())
	return ns
}

// GetCoreOsNodes returns a list with the CoreOs nodes that belong to the machine config pool
func (mcp *MachineConfigPool) GetCoreOsNodes() ([]*Node, error) {
	return mcp.GetNodesByLabel("node.openshift.io/os_id=rhel")
}

// GetCoreOsNodesOrFail returns a list with the CoreOs nodes that belong to the machine config pool. If any error happens it fails the test.
func (mcp *MachineConfigPool) GetCoreOsNodesOrFail() []*Node {
	ns, err := mcp.GetCoreOsNodes()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Cannot get the coreOS nodes in %s MCP", mcp.GetName())
	return ns
}

// GetSortedNodes returns a list with the nodes that belong to the machine config pool in the same order used to update them
// when a configuration is applied
func (mcp *MachineConfigPool) GetSortedNodes() ([]*Node, error) {

	poolNodes, err := mcp.GetNodes()
	if err != nil {
		return nil, err
	}

	if !mcp.IsMaster() {
		return sortNodeList(poolNodes), nil
	}

	return sortMasterNodeList(mcp.oc, poolNodes)

}

// GetSortedNodesOrFail returns a list with the nodes that belong to the machine config pool in the same order used to update them
// when a configuration is applied. If any error happens while getting the list, then the test is failed.
func (mcp *MachineConfigPool) GetSortedNodesOrFail() []*Node {
	nodes, err := mcp.GetSortedNodes()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(),
		"Cannot get the list of nodes that belong to '%s' MCP", mcp.GetName())

	return nodes
}

// GetSortedUpdatedNodes returns the list of the UpdatedNodes sorted by the time when they started to be updated.
// If maxUnavailable>0, then the function will fail if more that maxUpdatingNodes are being updated at the same time
func (mcp *MachineConfigPool) GetSortedUpdatedNodes(maxUnavailable int) []*Node {
	timeToWait := mcp.estimateWaitDuration()
	logger.Infof("Waiting %s in pool %s for all nodes to start updating.", timeToWait, mcp.name)

	poolNodes, errget := mcp.GetNodes()
	o.Expect(errget).NotTo(o.HaveOccurred(), fmt.Sprintf("Cannot get nodes in pool %s", mcp.GetName()))

	pendingNodes := poolNodes
	updatedNodes := []*Node{}
	immediate := false
	err := wait.PollUntilContextTimeout(context.TODO(), 20*time.Second, timeToWait, immediate, func(_ context.Context) (bool, error) {
		// If there are degraded machines, stop polling, directly fail
		degradedstdout, degradederr := mcp.getDegradedMachineCount()
		if degradederr != nil {
			logger.Errorf("the err:%v, and try next round", degradederr)
			return false, nil
		}

		if degradedstdout != 0 {
			logger.Errorf("Degraded MC:\n%s", mcp.PrettyString())
			exutil.AssertWaitPollNoErr(fmt.Errorf("Degraded machines"), fmt.Sprintf("mcp %s has degraded %d machines", mcp.name, degradedstdout))
		}

		// Check that there aren't more thatn maxUpdatingNodes updating at the same time
		if maxUnavailable > 0 {
			totalUpdating := 0
			for _, node := range poolNodes {
				isUpdating, err := node.IsUpdating()
				if err != nil {
					logger.Errorf("Error getting IsUpdating state for node %s: %v", node.GetName(), err)
					return false, err
				}
				if isUpdating {
					totalUpdating++
				}
			}
			if totalUpdating > maxUnavailable {
				// print nodes for debug
				mcp.oc.Run("get").Args("nodes").Execute()
				exutil.AssertWaitPollNoErr(fmt.Errorf("maxUnavailable Not Honored. Pool %s, error: %d nodes were updating at the same time. Only %d nodes should be updating at the same time", mcp.GetName(), totalUpdating, maxUnavailable), "")
			}
		}

		remainingNodes := []*Node{}
		for _, node := range pendingNodes {
			isUpdating, err := node.IsUpdating()
			if err != nil {
				logger.Errorf("Error getting IsUpdating state for node %s: %v", node.GetName(), err)
				return false, err
			}
			if isUpdating {
				logger.Infof("Node %s is UPDATING", node.GetName())
				updatedNodes = append(updatedNodes, node)
			} else {
				remainingNodes = append(remainingNodes, node)
			}
		}

		if len(remainingNodes) == 0 {
			logger.Infof("All nodes have started to be updated on mcp %s", mcp.name)
			return true, nil

		}
		logger.Infof(" %d remaining nodes", len(remainingNodes))
		pendingNodes = remainingNodes
		return false, nil
	})

	exutil.AssertWaitPollNoErr(err, fmt.Sprintf("Could not get the list of updated nodes on mcp %s", mcp.name))
	return updatedNodes
}

// GetCordonedNodes get cordoned nodes (if maxUnavailable > 1 ) otherwise return the 1st cordoned node
func (mcp *MachineConfigPool) GetCordonedNodes() []*Node {

	// requirement is: when pool is in updating state, get the updating node list
	o.Expect(mcp.WaitForUpdatingStatus()).NotTo(o.HaveOccurred(), "Waiting for Updating status change failed")
	// polling all nodes in this pool and check whether all cordoned nodes (SchedulingDisabled)
	var allUpdatingNodes []*Node
	err := wait.PollUntilContextTimeout(context.TODO(), 5*time.Second, 10*time.Minute, true, func(_ context.Context) (bool, error) {
		nodes, nerr := mcp.GetNodes()
		if nerr != nil {
			return false, fmt.Errorf("get all linux node failed, will try again in next run %v", nerr)
		}
		for _, node := range nodes {
			schedulable, serr := node.IsSchedulable()
			if serr != nil {
				logger.Errorf("Checking node is schedulable failed %v", serr)
				continue
			}
			if !schedulable {
				allUpdatingNodes = append(allUpdatingNodes, node)
			}
		}

		return len(allUpdatingNodes) > 0, nil
	})

	exutil.AssertWaitPollNoErr(err, fmt.Sprintf("Could not get the list of updating nodes on mcp %s", mcp.GetName()))

	return allUpdatingNodes
}

// GetUnreconcilableNodes get all nodes that value of annotation machineconfiguration.openshift.io/state is Unreconcilable
func (mcp *MachineConfigPool) GetUnreconcilableNodes() ([]*Node, error) {

	allUnreconcilableNodes := []*Node{}
	allNodes, err := mcp.GetNodes()
	if err != nil {
		return nil, err
	}

	for _, n := range allNodes {
		state := n.GetAnnotationOrFail(NodeAnnotationState)
		if state == "Unreconcilable" {
			allUnreconcilableNodes = append(allUnreconcilableNodes, n)
		}
	}

	return allUnreconcilableNodes, nil
}

// GetUnreconcilableNodesOrFail get all nodes that value of annotation machineconfiguration.openshift.io/state is Unreconcilable
// fail the test if any error occurred
func (mcp *MachineConfigPool) GetUnreconcilableNodesOrFail() []*Node {

	allUnreconcilableNodes, err := mcp.GetUnreconcilableNodes()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Cannot get the unreconcilable nodes in %s MCP", mcp.GetName())

	return allUnreconcilableNodes
}

// WaitForNotDegradedStatus waits until MCP is not degraded, if the condition times out the returned error is != nil
func (mcp MachineConfigPool) WaitForNotDegradedStatus() error {
	timeToWait := mcp.estimateWaitDuration()
	logger.Infof("Waiting %s for MCP %s status to be not degraded.", timeToWait, mcp.name)

	err := wait.PollUntilContextTimeout(context.TODO(), 1*time.Minute, timeToWait, false, func(_ context.Context) (bool, error) {
		stdout, err := mcp.GetDegradedStatus()
		if err != nil {
			logger.Errorf("the err:%v, and try next round", err)
			return false, nil
		}
		if strings.Contains(stdout, "False") {
			logger.Infof("MCP degraded status is False %s", mcp.name)
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		logger.Errorf("MCP: %s .Error waiting for not degraded status: %s", mcp.GetName(), err)
	}

	return err
}

// WaitForUpdatedStatus waits until MCP is rerpoting updated status, if the condition times out the returned error is != nil
func (mcp MachineConfigPool) WaitForUpdatedStatus() error {
	return mcp.waitForConditionStatus("Updated", "True", mcp.estimateWaitDuration(), 1*time.Minute, false)
}

// WaitImmediateForUpdatedStatus waits until MCP is rerpoting updated status, if the condition times out the returned error is != nil. It starts checking immediately.
func (mcp MachineConfigPool) WaitImmediateForUpdatedStatus() error {
	return mcp.waitForConditionStatus("Updated", "True", mcp.estimateWaitDuration(), 1*time.Minute, true)
}

// WaitForUpdatingStatus waits until MCP is rerpoting updating status, if the condition times out the returned error is != nil
func (mcp MachineConfigPool) WaitForUpdatingStatus() error {
	return mcp.waitForConditionStatus("Updating", "True", 10*time.Minute, 5*time.Second, true)
}

func (mcp MachineConfigPool) waitForConditionStatus(condition, status string, timeout, interval time.Duration, immediate bool) error {

	logger.Infof("Waiting %s for MCP %s condition %s to be %s", timeout, mcp.GetName(), condition, status)

	err := wait.PollUntilContextTimeout(context.TODO(), interval, timeout, immediate, func(_ context.Context) (bool, error) {
		stdout, err := mcp.Get(`{.status.conditions[?(@.type=="` + condition + `")].status}`)
		if err != nil {
			logger.Errorf("the err:%v, and try next round", err)
			return false, nil
		}
		if strings.Contains(stdout, status) {
			logger.Infof("MCP %s condition %s status is %s", mcp.GetName(), condition, stdout)
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		logger.Errorf("MCP: %s .Error waiting for %s status: %s", mcp.GetName(), condition, err)
	}

	return err

}

// WaitForMachineCount waits until MCP is rerpoting the desired number of machineCount in the status, if the condition times out the returned error is != nil
func (mcp MachineConfigPool) WaitForMachineCount(expectedMachineCount int, timeToWait time.Duration) error {
	logger.Infof("Waiting %s for MCP %s to report %d machine count.", timeToWait, mcp.GetName(), expectedMachineCount)

	err := wait.PollUntilContextTimeout(context.TODO(), 30*time.Second, timeToWait, true, func(_ context.Context) (bool, error) {
		mCount, err := mcp.GetMachineCountStatusAsInt()
		if err != nil {
			logger.Errorf("the err:%v, and try next round", err)
			return false, nil
		}
		if mCount == expectedMachineCount {
			logger.Infof("MCP is reporting %d machine count", mCount)
			return true, nil
		}
		logger.Infof("Expected machine count %d. Reported machine count %d", expectedMachineCount, mCount)
		return false, nil
	})
	if err != nil {
		logger.Errorf("MCP: %s .Error waiting for %d machine count: %s", mcp.GetName(), expectedMachineCount, err)
	}

	return err
}

func (mcp *MachineConfigPool) waitForComplete() {
	timeToWait := mcp.estimateWaitDuration()
	logger.Infof("Waiting %s for MCP %s to be completed.", timeToWait, mcp.name)

	waitFunc := func(_ context.Context) (bool, error) {
		defer g.GinkgoRecover()
		// If there are degraded machines, stop polling, directly fail
		degradedstdout, degradederr := mcp.getDegradedMachineCount()
		if degradederr != nil {
			logger.Errorf("Error getting the number of degraded machines. Try next round: %s", degradederr)
			return false, nil
		}

		if degradedstdout != 0 {
			return true, fmt.Errorf("mcp %s has degraded %d machines", mcp.name, degradedstdout)
		}

		degradedStatus, err := mcp.GetDegradedStatus()
		if err != nil {
			logger.Errorf("Error getting degraded status.Try next round: %s", err)
			return false, nil
		}

		if degradedStatus != FalseString {
			return true, fmt.Errorf("mcp %s has degraded status: %s", mcp.name, degradedStatus)
		}

		stdout, err := mcp.Get(`{.status.conditions[?(@.type=="Updated")].status}`)
		if err != nil {
			logger.Errorf("the err:%v, and try next round", err)
			return false, nil
		}
		if strings.Contains(stdout, "True") {
			// i.e. mcp updated=true, mc is applied successfully
			logger.Infof("The new MC has been successfully applied to MCP '%s'", mcp.name)
			return true, nil
		}
		return false, nil
	}

	err := wait.PollUntilContextTimeout(context.TODO(), 1*time.Minute, timeToWait, false, waitFunc)
	if err != nil && !strings.Contains(err.Error(), "degraded") {
		mccLogs, logErr := NewController(mcp.GetOC()).GetLogs()
		if logErr != nil {
			logger.Errorf("Error getting MCC logs. Cannot check if drain is taking too long")
		} else {
			mccLatestLogs := GetLastNLines(mccLogs, 20)
			if strings.Contains(mccLatestLogs, "error when evicting") {
				logger.Infof("Some pods are taking too long to be evicted:\n%s", mccLatestLogs)
				logger.Infof("Waiting for MCP %s another round! %s", mcp.name, timeToWait)
				err = wait.PollUntilContextTimeout(context.TODO(), 1*time.Minute, timeToWait, true, waitFunc)
			}
		}
	}
	if err != nil {
		DebugDegradedStatus(mcp)
	}

	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), fmt.Sprintf("mc operation is not completed on mcp %s: %s", mcp.name, err))
}

func (mcp *MachineConfigPool) GetPoolSynchronizersStatusByType(pType string) (string, error) {
	return mcp.Get(`{.status.poolSynchronizersStatus[?(@.poolSynchronizerType=="` + pType + `")]}`)
}

// IsPinnedImagesComplete returns if the MCP is reporting that there is no pinnedimages operation in progress
func (mcp *MachineConfigPool) IsPinnedImagesComplete() (bool, error) {

	pinnedStatus, err := mcp.GetPoolSynchronizersStatusByType("PinnedImageSets")
	if err != nil {
		return false, err
	}

	logger.Infof("Pinned status: %s", pinnedStatus)

	mcpMachineCount, err := mcp.Get(`{.status.machineCount}`)
	if err != nil {
		return false, err
	}

	if mcpMachineCount == "" {
		return false, fmt.Errorf("status.machineCount is empty in mcp %s", mcp.GetName())
	}

	pinnedMachineCount := gjson.Get(pinnedStatus, "machineCount").String()
	if pinnedMachineCount == "" {
		return false, fmt.Errorf("pinned status machineCount is empty in mcp %s", mcp.GetName())
	}

	pinnedUnavailableMachineCount := gjson.Get(pinnedStatus, "unavailableMachineCount").String()
	if pinnedUnavailableMachineCount == "" {
		return false, fmt.Errorf("pinned status unavailableMachineCount is empty in mcp %s", mcp.GetName())
	}

	updatedMachineCount := gjson.Get(pinnedStatus, "updatedMachineCount").String()
	if updatedMachineCount == "" {
		return false, fmt.Errorf("pinned status updatedMachineCount is empty in mcp %s", mcp.GetName())
	}

	return mcpMachineCount == pinnedMachineCount && updatedMachineCount == pinnedMachineCount && pinnedUnavailableMachineCount == "0", nil
}

// allNodesReportingPinnedSuccess returns true if all nodes in the pool are reporting pinned images success
func (mcp *MachineConfigPool) allNodesReportingPinnedSuccess() (bool, error) {
	allNodes, err := mcp.GetNodes()
	if err != nil {
		return false, err
	}

	if len(allNodes) == 0 {
		logger.Infof("Warning, pool %s has no nodes!! We consider all nodes as correctly pinned", mcp.GetName())
	}

	for _, node := range allNodes {
		nodeMCN := node.GetMachineConfigNode()
		if nodeMCN.IsPinnedImageSetsDegraded() {
			logger.Infof("Node %s is pinned degraded. Condition:\n%s", node.GetName(), nodeMCN.GetConditionByType("PinnedImageSetsDegraded"))
			return false, nil
		}

		if nodeMCN.IsPinnedImageSetsProgressing() {
			return false, nil
		}
	}

	return true, nil
}

// waitForPinComplete waits for the MCP to complete pinning images
func (mcp *MachineConfigPool) waitForPinComplete(timeToWait time.Duration) error {
	logger.Infof("Waiting %s for MCP %s to complete pinned images.", timeToWait, mcp.name)

	immediate := false
	err := wait.PollUntilContextTimeout(context.TODO(), 1*time.Minute, timeToWait, immediate, func(_ context.Context) (bool, error) {
		pinnedComplete, err := mcp.IsPinnedImagesComplete()
		if err != nil {

			logger.Infof("Error getting pinned complete: %s", err)
			return false, err
		}

		if !pinnedComplete {
			logger.Infof("Waiting for PinnedImageSets poolSynchronizersStatus status to repot success")
			return false, nil
		}

		allNodesComplete, err := mcp.allNodesReportingPinnedSuccess()
		if err != nil {
			logger.Infof("Error getting if all nodes finished")
			return false, err
		}

		if !allNodesComplete {
			logger.Infof("Waiting for all nodes to report pinned images success")
			return false, nil
		}

		logger.Infof("Pool %s successfully pinned the images! Complete!", mcp.GetName())
		return true, nil
	})

	if err != nil {
		logger.Infof("Pinned images operation is not completed on mcp %s", mcp.name)
	}
	return err
}

// GetReportedOsImageOverrideValue gets the os_image_url_override metric value for this MCP
func (mcp *MachineConfigPool) GetReportedOsImageOverrideValue() (string, error) {
	query := fmt.Sprintf(`os_image_url_override{pool="%s"}`, strings.ToLower(mcp.GetName()))

	mon, err := exutil.NewMonitor(mcp.oc.AsAdmin())
	if err != nil {
		return "", err
	}

	osImageOverride, err := mon.SimpleQuery(query)
	if err != nil {
		return "", err
	}

	jsonOsImageOverride := JSON(osImageOverride)
	status := jsonOsImageOverride.Get("status").ToString()
	if status != "success" {
		return "", fmt.Errorf("Query %s execution failed: %s", query, osImageOverride)
	}

	logger.Infof("%s metric is:%s", query, osImageOverride)

	results := jsonOsImageOverride.Get("data").Get("result")
	resultList := results.ToList()
	if len(resultList) == 0 {
		return "", fmt.Errorf("Query %s returned no results", query)
	}

	metricValue := results.Item(0).Get("value").Item(1).ToString()
	return metricValue, nil
}

// RecoverFromDegraded updates the current and desired machine configs so that the pool can recover from degraded state once the offending MC is deleted
func (mcp *MachineConfigPool) RecoverFromDegraded() error {
	logger.Infof("Recovering %s pool from degraded status", mcp.GetName())
	mcpNodes, _ := mcp.GetNodes()
	for _, node := range mcpNodes {
		logger.Infof("Restoring desired config in node: %s", node)
		isUpdated, err := node.IsUpdated()
		if err != nil {
			return fmt.Errorf("error checking if node %s is updated: %s", node.GetName(), err)
		}
		if isUpdated {
			logger.Infof("node is updated, don't need to recover")
		} else {
			err := node.RestoreDesiredConfig()
			if err != nil {
				return fmt.Errorf("error restoring desired config in node %s. Error: %s",
					mcp.GetName(), err)
			}
		}
	}

	derr := mcp.WaitForNotDegradedStatus()
	if derr != nil {
		logger.Infof("Could not recover from the degraded status: %s", derr)
		return derr
	}

	uerr := mcp.WaitForUpdatedStatus()
	if uerr != nil {
		logger.Infof("Could not recover from the degraded status: %s", uerr)
		return uerr
	}

	return nil
}

// GetConfiguredMachineConfig returns the MachineConfig that is currently configured in this pool
func (mcp *MachineConfigPool) GetConfiguredMachineConfig() (*MachineConfig, error) {
	currentMcName, err := mcp.Get("{.status.configuration.name}")
	if err != nil {
		logger.Errorf("Error getting the currently configured MC in pool %s: %s", mcp.GetName(), err)
		return nil, err
	}

	logger.Debugf("The currently configured MC in pool %s is: %s", mcp.GetName(), currentMcName)
	return NewMachineConfig(mcp.oc, currentMcName, mcp.GetName()), nil
}

// SanityCheck returns an error if the MCP is Degraded or Updating.
// We can't use WaitForUpdatedStatus or WaitForNotDegradedStatus because they always wait the interval. In a sanity check we want a fast response.
func (mcp *MachineConfigPool) SanityCheck() error {
	timeToWait := mcp.estimateWaitDuration() / 13
	logger.Infof("Waiting %s for MCP %s to be completed.", timeToWait.Round(time.Second), mcp.name)

	const trueStatus = "True"
	var message string

	err := wait.PollUntilContextTimeout(context.TODO(), 1*time.Minute, timeToWait, true, func(_ context.Context) (bool, error) {
		// If there are degraded machines, stop polling, directly fail
		degraded, degradederr := mcp.GetDegradedStatus()
		if degradederr != nil {
			message = fmt.Sprintf("Error gettting Degraded status: %s", degradederr)
			return false, nil
		}

		if degraded == trueStatus {
			message = fmt.Sprintf("MCP '%s' is degraded", mcp.GetName())
			return false, nil
		}

		updated, err := mcp.GetUpdatedStatus()
		if err != nil {
			message = fmt.Sprintf("Error gettting Updated status: %s", err)
			return false, nil
		}
		if updated == trueStatus {
			logger.Infof("MCP '%s' is ready for testing", mcp.name)
			return true, nil
		}
		message = fmt.Sprintf("MCP '%s' is not updated", mcp.GetName())
		return false, nil
	})

	if err != nil {
		return errors.New(message)
	}

	return nil
}

// GetArchitectures returns the list of architectures that the nodes in this pool are using
func (mcp *MachineConfigPool) GetArchitectures() ([]architecture.Architecture, error) {
	archs := []architecture.Architecture{}
	nodes, err := mcp.GetNodes()
	if err != nil {
		return archs, err
	}

	for _, node := range nodes {
		archs = append(archs, node.GetArchitectureOrFail())
	}

	return archs, nil
}

// GetArchitecturesOrFail returns the list of architectures that the nodes in this pool are using, if there is any error it fails the test
func (mcp *MachineConfigPool) GetArchitecturesOrFail() []architecture.Architecture {
	archs, err := mcp.GetArchitectures()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error getting the architectures used by nodes in MCP %s", mcp.GetName())
	return archs
}

// AllNodesUseArch return true if all the nodes in the pool has the given architecture
func (mcp *MachineConfigPool) AllNodesUseArch(arch architecture.Architecture) bool {
	for _, currentArch := range mcp.GetArchitecturesOrFail() {
		if arch != currentArch {
			return false
		}
	}
	return true
}

// CaptureAllNodeLogsBeforeRestart will poll the logs of every node in the pool until thy are restarted and will return them once all nodes have been restarted
func (mcp *MachineConfigPool) CaptureAllNodeLogsBeforeRestart() (map[string]string, error) {

	type nodeLogs struct {
		nodeName string
		nodeLogs string
		err      error
	}

	returnMap := map[string]string{}
	c := make(chan nodeLogs)
	var wg sync.WaitGroup

	timeToWait := mcp.estimateWaitDuration()

	logger.Infof("Waiting %s until all nodes nodes %s MCP are restarted and their logs are captured before restart", timeToWait.String(), mcp.GetName())

	nodes, err := mcp.GetNodes()
	if err != nil {
		return nil, err
	}

	for _, item := range nodes {
		node := item
		wg.Add(1)
		go func() {
			defer g.GinkgoRecover()
			defer wg.Done()

			logger.Infof("Capturing node %s logs until restart", node.GetName())
			logs, err := node.CaptureMCDaemonLogsUntilRestartWithTimeout(timeToWait.String())
			if err != nil {
				logger.Errorf("Error while tring to capture the MCD lgos in node %s before restart", node.GetName())
			} else {
				logger.Infof("Captured MCD logs before node %s was rebooted", node.GetName())
			}

			c <- nodeLogs{nodeName: node.GetName(), nodeLogs: logs, err: err}
		}()
	}

	// We are using a 0 size channel, so every previous channel call will be locked on "c <- nodeLogs" if we directly call wg.Wait because noone is already reading
	// One solution is to wait inside a goroutine and close the channel once every node has reported his log
	// Another solution could be to use a channel with a size = len(nodes) like `c := make(chan nodeLogs, len(nodes))` so that all tasks can write in the channel without being locked
	go func() {
		defer g.GinkgoRecover()

		logger.Infof("Waiting for all pre-reboot logs to be collected")
		wg.Wait()
		logger.Infof("All logs collected. Closing the channel")
		close(c)
	}()

	// Here we read from the channel and unlock the "c <- nodeLogs" instruction. If we call wg.Wait before this point, tasks will be locked there forever
	for nl := range c {
		if nl.err != nil {
			return nil, err
		}
		returnMap[nl.nodeName] = nl.nodeLogs
	}

	return returnMap, nil
}

// GetPinnedImageSets returns a list with the nodes that match the .spec.nodeSelector.matchLabels criteria plus the provided extraLabels
func (mcp *MachineConfigPool) GetPinnedImageSets() ([]*PinnedImageSet, error) {
	mcp.oc.NotShowInfo()
	defer mcp.oc.SetShowInfo()

	labelsString, err := mcp.Get(`{.spec.machineConfigSelector.matchLabels}`)
	if err != nil {
		return nil, err
	}

	if labelsString == "" {
		return nil, fmt.Errorf("no machineConfigSelector found in %s", mcp)
	}

	labels := gjson.Parse(labelsString)

	requiredLabel := ""
	labels.ForEach(func(key, value gjson.Result) bool {
		requiredLabel += fmt.Sprintf("%s=%s,", key.String(), value.String())
		return true // keep iterating
	})

	if requiredLabel == "" {
		return nil, fmt.Errorf("no labels matcher could be built for %s", mcp)
	}
	// remove the last comma
	requiredLabel = strings.TrimSuffix(requiredLabel, ",")

	pisList := NewPinnedImageSetList(mcp.oc)
	pisList.ByLabel(requiredLabel)

	return pisList.GetAll()
}

// GetMOSC returns the MachineOSConfig resource for this pool
func (mcp MachineConfigPool) GetMOSC() (*MachineOSConfig, error) {
	moscList := NewMachineOSConfigList(mcp.GetOC())
	moscList.SetItemsFilter(`?(@.spec.machineConfigPool.name=="` + mcp.GetName() + `")`)
	moscs, err := moscList.GetAll()
	if err != nil {
		return nil, err
	}
	if len(moscs) > 1 {
		moscList.PrintDebugCommand()
		return nil, fmt.Errorf("there are more than one MOSC for pool %s", mcp.GetName())
	}

	if len(moscs) == 0 {
		return nil, nil
	}
	return moscs[0], nil
}

// GetCertsExpiry returns the information about the certificates tracked by the MCP
func (mcp *MachineConfigPool) GetCertsExpiry() ([]CertExpiry, error) {
	expiryString, err := mcp.Get(`{.status.certExpirys}`)
	if err != nil {
		return nil, err
	}

	var certsExp []CertExpiry

	jsonerr := json.Unmarshal([]byte(expiryString), &certsExp)

	if jsonerr != nil {
		return nil, jsonerr
	}

	return certsExp, nil
}

// GetAll returns a []*MachineConfigPool list with all existing machine config pools sorted by creation time
func (mcpl *MachineConfigPoolList) GetAll() ([]*MachineConfigPool, error) {
	mcpl.ResourceList.SortByTimestamp()
	allMCPResources, err := mcpl.ResourceList.GetAll()
	if err != nil {
		return nil, err
	}
	allMCPs := make([]*MachineConfigPool, 0, len(allMCPResources))

	for _, mcpRes := range allMCPResources {
		allMCPs = append(allMCPs, NewMachineConfigPool(mcpl.oc, mcpRes.name))
	}

	return allMCPs, nil
}

// GetAllOrFail returns a []*MachineConfigPool list with all existing machine config pools sorted by creation time, if any error happens it fails the test
func (mcpl *MachineConfigPoolList) GetAllOrFail() []*MachineConfigPool {
	mcps, err := mcpl.GetAll()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error getting the list of existing MCP in the cluster")
	return mcps
}

// waitForComplete waits until all MCP in the list are updated
func (mcpl *MachineConfigPoolList) waitForComplete() {
	mcps, err := mcpl.GetAll()
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "Error getting the list of existing MCP in the cluster")
	// We always wait for master first, to make sure that we avoid problems in SNO
	for _, mcp := range mcps {
		if mcp.IsMaster() {
			mcp.waitForComplete()
			break
		}
	}

	for _, mcp := range mcps {
		if !mcp.IsMaster() {
			mcp.waitForComplete()
		}
	}
}

// GetCompactCompatiblePool returns worker pool if the cluster is not compact/SNO. Else it will return master pool or custom pool if worker pool is empty.
// Current logic:
// If worker pool has nodes, we return worker pool
// Else if worker pool is empty
//
//		If custom pools exist
//			If any custom pool has nodes, we return the custom pool
//	    	Else (all custom pools are empty) we are in a Compact/SNO cluster with extra empty custom pools, we return master
//		Else (worker pool is empty and there is no custom pool) we are in a Compact/SNO cluster, we return master
func GetCompactCompatiblePool(oc *exutil.CLI) *MachineConfigPool {
	var (
		wMcp    = NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolWorker)
		mMcp    = NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolMaster)
		mcpList = NewMachineConfigPoolList(oc.AsAdmin())
	)

	mcpList.PrintDebugCommand()

	if IsCompactOrSNOCluster(oc) {
		return mMcp
	}

	if !wMcp.IsEmpty() {
		return wMcp
	}

	// The cluster is not Compact/SNO but the the worker pool is empty. All nodes have been moved to one or several custom pool
	for _, mcp := range mcpList.GetAllOrFail() {
		if mcp.IsCustom() && !mcp.IsEmpty() { // All worker pools were moved to cutom pools
			logger.Infof("Worker pool is empty, but there is a custom pool with nodes. Proposing %s MCP for testing", mcp.GetName())
			return mcp
		}
	}

	e2e.Failf("Something went wrong. There is no suitable pool to execute the test case")
	return nil
}

// GetCompactCompatibleOrCustomPool returns compact compatible pool or creates custom pool that will use the same stream as the worker pool
func GetCompactCompatibleOrCustomPool(oc *exutil.CLI, numNodes int) (*MachineConfigPool, func() error, error) {
	osstream, err := GetEffectiveOsImageStream(NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolWorker))
	if err != nil {
		return nil, func() error { return nil }, err
	}

	compactPool := GetCompactCompatiblePool(oc)

	if !compactPool.IsWorker() {
		logger.Infof("Compact or SNO cluster. Using %s pool", compactPool.GetName())
		noopCleanup := func() error { return nil }
		return compactPool, noopCleanup, nil
	}

	customName := fmt.Sprintf("custom-%s", exutil.GetRandomString())
	logger.Infof("HA cluster. Creating custom MCP with name %s and 1 node", customName)

	cleanup := func() error {
		return DeleteCustomMCP(oc, customName)
	}

	customMcp, err := CreateCustomMCPWithStream(oc, customName, osstream, numNodes)
	return customMcp, cleanup, err
}

// GetCoreOsCompatiblePool returns worker pool if it has CoreOs nodes. If there is no CoreOs node in the worker pool, then it returns master pool.
func GetCoreOsCompatiblePool(oc *exutil.CLI) *MachineConfigPool {
	var (
		wMcp = NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolWorker)
		mMcp = NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolMaster)
	)

	if len(wMcp.GetCoreOsNodesOrFail()) == 0 {
		logger.Infof("No CoreOs nodes in the worker pool. Using master pool for testing")
		return mMcp
	}

	return wMcp
}

// CreateCustomMCPWithStreamByLabel Creates a new custom MCP using the nodes in the worker pool with the given label. If numNodes < 0, we will add all existing nodes to the custom pool
// If numNodes == 0, no node will be added to the new custom pool.
func CreateCustomMCPWithStreamByLabel(oc *exutil.CLI, name, label, osstream string, numNodes int) (*MachineConfigPool, error) {
	wMcp := NewMachineConfigPool(oc, MachineConfigPoolWorker)
	nodes, err := wMcp.GetNodesByLabel(label)
	if err != nil {
		logger.Errorf("Could not get the nodes with %s label", label)
		return nil, err
	}

	if len(nodes) < numNodes {
		return nil, fmt.Errorf("the worker MCP only has %d nodes, it is not possible to take %d nodes from worker pool to create a custom pool",
			len(nodes), numNodes)
	}

	customMcpNodes := []*Node{}
	for i, item := range nodes {
		n := item
		if numNodes > 0 && i >= numNodes {
			break
		}
		customMcpNodes = append(customMcpNodes, n)
	}

	return CreateCustomMCPWithStreamByNodes(oc, name, osstream, customMcpNodes)
}

// AddNodesToMachineConfigPool adds the given nodes to the specified MCP by labeling them
// and waits for the MCP to report the expected machine count and updated status
func AddNodesToMachineConfigPool(oc *exutil.CLI, mcpName string, nodes []*Node) error {
	mcp := NewMachineConfigPool(oc, mcpName)

	currentNodes, err := mcp.GetNodes()
	if err != nil {
		return fmt.Errorf("error getting current nodes from %s: %w", mcpName, err)
	}
	expectedCount := len(currentNodes) + len(nodes)

	for _, n := range nodes {
		err := n.AddLabel(fmt.Sprintf("node-role.kubernetes.io/%s", mcpName), "")
		if err != nil {
			return fmt.Errorf("error labeling node %s to add it to pool %s: %w", n.GetName(), mcpName, err)
		}
		logger.Infof("Node %s added to pool %s", n.GetName(), mcpName)
	}

	err = mcp.WaitForMachineCount(expectedCount, 5*time.Minute)
	if err != nil {
		return fmt.Errorf("the %s MCP is not reporting the expected machine count: %w", mcpName, err)
	}

	err = mcp.WaitImmediateForUpdatedStatus()
	if err != nil {
		return fmt.Errorf("the %s MCP is not updated: %w", mcpName, err)
	}

	return nil
}

// CreateCustomMCP creates a new custom MCP with the given name and number of nodes
// No osstream field is set - MCP will inherit from worker pool automatically
// Nodes will be taken from the worker pool
func CreateCustomMCP(oc *exutil.CLI, name string, numNodes int) (*MachineConfigPool, error) {
	// Delegate to CreateCustomMCPWithStream with empty osstream
	// This reuses the template selection logic in CreateCustomMCPWithStreamByNodes
	return CreateCustomMCPWithStream(oc, name, "", numNodes)
}

// CreateCustomMCPWithStream creates a new custom MCP with the given name, osstream, and number of nodes
// If osstream is empty, creates MCP without osImageStream field (inherits from worker pool)
// If osstream is provided, creates MCP with the specified osImageStream
// Nodes will be taken from the worker pool
func CreateCustomMCPWithStream(oc *exutil.CLI, name, osstream string, numNodes int) (*MachineConfigPool, error) {
	var (
		wMcp = NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolWorker)
	)

	workerNodes, err := wMcp.GetNodes()
	if err != nil {
		return NewMachineConfigPool(oc, name), err
	}

	if numNodes > len(workerNodes) {
		return NewMachineConfigPool(oc, name), fmt.Errorf("a %d nodes custom pool cannot be created because there are only %d nodes in the %s pool",
			numNodes, len(workerNodes), wMcp.GetName())
	}

	return CreateCustomMCPWithStreamByNodes(oc, name, osstream, workerNodes[0:numNodes])
}

// CreateCustomMCPWithStreamByNodes creates a new MCP containing the nodes provided in the "nodes" parameter
// If osstream is empty, creates MCP without osImageStream field (inherits from worker pool)
// If osstream is provided, creates MCP with the specified osImageStream
func CreateCustomMCPWithStreamByNodes(oc *exutil.CLI, name, osstream string, nodes []*Node) (*MachineConfigPool, error) {
	customMcp := NewMachineConfigPool(oc, name)

	var err error
	// Choose template based on whether osstream is provided
	if osstream == "" {
		// Use basic template without osImageStream
		err = NewMCOTemplate(oc, "custom-machine-config-pool.yaml").Create(
			"-p", fmt.Sprintf("NAME=%s", name),
		)
	} else {
		// Use template with osImageStream
		err = NewMCOTemplate(oc, "custom-machine-config-pool-osimagestream.yaml").Create(
			"-p", fmt.Sprintf("NAME=%s", name),
			"-p", fmt.Sprintf("OSIMAGESTREAM=%s", osstream),
		)
	}

	if err != nil {
		logger.Errorf("Could not create a custom MCP for worker nodes with nodes %s", nodes)
		return customMcp, err
	}

	// Reuse AddNodesToMachineConfigPool to add nodes and wait for MCP to be ready
	err = AddNodesToMachineConfigPool(oc, name, nodes)
	if err != nil {
		return customMcp, err
	}

	return customMcp, nil
}

// DeleteCustomMCP deletes a custom MCP and removes its labels from all nodes
func DeleteCustomMCP(oc *exutil.CLI, name string) error {
	mcp := NewMachineConfigPool(oc, name)
	if !mcp.Exists() {
		logger.Infof("MCP %s does not exist. No need to remove it", mcp.GetName())
		return nil
	}

	exutil.By(fmt.Sprintf("Removing custom MCP %s", name))

	nodes, err := mcp.GetNodes()
	if err != nil {
		logger.Errorf("Could not get the nodes that belong to MCP %s: %s", mcp.GetName(), err)
		return err
	}

	label := fmt.Sprintf("node-role.kubernetes.io/%s", mcp.GetName())
	for _, node := range nodes {
		logger.Infof("Removing pool label from node %s", node.GetName())
		err := node.RemoveLabel(label)
		if err != nil {
			logger.Errorf("Could not remove the role label from node %s: %s", node.GetName(), err)
			return err
		}
	}

	for _, node := range nodes {
		err := node.WaitForLabelRemoved(label)
		if err != nil {
			logger.Errorf("The label %s was not removed from node %s", label, node.GetName())
		}
	}

	err = mcp.WaitForMachineCount(0, 5*time.Minute)
	if err != nil {
		logger.Errorf("The %s MCP already contains nodes, it cannot be deleted: %s", mcp.GetName(), err)
		return err
	}

	// Wait for worker MCP to be updated before removing the custom pool
	// in order to make sure that no node has any annotation pointing to resources that depend on the custom pool that we want to delete
	wMcp := NewMachineConfigPool(oc, MachineConfigPoolWorker)
	wMcp.waitForComplete()

	err = mcp.Delete()
	if err != nil {
		logger.Errorf("Could not delete %s MCP", mcp.GetName())
		return err
	}

	return nil
}

// GetPoolAndNodesForArchitectureOrFail returns a MCP in this order of priority:
// 1) The master pool if it is a arm64 compact/SNO cluster.
// 2) A custom pool with 1 arm node in it if there are arm nodes in the worker pool. The pool will have the same osstream used by the worker pool
// 3) Any existing custom MCP with all nodes using arm64
// 4) The master pools if the master pool is arm64
func GetPoolAndNodesForArchitectureOrFail(oc *exutil.CLI, createMCPName string, arch architecture.Architecture, numNodes int) (*MachineConfigPool, []*Node) {

	var (
		wMcp                  = NewMachineConfigPool(oc, MachineConfigPoolWorker)
		mMcp                  = NewMachineConfigPool(oc, MachineConfigPoolMaster)
		masterHasTheRightArch = mMcp.AllNodesUseArch(arch)
		mcpList               = NewMachineConfigPoolList(oc.AsAdmin())
	)

	mcpList.PrintDebugCommand()

	if masterHasTheRightArch && IsCompactOrSNOCluster(oc) {
		return mMcp, mMcp.GetNodesOrFail()
	}

	// If there are nodes with the rewquested architecture in the worker pool we build our own custom MCP
	// Pass empty osstream so the custom MCP inherits osImageStream from the worker pool
	if len(wMcp.GetNodesByArchitectureOrFail(arch)) > 0 {
		var err error

		mcp, err := CreateCustomMCPWithStreamByLabel(oc.AsAdmin(), createMCPName, fmt.Sprintf(`%s=%s`, architecture.NodeArchitectureLabel, arch), "", numNodes)
		o.Expect(err).NotTo(o.HaveOccurred(), "Error creating the custom pool for infrastructure %s", architecture.ARM64)
		return mcp, mcp.GetNodesOrFail()
	}

	// we check if there is an already existing pool with all its nodes using the requested architecture
	for _, pool := range mcpList.GetAllOrFail() {
		if !pool.IsCustom() {
			continue
		}

		// If there isn't a node with the requested architecture in the worker pool,
		// but there is a custom pool where all nodes have this architecture
		if !pool.IsEmpty() && pool.AllNodesUseArch(arch) {
			logger.Infof("Using the predefined MCP %s", pool.GetName())
			return pool, pool.GetNodesOrFail()
		}
		logger.Infof("The predefined %s MCP exists, but it is not suitable for testing", pool.GetName())
	}

	// If we are in a HA cluster but worker nor custom pools meet the achitecture conditions for the test
	// we return the master pool if it is using the right architecture
	if masterHasTheRightArch {
		logger.Infof("The cluster is not a Compact/SNO cluster and there are no %s worker nodes available for testing. We will use the master pool.", arch)
		return mMcp, mMcp.GetNodesOrFail()
	}

	e2e.Failf("Something went wrong. There is no suitable pool to execute the test case using architecture %s", arch)
	return nil, nil
}

// DebugDegradedStatus prints the necessary information to debug why a MCP became degraded
func DebugDegradedStatus(mcp *MachineConfigPool) {
	var (
		nodeList    = NewNodeList(mcp.GetOC())
		mcc         = NewController(mcp.GetOC())
		maxMCCLines = 30
		maxMCDLines = 30
	)

	logger.Infof("START DEBUG")
	_ = mcp.GetOC().Run("get").Args("co", "machine-config").Execute()
	_ = mcp.GetOC().Run("get").Args("mcp").Execute()
	_ = mcp.GetOC().Run("get").Args("nodes", "-o", "wide").Execute()
	logger.Infof("Not updated MCP %s", mcp.GetName())
	logger.Infof("%s", mcp.PrettyString())
	logger.Infof("#######################\n\n")
	allNodes, err := nodeList.GetAll()
	if err == nil {
		for _, node := range allNodes {
			state, err := node.GetMachineConfigState()
			if state != "Done" || err != nil {
				if err != nil {
					logger.Infof("Error getting machine config state for node %s: %v", node.GetName(), err)
				} else {
					logger.Infof("NODE %s IS %s", node.GetName(), state)
				}
				logger.Infof("%s", node.PrettyString())
				logger.Infof("#######################\n\n")
				mcdLogs, err := node.GetMCDaemonLogs("")
				if err != nil {
					logger.Infof("Error getting MCD logs for node %s", node.GetName())
				}
				logger.Infof("Node %s MCD logs:\n%s", node.GetName(), GetLastNLines(mcdLogs, maxMCDLines))
				logger.Infof("#######################\n\n")
				logger.Infof("MachineConfigNode:\n%s", node.GetMachineConfigNode().PrettyString())
				logger.Infof("#######################\n\n")
			}
		}
	} else {
		logger.Infof("Error getting the list of degraded nodes: %s", err)
	}

	mccLogs, err := mcc.GetLogs()
	if err != nil {
		logger.Infof("Error getting the logs from MCC: %s", err)
	}
	logger.Infof("Last %d lines of MCC:\n%s", maxMCCLines, GetLastNLines(mccLogs, maxMCCLines))
	logger.Infof("END DEBUG")
}

// MoveNodeToAnotherCustomPool modify the role labels in the node so that it is moved from one custom pool to another custom pool in a way that he never belongs to both custom pools at the same time, which is forbidden
func MoveNodeToAnotherCustomPool(node *Node, origMCP, destMCP string) error {
	return node.Patch("json",
		fmt.Sprintf(`[{"op":"remove", "path": "/metadata/labels/node-role.kubernetes.io~1%s"},{"op": "add", "path":"/metadata/labels/node-role.kubernetes.io~1%s", "value": ""}]`, origMCP, destMCP))
}

// FilterExtensions filters extensions based on architecture, FIPS, and osImageStream and returns the filtered extensions map, extension names list, and packages list
func FilterExtensions(extensions map[string][]string, hasARM64, fips bool, osImageStream string) (map[string][]string, []string, []string) {
	filteredExtensions := make(map[string][]string)
	for ext, pkgs := range extensions {
		filteredExtensions[ext] = pkgs
	}

	// sandboxed-containers extension is not supported for ARM64 if FIPS is enabled
	if fips && hasARM64 {
		logger.Infof("%s extension not supported in ARM64+FIPS clusters. Skipping extension.", sandboxedContainersExtension)
		delete(filteredExtensions, sandboxedContainersExtension)
	} else if hasARM64 && osImageStream == OSImageStreamRHEL10 {
		// TODO Remove with https://issues.redhat.com/browse/MCO-2156
		// This change is temporal till RHEL 10 ARM64 builds have kata-containers
		logger.Infof("%s extension is temporarily not supported in RHEL 10 ARM64 clusters. Skipping extension.", sandboxedContainersExtension)
		delete(filteredExtensions, sandboxedContainersExtension)
	}

	// ipsec extension is not supported in rhel-10
	if osImageStream == OSImageStreamRHEL10 {
		logger.Infof("%s extension not supported in %s. Skipping extension.", ipsecExtension, OSImageStreamRHEL10)
		delete(filteredExtensions, ipsecExtension)
	}

	extensionNames := make([]string, 0, len(filteredExtensions))
	packages := []string{}
	for ext, pkgs := range filteredExtensions {
		extensionNames = append(extensionNames, ext)
		packages = append(packages, pkgs...)
	}

	return filteredExtensions, extensionNames, packages
}

// GetAllApplicableExtensionsToMCPOrFail returns all the extensions that are supported for the given MCP, and all the packages that will install those extensions
func GetAllApplicableExtensionsToMCPOrFail(mcp *MachineConfigPool) (extensions, packages []string) {
	fips := isFIPSEnabledInClusterConfig(mcp.GetOC().AsAdmin())

	armNodes, err := mcp.GetNodesByArchitecture(architecture.ARM64)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error getting the list of ARM nodes in %s", mcp)

	osImageStream, err := GetEffectiveOsImageStream(mcp)
	o.Expect(err).NotTo(o.HaveOccurred(), "Error getting effective osImageStream from MCP %s", mcp.GetName())

	_, extensions, packages = FilterExtensions(AllExtenstions, len(armNodes) > 0, fips, osImageStream)

	logger.Infof("All extensions that can be applied to %s: %s", mcp, extensions)
	logger.Infof("All packages that will be installed with those extensions: %s", packages)
	return extensions, packages
}

// FilterExtensionsForStreams returns extensions compatible with all the given OS image streams
func FilterExtensionsForStreams(extensions map[string][]string, hasARM64, fips bool, osImageStreams ...string) (map[string][]string, []string, []string) {
	var filtered map[string][]string
	var names []string
	var packages []string
	for _, stream := range osImageStreams {
		filtered, names, packages = FilterExtensions(extensions, hasARM64, fips, stream)
		extensions = filtered
	}
	return filtered, names, packages
}

func (mcp *MachineConfigPool) GetNodesWithoutArchitecture(arch architecture.Architecture, archs ...architecture.Architecture) ([]*Node, error) {
	archsList := arch.String()
	for _, itemArch := range archs {
		archsList = archsList + "," + itemArch.String()
	}
	return mcp.GetNodesByLabel(fmt.Sprintf(`%s notin (%s)`, architecture.NodeArchitectureLabel, archsList))
}

// GetNodesWithoutArchitectureOrFail returns a list of nodes that belong to this pool and do NOT use the given architectures. It fails the test if any error happens
func (mcp *MachineConfigPool) GetNodesWithoutArchitectureOrFail(arch architecture.Architecture, archs ...architecture.Architecture) []*Node {
	nodes, err := mcp.GetNodesWithoutArchitecture(arch, archs...)
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(), "In MCP %s. Cannot get the nodes NOT using architectures %s", mcp.GetName(), append(archs, arch))
	return nodes
}

func (mcp *MachineConfigPool) IsRealTimeKernel() (bool, error) {
	nodes, err := mcp.GetNodes()
	if err != nil {
		logger.Errorf("Error getting the nodes in pool %s", mcp.GetName())
		return false, err
	}

	if len(nodes) == 0 {
		logger.Infof("Pool %s has no nodes, skipping RT kernel check", mcp.GetName())
		return false, nil
	}

	return nodes[0].IsRealTimeKernel()
}

// GetPoolWithArchDifferentFromOrFail returns an existing pool that has nodes with different architecture than the provided one
func GetPoolWithArchDifferentFromOrFail(oc *exutil.CLI, arch architecture.Architecture) *MachineConfigPool {
	var (
		mcpList = NewMachineConfigPoolList(oc.AsAdmin())
		mMcp    = NewMachineConfigPool(oc, MachineConfigPoolMaster)
	)

	mcpList.PrintDebugCommand()

	// we check if there is an already existing pool with all its nodes using the requested architecture
	for _, pool := range mcpList.GetAllOrFail() {
		if pool.IsMaster() {
			continue
		}

		// If there isn't a node with the requested architecture in the worker pool,
		// but there is a custom pool where all nodes have this architecture
		if !pool.IsEmpty() && len(pool.GetNodesWithoutArchitectureOrFail(arch)) > 0 {
			logger.Infof("Using pool %s", pool.GetName())
			return pool
		}
	}

	// It includes compact and SNO
	if len(mMcp.GetNodesWithoutArchitectureOrFail(arch)) > 0 {
		return mMcp
	}

	e2e.Failf("Something went wrong. There is no suitable pool to execute the test case. There is no pool with nodes using  an architecture different from %s", arch)
	return nil
}

// IsOCL returns true if the pool is using On Cluster Layering functionality
func (mcp MachineConfigPool) IsOCL() (bool, error) {
	isOCLEnabled, err := IsFeaturegateEnabled(mcp.GetOC(), "OnClusterBuild")
	if err != nil {
		return false, err
	}
	if !isOCLEnabled {
		logger.Infof("IS pool %s OCL: false", mcp.GetName())
		return false, nil
	}

	mosc, err := mcp.GetMOSC()
	if err != nil {
		return false, err
	}
	isOCL := mosc != nil
	logger.Infof("IS pool %s OCL: %t", mcp.GetName(), isOCL)
	return isOCL, err
}

// CreateCustomMCPWithMachineSet creates a custom MCP with the given osImageStream and provisions
// new nodes by cloning a ready ManagedMachineResource picked automatically.
// See CreateCustomMCPFromSource for details.
func CreateCustomMCPWithMachineSet(oc *exutil.CLI, mcpName, osstream string, numNodes int) (*MachineConfigPool, ManagedMachineResource, func() error, error) {
	source, err := GetValidManagedMachineResource(oc)
	if err != nil {
		noopCleanup := func() error { return nil }
		return nil, nil, noopCleanup, fmt.Errorf("cannot create MCP %s: %w", mcpName, err)
	}
	return CreateCustomMCPFromSource(oc, mcpName, osstream, numNodes, source)
}

// CreateCustomMCPWithMachineSetForArchitecture creates a custom MCP with the given osImageStream
// and provisions new nodes by cloning a ready ManagedMachineResource that matches the given architecture.
// See CreateCustomMCPFromSource for details.
func CreateCustomMCPWithMachineSetForArchitecture(oc *exutil.CLI, mcpName, osstream string, numNodes int, arch architecture.Architecture) (*MachineConfigPool, ManagedMachineResource, func() error, error) {
	source, err := GetValidManagedMachineResourceByArchitecture(oc, arch)
	if err != nil {
		noopCleanup := func() error { return nil }
		return nil, nil, noopCleanup, fmt.Errorf("cannot create MCP %s for architecture %s: %w", mcpName, arch, err)
	}
	return CreateCustomMCPFromSource(oc, mcpName, osstream, numNodes, source)
}

// SkipOrPrepareForMachineSetScaleUp checks that the cluster can create new nodes via MachineSet.
// On baremetal, it checks that there are enough worker nodes to keep at least 2 after
// freeing numNodes BareMetalHost(s), and scales down a source MachineSet accordingly.
// The restore is registered via g.DeferCleanup so it runs even if the test fails.
// Skips the test if the preconditions are not met.
func SkipOrPrepareForMachineSetScaleUp(oc *exutil.CLI, numNodes int) {
	source, err := GetValidManagedMachineResource(oc)
	if err != nil {
		g.Skip(fmt.Sprintf("Cannot scale up nodes: %s", err))
	}

	if exutil.CheckPlatform(oc) != BaremetalPlatform {
		return
	}

	// Check if there are already free BareMetalHosts
	availableBMHs := NewNamespacedResourceList(oc, "baremetalhost.metal3.io", MachineAPINamespace)
	availableBMHs.SetItemsFilter(`?(@.status.provisioning.state=="available")`)
	freeBMHs, err := availableBMHs.GetAll()
	o.Expect(err).NotTo(o.HaveOccurred(), "Error listing available BareMetalHosts")

	if len(freeBMHs) >= numNodes {
		logger.Infof("Baremetal: %d free BareMetalHost(s) available, no need to scale down", len(freeBMHs))
		return
	}

	wMcp := NewMachineConfigPool(oc, MachineConfigPoolWorker)
	workerNodes, err := wMcp.GetNodes()
	o.Expect(err).NotTo(o.HaveOccurred(), "Error getting worker nodes")

	needed := numNodes - len(freeBMHs)
	minWorkers := needed + 2
	if len(workerNodes) < minWorkers {
		g.Skip(fmt.Sprintf("Baremetal cluster has %d worker nodes and %d free BareMetalHost(s), need at least %d more workers to free %d host(s) and keep 2 workers",
			len(workerNodes), len(freeBMHs), minWorkers, needed))
	}

	originalReplicas, err := strconv.Atoi(OrFail[string](source.GetReplicaOfSpec()))
	o.Expect(err).NotTo(o.HaveOccurred(), "Error parsing replicas for %s", source.GetName())
	if originalReplicas < needed {
		g.Skip(fmt.Sprintf("Baremetal source %s has %d replicas, need at least %d to scale down", source.GetName(), originalReplicas, needed))
	}

	g.DeferCleanup(SafeCleanup, func() {
		logger.Infof("Baremetal: restoring %s to %d replicas", source.GetName(), originalReplicas)
		o.Expect(source.ScaleTo(originalReplicas)).To(o.Succeed(),
			"Error restoring scale on %s", source.GetName())
		wMcp := NewMachineConfigPool(oc, MachineConfigPoolWorker)
		o.Expect(wMcp.WaitForPoolToBeSettled(len(workerNodes))).To(o.Succeed(),
			"Worker pool did not settle after restoring %s", source.GetName())
	})

	expectedWorkers := len(workerNodes) - needed
	logger.Infof("Baremetal: scaling down %s by %d to free BareMetalHost(s) (%d already free)", source.GetName(), needed, len(freeBMHs))
	o.Expect(source.AddToScale(-needed)).To(o.Succeed(),
		"Error scaling down %s to free BareMetalHost(s)", source.GetName())
	o.Expect(wMcp.WaitForPoolToBeSettled(expectedWorkers)).To(o.Succeed(),
		"Worker pool did not settle after scaling down %s", source.GetName())

	logger.Infof("Baremetal: waiting for %d available BareMetalHost(s)", numNodes)
	o.Eventually(availableBMHs.GetAll, "20m", "30s").Should(o.HaveLen(numNodes),
		"Timed out waiting for %d BareMetalHost(s) to become available after deprovisioning", numNodes)
}

// CreateCustomMCPFromSource creates a custom MCP with the given osImageStream and provisions
// new nodes by cloning the provided source ManagedMachineResource. This avoids taking nodes
// from the worker pool, which is essential when the desired stream differs from the worker
// pool's current stream (e.g., creating a rhel-9 pool on a cluster running rhel-10).
//
// Use this when the new nodes must have a specific architecture — pass a ManagedMachineResource
// that matches the desired architecture.
//
// The cloned resource's userDataSecret is set to "<mcpName>-user-data-managed" so that
// new nodes boot directly into the custom pool.
//
// Returns the custom MCP, the cloned ManagedMachineResource, and a cleanup function.
// Call the cleanup function in a defer to scale down, delete the cloned resource, and delete the custom MCP.
func CreateCustomMCPFromSource(oc *exutil.CLI, mcpName, osstream string, numNodes int, source ManagedMachineResource) (*MachineConfigPool, ManagedMachineResource, func() error, error) {
	machineSetName := mcpName

	var clonedMs ManagedMachineResource

	cleanup := func() error {
		var firstErr error
		if clonedMs != nil && clonedMs.Exists() {
			logger.Infof("Scaling down %s to 0", clonedMs.GetName())
			if err := clonedMs.ScaleTo(0); err != nil {
				logger.Errorf("Failed to scale down %s: %v", clonedMs.GetName(), err)
				if firstErr == nil {
					firstErr = err
				}
			}

			mcp := NewMachineConfigPool(oc, mcpName)
			if mcp.Exists() {
				logger.Infof("Waiting for MCP %s to settle with 0 nodes", mcpName)
				if err := mcp.WaitForPoolToBeSettled(0); err != nil {
					logger.Errorf("MCP %s did not settle at 0 nodes: %v", mcpName, err)
					if firstErr == nil {
						firstErr = err
					}
				}
			}

			logger.Infof("Deleting %s", clonedMs.GetName())
			if err := clonedMs.Delete(); err != nil {
				logger.Errorf("Failed to delete %s: %v", clonedMs.GetName(), err)
				if firstErr == nil {
					firstErr = err
				}
			}
		}

		if err := DeleteCustomMCP(oc, mcpName); err != nil {
			logger.Errorf("Failed to delete custom MCP %s: %v", mcpName, err)
			if firstErr == nil {
				firstErr = err
			}
		}

		return firstErr
	}

	customMcp, err := CreateCustomMCPWithStreamByNodes(oc, mcpName, osstream, nil)
	if err != nil {
		return customMcp, nil, cleanup, fmt.Errorf("error creating custom MCP %s: %w", mcpName, err)
	}

	platform := exutil.CheckPlatform(oc)
	arch, err := source.GetArchitecture()
	if err != nil {
		return customMcp, nil, cleanup, fmt.Errorf("error getting architecture from %s: %w", source.GetName(), err)
	}
	region := ""
	if platform == AWSPlatform {
		region = NewResource(oc.AsAdmin(), "infrastructure", "cluster").GetOrFail(`{.status.platformStatus.aws.region}`)
	}

	coreosBootimagesCM := NewConfigMap(oc.AsAdmin(), MachineConfigNamespace, "coreos-bootimages")
	bootImage, err := getCoreOsBootImageFromConfigMapForStream(platform, region, arch, osstream, coreosBootimagesCM)
	if err != nil {
		return customMcp, nil, cleanup, fmt.Errorf("error getting boot image for stream %s: %w", osstream, err)
	}

	if platform == VspherePlatform {
		baseImageURL, err := getCoreOsBootImageURLFromConfigMapForStream(platform, arch, osstream, coreosBootimagesCM)
		if err != nil {
			return customMcp, nil, cleanup, fmt.Errorf("error getting boot image URL for stream %s: %w", osstream, err)
		}
		bootImage = "mcotest-" + bootImage
		if err := uploadBaseImageToCloud(source, platform, baseImageURL, bootImage); err != nil {
			return customMcp, nil, cleanup, fmt.Errorf("error uploading boot image %s for stream %s: %w", bootImage, osstream, err)
		}
	}

	// In baremetal disconnected (IPv6) clusters, the initramfs cannot reach the configured
	// image URL, so the boot image cannot be overridden. Clone without changing it.
	if platform == BaremetalPlatform && IsDisconnectedCluster(oc) {
		logger.Infof("Cloning %s as %s (baremetal disconnected: keeping existing boot image)", source.GetName(), machineSetName)
		clonedMs, err = source.Duplicate(machineSetName)
	} else {
		logger.Infof("Cloning %s as %s with boot image %s for stream %s", source.GetName(), machineSetName, bootImage, osstream)
		clonedMs, err = source.DuplicateWithBootImage(machineSetName, bootImage)
	}
	if err != nil {
		return customMcp, nil, cleanup, fmt.Errorf("error cloning %s: %w", source.GetName(), err)
	}

	logger.Infof("Setting pool to %s on %s", mcpName, machineSetName)
	if err := clonedMs.SetPool(mcpName); err != nil {
		return customMcp, clonedMs, cleanup, fmt.Errorf("error setting pool on %s: %w", machineSetName, err)
	}

	logger.Infof("Setting osstream label to %s on %s", osstream, machineSetName)
	if err := clonedMs.AddOSStreamLabel(osstream); err != nil {
		return customMcp, clonedMs, cleanup, fmt.Errorf("error setting osstream label on %s: %w", machineSetName, err)
	}

	logger.Infof("Scaling %s to %d", machineSetName, numNodes)
	if err := clonedMs.ScaleTo(numNodes); err != nil {
		return customMcp, clonedMs, cleanup, fmt.Errorf("error scaling %s: %w", machineSetName, err)
	}

	logger.Infof("Waiting for MCP %s to be settled with %d nodes", mcpName, numNodes)
	if err := customMcp.WaitForPoolToBeSettled(numNodes); err != nil {
		return customMcp, clonedMs, cleanup, fmt.Errorf("MCP %s did not settle with %d nodes: %w", mcpName, numNodes, err)
	}

	logger.Infof("Custom MCP %s is ready with %d nodes via %s", mcpName, numNodes, machineSetName)
	return customMcp, clonedMs, cleanup, nil
}
