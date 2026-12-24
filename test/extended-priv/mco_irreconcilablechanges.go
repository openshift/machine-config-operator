package extended

import (
	"errors"
	"fmt"
	"sync"

	g "github.com/onsi/ginkgo/v2"
	o "github.com/onsi/gomega"
	exutil "github.com/openshift/machine-config-operator/test/extended-priv/util"
	logger "github.com/openshift/machine-config-operator/test/extended-priv/util/logext"
)

var _ = g.Describe("[sig-mco][Suite:openshift/machine-config-operator/disruptive][Disruptive][OCPFeatureGate:IrreconcilableMachineConfig][Serial]", g.Ordered, func() {
	defer g.GinkgoRecover()

	oc := exutil.NewCLI("mco-irreconcilable-changes", exutil.KubeConfigPath()).AsAdmin()

	// Lazy and single call to get platform. Avoids early calls whose logs break OTE's json
	platform := sync.OnceValue(func() string {
		return exutil.CheckPlatform(oc)
	})

	g.JustBeforeEach(func() {
		PreChecks(oc)
		skipTestIfSupportedPlatformNotMatched(oc, AWSPlatform, GCPPlatform, AzurePlatform, VspherePlatform, BaremetalPlatform)
		SkipIfCompactOrSNO(oc)
	})

	g.It("Base irreconcilable changes detection on existing nodes", g.Label("Platform:aws", "Platform:gce", "Platform:azure", "Platform:vsphere", "Platform:baremetal"), func() {
		var (
			machineconfiguration = GetMachineConfiguration(oc)
			mcName               = "irreconcilable-base-test"
			initialMcSpecs       = machineconfiguration.GetSpecOrFail()
		)

		mcp := NewMachineConfigPool(oc, MachineConfigPoolWorker)

		defer func() {
			logger.Infof("Restore initial MachineConfiguration spec")
			err := machineconfiguration.SetSpec(initialMcSpecs)
			o.Expect(err).NotTo(o.HaveOccurred())
		}()

		exutil.By("Step 1: Enable irreconcilableValidationOverrides")
		err := machineconfiguration.EnableIrreconcilableValidationOverrides()
		o.Expect(err).NotTo(o.HaveOccurred())
		err = mcp.WaitForUpdatedStatus()
		o.Expect(err).NotTo(o.HaveOccurred())

		mc := NewMachineConfig(oc, mcName, MachineConfigPoolWorker).SetMCOTemplate("extra-disks.yaml")
		disks := platformBasedDisksNames(platform())

		defer mc.DeleteWithWait()

		exutil.By("Step 2: Apply extra-disks MachineConfig")
		err = mc.Create(
			"-p", "NAME="+mcName,
			"-p", "POOL="+MachineConfigPoolWorker,
			"-p", "DEVICE1="+disks[0],
			"-p", "DEVICE2="+disks[1],
		)
		o.Expect(err).NotTo(o.HaveOccurred())
		logger.Infof("MC %s created successfully", mcName)

		err = mcp.WaitForUpdatedStatus()
		o.Expect(err).NotTo(o.HaveOccurred())

		exutil.By("Step 3: Verify all worker nodes report irreconcilable changes")
		workerNodes := mcp.GetSortedNodesOrFail()

		for _, node := range workerNodes {
			o.Eventually(node.GetIrreconcilableChanges, "5m", "10s").Should(o.SatisfyAll(
				o.ContainSubstring("spec.config.storage.disks"),
				o.ContainSubstring("spec.config.storage.raid"),
				o.ContainSubstring("spec.config.storage.filesystems"),
			), "Node %s should have irreconcilable changes", node.GetName())
			logger.Infof("Node %s has irreconcilable changes as expected", node.GetName())
		}
		logger.Infof("All worker nodes have irreconcilable changes as expected!\n")
	})

	g.It("[PolarionID:84219] Verify irreconcilable changes on new and existing nodes after scale up [Disruptive]", g.Label("Lifecycle:informing", "Platform:aws", "Platform:gce", "Platform:azure", "Platform:vsphere", "Platform:baremetal"), func() {
		var (
			machineconfiguration = GetMachineConfiguration(oc)
			mcName               = "irreconcilable-scaleup-test"
			initialMcSpecs       = machineconfiguration.GetSpecOrFail()
			machineset           ManagedMachineResource
			bareMetalHost        *BareMetalHost
			bareMetalDisks       []string
			hostLabel            string
			removeHostLabel      func() error
			testNode             *Node
			scaleAttempted       bool
			probeNode            *Node
			workerNodes          []*Node
		)
		machineset, bareMetalHost, bareMetalDisks = selectIrreconcilableScaleUpResources(oc, platform())
		if bareMetalHost != nil {
			defer SafeCleanup(func() {
				if removeHostLabel != nil {
					o.Expect(removeHostLabel()).To(o.Succeed(), "Error removing test label from host %s", bareMetalHost)
				}
			})
		}
		mcp := NewMachineConfigPool(oc, MachineConfigPoolWorker)
		initialNodeCount := len(mcp.GetNodesOrFail())

		defer func() {
			logger.Infof("Restore initial MachineConfiguration spec")
			err := machineconfiguration.SetSpec(initialMcSpecs)
			o.Expect(err).NotTo(o.HaveOccurred())
		}()

		exutil.By("Step 1: Enable irreconcilableValidationOverrides")
		err := machineconfiguration.EnableIrreconcilableValidationOverrides()
		o.Expect(err).NotTo(o.HaveOccurred())
		err = mcp.WaitForUpdatedStatus()
		o.Expect(err).NotTo(o.HaveOccurred())

		exutil.By("Step 2: Create duplicate machineset with custom disks")
		if platform() == VspherePlatform && machineset.GetAPIGroup() == CAPIApiGroup {
			g.Skip("vSphere CAPI machinesets do not support attaching data disks; cannot run the scale-up test")
		}
		newMS := duplicateIrreconcilableScaleUpMachineSet(machineset)
		defer SafeCleanup(func() {
			scaleDownAndDeleteTestMachineSet(newMS, mcp, initialNodeCount, bareMetalHost, bareMetalDisks, scaleAttempted, testNode)
		})
		if bareMetalHost != nil {
			hostLabel, removeHostLabel = pinBareMetalHostToMachineSet(bareMetalHost, newMS)
		}

		err = platformBasedDisksPatch(platform(), newMS)
		o.Expect(err).NotTo(o.HaveOccurred())

		// On AWS, NVMe device enumeration is non-deterministic. Scale up a probe
		// node first to discover the stable /dev/disk/by-path entries, then use
		// those paths in the MachineConfig so Ignition can reliably find the disks.
		// On vSphere, the stable by-path entries of a future clone are derived
		// from an existing node of the source MachineSet instead, so no probe
		// node is needed there.
		disks := platformBasedDisksNames(platform())
		if bareMetalHost != nil {
			disks = bareMetalDisks
		}
		if platform() == AWSPlatform {
			exutil.By("Step 2.5: Scale up probe node to discover disk paths")
			probeNode, disks = scaleUpProbeNodeToDiscoverDiskPaths(newMS)
		}
		if platform() == VspherePlatform {
			exutil.By("Step 2.5: Derive data disk paths from an existing worker")
			disks = deriveVSphereDataDiskPathsOrFail(machineset)
		}

		exutil.By("Step 3: Apply extra-disks-with-files MachineConfig")
		mc := applyExtraDisksMachineConfig(oc, mcName, disks, bareMetalHost)
		defer SafeCleanup(func() {
			if mc.Exists() {
				o.Expect(mc.Delete()).NotTo(o.HaveOccurred())
			}
		})

		err = mcp.WaitForUpdatedStatus()
		o.Expect(err).NotTo(o.HaveOccurred())

		exutil.By("Step 4: Verify existing nodes report storage irreconcilable changes")
		workerNodes = mcp.GetSortedNodesOrFail()
		verifyNodesReportStorageIrreconcilableChanges(workerNodes)

		exutil.By("Step 5: Scale up test node with MC applied via Ignition")
		if bareMetalHost != nil {
			recheckBareMetalHostForScaleUp(bareMetalHost, newMS, hostLabel, bareMetalDisks)
		}
		if platform() == AWSPlatform {
			testNode = scaleUpAWSTestNode(newMS, probeNode)
		} else {
			if bareMetalHost != nil {
				scaleAttempted = true
			}
			testNode = scaleUpSingleTestNode(newMS)
		}
		logger.Infof("Test node is: %s", testNode.GetName())
		if bareMetalHost != nil {
			o.Expect(bareMetalHost.VerifyNode(newMS, testNode)).To(o.Succeed(), "Test node is not on the selected host")
			o.Expect(mcp.WaitForPoolToBeSettled(initialNodeCount+1)).To(o.Succeed(),
				"MCP counts did not settle after scale-up.\n%s", mcp.PrettyString())
		}

		exutil.By("Step 6: Verify test node has no irreconcilable changes")
		o.Eventually(testNode.GetIrreconcilableChanges, "5m", "10s").Should(o.BeEmpty(), "Test node should have no irreconcilable changes")
		logger.Infof("Test node %s has no irreconcilable changes as expected\n", testNode.GetName())

		exutil.By("Step 7: Verify storage configuration on test node")
		_, err = testNode.DebugNodeWithChroot("mount", "/dev/md/data", "/var/lib/data")
		o.Expect(err).NotTo(o.HaveOccurred())

		o.Expect(testNode.DebugNodeWithChroot("mdadm", "--detail", "--scan")).Should(o.ContainSubstring("/dev/md/data"))
		logger.Infof("Storage configuration verified on test node\n")

		if platform() == VspherePlatform {
			exutil.By("Step 7.5: Verify test node data disks match the derived by-path entries")
			verifyTestNodeDataDiskPaths(testNode, disks)
		}

		exutil.By("Step 8: Delete the irreconcilable MC")
		mc.DeleteWithWait()

		exutil.By("Step 9: Verify existing nodes have irreconcilable changes cleared")
		verifyNodesClearedIrreconcilableChanges(workerNodes)

		exutil.By("Step 10: Verify test node now reports irreconcilable changes")
		o.Eventually(testNode.GetIrreconcilableChanges, "5m", "10s").Should(o.SatisfyAll(
			o.ContainSubstring("spec.config.storage.disks"),
			o.ContainSubstring("spec.config.storage.raid"),
			o.ContainSubstring("spec.config.storage.filesystems"),
		), "Test node should report irreconcilable changes after MC removal")
		logger.Infof("Test node %s correctly reports irreconcilable changes after MC removal\n", testNode.GetName())
	})

	g.It("Verify MCS Ignition contents for irreconcilable MachineConfig", g.Label("Platform:aws", "Platform:gce", "Platform:azure", "Platform:vsphere", "Platform:baremetal"), func() {
		var (
			machineconfiguration = GetMachineConfiguration(oc)
			mcName               = "irreconcilable-ignition-test"
			initialMcSpecs       = machineconfiguration.GetSpecOrFail()
			ignitionVersion      = "3.4.0"
			filePath             = "/etc/temp_config.conf"
			fileContent          = "THIS_IS_A_TEST_FILE_CONF"
		)

		mcp := NewMachineConfigPool(oc, MachineConfigPoolWorker)

		defer func() {
			logger.Infof("Restore initial MachineConfiguration spec")
			err := machineconfiguration.SetSpec(initialMcSpecs)
			o.Expect(err).NotTo(o.HaveOccurred())
		}()

		exutil.By("Step 1: Enable irreconcilableValidationOverrides")
		err := machineconfiguration.EnableIrreconcilableValidationOverrides()
		o.Expect(err).NotTo(o.HaveOccurred())
		err = mcp.WaitForUpdatedStatus()
		o.Expect(err).NotTo(o.HaveOccurred())

		disks := platformBasedDisksNames(platform())
		o.Expect(disks).To(o.HaveLen(4), "Expected platform-specific disk names for %s", platform())

		mc := NewMachineConfig(oc, mcName, MachineConfigPoolWorker).SetMCOTemplate("extra-disks-with-files.yaml")
		defer mc.DeleteWithWait()

		exutil.By("Step 2: Apply extra-disks-with-files MachineConfig")
		err = mc.Create(
			"-p", "NAME="+mcName,
			"-p", "POOL="+MachineConfigPoolWorker,
			"-p", "DEVICE1="+disks[0],
			"-p", "DEVICE2="+disks[1],
			"-p", "FILE_PATH="+filePath,
			"-p", "FILE_CONTENT="+fileContent,
		)
		o.Expect(err).NotTo(o.HaveOccurred())
		logger.Infof("MC %s created successfully", mcName)

		err = mcp.WaitForUpdatedStatus()
		o.Expect(err).NotTo(o.HaveOccurred())

		exutil.By("Step 3: Verify MCS Ignition contains the expected storage and file configuration")
		diskOnePath := fmt.Sprintf(`storage.disks.#(device==%q)`, disks[0])
		diskTwoPath := fmt.Sprintf(`storage.disks.#(device==%q)`, disks[1])
		renderedFilePath := fmt.Sprintf(`storage.files.#(path==%q)`, filePath)
		o.Eventually(mcp.GetMCSIgnitionConfig, "1m", "20s").WithArguments(true, ignitionVersion).Should(o.SatisfyAll(
			HavePathWithValue("ignition.version", o.Equal(ignitionVersion)),
			HavePathWithValue(diskOnePath+`.partitions.0.label`, o.Equal("raid.1.1")),
			HavePathWithValue(diskTwoPath+`.partitions.0.label`, o.Equal("raid.1.2")),
			HavePathWithValue(`storage.raid.#(name=="data").level`, o.Equal("stripe")),
			HavePathWithValue(`storage.raid.#(name=="data").devices.0`, o.Equal("/dev/disk/by-partlabel/raid.1.1")),
			HavePathWithValue(`storage.raid.#(name=="data").devices.1`, o.Equal("/dev/disk/by-partlabel/raid.1.2")),
			HavePathWithValue(`storage.filesystems.#(path=="/var/lib/data").device`, o.Equal("/dev/md/data")),
			HavePathWithValue(`storage.filesystems.#(path=="/var/lib/data").format`, o.Equal("ext4")),
			HavePathWithValue(`storage.filesystems.#(path=="/var/lib/data").label`, o.Equal("DATA")),
			HavePathWithValue(renderedFilePath+`.contents.source`, o.Equal("data:,"+fileContent)),
			HavePathWithValue(renderedFilePath+`.mode`, o.BeEquivalentTo(0o644)),
			HavePathWithValue(renderedFilePath+`.overwrite`, o.BeTrue()),
		), "Worker Ignition should contain the expected MachineConfig contents")
		logger.Infof("MCS Ignition contains the irreconcilable storage and file configuration")

		exutil.By("Step 4: Delete the irreconcilable MachineConfig")
		mc.Delete()
		err = mcp.WaitForUpdatedStatus()
		o.Expect(err).NotTo(o.HaveOccurred())

		exutil.By("Step 5: Verify the removed MachineConfig contents are absent from MCS Ignition")
		o.Eventually(mcp.GetMCSIgnitionConfig, "1m", "20s").WithArguments(true, ignitionVersion).Should(
			o.And(
				HavePathWithValue("ignition.version", o.Equal(ignitionVersion)),
				o.Not(HavePath(diskOnePath)),
				o.Not(HavePath(diskTwoPath)),
				o.Not(HavePath(`storage.raid.#(name=="data")`)),
				o.Not(HavePath(`storage.filesystems.#(path=="/var/lib/data")`)),
				o.Not(HavePath(renderedFilePath)),
			),
			"Removed MachineConfig contents should be absent from valid worker Ignition version %s", ignitionVersion)
		logger.Infof("MCS Ignition no longer contains the removed MachineConfig contents\n")
	})

	g.It("Irreconcilable changes persist after feature has been disabled. New irreconcilable configs will be rejected", g.Label("Platform:aws", "Platform:gce", "Platform:azure", "Platform:vsphere", "Platform:baremetal"), func() {
		var (
			machineconfiguration = GetMachineConfiguration(oc)
			mcName               = "irreconcilable-persist-test"
			initialMcSpecs       = machineconfiguration.GetSpecOrFail()
		)

		mcp := NewMachineConfigPool(oc, MachineConfigPoolWorker)

		defer func() {
			logger.Infof("Restore initial MachineConfiguration spec")
			err := machineconfiguration.SetSpec(initialMcSpecs)
			o.Expect(err).NotTo(o.HaveOccurred())
		}()

		exutil.By("Step 1: Enable irreconcilableValidationOverrides")
		err := machineconfiguration.EnableIrreconcilableValidationOverrides()
		o.Expect(err).NotTo(o.HaveOccurred())
		err = mcp.WaitForUpdatedStatus()
		o.Expect(err).NotTo(o.HaveOccurred())

		mc := NewMachineConfig(oc, mcName, MachineConfigPoolWorker).SetMCOTemplate("extra-disks.yaml")
		disks := platformBasedDisksNames(platform())

		defer func() {
			// Re-enable the override before deleting mc: without it, SetSpec (which replaces
			// the entire /spec via op:add) triggers a full MCO reconciliation that detects the
			// irreconcilable disk changes in the current rendered config → RenderDegraded.
			err := machineconfiguration.EnableIrreconcilableValidationOverrides()
			o.Expect(err).NotTo(o.HaveOccurred())
			mc.DeleteWithWait()
		}()

		exutil.By("Step 2: Apply extra-disks MachineConfig")
		err = mc.Create(
			"-p", "NAME="+mcName,
			"-p", "POOL="+MachineConfigPoolWorker,
			"-p", "DEVICE1="+disks[0],
			"-p", "DEVICE2="+disks[1],
		)
		o.Expect(err).NotTo(o.HaveOccurred())
		logger.Infof("MC %s created successfully", mcName)

		err = mcp.WaitForUpdatedStatus()
		o.Expect(err).NotTo(o.HaveOccurred())

		exutil.By("Step 3: Verify nodes report irreconcilable changes")
		workerNodes := mcp.GetSortedNodesOrFail()

		for _, node := range workerNodes {
			o.Eventually(node.GetIrreconcilableChanges, "5m", "10s").Should(o.SatisfyAll(
				o.ContainSubstring("spec.config.storage.disks"),
				o.ContainSubstring("spec.config.storage.raid"),
				o.ContainSubstring("spec.config.storage.filesystems"),
			), "Node %s should have irreconcilable changes", node.GetName())
			logger.Infof("Node %s has irreconcilable changes as expected", node.GetName())
		}
		logger.Infof("All worker nodes have irreconcilable changes as expected!\n")

		exutil.By("Step 4: Disable irreconcilable feature")
		err = machineconfiguration.RemoveIrreconcilableValidationOverrides()
		o.Expect(err).NotTo(o.HaveOccurred())
		err = mcp.WaitForUpdatedStatus()
		o.Expect(err).NotTo(o.HaveOccurred())

		exutil.By("Step 5: Verify irreconcilable changes persist after disabling")
		for _, node := range workerNodes {
			o.Eventually(node.GetIrreconcilableChanges, "5m", "10s").Should(o.SatisfyAll(
				o.ContainSubstring("spec.config.storage.disks"),
				o.ContainSubstring("spec.config.storage.raid"),
				o.ContainSubstring("spec.config.storage.filesystems"),
			), "Node %s should still have irreconcilable changes after disabling", node.GetName())
			logger.Infof("Node %s irreconcilable changes persisted as expected", node.GetName())
		}
		logger.Infof("All worker nodes still have irreconcilable changes!\n")

		exutil.By("Step 6: Apply new irreconcilable MC and verify rejection")
		newMcName := mcName + "-2"
		mc2 := NewMachineConfig(oc, newMcName, MachineConfigPoolWorker).SetMCOTemplate("extra-disks.yaml")

		defer func() {
			mc2.DeleteWithWait()
			o.Expect(mcp.WaitForNotDegradedStatus()).To(o.Succeed())
		}()

		err = mc2.Create(
			"-p", "NAME="+newMcName,
			"-p", "POOL="+MachineConfigPoolWorker,
			"-p", "DEVICE1="+disks[2],
			"-p", "DEVICE2="+disks[3],
		)
		o.Expect(err).NotTo(o.HaveOccurred())

		o.Eventually(mcp, "5m", "10s").Should(o.SatisfyAll(
			HaveConditionField("RenderDegraded", "status", o.Equal("True")),
			HaveConditionField("RenderDegraded", "message", o.ContainSubstring("ignition disks section contains changes")),
		), "MCP should be RenderDegraded after applying irreconcilable MC without override")
	})

	g.It("Irreconcilable changes cleared after reverting MC", g.Label("Platform:aws", "Platform:gce", "Platform:azure", "Platform:vsphere", "Platform:baremetal"), func() {
		var (
			machineconfiguration = GetMachineConfiguration(oc)
			mcName               = "irreconcilable-clear-test"
			initialMcSpecs       = machineconfiguration.GetSpecOrFail()
		)

		mcp := NewMachineConfigPool(oc, MachineConfigPoolWorker)

		defer func() {
			logger.Infof("Restore initial MachineConfiguration spec")
			err := machineconfiguration.SetSpec(initialMcSpecs)
			o.Expect(err).NotTo(o.HaveOccurred())
		}()

		exutil.By("Step 1: Enable irreconcilableValidationOverrides and apply MC")
		err := machineconfiguration.EnableIrreconcilableValidationOverrides()
		o.Expect(err).NotTo(o.HaveOccurred())
		err = mcp.WaitForUpdatedStatus()
		o.Expect(err).NotTo(o.HaveOccurred())

		mc := NewMachineConfig(oc, mcName, MachineConfigPoolWorker).SetMCOTemplate("extra-disks.yaml")
		disks := platformBasedDisksNames(platform())

		defer mc.DeleteWithWait()

		err = mc.Create(
			"-p", "NAME="+mcName,
			"-p", "POOL="+MachineConfigPoolWorker,
			"-p", "DEVICE1="+disks[0],
			"-p", "DEVICE2="+disks[1],
		)
		o.Expect(err).NotTo(o.HaveOccurred())
		logger.Infof("MC %s created successfully", mcName)

		err = mcp.WaitForUpdatedStatus()
		o.Expect(err).NotTo(o.HaveOccurred())

		exutil.By("Step 2: Verify nodes report irreconcilable changes")
		workerNodes := mcp.GetSortedNodesOrFail()

		for _, node := range workerNodes {
			o.Eventually(node.GetIrreconcilableChanges, "5m", "10s").Should(o.SatisfyAll(
				o.ContainSubstring("spec.config.storage.disks"),
				o.ContainSubstring("spec.config.storage.raid"),
				o.ContainSubstring("spec.config.storage.filesystems"),
			), "Node %s should have irreconcilable changes", node.GetName())
			logger.Infof("Node %s has irreconcilable changes as expected", node.GetName())
		}
		logger.Infof("All worker nodes have irreconcilable changes as expected!\n")

		exutil.By("Step 3: Delete the irreconcilable MC")
		mc.DeleteWithWait()

		exutil.By("Step 4: Verify irreconcilable changes cleared on all nodes")
		for _, node := range workerNodes {
			o.Eventually(node.GetIrreconcilableChanges, "5m", "10s").Should(o.BeEmpty(),
				"Node %s should have cleared irreconcilable changes after MC removal", node.GetName())
			logger.Infof("Node %s has cleared irreconcilable changes as expected", node.GetName())
		}
		logger.Infof("All worker nodes have cleared irreconcilable changes!\n")
	})

	g.It("Irreconcilable MC rejected without override enabled", g.Label("Platform:aws", "Platform:gce", "Platform:azure", "Platform:vsphere", "Platform:baremetal"), func() {
		var (
			mcName = "irreconcilable-reject-test"
		)

		mcp := NewMachineConfigPool(oc, MachineConfigPoolWorker)
		mc := NewMachineConfig(oc, mcName, MachineConfigPoolWorker).SetMCOTemplate("extra-disks.yaml")
		disks := platformBasedDisksNames(platform())

		defer mc.DeleteWithWait()

		exutil.By("Step 1: Apply irreconcilable MC without enabling override")
		err := mc.Create(
			"-p", "NAME="+mcName,
			"-p", "POOL="+MachineConfigPoolWorker,
			"-p", "DEVICE1="+disks[0],
			"-p", "DEVICE2="+disks[1],
		)
		o.Expect(err).NotTo(o.HaveOccurred())

		exutil.By("Step 2: Verify MCP becomes RenderDegraded")
		o.Eventually(mcp, "5m", "10s").Should(o.SatisfyAll(
			HaveConditionField("RenderDegraded", "status", o.Equal("True")),
			HaveConditionField("RenderDegraded", "message", o.ContainSubstring("ignition disks section contains changes")),
		), "MCP should be RenderDegraded after applying irreconcilable MC without override")

		exutil.By("Step 3: Delete MC and verify pool recovers")
		mc.DeleteWithWait()
		o.Expect(mcp.WaitForNotDegradedStatus()).To(o.Succeed())
	})
})

