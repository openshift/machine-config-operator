package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/clarketm/json"
	"github.com/coreos/go-semver/semver"
	ign3types "github.com/coreos/ignition/v2/config/v3_6/types"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
)

const (
	// SecurePort is the tls secured port to serve ignition configs
	SecurePort = 22623
	// InsecurePort is the port to serve ignition configs w/o tls
	InsecurePort = 22624
)

type poolRequest struct {
	machineConfigPool string
	version           *semver.Version
}

// APIServer provides the HTTP(s) endpoint
// for providing the machine configs.
type APIServer struct {
	handler   http.Handler
	port      int
	insecure  bool
	cert      string
	key       string
	tlsConfig *tls.Config
}

// NewAPIServer initializes a new API server
// that runs the Machine Config Server as a
// handler.
// A nil failureHandler leaves the firstboot failure reporting endpoint
// unregistered; callers pass nil for the insecure server so that reports are
// only accepted over TLS.
func NewAPIServer(a *APIHandler, failureHandler *NodeFailureHandler, p int, is bool, c, k string, t *tls.Config) *APIServer {
	mux := http.NewServeMux()
	mux.Handle("/config/", a)
	mux.Handle("/healthz", &healthHandler{})
	if failureHandler != nil {
		mux.Handle("/v1/node-failure", failureHandler)
	}
	mux.Handle("/", &defaultHandler{})

	return &APIServer{
		handler:   mux,
		port:      p,
		insecure:  is,
		cert:      c,
		key:       k,
		tlsConfig: t,
	}
}

// Serve launches the API Server.
func (a *APIServer) Serve() {
	mcs := getHTTPServerCfg(fmt.Sprintf(":%v", a.port), a.handler, a.tlsConfig)

	klog.Infof("Launching server on %s", mcs.Addr)
	if a.insecure {
		// Serve a non TLS server.
		if err := mcs.ListenAndServe(); err != http.ErrServerClosed {
			klog.Exitf("Machine Config Server exited with error: %v", err)
		}
	} else {
		certWatcher, err := certwatcher.New(a.cert, a.key)
		if err != nil {
			klog.Exitf("failed to load serving cert: %v", err)
		}

		mcs.TLSConfig.GetCertificate = certWatcher.GetCertificate

		go func() {
			if err := certWatcher.Start(context.Background()); err != nil {
				klog.Fatalf("Certificate watcher failed to start: %v", err)
			}
		}()

		if err := mcs.ListenAndServeTLS("", ""); err != http.ErrServerClosed {
			klog.Exitf("Machine Config Server exited with error: %v", err)
		}
	}
}

// APIHandler is the HTTP Handler for the
// Machine Config Server.
type APIHandler struct {
	server Server
}

// NewServerAPIHandler initializes a new API handler
// for the Machine Config Server.
func NewServerAPIHandler(s Server) *APIHandler {
	return &APIHandler{
		server: s,
	}
}

// ServeHTTP handles the requests for the machine config server
// API handler.
func (sh *APIHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	if r.URL.Path == "" {
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	poolName := path.Base(r.URL.Path)
	useragent := r.Header.Get("User-Agent")
	acceptHeader := r.Header.Get("Accept")
	klog.Infof("Pool %q requested by address:%q User-Agent:%q Accept-Header: %q", poolName, r.RemoteAddr, useragent, acceptHeader)

	reqConfigVer, err := detectSpecVersionFromAcceptHeader(acceptHeader)
	if err != nil {
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusBadRequest)
		klog.Error(err.Error())
		return
	}

	cr := poolRequest{
		machineConfigPool: poolName,
		version:           reqConfigVer,
	}

	conf, err := sh.server.GetConfig(cr)
	if err != nil {
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusInternalServerError)
		klog.Errorf("couldn't get config for req: %+v, error: %v", cr, err)
		return
	}
	if conf == nil {
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusNotFound)
		return
	}

	serveConf, err := ctrlcommon.ConvertRawExtIgnitionToVersion(conf, *reqConfigVer)
	if err != nil {
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusInternalServerError)
		klog.Errorf("couldn't convert config for req: %v, error: %v", cr, err)
		return
	}

	data, err := json.Marshal(&serveConf)
	if err != nil {
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusInternalServerError)
		klog.Errorf("failed to marshal %v config: %v", cr, err)
		return
	}

	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}

	_, err = w.Write(data)
	if err != nil {
		klog.Errorf("failed to write %v response: %v", cr, err)
	}
}

