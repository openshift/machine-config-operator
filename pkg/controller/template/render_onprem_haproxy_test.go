package template

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	ctrlcommon "github.com/openshift/machine-config-operator/pkg/controller/common"
)

const onPremHAProxyConfigTemplatePath = "/etc/kubernetes/static-pod-resources/haproxy/haproxy.cfg.tmpl"

// clientGoTLSHandshakeTimeout is the TLS handshake timeout of client-go's
// default transport (net/http.DefaultTransport). A client connection that
// haproxy cannot hand over to a reachable master within it fails with
// "net/http: TLS handshake timeout".
const clientGoTLSHandshakeTimeout = 10 * time.Second

// initialSYNRetransmissionTimeout is the initial TCP SYN retransmission
// timeout on Linux (RFC 6298). A connect timeout at or below it gives up on a
// reachable master as soon as a single SYN is lost.
const initialSYNRetransmissionTimeout = time.Second

// TestOnPremAPIHAProxyRedispatchesUnreachableMasters verifies that the API VIP
// load balancer moves a connection it cannot establish to one master over to
// another master before client-go gives up on the TLS handshake, even when the
// second master it tries is unreachable as well (OCPBUGS-72554).
func TestOnPremAPIHAProxyRedispatchesUnreachableMasters(t *testing.T) {
	for _, platform := range []string{"baremetal", "vsphere", "openstack", "nutanix"} {
		t.Run(platform, func(t *testing.T) {
			masters := parseHAProxyBackend(t, renderOnPremHAProxyConfigTemplate(t, platform), "masters")

			if masters.redispatchInterval != 1 {
				t.Errorf("backend masters must redispatch on every connection retry (option redispatch 1), got redispatch interval %d (0 means disabled)", masters.redispatchInterval)
			}
			if masters.retries != 3 {
				t.Errorf("backend masters must retain 3 connection retries, got %d", masters.retries)
			}
			if masters.connectTimeout != 2*time.Second {
				t.Errorf("backend masters must retain timeout connect 2s, got %s", masters.connectTimeout)
			}
			if masters.connectTimeout <= initialSYNRetransmissionTimeout {
				t.Errorf("backend masters timeout connect %s must allow one SYN retransmission (> %s)", masters.connectTimeout, initialSYNRetransmissionTimeout)
			}
			if 2*masters.connectTimeout >= clientGoTLSHandshakeTimeout {
				t.Errorf("two connection attempts to unreachable masters (2 x timeout connect %s) must end before client-go's TLS handshake timeout (%s)", masters.connectTimeout, clientGoTLSHandshakeTimeout)
			}
		})
	}
}

// TestOnPremAPIHAProxyPreservesConnectingSessions checks that the rendered masters
// health checks retain their tuning without forcibly closing connecting sessions.
func TestOnPremAPIHAProxyPreservesConnectingSessions(t *testing.T) {
	for _, platform := range []string{"baremetal", "vsphere", "openstack", "nutanix"} {
		t.Run(platform, func(t *testing.T) {
			masters := parseHAProxyBackend(t, renderOnPremHAProxyConfigTemplate(t, platform), "masters")
			if len(masters.servers) != 1 {
				t.Fatalf("backend masters must have one server template, got %d", len(masters.servers))
			}
			want := "server {{ .Host }} {{ .Address }}:{{ .Port }} weight 256 verify none check check-ssl inter 5s fall 3 rise 3 slowstart 60s tcp-ut 5s"
			if masters.servers[0] != want {
				t.Errorf("backend masters must retain its health-check settings without fastinter or on-marked-down shutdown-sessions:\ngot:  %s\nwant: %s", masters.servers[0], want)
			}
		})
	}
}

