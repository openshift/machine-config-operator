package node

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/klog/v2"
)

const (
	mcdContainer = "machine-config-daemon"
	// hostRoot is where the MCD mounts the node's root filesystem. This is the
	// same host tree oc debug node exposes at /host.
	hostRoot       = "/rootfs"
	defaultTimeout = 45 * time.Second
	mcdDaemonLabel = "k8s-app"
	mcdDaemonValue = "machine-config-daemon"
)

// Reader reads a file from a live node's host filesystem.
type Reader interface {
	ReadFile(ctx context.Context, nodeName, path string) (content []byte, mode *int, err error)
}

type commandExecutor interface {
	Exec(ctx context.Context, namespace, pod, container string, command []string) (stdout, stderr []byte, err error)
}

type kubeReader struct {
	kube    kubernetes.Interface
	execer  commandExecutor
	timeout time.Duration

	mu        sync.Mutex
	podByNode map[string]*corev1.Pod
}

// NewKubeReader returns a Reader that execs into the machine-config-daemon pod
// on the named node and reads from the host rootfs mount.
func NewKubeReader(kube kubernetes.Interface, config *rest.Config) Reader {
	return &kubeReader{
		kube:    kube,
		execer:  newSPDYExecutor(kube, config),
		timeout: defaultTimeout,
	}
}

func (r *kubeReader) ReadFile(ctx context.Context, nodeName, filePath string) ([]byte, *int, error) {
	if r == nil || r.kube == nil {
		return nil, nil, fmt.Errorf("node reader is not configured")
	}
	if nodeName == "" {
		return nil, nil, fmt.Errorf("node name must not be empty")
	}
	hostPath, err := hostFilePath(filePath)
	if err != nil {
		return nil, nil, err
	}

	if _, ok := ctx.Deadline(); !ok && r.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.timeout)
		defer cancel()
	}

	return r.readHostFile(ctx, nodeName, filePath, hostPath, true)
}

func (r *kubeReader) readHostFile(ctx context.Context, nodeName, filePath, hostPath string, allowRetry bool) ([]byte, *int, error) {
	pod, err := r.podForNode(ctx, nodeName)
	if err != nil {
		return nil, nil, err
	}

	klog.V(2).Info("reading host file via machine-config-daemon")

	mode, err := r.statHostFile(ctx, pod.Name, nodeName, filePath, hostPath)
	if err != nil {
		if allowRetry && podExecUnavailable(err) {
			r.dropPod(nodeName)
			return r.readHostFile(ctx, nodeName, filePath, hostPath, false)
		}
		return nil, nil, err
	}

	stdout, stderr, err := r.execer.Exec(ctx, ctrlcommon.MCONamespace, pod.Name, mcdContainer, []string{"cat", hostPath})
	if err != nil {
		classified := classifyExecError(nodeName, filePath, stderr, err)
		if allowRetry && podExecUnavailable(classified) {
			r.dropPod(nodeName)
			return r.readHostFile(ctx, nodeName, filePath, hostPath, false)
		}
		return nil, mode, classified
	}
	if looksMissing(remoteReason(stderr)) {
		return nil, nil, wrapFileNotFound(nodeName, filePath)
	}
	if looksDenied(remoteReason(stderr)) {
		return nil, mode, wrapPermissionDenied(nodeName, filePath, nil)
	}
	if stdout == nil {
		stdout = []byte{}
	}
	return stdout, mode, nil
}

func (r *kubeReader) dropPod(nodeName string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.podByNode, nodeName)
}

// podExecUnavailable reports whether an exec failure means the cached
// machine-config-daemon pod can no longer be used. Missing files and
// permission errors are not pod failures.
func podExecUnavailable(err error) bool {
	if err == nil || errors.Is(err, ErrFileNotFound) || errors.Is(err, ErrPermissionDenied) {
		return false
	}
	if apierrors.IsNotFound(err) {
		return true
	}
	msg := strings.ToLower(string(remoteReason([]byte(err.Error()))))
	if strings.Contains(msg, "no such file") {
		return false
	}
	return strings.Contains(msg, "not found") && (strings.Contains(msg, "pod") || strings.Contains(msg, "container"))
}

func (r *kubeReader) statHostFile(ctx context.Context, podName, nodeName, filePath, hostPath string) (*int, error) {
	stdout, stderr, err := r.execer.Exec(ctx, ctrlcommon.MCONamespace, podName, mcdContainer, []string{"stat", "-c", "%a", hostPath})
	if err != nil {
		return nil, classifyExecError(nodeName, filePath, stderr, err)
	}
	if looksMissing(remoteReason(stderr)) || looksMissing(stdout) {
		return nil, wrapFileNotFound(nodeName, filePath)
	}
	if looksDenied(remoteReason(stderr)) {
		return nil, wrapPermissionDenied(nodeName, filePath, nil)
	}
	mode, parseErr := parseOctalMode(strings.TrimSpace(string(stdout)))
	if parseErr != nil {
		klog.V(4).Info("could not parse file mode from stat output")
		return nil, nil
	}
	return &mode, nil
}