type healthHandler struct{}

// maxReportBodyBytes bounds the request body. The report is a few short fields
// and the error is cut to 1 KiB anyway, so this is ample headroom.
const maxReportBodyBytes = 8 << 10

// NodeFailureHandler handles POST requests to /v1/node-failure
type NodeFailureHandler struct {
	reporter FailureReporter
}

// writeFailureReportError replies with a JSON error body.
func writeFailureReportError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// NewNodeFailureHandler creates a handler for node failure reports
func NewNodeFailureHandler(reporter FailureReporter) *NodeFailureHandler {
	return &NodeFailureHandler{
		reporter: reporter,
	}
}

// ServeHTTP processes firstboot failure reports from nodes
func (h *NodeFailureHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Only accept POST
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	// The endpoint is unauthenticated, so bound what a caller can make us read.
	r.Body = http.MaxBytesReader(w, r.Body, maxReportBodyBytes)

	// Read and decode JSON body
	var report ctrlcommon.FirstbootFailureReport
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&report); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			klog.Errorf("Rejected oversized failure report (limit %d bytes)", maxBytesErr.Limit)
			writeFailureReportError(w, http.StatusRequestEntityTooLarge, "Request body too large")
			return
		}
		klog.Errorf("Failed to decode failure report: %v", err)
		writeFailureReportError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	// Bound and flatten before any of this reaches a log line, the pool lookup
	// or the event message.
	sanitizeReport(&report)

	// Validate required fields
	if report.Pool == "" || report.NodeID == "" || report.Stage == "" {
		klog.Errorf("Missing required fields in failure report: pool=%s node=%s stage=%s",
			report.Pool, report.NodeID, report.Stage)
		writeFailureReportError(w, http.StatusBadRequest, "Missing required fields: pool, nodeID, and stage are required")
		return
	}

	klog.Infof("Received failure report: pool=%s node=%s stage=%s",
		report.Pool, report.NodeID, report.Stage)

	// Report the failure (best-effort, errors are logged but don't fail the request)
	// In bootstrap mode, reporter may be nil
	if h.reporter != nil {
		ctx := r.Context()
		if err := h.reporter.ReportFailure(ctx, &report); err != nil {
			// Log error but still return 202 - we don't want the node to retry-loop
			klog.Errorf("Failed to process failure report (still returning 202): %v", err)
		}
	}

	// Always return 202 Accepted (best-effort delivery)
	// Never return 5xx - the node must not retry-loop on reporter errors
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]string{
		"status": "accepted",
	})
}

type acceptHeaderValue struct {
	MIMEType    string
	MIMESubtype string
	SemVer      *semver.Version
	QValue      *float32
}

// Parse an accept header, ignoring any extensions that aren't
// either version or relative quality factor q.
func parseAcceptHeader(input string) ([]acceptHeaderValue, error) {
	var header []acceptHeaderValue

	values := strings.Split(input, ",")
	for _, value := range values {
		// remove spaces
		value = strings.TrimSpace(value)
		parts := strings.Split(value, ";")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}

		if !strings.Contains(parts[0], "/") {
			// This is not a MIME type, ignore bad data
			continue
		}
		// mtype[0] is the main MIME type, mtype[1] is the sub MIME type
		mtype := strings.SplitN(parts[0], "/", 2)

		// check value extensions for version and q parameters, ignore other extensions
		var v *semver.Version
		var q *float32
		for _, ext := range parts[1:] {
			if strings.Contains(ext, "=") {
				keyval := strings.SplitN(ext, "=", 2)
				if keyval[0] == "version" && v == nil {
					var err error
					v, err = semver.NewVersion(keyval[1])
					if err != nil {
						// This is not a valid version
						continue
					}
				} else if keyval[0] == "q" && q == nil {
					q64, err := strconv.ParseFloat(keyval[1], 32)
					if err != nil {
						// This is not a valid relative quality factor
						continue
					}
					qval := float32(q64)
					q = &qval
				}
			}
		}

		// Default q to 1
		if q == nil {
			q1 := float32(1.0)
			q = &q1
		}

		header = append(header, acceptHeaderValue{
			mtype[0],
			mtype[1],
			v,
			q,
		})
	}

	if len(header) == 0 {
		return nil, fmt.Errorf("no valid accept header detected")
	}

	// Sort headers by descending q factor value.
	// This is the order of precedence any application
	// that receives this header should operate with.
	sort.SliceStable(header, func(i, j int) bool { return *header[i].QValue > *header[j].QValue })

	return header, nil
}