// TestOnPremAPIHAProxyDetectsDeadMasterConnections verifies that the API VIP
// load balancer detects a blackholed master on each connection: tcp-ut
// (TCP_USER_TIMEOUT) on the server lines and TCP keepalives to the masters close
// established sessions to it in about 5-12s. Clients such as the kubelet lease
// and watches then reconnect to a healthy master instead of hanging until
// client-go's HTTP/2 health check gives up (about 45s, longer than the default
// 40s node-monitor-grace-period) (OCPBUGS-156064).
//
// on-marked-down shutdown-sessions must not be set instead: on HAProxy 3.2 it
// also kills connections still being established when a master is marked
// DOWN, before option redispatch can move them
// (openshift/machine-config-operator#6716), and it cuts sessions to a master
// that drains gracefully while /readyz returns 503.
func TestOnPremAPIHAProxyDetectsDeadMasterConnections(t *testing.T) {
	for _, platform := range []string{"baremetal", "vsphere", "openstack", "nutanix"} {
		t.Run(platform, func(t *testing.T) {
			masters := parseHAProxyBackend(t, renderOnPremHAProxyConfigTemplate(t, platform), "masters")

			if len(masters.servers) == 0 {
				t.Fatal("backend masters has no server lines")
			}
			for _, server := range masters.servers {
				if !haproxyServerHasOption(server, "tcp-ut", "5s") {
					t.Errorf("backend masters server line must set tcp-ut 5s, got: %s", server)
				}
				if haproxyServerHasOption(server, "on-marked-down", "shutdown-sessions") {
					t.Errorf("backend masters server line must not set on-marked-down shutdown-sessions, got: %s", server)
				}
			}
			if !masters.srvTCPKeepAlive {
				t.Error("backend masters must send TCP keepalives to the masters (option srvtcpka)")
			}
			if masters.srvTCPKeepAliveIdle != 5*time.Second {
				t.Errorf("backend masters srvtcpka-idle must be 5s, got %s (0 means the kernel default)", masters.srvTCPKeepAliveIdle)
			}
			if masters.srvTCPKeepAliveInterval != 2*time.Second {
				t.Errorf("backend masters srvtcpka-intvl must be 2s, got %s (0 means the kernel default)", masters.srvTCPKeepAliveInterval)
			}
			if masters.srvTCPKeepAliveCount != 3 {
				t.Errorf("backend masters srvtcpka-cnt must be 3, got %d (0 means the kernel default)", masters.srvTCPKeepAliveCount)
			}
		})
	}
}

func renderOnPremHAProxyConfigTemplate(t *testing.T, platform string) string {
	t.Helper()

	controllerConfig, err := controllerConfigFromFile(configs[platform])
	if err != nil {
		t.Fatalf("failed to read controller config for %s: %v", platform, err)
	}
	cfgs, err := generateTemplateMachineConfigs(&RenderConfig{
		ControllerConfigSpec: &controllerConfig.Spec,
		PullSecret:           `{"dummy":"dummy"}`,
	}, templateDir)
	if err != nil {
		t.Fatalf("failed to generate machine configs for %s: %v", platform, err)
	}

	for _, cfg := range cfgs {
		ign, err := ctrlcommon.ParseAndConvertConfig(cfg.Spec.Config.Raw)
		if err != nil {
			t.Fatalf("failed to parse ignition config of %s: %v", cfg.Name, err)
		}
		for _, file := range ign.Storage.Files {
			if file.Path != onPremHAProxyConfigTemplatePath {
				continue
			}
			contents, err := ctrlcommon.DecodeIgnitionFileContents(file.Contents.Source, file.Contents.Compression)
			if err != nil {
				t.Fatalf("failed to decode %s from %s: %v", file.Path, cfg.Name, err)
			}
			return string(contents)
		}
	}
	t.Fatalf("no machine config rendered %s for %s", onPremHAProxyConfigTemplatePath, platform)
	return ""
}

// haproxyBackend records rendered server lines, explicit retry settings and
// server-side TCP keepalive settings, including directives inherited from the
// defaults section.
type haproxyBackend struct {
	servers []string
	retries int
	// connectTimeout is zero when no connect timeout applies (haproxy then
	// waits forever).
	connectTimeout time.Duration
	// redispatchInterval follows "option redispatch [<interval>]": 0 when
	// redispatch is disabled, -1 (the default interval) for the last retry only,
	// and N > 0 for every Nth retry.
	redispatchInterval int
	// srvTCPKeepAlive follows "[no] option srvtcpka".
	srvTCPKeepAlive bool
	// srvTCPKeepAliveIdle, srvTCPKeepAliveInterval and srvTCPKeepAliveCount
	// follow srvtcpka-idle, srvtcpka-intvl and srvtcpka-cnt. They are zero when
	// not set (the kernel's tcp_keepalive_* settings then apply).
	srvTCPKeepAliveIdle     time.Duration
	srvTCPKeepAliveInterval time.Duration
	srvTCPKeepAliveCount    int
}

var haproxySectionKeywords = map[string]bool{
	"global": true, "defaults": true, "frontend": true, "backend": true, "listen": true,
	"peers": true, "resolvers": true, "userlist": true, "mailers": true, "program": true,
	"http-errors": true, "ring": true, "cache": true,
}

