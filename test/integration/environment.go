package integration

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/openshift-eng/kit/daemon/client"
)

//go:embed kit/resources/*/*.yaml
var resources embed.FS

// Environment variables that configure the cluster. The KIT_CI_* ones are
// set by the runner and take precedence over the MCO_IT_* ones.
const (
	envVarRelease    = "MCO_IT_RELEASE_IMAGE"
	envVarPullSecret = "MCO_IT_PULL_SECRET"
	envVarFeatureSet = "MCO_IT_FEATURE_SET"

	envVarKitCiPullSecret = "KIT_CI_PULL_SECRET"
	envVarKitCiRelease    = "KIT_CI_RELEASE_IMAGE"
	envVarKitCiFeatureSet = "KIT_CI_FEATURE_SET"

	// envVarClusterProfile is where CI mounts the cluster profile, which
	// includes the pull secret.
	envVarClusterProfile = "CLUSTER_PROFILE_DIR"
	ciProfileSecretPath  = "/run/secrets/ci.openshift.io/cluster-profile/pull-secret"
)

// defaultCluster returns the cluster spec used before overrides run.
// The release image has no default and must be provided.
func defaultCluster() Cluster {
	return Cluster{
		Provider:   "kwok",
		Image:      fromEnv(envVarKitCiRelease, fromEnv(envVarRelease, "")),
		FeatureSet: fromEnv(envVarKitCiFeatureSet, fromEnv(envVarFeatureSet, "")),
		Workers:    1,
		// The pull secret is optional, so it may end up empty.
		PullSecret: fromEnv(envVarKitCiPullSecret, fromEnv(envVarPullSecret, ciPullSecret())),
		Timeout:    20 * time.Minute,
	}
}

// Cluster describes the cluster an environment is built on.
type Cluster struct {
	Provider    string
	Image       string
	KubeVersion string
	FeatureSet  string
	Workers     int
	PullSecret  string
	Timeout     time.Duration
}

// Override customizes the Cluster spec. It only runs in the process that
// builds the cluster; processes that join an existing one ignore it.
type Override func(*Cluster)

// Environment is a kit cluster, with the scenario's resources applied, that
// tests run against.
type Environment struct {
	Cluster    string
	Kubeconfig string

	readyAt time.Time
}

// Clients returns Kubernetes clients for the environment's cluster.
func (e *Environment) Clients() (kubernetes.Interface, dynamic.Interface, error) {
	config, err := clientcmd.BuildConfigFromFlags("", e.Kubeconfig)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the kubeconfig %s: %w", e.Kubeconfig, err)
	}
	kube, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, nil, err
	}
	dynamic, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, nil, err
	}
	return kube, dynamic, nil
}

// EnsureEnvironment joins the named environment, building it if this process
// is the first to ask. The name identifies the environment across the tests
// of a group; scenario is a folder under kit/resources ("" means "default").
func EnsureEnvironment(name, scenario string, overrides ...Override) (*Environment, error) {
	if scenario == "" {
		scenario = "default"
	}
	found, err := fs.Glob(resources, "kit/resources/"+scenario+"/*.yaml")
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("the scenario %q is no folder of resources under kit/resources/%s", scenario, scenario)
	}
	return ensure(name, scenario, overrides)
}

// EnsureBareEnvironment is like EnsureEnvironment but with no resources
// applied to the cluster.
func EnsureBareEnvironment(name string, overrides ...Override) (*Environment, error) {
	return ensure(name, "", overrides)
}

// ensure joins the named environment or builds it under a file lock so that
// concurrent processes build it only once. An empty scenario means a bare cluster.
func ensure(name, scenario string, overrides []Override) (*Environment, error) {
	if name == "" {
		return nil, fmt.Errorf("an environment needs a name: the name is what the group's tests join by")
	}
	artifactDir := os.Getenv("KIT_CI_ARTIFACT_DIR")
	if artifactDir == "" {
		return nil, fmt.Errorf("no KIT_CI_ARTIFACT_DIR: the runner must provide the execution's artifact directory")
	}
	stateDir := filepath.Join(artifactDir, "state", sanitizeName(name))
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return nil, fmt.Errorf("creating integration state dir %s: %w", stateDir, err)
	}
	readyPath := filepath.Join(stateDir, "ready")

	if env, built, ok := readMarker(readyPath); ok && env.healthy() {
		if err := sameScenario(name, built, scenario); err != nil {
			return nil, err
		}
		return env, nil
	}

	lockFile, err := os.OpenFile(filepath.Join(stateDir, "setup.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("opening integration setup lock: %w", err)
	}
	defer lockFile.Close()
	if err := unix.Flock(int(lockFile.Fd()), unix.LOCK_EX); err != nil {
		return nil, fmt.Errorf("acquiring integration setup lock: %w", err)
	}
	defer func() { _ = unix.Flock(int(lockFile.Fd()), unix.LOCK_UN) }()

	// Another process may have finished building while we waited.
	if env, built, ok := readMarker(readyPath); ok && env.healthy() {
		if err := sameScenario(name, built, scenario); err != nil {
			return nil, err
		}
		return env, nil
	}

	env, err := build(stateDir, scenario, overrides)
	if err != nil {
		return nil, err
	}
	if err := writeMarker(readyPath, env, scenario); err != nil {
		return nil, fmt.Errorf("publishing integration ready marker: %w", err)
	}
	return env, nil
}