// detectSpecVersionFromAcceptHeaderUseragent returns a supported Ignition config spec version for a given Accept header.
// For non-Ignition Accept headers, and Ignition Accept headers without a version,
// it defaults to the latest supported config spec version.
func detectSpecVersionFromAcceptHeader(acceptHeader string) (*semver.Version, error) {
	// serve the latest supported spec if we receive a request without a versioned
	// Ignition accept header. This happens if the user pings the endpoint directly
	// (e.g. with curl). Ignition clients always send a versioned accept header, so
	// they are not affected by this default.
	// For Ignition v0.x, the accept header looks like:
	// "application/vnd.coreos.ignition+json; version=2.4.0, application/vnd.coreos.ignition+json; version=1; q=0.5, */*; q=0.1".
	// For v2.x, it looks like:
	// "application/vnd.coreos.ignition+json;version=3.2.0, */*;q=0.1".

	v22Version := semver.New("2.2.0")
	headers, err := parseAcceptHeader(acceptHeader)
	if err != nil {
		// no valid accept headers detected at all, serve the latest supported spec
		return &ign3types.MaxVersion, nil
	}

	for _, header := range headers {
		if header.MIMESubtype != "vnd.coreos.ignition+json" || header.SemVer == nil {
			continue
		}

		reqVersion := header.SemVer
		// If the version is > 2.2, but it's still a v2 -> Assume 2.2 handling
		if reqVersion.Compare(*v22Version) >= 0 && reqVersion.Major == v22Version.Major {
			reqVersion = v22Version
		}

		version, err := ctrlcommon.IgnitionConverterSingleton().GetSupportedMinorVersion(*reqVersion)
		if err != nil {
			// Check if the error is because the client is asking for a minor version we still don't support
			// We can assume it's safe to return our latest minor if the requested version is of the same
			// major but higher minor version.
			newerMinorRequested := ign3types.MaxVersion.Major == reqVersion.Major && ign3types.MaxVersion.Minor < reqVersion.Minor
			if errors.Is(err, ctrlcommon.ErrIgnitionConverterUnknownVersion) && newerMinorRequested {
				// The requested version is not in our supported list, but it's safe to return the latest supported
				// version if the major version matches
				return &ign3types.MaxVersion, nil

			}
			return nil, fmt.Errorf("unsupported Ignition version in Accept header: %s", acceptHeader)
		}
		return &version, nil
	}

	// default to serving the latest supported spec for all non-Ignition headers
	// as well as Ignition headers without a version specified.
	return &ign3types.MaxVersion, nil
}

// ServeHTTP handles /healthz requests.
func (h *healthHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Length", "0")
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}

	w.WriteHeader(http.StatusMethodNotAllowed)
	return
}

// defaultHandler is the HTTP Handler for backstopping invalid requests.
type defaultHandler struct{}

// ServeHTTP handles invalid requests.
func (h *defaultHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Length", "0")
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	w.WriteHeader(http.StatusMethodNotAllowed)
	return
}

// getHTTPServerCfg returns the basic HTTP Server
func getHTTPServerCfg(addr string, handler http.Handler, tlsConfig *tls.Config) *http.Server {
	return &http.Server{
		Addr:    addr,
		Handler: handler,
		// CVE-2016-2183: disable http/2, which by definition, requires insecure ciphers
		// Per https://golang.org/src/net/http/doc.go this is the runtime method of disabling HTTP/2
		TLSNextProto: make(map[string]func(*http.Server, *tls.Conn, http.Handler)),
		// We don't want to allow 1.1 as that's old.  This was flagged in a security audit.
		TLSConfig: tlsConfig,
	}

}