// scaleDownAndDeleteTestMachineSet tears down the MachineSet created by the
// scale-up test: it cleans the bare-metal test disks when a scale-up was
// attempted, scales the test MachineSet down to zero replicas, deletes it and
// waits for the worker pool to settle back to its initial node count.
func scaleDownAndDeleteTestMachineSet(newMS ManagedMachineResource, mcp *MachineConfigPool, initialNodeCount int, bareMetalHost *BareMetalHost, bareMetalDisks []string, scaleAttempted bool, testNode *Node) {
	machineSetExists := false
	if newMS != nil {
		machineSetExists = newMS.Exists()
	}
	if machineSetExists {
		if bareMetalHost != nil && scaleAttempted {
			if testNode == nil {
				nodes, nodeErr := newMS.GetNodes()
				if nodeErr == nil && len(nodes) == 1 {
					testNode = nodes[0]
				}
			}
			if testNode == nil {
				o.Expect(testNode).NotTo(o.BeNil(), "Cannot verify test disk cleanup: the bare-metal test node is inaccessible")
			} else {
				identityErr := bareMetalHost.VerifyNode(newMS, testNode)
				o.Expect(identityErr).To(o.Succeed(), "Cannot verify host identity for disk cleanup")
				if identityErr == nil {
					o.Expect(cleanBareMetalTestDisks(testNode, bareMetalDisks)).To(o.Succeed(), "Error cleaning test disks")
				}
			}
		}
		err := newMS.ScaleTo(0)
		o.Expect(err).NotTo(o.HaveOccurred())
		err = newMS.WaitUntilReady("20m")
		o.Expect(err).NotTo(o.HaveOccurred())
		err = newMS.Delete()
		o.Expect(err).NotTo(o.HaveOccurred())
		o.Expect(mcp.WaitForPoolToBeSettled(initialNodeCount)).To(o.Succeed(),
			"MCP counts did not settle after scale-down.\n%s", mcp.PrettyString())
		if bareMetalHost != nil && scaleAttempted {
			o.Eventually(bareMetalHost.IsAvailable, "20m", "30s").Should(o.BeTrue(), "BareMetalHost %s did not become available after scale-down", bareMetalHost)
		}
	} else if bareMetalHost != nil && scaleAttempted {
		o.Expect(machineSetExists).To(o.BeTrue(), "Cannot verify test disk cleanup: the test MachineSet is inaccessible")
	}
}