// parseHAProxyBackend extracts rendered directives without supplying HAProxy's
// implicit retry default, so tests require the explicit retries directive.
func parseHAProxyBackend(t *testing.T, cfg, name string) haproxyBackend {
	t.Helper()

	var defaults haproxyBackend
	var backend haproxyBackend
	section, found := "", false

	scanner := bufio.NewScanner(strings.NewReader(cfg))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") || strings.HasPrefix(fields[0], "{{") {
			continue
		}
		if haproxySectionKeywords[fields[0]] {
			section = strings.Join(fields, " ")
			if section == "backend "+name {
				backend, found = defaults, true
			}
			continue
		}
		var target *haproxyBackend
		switch {
		case section == "defaults":
			target = &defaults
		case section == "backend "+name:
			target = &backend
		default:
			continue
		}
		if err := applyHAProxyDirective(target, fields); err != nil {
			t.Fatalf("section %q: %v", section, err)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("failed to read haproxy config: %v", err)
	}
	if !found {
		t.Fatalf("haproxy config has no backend %q:\n%s", name, cfg)
	}
	return backend
}

// applyHAProxyDirective records a rendered server, retry or server-side TCP
// keepalive directive on a backend.
func applyHAProxyDirective(b *haproxyBackend, fields []string) error {
	switch {
	case fields[0] == "server":
		b.servers = append(b.servers, strings.Join(fields, " "))
	case fields[0] == "retries" && len(fields) == 2:
		retries, err := strconv.Atoi(fields[1])
		if err != nil {
			return fmt.Errorf("invalid retries %q: %w", fields[1], err)
		}
		b.retries = retries
	case fields[0] == "timeout" && len(fields) == 3 && fields[1] == "connect":
		timeout, err := parseHAProxyTime(fields[2])
		if err != nil {
			return err
		}
		b.connectTimeout = timeout
	case fields[0] == "option" && len(fields) >= 2 && fields[1] == "redispatch":
		b.redispatchInterval = -1
		if len(fields) == 3 {
			interval, err := strconv.Atoi(fields[2])
			if err != nil {
				return fmt.Errorf("invalid redispatch interval %q: %w", fields[2], err)
			}
			b.redispatchInterval = interval
		}
	case fields[0] == "no" && len(fields) >= 3 && fields[1] == "option" && fields[2] == "redispatch":
		b.redispatchInterval = 0
	case fields[0] == "option" && len(fields) == 2 && fields[1] == "srvtcpka":
		b.srvTCPKeepAlive = true
	case fields[0] == "no" && len(fields) == 3 && fields[1] == "option" && fields[2] == "srvtcpka":
		b.srvTCPKeepAlive = false
	case fields[0] == "srvtcpka-idle" && len(fields) == 2:
		idle, err := parseHAProxySeconds(fields[1])
		if err != nil {
			return err
		}
		b.srvTCPKeepAliveIdle = idle
	case fields[0] == "srvtcpka-intvl" && len(fields) == 2:
		interval, err := parseHAProxySeconds(fields[1])
		if err != nil {
			return err
		}
		b.srvTCPKeepAliveInterval = interval
	case fields[0] == "srvtcpka-cnt" && len(fields) == 2:
		count, err := strconv.Atoi(fields[1])
		if err != nil {
			return fmt.Errorf("invalid srvtcpka-cnt %q: %w", fields[1], err)
		}
		b.srvTCPKeepAliveCount = count
	}
	return nil
}

// haproxyServerHasOption reports whether an haproxy server line sets keyword to
// value, as in "tcp-ut 5s".
func haproxyServerHasOption(server, keyword, value string) bool {
	fields := strings.Fields(server)
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] == keyword && fields[i+1] == value {
			return true
		}
	}
	return false
}

// parseHAProxyTime parses an haproxy time value, which is in milliseconds
// unless a unit is given.
func parseHAProxyTime(value string) (time.Duration, error) {
	units := []struct {
		suffix string
		unit   time.Duration
	}{
		{"us", time.Microsecond}, {"ms", time.Millisecond}, {"s", time.Second},
		{"m", time.Minute}, {"h", time.Hour}, {"d", 24 * time.Hour},
	}
	number, unit := value, time.Millisecond
	for _, u := range units {
		if strings.HasSuffix(value, u.suffix) {
			number, unit = strings.TrimSuffix(value, u.suffix), u.unit
			break
		}
	}
	n, err := strconv.Atoi(number)
	if err != nil {
		return 0, fmt.Errorf("invalid haproxy time %q: %w", value, err)
	}
	return time.Duration(n) * unit, nil
}

// parseHAProxySeconds parses an haproxy time value that is in seconds unless a
// unit is given, as for srvtcpka-idle and srvtcpka-intvl.
func parseHAProxySeconds(value string) (time.Duration, error) {
	if _, err := strconv.Atoi(value); err == nil {
		value += "s"
	}
	return parseHAProxyTime(value)
}