// build creates the cluster, applying the scenario's resources if any.
func build(stateDir, scenario string, overrides []Override) (*Environment, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Minute)
	defer cancel()

	daemon, err := connect(ctx)
	if err != nil {
		return nil, err
	}

	name := clusterName(stateDir)
	// The name is deterministic: remove any leftover from a failed build.
	_ = daemon.Destroy(ctx, name)

	spec := defaultCluster()
	for _, override := range overrides {
		override(&spec)
	}
	// The pull secret may be empty (e.g. OKD), but if set it must be readable.
	if spec.Image == "" {
		return nil, fmt.Errorf("no release image: set %s or %s to one", envVarKitCiRelease, envVarRelease)
	}
	if spec.PullSecret != "" {
		if _, err := os.Stat(spec.PullSecret); err != nil {
			return nil, fmt.Errorf("the pull secret %s is not readable, set %s or %s: %w", spec.PullSecret, envVarKitCiPullSecret, envVarPullSecret, err)
		}
	}

	opts := []client.CreateOption{
		client.WithName(name),
		client.WithProvider(spec.Provider),
		client.WithImage(spec.Image),
		client.WithKubeVersion(spec.KubeVersion),
		client.WithFeatureSet(spec.FeatureSet),
		client.WithWorkers(spec.Workers),
		client.WithPullSecret(spec.PullSecret),
		client.WithTimeout(spec.Timeout),
	}
	if scenario != "" {
		opts = append(opts, client.WithResources(client.FromFS(resources, "kit/resources/"+scenario+"/*.yaml")))
	}
	if labels := clusterLabels(); len(labels) > 0 {
		opts = append(opts, client.WithLabels(labels))
	}

	cluster, err := daemon.Create(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("creating the kit cluster: %w", err)
	}

	env := &Environment{
		Cluster:    name,
		Kubeconfig: cluster.Kubeconfig,
		readyAt:    time.Now(),
	}
	if !env.healthy() {
		return nil, fmt.Errorf("the cluster %s does not answer through %s", name, env.Kubeconfig)
	}
	return env, nil
}

// clusterLabels parses KIT_CI_CLUSTER_LABELS ("k=v,k=v"). The runner uses
// them to find and clean up the clusters of a run.
func clusterLabels() map[string]string {
	var labels map[string]string
	for _, pair := range strings.Split(os.Getenv("KIT_CI_CLUSTER_LABELS"), ",") {
		key, value, ok := strings.Cut(pair, "=")
		if !ok || key == "" || value == "" {
			continue
		}
		if labels == nil {
			labels = make(map[string]string)
		}
		labels[key] = value
	}
	return labels
}

// connect reaches the kit daemon, using a running one if available and
// otherwise starting it from $KIT_BINARY or the PATH.
func connect(ctx context.Context) (*client.Client, error) {
	var opts []client.Option
	if bin := os.Getenv("KIT_BINARY"); bin != "" {
		opts = append(opts, client.WithBinary(bin))
	} else if bin, err := exec.LookPath("kit"); err == nil {
		opts = append(opts, client.WithBinary(bin))
	}
	daemon, err := client.Connect(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("reaching the kit daemon: %w (start one, or set KIT_BINARY so a test can)", err)
	}
	return daemon, nil
}

// healthy reports whether the cluster answers through its kubeconfig.
func (e *Environment) healthy() bool {
	if e.Kubeconfig == "" {
		return false
	}
	if _, err := os.Stat(e.Kubeconfig); err != nil {
		return false
	}
	kube, _, err := e.Clients()
	if err != nil {
		return false
	}
	nodes, err := kube.CoreV1().Nodes().List(context.Background(), metav1.ListOptions{})
	return err == nil && len(nodes.Items) > 0
}

// marker is the on-disk format of the ready marker.
type marker struct {
	Cluster    string    `json:"cluster"`
	Scenario   string    `json:"scenario"`
	Kubeconfig string    `json:"kubeconfig"`
	ReadyAt    time.Time `json:"readyAt"`
}

func readMarker(path string) (*Environment, string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", false
	}
	var m marker
	if err := json.Unmarshal(data, &m); err != nil || m.Cluster == "" || m.Kubeconfig == "" {
		return nil, "", false
	}
	return &Environment{Cluster: m.Cluster, Kubeconfig: m.Kubeconfig, readyAt: m.ReadyAt}, m.Scenario, true
}

func writeMarker(path string, env *Environment, scenario string) error {
	data, err := json.Marshal(marker{Cluster: env.Cluster, Scenario: scenario, Kubeconfig: env.Kubeconfig, ReadyAt: env.readyAt})
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	// Rename so other processes never see a partial marker.
	return os.Rename(tmp, path)
}

// sameScenario fails if an environment name is reused with a different scenario.
func sameScenario(name, built, asked string) error {
	if built == asked {
		return nil
	}
	say := func(scenario string) string {
		if scenario == "" {
			return "no resources"
		}
		return scenario
	}
	return fmt.Errorf("the environment %q is already built from %s, not %s: a name is one environment — pick another",
		name, say(built), say(asked))
}

// clusterName is deterministic per state dir, so reusing the dir reuses the cluster.
func clusterName(stateDir string) string {
	abs, err := filepath.Abs(stateDir)
	if err != nil {
		abs = stateDir
	}
	digest := sha256.Sum256([]byte(abs))
	return "mco-it-" + hex.EncodeToString(digest[:])[:8]
}

// ciPullSecret looks for the pull secret in the usual CI locations and
// returns "" if none is found.
func ciPullSecret() string {
	paths := make([]string, 0, 2)
	if dir := os.Getenv(envVarClusterProfile); dir != "" {
		paths = append(paths, filepath.Join(dir, "pull-secret"))
	}
	paths = append(paths, ciProfileSecretPath)
	for _, path := range paths {
		if file, err := os.Stat(path); err == nil && !file.IsDir() {
			return path
		}
	}
	return ""
}

// sanitizeName maps an environment name to a directory name.
func sanitizeName(name string) string {
	mapped := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		default:
			return '-'
		}
	}, name)
	return strings.Trim(mapped, "-")
}

func fromEnv(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
