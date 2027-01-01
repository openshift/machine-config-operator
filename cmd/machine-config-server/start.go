package main

import (
	"flag"

	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	"github.com/openshift/machine-config-operator/pkg/server"
	"github.com/openshift/machine-config-operator/pkg/version"
	"github.com/spf13/cobra"

	"k8s.io/client-go/tools/record"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

var (
	startCmd = &cobra.Command{
		Use:   "start",
		Short: "Starts Machine Config Server",
		Long:  "",
		Run:   runStartCmd,
	}

	startOpts struct {
		kubeconfig   string
		apiserverURL string
		mcsURL       string
	}
)

func init() {
	rootCmd.AddCommand(startCmd)
	startCmd.PersistentFlags().StringVar(&startOpts.kubeconfig, "kubeconfig", "", "Kubeconfig file to access a remote cluster (testing only)")
	startCmd.PersistentFlags().StringVar(&startOpts.apiserverURL, "apiserver-url", "", "URL for apiserver; Used to generate kubeconfig")
	startCmd.PersistentFlags().StringVar(&startOpts.mcsURL, "mcs-url", "", "URL this server is reached at; served to nodes so they can report firstboot failures. Reporting is disabled when empty")

}

func runStartCmd(_ *cobra.Command, _ []string) {
	flag.Set("logtostderr", "true")
	flag.Parse()

	// Initialize controller-runtime logger before any controller-runtime components are used
	log.SetLogger(klog.NewKlogr())

	// To help debugging, immediately log version
	klog.Infof("Version: %+v (%s)", version.Raw, version.Hash)

	if startOpts.apiserverURL == "" {
		klog.Exitf("--apiserver-url cannot be empty")
	}

	// Create EventBroadcaster for failure reporting
	// EventBroadcaster must be shut down on exit to avoid leaking goroutines
	eventBroadcaster := record.NewBroadcaster()
	defer eventBroadcaster.Shutdown()

	cs, err := server.NewClusterServer(startOpts.kubeconfig, startOpts.apiserverURL, startOpts.mcsURL, rootOpts.tlsminversion, eventBroadcaster)
	if err != nil {
		ctrlcommon.WriteTerminationError(err)
	}

	klog.Infof("Launching server with tls min version: %v & cipher suites %v", rootOpts.tlsminversion, rootOpts.tlsciphersuites)
	tlsConfig := ctrlcommon.GetGoTLSConfig(rootOpts.tlsminversion, rootOpts.tlsciphersuites, rootOpts.tlscurvepreferences)

	// Without --mcs-url nothing tells nodes where to report, so registering the
	// endpoint would expose a POST surface that serves no one.
	var failureHandler *server.NodeFailureHandler
	if startOpts.mcsURL != "" {
		failureHandler = server.NewNodeFailureHandler(cs.GetFailureReporter())
	}

	apiHandler := server.NewServerAPIHandler(cs)
	// Failure reports are only accepted on the secure server; the insecure
	// server does not register the endpoint.
	secureServer := server.NewAPIServer(apiHandler, failureHandler, rootOpts.sport, false, rootOpts.cert, rootOpts.key, tlsConfig)
	insecureServer := server.NewAPIServer(apiHandler, nil, rootOpts.isport, true, "", "", tlsConfig)

	stopCh := make(chan struct{})
	go secureServer.Serve()
	go insecureServer.Serve()
	<-stopCh
	panic("not possible")
}