// selectIrreconcilableScaleUpResources picks the MachineSet to duplicate and,
// on bare metal, the spare host to run the scale-up test on. It skips the test
// when no scalable MachineSet or usable spare host is available.
func selectIrreconcilableScaleUpResources(oc *exutil.CLI, platform string) (ManagedMachineResource, *BareMetalHost, []string) {
	var (
		machineset     ManagedMachineResource
		bareMetalHost  *BareMetalHost
		bareMetalDisks []string
	)
	if platform == BaremetalPlatform {
		if !IsCapabilityEnabled(oc, "MachineAPI") {
			g.Skip("MachineAPI capability is disabled; bare-metal workers cannot be scaled")
		}
		var err error
		machineset, err = GetValidManagedMachineResource(oc)
		if errors.Is(err, ErrNoValidManagedMachineResource) {
			g.Skip("No ready MachineSet with replicas > 0 was found; cannot select a bare-metal test host")
		}
		o.Expect(err).NotTo(o.HaveOccurred(), "Error getting a MachineSet for the bare-metal test host")
		bareMetalHost, err = FindAvailableBareMetalHost(oc, machineset, func(host *BareMetalHost) error {
			var diskErr error
			bareMetalDisks, diskErr = host.VerifiedTestDisks()
			return diskErr
		})
		o.Expect(err).To(o.Succeed(), "Error checking bare-metal test hosts")
		if bareMetalHost == nil {
			g.Skip("No healthy, free CI spare worker has verified non-root test disks and a matching host selector")
		}
	} else {
		SkipTestIfWorkersCannotBeScaled(oc)
		machineset = OrFail(GetValidManagedMachineResource(oc.AsAdmin()))
	}
	return machineset, bareMetalHost, bareMetalDisks
}

