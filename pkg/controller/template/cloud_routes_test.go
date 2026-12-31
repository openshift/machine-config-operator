package template

import (
	"strings"
	"testing"

	"github.com/coreos/go-systemd/v22/unit"
	ign3types "github.com/coreos/ignition/v2/config/v3_6/types"
	"github.com/stretchr/testify/require"

	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
)

// The Azure load balancer hairpin workaround is driven by five units: a path
// unit and a timer that both trigger the reconciliation service, plus a
// one-shot timer/service pair that switches the periodic trigger off once the
// boot window has passed. See OCPBUGS-61487.
const (
	azureRoutesService        = "openshift-azure-routes.service"
	azureRoutesPath           = "openshift-azure-routes.path"
	azureRoutesTimer          = "openshift-azure-routes.timer"
	azureRoutesTimerStopUnit  = "openshift-azure-routes-timer-stop.service"
	azureRoutesTimerStopTimer = "openshift-azure-routes-timer-stop.timer"

	azureRoutesScriptPath = "/opt/libexec/openshift-azure-routes.sh"
	azureRoutesUnitPrefix = "openshift-azure-routes"

	gcpRoutesService = "openshift-gcp-routes.service"
)

// renderedPlatform holds everything a platform's templates render, indexed by
// MachineConfig role and then by unit name or file path.
type renderedPlatform struct {
	units map[string]map[string]ign3types.Unit
	files map[string]map[string]ign3types.File
}

// renderPlatform renders every template for the named test_data
// ControllerConfig. The name must be a key of the configs map.
func renderPlatform(t *testing.T, platform string) renderedPlatform {
	t.Helper()

	path, ok := configs[platform]
	require.True(t, ok, "no test_data ControllerConfig registered for %s", platform)

	controllerConfig, err := controllerConfigFromFile(path)
	require.NoError(t, err, "reading the %s ControllerConfig", platform)

	cfgs, err := generateTemplateMachineConfigs(&RenderConfig{
		ControllerConfigSpec: &controllerConfig.Spec,
		PullSecret:           `{"dummy":"dummy"}`,
		TLSMinVersion:        "dummy",
	}, templateDir)
	require.NoError(t, err, "rendering the %s templates", platform)

	rendered := renderedPlatform{
		units: map[string]map[string]ign3types.Unit{},
		files: map[string]map[string]ign3types.File{},
	}
	for _, cfg := range cfgs {
		role := cfg.Labels[mcfgv1.MachineConfigRoleLabelKey]
		require.NotEmpty(t, role, "MachineConfig %s carries no role label", cfg.Name)

		ign, err := ctrlcommon.ParseAndConvertConfig(cfg.Spec.Config.Raw)
		require.NoError(t, err, "parsing the Ignition config of %s", cfg.Name)

		if rendered.units[role] == nil {
			rendered.units[role] = map[string]ign3types.Unit{}
			rendered.files[role] = map[string]ign3types.File{}
		}
		for _, u := range ign.Systemd.Units {
			rendered.units[role][u.Name] = u
		}
		for _, f := range ign.Storage.Files {
			rendered.files[role][f.Path] = f
		}
	}
	return rendered
}

// requireUnit returns the named unit rendered for the given role.
func (r renderedPlatform) requireUnit(t *testing.T, role, name string) ign3types.Unit {
	t.Helper()
	u, ok := r.units[role][name]
	require.True(t, ok, "%s is not rendered for the %s role", name, role)
	return u
}

// requireFileContents returns the decoded contents of the named file rendered
// for the given role.
func (r renderedPlatform) requireFileContents(t *testing.T, role, path string) string {
	t.Helper()
	f, ok := r.files[role][path]
	require.True(t, ok, "%s is not rendered for the %s role", path, role)
	contents, err := ctrlcommon.DecodeIgnitionFileContents(f.Contents.Source, f.Contents.Compression)
	require.NoError(t, err, "decoding %s", path)
	return string(contents)
}

// unitValues returns every value the unit sets for the given section and
// directive, in the order they appear.
func unitValues(t *testing.T, u ign3types.Unit, section, directive string) []string {
	t.Helper()
	require.NotNil(t, u.Contents, "unit %s has no contents", u.Name)

	opts, err := unit.DeserializeOptions(strings.NewReader(*u.Contents))
	require.NoError(t, err, "parsing unit %s", u.Name)

	var values []string
	for _, opt := range opts {
		if opt.Section == section && opt.Name == directive {
			values = append(values, opt.Value)
		}
	}
	return values
}

// unitValue returns the only value the unit sets for the given section and
// directive, failing when it is missing or set more than once.
func unitValue(t *testing.T, u ign3types.Unit, section, directive string) string {
	t.Helper()
	values := unitValues(t, u, section, directive)
	require.Len(t, values, 1, "unit %s must set [%s] %s exactly once, got %v", u.Name, section, directive, values)
	return values[0]
}

// TestAzureRoutesUnitsRendered pins the set of units that make up the Azure VIP
// route workaround, which roles they land on, and whether systemd starts them
// on its own. Only the triggers may be enabled: enabling a triggered service
// would run it unconditionally at boot, and disabling a trigger would stop
// reconciliation from ever happening.
func TestAzureRoutesUnitsRendered(t *testing.T) {
	rendered := renderPlatform(t, "azure")

	want := map[string]bool{
		azureRoutesPath:           true,
		azureRoutesTimer:          true,
		azureRoutesTimerStopTimer: true,
		azureRoutesService:        false,
		azureRoutesTimerStopUnit:  false,
	}

	got := map[string]bool{}
	for name, u := range rendered.units[masterRole] {
		if !strings.HasPrefix(name, azureRoutesUnitPrefix) {
			continue
		}
		require.NotNil(t, u.Enabled, "unit %s does not set enabled", name)
		got[name] = *u.Enabled
	}
	require.Equal(t, want, got, "Azure VIP route units rendered for the master role")

	for role, units := range rendered.units {
		if role == masterRole {
			continue
		}
		for name := range units {
			require.False(t, strings.HasPrefix(name, azureRoutesUnitPrefix),
				"Azure VIP route unit %s must not render for the %s role", name, role)
		}
	}
}