func (r *kubeReader) podForNode(ctx context.Context, nodeName string) (*corev1.Pod, error) {
	r.mu.Lock()
	if pod := r.podByNode[nodeName]; pod != nil {
		r.mu.Unlock()
		return pod, nil
	}
	r.mu.Unlock()

	if _, err := r.kube.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, wrapNodeNotFound(nodeName, err)
		}
		return nil, fmt.Errorf("failed to get node %q: %w", nodeName, err)
	}

	pod, err := r.lookupMCDPod(ctx, nodeName)
	if err != nil {
		return nil, err
	}
	if pod.Status.Phase != corev1.PodRunning {
		return nil, wrapMCDUnavailable(nodeName, fmt.Errorf("pod %q is not running (phase %s)", pod.Name, pod.Status.Phase))
	}

	r.mu.Lock()
	if r.podByNode == nil {
		r.podByNode = map[string]*corev1.Pod{}
	}
	r.podByNode[nodeName] = pod
	r.mu.Unlock()
	return pod, nil
}

func (r *kubeReader) lookupMCDPod(ctx context.Context, nodeName string) (*corev1.Pod, error) {
	list, err := r.kube.CoreV1().Pods(ctrlcommon.MCONamespace).List(ctx, metav1.ListOptions{
		LabelSelector: labels.SelectorFromSet(labels.Set{mcdDaemonLabel: mcdDaemonValue}).String(),
		FieldSelector: fields.SelectorFromSet(fields.Set{"spec.nodeName": nodeName}).String(),
	})
	if err != nil {
		return nil, wrapMCDUnavailable(nodeName, err)
	}
	running := make([]corev1.Pod, 0, len(list.Items))
	for _, p := range list.Items {
		if p.DeletionTimestamp != nil {
			continue
		}
		running = append(running, p)
	}
	if len(running) == 0 {
		return nil, wrapMCDUnavailable(nodeName, fmt.Errorf("no machine-config-daemon pod on node %s", nodeName))
	}
	if len(running) > 1 {
		return nil, wrapMCDUnavailable(nodeName, fmt.Errorf("found %d machine-config-daemon pods on node %s", len(running), nodeName))
	}
	return &running[0], nil
}

func hostFilePath(filePath string) (string, error) {
	if filePath == "" {
		return "", fmt.Errorf("path must not be empty")
	}
	if !strings.HasPrefix(filePath, "/") {
		return "", fmt.Errorf("path %q must be an absolute Unix path", filePath)
	}
	if strings.Contains(filePath, "\x00") {
		return "", fmt.Errorf("path %q is invalid", filePath)
	}
	cleaned := path.Clean(filePath)
	if cleaned == "/" {
		return "", fmt.Errorf("path %q is not a file", filePath)
	}
	return path.Join(hostRoot, cleaned), nil
}

func parseOctalMode(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("empty mode")
	}
	var mode int
	n, err := fmt.Sscanf(s, "%o", &mode)
	if err != nil || n != 1 {
		return 0, fmt.Errorf("invalid mode %q", s)
	}
	return mode, nil
}

// quotedPath matches a single- or double-quoted span. stat and cat include the
// host path in quotes, so a file name must not be treated as the failure reason.
var quotedPath = regexp.MustCompile(`'(?:\\.|[^'])*'|"(?:\\.|[^"])*"`)

func remoteReason(stderr []byte) []byte {
	return quotedPath.ReplaceAll(stderr, nil)
}

func classifyExecError(nodeName, filePath string, stderr []byte, err error) error {
	reason := remoteReason(stderr)
	errText := []byte{}
	if err != nil {
		errText = remoteReason([]byte(err.Error()))
	}
	if looksDenied(reason) || looksDenied(errText) {
		return wrapPermissionDenied(nodeName, filePath, err)
	}
	if looksMissing(reason) || looksMissing(errText) {
		return wrapFileNotFound(nodeName, filePath)
	}
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(string(errText), "deadline exceeded") {
		return fmt.Errorf("timed out reading %q from node %q: %w", filePath, nodeName, err)
	}
	return fmt.Errorf("failed to read %q from node %q: %w", filePath, nodeName, err)
}

func looksMissing(b []byte) bool {
	return strings.Contains(strings.ToLower(string(b)), "no such file")
}

func looksDenied(b []byte) bool {
	return strings.Contains(strings.ToLower(string(b)), "permission denied")
}

type spdyExecutor struct {
	kube   kubernetes.Interface
	config *rest.Config
}

func newSPDYExecutor(kube kubernetes.Interface, config *rest.Config) commandExecutor {
	return &spdyExecutor{kube: kube, config: config}
}

func (s *spdyExecutor) Exec(ctx context.Context, namespace, pod, container string, command []string) ([]byte, []byte, error) {
	if s.config == nil {
		return nil, nil, fmt.Errorf("rest config is nil")
	}
	req := s.kube.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(pod).
		Namespace(namespace).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: container,
			Command:   command,
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec)

	executor, err := remotecommand.NewSPDYExecutor(s.config, "POST", req.URL())
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create exec executor: %w", err)
	}

	var stdout, stderr strings.Builder
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdout: &stdout,
		Stderr: &stderr,
	})
	return []byte(stdout.String()), []byte(stderr.String()), err
}