// duplicateIrreconcilableScaleUpMachineSet duplicates the selected MachineSet
// for the scale-up test.
func duplicateIrreconcilableScaleUpMachineSet(machineset ManagedMachineResource) ManagedMachineResource {
	newMSName := machineset.GetName() + "-ms-ic-t2"
	newMS, err := machineset.Duplicate(newMSName)
	o.Expect(err).NotTo(o.HaveOccurred())
	return newMS
}

// pinBareMetalHostToMachineSet pins the bare-metal test host to the duplicated
// MachineSet so the scale-up lands on it. It skips the test when no host can
// be selected.
func pinBareMetalHostToMachineSet(bareMetalHost *BareMetalHost, newMS ManagedMachineResource) (string, func() error) {
	hostLabel, removeHostLabel, err := bareMetalHost.Pin(newMS)
	if errors.Is(err, ErrBareMetalHostUnavailable) {
		g.Skip(fmt.Sprintf("Cannot select host: %s", err))
	}
	o.Expect(err).To(o.Succeed(), "Error selecting host %s", bareMetalHost)
	return hostLabel, removeHostLabel
}

// scaleUpProbeNodeToDiscoverDiskPaths scales up a probe node and returns it
// together with the stable /dev/disk/by-path/ entries of its non-boot NVMe
// disks, so the MachineConfig can reference disks Ignition can reliably find.
func scaleUpProbeNodeToDiscoverDiskPaths(newMS ManagedMachineResource) (*Node, []string) {
	o.Expect(newMS.ScaleTo(1)).To(o.Succeed())
	o.Expect(newMS.WaitUntilReady("10m")).To(o.Succeed())

	probeNodes := newMS.GetNodesOrFail()
	o.Expect(probeNodes).To(o.HaveLen(1))
	probeNode := probeNodes[0]
	logger.Infof("Probe node is: %s", probeNode.GetName())

	discoveredDisks := discoverNVMeByPathDisks(probeNode)
	o.Expect(discoveredDisks).To(o.HaveLen(2), "Expected exactly 2 non-boot NVMe disks on probe node %s", probeNode.GetName())
	return probeNode, discoveredDisks
}

