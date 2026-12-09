package extended

import (
	"fmt"
	"os"

	g "github.com/onsi/ginkgo/v2"
	o "github.com/onsi/gomega"
	exutil "github.com/openshift/machine-config-operator/test/extended-priv/util"
	"github.com/openshift/machine-config-operator/test/extended-priv/util/architecture"
	logger "github.com/openshift/machine-config-operator/test/extended-priv/util/logext"
)

// The explicit MCO upgrade CI flow selects [MCOUpgrade:Pre] and [MCOUpgrade:Post]
// in separate invocations. [Early] and [Late] remain for generic run-upgrade jobs.
var _ = g.Describe("[sig-mco][Suite:openshift/machine-config-operator/upgrade][Serial][Disruptive] MCO Upgrade", func() {
	defer g.GinkgoRecover()

	var (
		// init cli object, temp namespace contains prefix mco.
		// tip: don't put this in BeforeEach/JustBeforeEach, you will get error
		// "You may only call AfterEach from within a Describe, Context or When"
		oc = exutil.NewCLI("mco-upgrade", exutil.KubeConfigPath())
		// temp dir to store all test files, and it will be recycled when test is finished
		tmpdir string
		wMcp   *MachineConfigPool
	)

	g.JustBeforeEach(func() {
		tmpdir = createTmpDir()
		PreChecks(oc)
		wMcp = NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolWorker)
	})

	g.JustAfterEach(func() {
		if err := os.RemoveAll(tmpdir); err != nil {
			logger.Warnf("failed to cleanup test dir %s: %v", tmpdir, err)
		} else {
			logger.Infof("test dir %s is cleaned up", tmpdir)
		}
	})

	g.It("[PolarionID:55748][OTP][Feature:ClusterUpgrade][Late][MCOUpgrade:Post] Upgrade failed with Transaction in progress", func() {

		exutil.By("check machine config daemon log to verify no error `Transaction in progress` found")

		allNodes, getNodesErr := NewNodeList(oc.AsAdmin()).GetAllLinux()
		o.Expect(getNodesErr).NotTo(o.HaveOccurred(), "Get all linux nodes error")
		for _, node := range allNodes {
			logger.Infof("checking mcd log on %s", node.GetName())
			errLog, getLogErr := node.GetMCDaemonLogs("'Transaction in progress: (null)'")
			// GetMCDaemonLogs uses grep which returns exit status 1 when pattern not found
			// We want the pattern NOT to be found (errLog should be empty)
			// but we need to distinguish between "pattern not found" vs real errors
			if getLogErr != nil && errLog == "" {
				// This is expected - grep didn't find the error pattern (exit 1)
				logger.Infof("no 'Transaction in progress' error found (as expected)")
			} else if getLogErr == nil && errLog != "" {
				// Pattern was found - this is bad
				o.Expect(errLog).Should(o.BeEmpty(), "Transaction in progress error found, it is unexpected")
			} else if getLogErr != nil && errLog != "" {
				// Real error occurred while getting logs
				o.Expect(getLogErr).NotTo(o.HaveOccurred(), "Error getting MCD logs from %s", node.GetName())
			}
		}
	})

	g.It("[PolarionID:59427][OTP][Feature:ClusterUpgrade][Late][MCOUpgrade:Post] ssh keys can be migrated to new dir when node is upgraded from RHCOS8 to RHCOS9", func() {

		var (
			oldAuthorizedKeyPath = "/home/core/.ssh/authorized_key"
			newAuthorizedKeyPath = "/home/core/.ssh/authorized_keys.d/ignition"
		)

		allCoreOsNodes := NewNodeList(oc.AsAdmin()).GetAllCoreOsNodesOrFail()
		for _, node := range allCoreOsNodes {
			// Some tests are intermittently leaking a "NoExecute" taint in the nodes. When it happens this test case fails because the "debug" pod cannot run in nodes with this taint
			// In order to avoid this instability we make sure that we only check nodes where the "debug" pod can run
			if node.HasTaintEffectOrFail("NoExecute") {
				logger.Infof("Node %s is tainted with 'NoExecute'. Validation skipped.", node.GetName())
				continue
			}

			if node.GetConditionStatusByType("DiskPressure") != FalseString {
				logger.Infof("Node %s is under disk pressure. The node cannot be debugged. We skip the validation for this node", node.GetName())
				continue
			}

			exutil.By(fmt.Sprintf("check authorized key dir and file on %s", node.GetName()))
			o.Eventually(func(gm o.Gomega) {
				output, err := node.DebugNodeWithChroot("stat", oldAuthorizedKeyPath)
				gm.Expect(err).Should(o.HaveOccurred(), "old authorized key file still exists")
				gm.Expect(output).Should(o.ContainSubstring("No such file or directory"))
			}, "3m", "20s",
			).Should(o.Succeed(),
				"The old authorized key file still exists")

			output, err := node.DebugNodeWithChroot("stat", newAuthorizedKeyPath)
			o.Expect(err).ShouldNot(o.HaveOccurred(), "new authorized key file not found")
			o.Expect(output).Should(o.ContainSubstring("File: " + newAuthorizedKeyPath))
		}

	})

	g.It("[PolarionID:62154][OTP][Feature:ClusterUpgrade][Early][MCOUpgrade:Pre] Don't render new MC until base MCs update", func() {
		var (
			kcName     = "mco-tc-62154-kubeletconfig"
			kcTemplate = generateTemplateAbsolutePath("generic-kubelet-config.yaml")
			crName     = "mco-tc-62154-crconfig"
			crTemplate = generateTemplateAbsolutePath("generic-container-runtime-config.yaml")

			kubeletConfig = `{"podsPerCore": 100}`
			crConfig      = `{"pidsLimit": 2048}`
		)

		if len(wMcp.GetNodesOrFail()) == 0 {
			g.Skip("Worker pool has 0 nodes configured.")
		}

		// For debugging purposes
		if err := oc.AsAdmin().WithoutNamespace().Run("get").Args("kubeletconfig,containerruntimeconfig").Execute(); err != nil {
			logger.Debugf("failed to get kubeletconfig,containerruntimeconfig (debug only): %v", err)
		}

		exutil.By("create kubelet config to add max 100 pods per core")
		kc := NewKubeletConfig(oc.AsAdmin(), kcName, kcTemplate)
		kc.create("-p", "KUBELETCONFIG="+kubeletConfig)

		exutil.By("create ContainerRuntimeConfig")
		cr := NewContainerRuntimeConfig(oc.AsAdmin(), crName, crTemplate)
		cr.create("-p", "CRCONFIG="+crConfig)

		exutil.By("wait for worker pool to be ready")
		wMcp.waitForComplete()

	})

	g.It("[PolarionID:62154][OTP][Feature:ClusterUpgrade][Late][MCOUpgrade:Post] Don't render new MC until base MCs update", func() {

		var (
			kcName     = "mco-tc-62154-kubeletconfig"
			kcTemplate = generateTemplateAbsolutePath("generic-kubelet-config.yaml")
			crName     = "mco-tc-62154-crconfig"
			crTemplate = generateTemplateAbsolutePath("generic-container-runtime-config.yaml")
		)

		// Skip if worker pool has no nodes
		if len(wMcp.GetNodesOrFail()) == 0 {
			g.Skip("Worker pool has 0 nodes configured.")
		}

		// For debugging purposes
		if err := oc.AsAdmin().WithoutNamespace().Run("get").Args("kubeletconfig,containerruntimeconfig").Execute(); err != nil {
			logger.Debugf("failed to get kubeletconfig,containerruntimeconfig (debug only): %v", err)
		}

		// The explicit MCO upgrade CI flow runs the MCOUpgrade:Pre tests before the
		// upgrade and runs this MCOUpgrade:Post test only after ClusterVersion reports
		// completion. Missing resources therefore mean pre-upgrade setup failed or the
		// upgrade lost them: a failure, not a skip. The no-worker skip is mirrored above.
		kc := NewKubeletConfig(oc.AsAdmin(), kcName, kcTemplate)
		o.Expect(kc).To(Exist(),
			"the MCOUpgrade:Pre phase should have created the KubeletConfig %q before the upgrade and it should have survived it", kcName)
		defer wMcp.waitForComplete()
		defer kc.Delete()

		cr := NewContainerRuntimeConfig(oc.AsAdmin(), crName, crTemplate)
		o.Expect(cr).To(Exist(),
			"the MCOUpgrade:Pre phase should have created the ContainerRuntimeConfig %q before the upgrade and it should have survived it", crName)
		defer cr.Delete()

		logger.Infof("Jira issure: https://issues.redhat.com/browse/OCPBUGS-6018")
		logger.Infof("PR: https://github.com/openshift/machine-config-operator/pull/3501")

		exutil.By("check controller versions")
		rmc, err := wMcp.GetConfiguredMachineConfig()
		o.Expect(err).NotTo(o.HaveOccurred(),
			"Cannot get the MC configured for worker pool")

		// We don't check that the kubelet configuration and the container runtime configuration have the values that we configured
		// because other preCheck test cases can override it. What we need to check is that the rendered MCs generated by our resources
		// are generated by the right controller version
		// Regarding the collision with other test cases we can have a look at https://issues.redhat.com/browse/OCPQE-19001
		// The test cases we are colliding with are: OCP-45351 and OCP-45436 from NODE team

		logger.Infof("Get controller version in rendered MC %s", rmc.GetName())
		rmcCV := rmc.GetOrFail(`{.metadata.annotations.machineconfiguration\.openshift\.io/generated-by-controller-version}`)
		logger.Infof("rendered MC controller version %s", rmcCV)

		kblmc := NewMachineConfig(oc.AsAdmin(), kc.GetGeneratedMCNameOrFail(), MachineConfigPoolWorker)
		logger.Infof("Get controller version in KubeletConfig generated MC %s", kblmc.GetName())
		kblmcCV := kblmc.GetOrFail(`{.metadata.annotations.machineconfiguration\.openshift\.io/generated-by-controller-version}`)
		logger.Infof("KubeletConfig generated MC controller version %s", kblmcCV)

		crcmc := NewMachineConfig(oc.AsAdmin(), cr.GetGeneratedMCNameOrFail(), MachineConfigPoolWorker)
		logger.Infof("Get controller version in ContainerRuntimeConfig generated MC %s", crcmc.GetName())
		crcmcCV := crcmc.GetOrFail(`{.metadata.annotations.machineconfiguration\.openshift\.io/generated-by-controller-version}`)
		logger.Infof("ContainerRuntimeConfig generated MC controller version %s", crcmcCV)

		o.Expect(kblmcCV).To(o.Equal(rmcCV),
			"KubeletConfig generated MC and worker pool rendered MC should have the same Controller Version annotation")
		o.Expect(crcmcCV).To(o.Equal(rmcCV),
			"ContainerRuntimeConfig generated MC and worker pool rendered MC should have the same Controller Version annotation")

	})

	g.It("[PolarionID:64781][OTP][Feature:ClusterUpgrade][Late][MCOUpgrade:Post] MAchine-Config-Operator should be compliant with CIS benchmark rule", func() {
		exutil.By("Verify that machine-config-opeartor pod is not using the default SA")

		serviceAccounts, err := oc.AsAdmin().WithoutNamespace().Run("get").Args("pod", "-n", MachineConfigNamespace, "-l", "k8s-app=machine-config-operator",
			"-o", `jsonpath={.items[*].spec.serviceAccountName}`).Output()
		o.Expect(err).NotTo(o.HaveOccurred(), "Error getting machine-config-operator pods")
		o.Expect(serviceAccounts).NotTo(o.BeEmpty(),
			"No machine-config-operator pods found")
		o.Expect(serviceAccounts).NotTo(o.ContainSubstring("default"),
			"machine-config-operator pod is using the 'default' serviceAccountName and it should not")
		logger.Infof("OK!\n")

		exutil.By("Verify that there is no clusterrolebinding for the default ServiceAccount")

		clusterRoleBindingName, err := NewResource(oc.AsAdmin(), "clusterrolebinding", "default-account-openshift-machine-config-operator").Get(
			"{.metadata.name}", "--ignore-not-found")
		o.Expect(err).NotTo(o.HaveOccurred(), "Error checking the legacy ClusterRoleBinding")
		o.Expect(clusterRoleBindingName).To(o.BeEmpty(),
			"The old clusterrolebinding for the 'default' service account should not exist")
		logger.Infof("OK!\n")
	})

	g.It("[PolarionID:70577][OTP][Feature:ClusterUpgrade][Late][MCOUpgrade:Post] Run ovs-configuration.service before dnsmasq.service on Azure", g.Label("Platform:azure"), func() {
		skipTestIfSupportedPlatformNotMatched(oc.AsAdmin(), "azure")

		var (
			ovsconfigSvcName = "ovs-configuration.service"
			dnsmasqSvcName   = "dnsmasq.service"
			masterNode       = NewMachineConfigPool(oc.AsAdmin(), MachineConfigPoolMaster).GetCoreOsNodesOrFail()[0] // to compatible with SNO/Compact cluster, get a coreOS node from master pool
		)

		exutil.By("Check service is enabled for ovs-configuration.service")
		o.Expect(masterNode.IsUnitEnabled(ovsconfigSvcName)).Should(o.BeTrue(), "service %s is not enabled", ovsconfigSvcName)

		exutil.By("Check service dependencies of ovs-configuration.service")
		o.Expect(masterNode.GetUnitProperties(ovsconfigSvcName)).Should(o.MatchRegexp(fmt.Sprintf(`Before=.*%s.*`, dnsmasqSvcName)), "Cannot find dependent service definition dnsmasq for ovs-configuration")
		o.Expect(masterNode.GetUnitDependencies(ovsconfigSvcName, "--before")).Should(o.ContainSubstring(dnsmasqSvcName), "Cannot find dependent service dnsmasq for ovs-configuration")

		exutil.By("Check service state of dnsmasq")
		isActive := masterNode.IsUnitActive(dnsmasqSvcName)
		isARO, err := IsAROCluster(oc)
		o.Expect(err).NotTo(o.HaveOccurred(), "Error checking if cluster is ARO")
		if isARO {
			o.Expect(isActive).Should(o.BeTrue(), "on ARO cluster service %s is not active", dnsmasqSvcName)
		} else {
			o.Expect(isActive).Should(o.BeFalse(), "on normal Azure cluster service %s should be inactive", dnsmasqSvcName)
		}

	})

	g.It("[PolarionID:70813][OTP][Feature:ClusterUpgrade][Early][MCOUpgrade:Pre] ManagedBootImages update boot image of machineset", g.Label("Platform:gce", "Platform:aws"), func() {
		// Bootimages Update functionality is only available in GCP(GA) and AWS(GA)
		skipTestIfSupportedPlatformNotMatched(oc, GCPPlatform, AWSPlatform)
		SkipTestIfWorkersCannotBeScaled(oc.AsAdmin())
		SkipIfNoFeatureGate(oc.AsAdmin(), "ManagedBootImages")
		SkipIfNoFeatureGate(oc.AsAdmin(), "ManagedBootImagesAWS")

		var (
			tmpNamespace         = NewResource(oc.AsAdmin(), "ns", "tc-70813-tmp-namespace")
			tmpConfigMap         = NewConfigMap(oc.AsAdmin(), tmpNamespace.GetName(), "tc-70813-tmp-configmap")
			clonedMSName         = "cloned-tc-70813-label"
			labelName            = "mcotest"
			labelValue           = "update"
			machineSet           = OrFail[ManagedMachineResource](GetValidManagedMachineResource(oc.AsAdmin()))
			machineConfiguration = GetMachineConfiguration(oc.AsAdmin())
			allMachineSets       = OrFail[[]ManagedMachineResource](GetAllManagedMachineResources(oc.AsAdmin()))
		)
		machineSetAPIGroup := machineSet.GetAPIGroup()
		machineSetArchitecture, err := machineSet.GetArchitecture()
		o.Expect(err).NotTo(o.HaveOccurred(), "Error getting the source MachineSet architecture")

		exutil.By("Persist information in a configmap in a tmp namespace")
		if !tmpNamespace.Exists() {
			logger.Infof("Creating namespace %s", tmpNamespace.GetName())
			err := oc.AsAdmin().WithoutNamespace().Run("new-project").Args(tmpNamespace.GetName(), "--skip-config-write").Execute()
			o.Expect(err).NotTo(o.HaveOccurred(), "Error creating the temporary namespace %s", tmpNamespace.GetName())
		}
		if !tmpConfigMap.Exists() {
			err := oc.AsAdmin().WithoutNamespace().Run("create").Args("-n", tmpConfigMap.GetNamespace(), "configmap", tmpConfigMap.GetName()).Execute()
			o.Expect(err).NotTo(o.HaveOccurred(), "Error creating the temporary configmap %s", tmpConfigMap.GetName())
		}

		for _, ms := range allMachineSets {
			if ms.GetAPIGroup() != machineSetAPIGroup {
				continue
			}
			logger.Infof("Store bootimage of machineset %s in tmp configmap", ms.GetName())
			o.Expect(
				tmpConfigMap.SetData(ms.GetName()+"="+ms.GetCoreOsBootImageOrFail()),
			).To(o.Succeed(), "Error storing %s data in temporary configmap", ms.GetName())
		}
		o.Expect(tmpConfigMap.SetData("managed-machine-api-group="+machineSetAPIGroup)).To(o.Succeed(),
			"Error storing the source machine API group")
		o.Expect(tmpConfigMap.SetData("source-machine-set-architecture="+machineSetArchitecture.String())).To(o.Succeed(),
			"Error storing the source MachineSet architecture")

		logger.Infof("OK!\n")

		exutil.By("Opt-in boot images update")
		o.Expect(
			machineConfiguration.SetPartialManagedBootImagesConfig(MachineSetResource, machineSetAPIGroup, labelName, labelValue),
		).To(o.Succeed(), "Error configuring Partial managedBootImages in the 'cluster' MachineConfiguration resource")
		logger.Infof("OK!\n")

		exutil.By("Clone the first machineset twice")
		clonedMS, err := machineSet.Duplicate(clonedMSName)
		o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
		logger.Infof("Successfully created %s machineset", clonedMS.GetName())
		logger.Infof("OK!\n")

		exutil.By("Label the cloned machineset so that it is updated by MCO")
		o.Expect(clonedMS.AddLabel(labelName, labelValue)).To(o.Succeed(),
			"Error labeling %s", clonedMS)
		logger.Infof("OK!\n")
	})

	g.It("[PolarionID:70813][OTP][Feature:ClusterUpgrade][Late][MCOUpgrade:Post] ManagedBootImages update boot image of machineset", g.Label("Platform:gce", "Platform:aws"), func() {
		SkipTestIfWorkersCannotBeScaled(oc.AsAdmin())
		// Bootimages Update functionality is only available in GCP(GA) and AWS(GA)
		skipTestIfSupportedPlatformNotMatched(oc, GCPPlatform, AWSPlatform)

		SkipIfNoFeatureGate(oc.AsAdmin(), "ManagedBootImages")
		SkipIfNoFeatureGate(oc.AsAdmin(), "ManagedBootImagesAWS")

		var (
			tmpNamespace       = NewResource(oc.AsAdmin(), "ns", "tc-70813-tmp-namespace")
			tmpConfigMap       = NewConfigMap(oc.AsAdmin(), tmpNamespace.GetName(), "tc-70813-tmp-configmap")
			clonedMSLabelName  = "cloned-tc-70813-label"
			allMachineSets     = OrFail[[]ManagedMachineResource](GetAllManagedMachineResources(oc.AsAdmin()))
			coreosBootimagesCM = NewConfigMap(oc.AsAdmin(), MachineConfigNamespace, "coreos-bootimages")
			currentVersion     = NewResource(oc.AsAdmin(), "ClusterVersion", "version").GetOrFail(`{.status.desired.version}`)
		)

		// The explicit MCO upgrade CI flow runs the MCOUpgrade:Pre tests before the
		// upgrade and runs this MCOUpgrade:Post test only after ClusterVersion reports
		// completion. Its valid skip conditions (platform, feature gates, worker scaling)
		// are mirrored above, so a missing MachineSet is a failure, not a skip.
		machineManagerAPIGroup := tmpConfigMap.GetDataValueOrFail("managed-machine-api-group")
		sourceMachineSetArchitecture := architecture.FromString(tmpConfigMap.GetDataValueOrFail("source-machine-set-architecture"))
		var clonedMS ManagedMachineResource
		for _, ms := range allMachineSets {
			if ms.GetName() == clonedMSLabelName && ms.GetAPIGroup() == machineManagerAPIGroup {
				clonedMS = ms
				break
			}
		}
		o.Expect(clonedMS).NotTo(o.BeNil(),
			"the MCOUpgrade:Pre phase should have created the %s MachineSet %q before the upgrade and it should have survived it", machineManagerAPIGroup, clonedMSLabelName)
		defer clonedMS.Delete()

		o.Expect(tmpConfigMap).To(Exist(), "The configmap with the pre-upgrade information was not found")

		exutil.By("Check that the MCO boot images ConfigMap was updated")
		o.Eventually(coreosBootimagesCM.Get, "5m", "20s").WithArguments(`{.data.MCOReleaseImageVersion}`).Should(o.Equal(currentVersion),
			"The MCO boot images configmap doesn't have the right version after the upgrade")
		logger.Infof("OK!\n")

		exutil.By("Check that the right machinesets were updated with the right bootimage and user-data secret")

		for _, ms := range allMachineSets {
			if ms.GetAPIGroup() != machineManagerAPIGroup {
				continue
			}
			logger.Infof("Checking machineset %s", ms.GetName())
			if ms.GetName() == clonedMS.GetName() {
				currentCoreOsBootImage := getCoreOsBootImageFromConfigMapOrFail(exutil.CheckPlatform(oc), getCurrentRegionOrFail(oc), sourceMachineSetArchitecture, coreosBootimagesCM)
				logger.Infof("Current coreOsBootImage: %s", currentCoreOsBootImage)
				logger.Infof("Machineset %s should be updated", ms.GetName())

				o.Eventually(ms.GetCoreOsBootImage, "5m", "20s").Should(o.ContainSubstring(currentCoreOsBootImage),
					"%s was NOT updated to use the right boot image", ms.GetName())
				o.Eventually(ms.GetUserDataSecret, "1m", "20s").ShouldNot(o.Equal("worker-user-data-managed"),
					"%s should NOT be using the worker-user-data-managed secret after updating the image", ms.GetName())
			} else {
				// We check that the machineset has the same boot image that we stored before the upgrade started
				logger.Infof("Machineset %s should NOT be updated", ms.GetName())
				oldCoreOsBootImaget, err := tmpConfigMap.GetDataValue(ms.GetName())
				if err != nil {
					logger.Warnf("Not checking boot image for machineset %s. No data found in the temporary configmap %s/%s for key %s", ms.GetName(), tmpConfigMap.GetNamespace(), tmpConfigMap.GetName(), ms.GetName())
					continue // We don't want to fail the test case. The new could have been added by any other test case and we don't want to collide with other test cases
				}
				logger.Infof("Old coreOsBootImage: %s", oldCoreOsBootImaget)

				o.Expect(ms.GetCoreOsBootImage()).To(o.Equal(oldCoreOsBootImaget),
					"%s was updated, but it should not be updated", ms.GetName())
			}
			logger.Infof("OK!\n")
		}

		exutil.By("Check that the updated machineset can be scaled without problems")
		initialNodeCount := len(wMcp.GetNodesOrFail())
		defer SafeCleanup(func() {
			o.Expect(clonedMS.ScaleTo(0)).To(o.Succeed(),
				"Error scaling down MachineSet %s", clonedMS.GetName())
			o.Expect(wMcp.WaitForPoolToBeSettled(initialNodeCount)).To(o.Succeed(),
				"MCP counts did not settle after scale-down.\n%s", wMcp.PrettyString())
		})
		o.Expect(clonedMS.ScaleTo(1)).To(o.Succeed(),
			"Error scaling up MachineSet %s", clonedMS.GetName())
		logger.Infof("Waiting %s machineset for being ready", clonedMS)
		o.Eventually(clonedMS.GetIsReady, "20m", "2m").Should(o.BeTrue(), "MachineSet %s is not ready", clonedMS.GetName())
		o.Expect(wMcp.WaitForPoolToBeSettled(initialNodeCount+1)).To(o.Succeed(),
			"MCP counts did not settle after scale-up.\n%s", wMcp.PrettyString())
		// When the node is created it is still executing rpm-ostree commands before joining
		// If we delete the node (scale to 0) before MCO has fully finished its job, it can degrade the MCP
		// Hence, we wait for ndoes to be updated before reverting to the initial state
		o.Eventually(clonedMS.AllNodesUpdated, "10m", "30s").Should(o.BeTrue(), "Machineset's nodes were never updated")
		logger.Infof("OK!\n")
	})

	g.It("[PolarionID:76216][OTP][Feature:ClusterUpgrade][Late][MCOUpgrade:Post] Scale up nodes after upgrade", func() {
		SkipTestIfWorkersCannotBeScaled(oc.AsAdmin())
		var (
			machineSet       = OrFail[ManagedMachineResource](GetValidManagedMachineResource(oc.AsAdmin()))
			clonedMSName     = "cloned-tc-76216-scaleup"
			initialNodeCount = len(wMcp.GetNodesOrFail())
		)

		exutil.By("Clone the first machineset")
		clonedMS, err := machineSet.Duplicate(clonedMSName)
		o.Expect(err).NotTo(o.HaveOccurred(), "Error duplicating %s", machineSet)
		defer clonedMS.Delete()
		logger.Infof("Successfully created %s machineset", clonedMS.GetName())
		logger.Infof("OK!\n")

		exutil.By("Check that the updated machineset can be scaled without problems")
		defer SafeCleanup(func() {
			o.Expect(clonedMS.ScaleTo(0)).To(o.Succeed(),
				"Error scaling down MachineSet %s", clonedMS.GetName())
			o.Expect(wMcp.WaitForPoolToBeSettled(initialNodeCount)).To(o.Succeed(),
				"MCP counts did not settle after scale-down.\n%s", wMcp.PrettyString())
		})
		o.Expect(clonedMS.ScaleTo(1)).To(o.Succeed(),
			"Error scaling up MachineSet %s", clonedMS.GetName())
		logger.Infof("Waiting %s machineset for being ready", clonedMS)
		o.Eventually(clonedMS.GetIsReady, "20m", "2m").Should(o.BeTrue(), "MachineSet %s is not ready", clonedMS.GetName())
		o.Expect(wMcp.WaitForPoolToBeSettled(initialNodeCount+1)).To(o.Succeed(),
			"MCP counts did not settle after scale-up.\n%s", wMcp.PrettyString())
		// When the node is created it is still executing rpm-ostree commands before joining
		// If we delete the node (scale to 0) before MCO has fully finished its job, it can degrade the MCP
		// Hence, we wait for ndoes to be updated before reverting to the initial state
		o.Eventually(clonedMS.AllNodesUpdated, "10m", "30s").Should(o.BeTrue(), "Machineset's nodes were never updated")
		logger.Infof("OK!\n")
	})

})