// TestAzureRoutesTimerReconcilesPeriodically covers the fallback trigger. The
// path unit drops file change events that land during a systemd daemon-reload,
// which leaves the azure-vips nftables table empty with no way to recover, so
// the timer has to re-run reconciliation both after boot and after every
// previous run.
func TestAzureRoutesTimerReconcilesPeriodically(t *testing.T) {
	timer := renderPlatform(t, "azure").requireUnit(t, masterRole, azureRoutesTimer)

	require.Equal(t, "30", unitValue(t, timer, "Timer", "OnBootSec"))
	require.Equal(t, "30", unitValue(t, timer, "Timer", "OnUnitActiveSec"),
		"without a repeating trigger the timer fires once and the fallback is lost")
	require.Equal(t, "timers.target", unitValue(t, timer, "Install", "WantedBy"))
}

// TestAzureRoutesTimerStopsAfterBootWindow covers the one-shot pair that ends
// the periodic reconciliation 15 minutes after boot, so that the service stops
// clogging the journal once the path unit alone is sufficient.
func TestAzureRoutesTimerStopsAfterBootWindow(t *testing.T) {
	rendered := renderPlatform(t, "azure")

	stopTimer := rendered.requireUnit(t, masterRole, azureRoutesTimerStopTimer)
	require.Equal(t, "15min", unitValue(t, stopTimer, "Timer", "OnBootSec"))
	require.Empty(t, unitValues(t, stopTimer, "Timer", "OnUnitActiveSec"),
		"the stopper must run once per boot, not repeatedly")
	require.Equal(t, "timers.target", unitValue(t, stopTimer, "Install", "WantedBy"))

	stopService := rendered.requireUnit(t, masterRole, azureRoutesTimerStopUnit)
	require.Equal(t, "oneshot", unitValue(t, stopService, "Service", "Type"))

	// The stopper names the periodic timer as a plain string. Renaming the
	// timer without updating this would leave a stopper that stops nothing and
	// reconciliation would keep running for the life of the node.
	require.Equal(t, "/bin/systemctl stop "+azureRoutesTimer,
		unitValue(t, stopService, "Service", "ExecStart"),
		"the stopper must target the timer that is actually rendered")
}

// TestAzureRoutesServiceSerializesInvocations covers the locking added along
// with the timer: the path unit and the timer can fire at the same moment, and
// two concurrent runs would race each other over the same nftables table and
// OVN logical router policies.
func TestAzureRoutesServiceSerializesInvocations(t *testing.T) {
	rendered := renderPlatform(t, "azure")
	service := rendered.requireUnit(t, masterRole, azureRoutesService)

	require.Equal(t,
		"/usr/bin/flock --exclusive --nonblock /run/azure-routes.lock /bin/bash "+azureRoutesScriptPath+" start",
		unitValue(t, service, "Service", "ExecStart"),
		"the reconciliation script must stay wrapped in a non-blocking exclusive lock")
	require.Equal(t, "openshift-azure-routes", unitValue(t, service, "Service", "SyslogIdentifier"))

	// The script the unit executes has to actually be delivered to the node.
	f, ok := rendered.files[masterRole][azureRoutesScriptPath]
	require.True(t, ok, "%s is not rendered for the master role", azureRoutesScriptPath)
	require.NotNil(t, f.Mode, "%s does not set a mode", azureRoutesScriptPath)
	require.Equal(t, 0o755, *f.Mode, "%s must be executable", azureRoutesScriptPath)
}

// TestAzureRoutesPathWatchesScriptRunDir covers the immediate-response trigger
// and pins it to the directory the script actually reads. The timer only masks
// a mismatch here for the first 15 minutes after boot.
func TestAzureRoutesPathWatchesScriptRunDir(t *testing.T) {
	rendered := renderPlatform(t, "azure")
	pathUnit := rendered.requireUnit(t, masterRole, azureRoutesPath)

	watched := unitValue(t, pathUnit, "Path", "PathChanged")
	require.Equal(t, "/run/cloud-routes/", watched)
	require.Equal(t, "true", unitValue(t, pathUnit, "Path", "MakeDirectory"),
		"the watched directory must be created so that the unit can start before apiserver-watcher writes to it")

	script := rendered.requireFileContents(t, masterRole, azureRoutesScriptPath)
	require.Contains(t, script, `RUN_DIR="`+strings.TrimSuffix(watched, "/")+`"`,
		"the script must read the VIP state from the directory the path unit watches")
}

// TestGCPRoutesServiceSyslogIdentifier keeps the GCP route service logging
// under its own identifier instead of under bash, so that journalctl -u can
// filter it.
func TestGCPRoutesServiceSyslogIdentifier(t *testing.T) {
	service := renderPlatform(t, "gcp").requireUnit(t, masterRole, gcpRoutesService)

	require.Equal(t, "openshift-gcp-routes", unitValue(t, service, "Service", "SyslogIdentifier"))
}