// applyExtraDisksMachineConfig creates the extra-disks-with-files MachineConfig
// using the resolved disk devices. On bare metal it refuses to replace an
// already existing MachineConfig.
func applyExtraDisksMachineConfig(oc *exutil.CLI, mcName string, disks []string, bareMetalHost *BareMetalHost) *MachineConfig {
	mc := NewMachineConfig(oc, mcName, MachineConfigPoolWorker).SetMCOTemplate("extra-disks-with-files.yaml")
	if bareMetalHost != nil {
		o.Expect(mc.Exists()).To(o.BeFalse(), "Refusing to replace existing MachineConfig %s", mc)
	}

	err := mc.Create(
		"-p", "NAME="+mcName,
		"-p", "POOL="+MachineConfigPoolWorker,
		"-p", "DEVICE1="+disks[0],
		"-p", "DEVICE2="+disks[1],
		"-p", "FILE_PATH=/etc/temp_config.conf",
		"-p", "FILE_CONTENT=THIS_IS_A_TEST_FILE_CONF",
	)
	o.Expect(err).NotTo(o.HaveOccurred(), "MachineConfig %s creation failed; check its status if the API result is uncertain", mcName)
	logger.Infof("MC %s created successfully", mcName)
	return mc
}

// deriveVSphereDataDiskPathsOrFail derives the stable /dev/disk/by-path entries
// that the data disks of VMs cloned from the source MachineSet's template will
// get, using one of its nodes as reference (its VMs are clones of the same
// template as the test ones). It skips the test when the template's boot disk
// is not on a SCSI controller, where the data disk paths cannot be derived
// this way.
func deriveVSphereDataDiskPathsOrFail(machineset ManagedMachineResource) []string {
	nodes := machineset.GetNodesOrFail()
	o.Expect(nodes).NotTo(o.BeEmpty(), "Cannot derive the data disk paths: MachineSet %s has no nodes", machineset.GetName())

	disks, err := deriveVSphereDataDiskPaths(nodes[0])
	if errors.Is(err, ErrVSphereBootDiskNotSCSI) {
		g.Skip(fmt.Sprintf("Cannot derive the vSphere data disk paths: %v", err))
	}
	o.ExpectWithOffset(1, err).NotTo(o.HaveOccurred(),
		"Error deriving the data disk paths from node %s of MachineSet %s", nodes[0].GetName(), machineset.GetName())
	return disks
}

// verifyNodesReportStorageIrreconcilableChanges checks that all given nodes
// report storage disks irreconcilable changes.
func verifyNodesReportStorageIrreconcilableChanges(nodes []*Node) {
	for _, node := range nodes {
		o.Eventually(node.GetIrreconcilableChanges, "5m", "10s").Should(o.ContainSubstring("spec.config.storage.disks"),
			"Node %s should have irreconcilable changes for storage.disks", node.GetName())
		logger.Infof("Node %s has irreconcilable changes as expected", node.GetName())
	}
	logger.Infof("All worker nodes report irreconcilable storage changes!\n")
}

// recheckBareMetalHostForScaleUp re-verifies, right before the scale-up, that
// the bare-metal test host is still available and healthy, still has the
// verified test disks and still matches the test MachineSet selector.
func recheckBareMetalHostForScaleUp(bareMetalHost *BareMetalHost, newMS ManagedMachineResource, hostLabel string, bareMetalDisks []string) {
	available, availErr := bareMetalHost.IsAvailable()
	o.Expect(availErr).To(o.Succeed(), "Error rechecking host %s", bareMetalHost)
	o.Expect(available).To(o.BeTrue(), "Host %s is no longer available", bareMetalHost)
	o.Expect(bareMetalHost.HealthCheck()).To(o.Succeed(), "Host %s is no longer healthy", bareMetalHost)
	verifiedDisks, disksErr := bareMetalHost.VerifiedTestDisks()
	o.Expect(disksErr).To(o.Succeed(), "Error re-verifying the test disks of host %s", bareMetalHost)
	o.Expect(verifiedDisks).To(o.Equal(bareMetalDisks), "Host %s no longer has the verified test disks", bareMetalHost)
	matches, pinnedErr := bareMetalHost.Pinned(newMS, hostLabel)
	o.Expect(pinnedErr).To(o.Succeed(), "Error rechecking the host selector of %s", bareMetalHost)
	o.Expect(matches).To(o.BeTrue(), "Host %s no longer matches the test MachineSet selector", bareMetalHost)
}

// scaleUpAWSTestNode scales the test MachineSet to two replicas and returns
// the newly created node, i.e. the one that is not the probe node.
func scaleUpAWSTestNode(newMS ManagedMachineResource, probeNode *Node) *Node {
	o.Expect(newMS.ScaleTo(2)).To(o.Succeed())
	o.Expect(newMS.WaitUntilReady("10m")).To(o.Succeed())

	allNodes := newMS.GetNodesOrFail()
	o.Expect(allNodes).To(o.HaveLen(2))
	var testNode *Node
	for _, n := range allNodes {
		if n.GetName() != probeNode.GetName() {
			testNode = n
		}
	}
	o.Expect(testNode).NotTo(o.BeNil(), "Could not identify test node among scaled-up nodes")
	return testNode
}

// scaleUpSingleTestNode scales the test MachineSet to one replica and returns
// the newly created node.
func scaleUpSingleTestNode(newMS ManagedMachineResource) *Node {
	o.Expect(newMS.ScaleTo(1)).To(o.Succeed())
	o.Expect(newMS.WaitUntilReady("20m")).To(o.Succeed())

	testNodes := newMS.GetNodesOrFail()
	o.Expect(testNodes).To(o.HaveLen(1))
	return testNodes[0]
}

// verifyNodesClearedIrreconcilableChanges checks that all given nodes have
// cleared their irreconcilable changes after the MC removal.
func verifyNodesClearedIrreconcilableChanges(nodes []*Node) {
	for _, node := range nodes {
		o.Eventually(node.GetIrreconcilableChanges, "5m", "10s").Should(o.BeEmpty(),
			"Node %s should have cleared irreconcilable changes after MC removal", node.GetName())
		logger.Infof("Node %s has cleared irreconcilable changes as expected", node.GetName())
	}
	logger.Infof("All existing worker nodes have cleared irreconcilable changes!\n")
}
