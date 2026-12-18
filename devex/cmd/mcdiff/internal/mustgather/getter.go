package mustgather

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	mcfgv1 "github.com/openshift/api/machineconfiguration/v1"
	"github.com/openshift/machine-config-operator/devex/cmd/mcdiff/internal/cluster"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"
)

// ClusterGetter loads MachineConfigPools and MachineConfigs from must-gather manifests.
type ClusterGetter struct {
	mg *MustGather
}

var _ cluster.Getter = (*ClusterGetter)(nil)

func (g *ClusterGetter) GetMachineConfigPool(ctx context.Context, name string) (*mcfgv1.MachineConfigPool, error) {
	_ = ctx
	if g == nil || g.mg == nil {
		return nil, fmt.Errorf("must-gather getter is not configured")
	}
	data, p, err := g.mg.findClusterObject("machineconfiguration.openshift.io", "machineconfigpools", name)
	if err != nil {
		if !errors.Is(err, errObjectNotFound) {
			return nil, fmt.Errorf("failed to get MachineConfigPool %q: %w", name, err)
		}
		return nil, fmt.Errorf("failed to get MachineConfigPool %q: %w: %w", name, cluster.ErrPoolNotFound, err)
	}
	var pool mcfgv1.MachineConfigPool
	if err := decodeBytes(data, &pool); err != nil {
		return nil, fmt.Errorf("failed to decode MachineConfigPool %q from %s: %w", name, p, err)
	}
	if pool.Name == "" {
		pool.Name = name
	}
	klog.V(4).Info("loaded MachineConfigPool from must-gather")
	return &pool, nil
}

func (g *ClusterGetter) GetMachineConfig(ctx context.Context, name string) (*mcfgv1.MachineConfig, error) {
	_ = ctx
	if g == nil || g.mg == nil {
		return nil, fmt.Errorf("must-gather getter is not configured")
	}
	data, p, err := g.mg.findClusterObject("machineconfiguration.openshift.io", "machineconfigs", name)
	if err != nil {
		if !errors.Is(err, errObjectNotFound) {
			return nil, fmt.Errorf("failed to get MachineConfig %q from must-gather: %w", name, err)
		}
		return nil, fmt.Errorf("failed to get MachineConfig %q from must-gather: %w: %w: %w",
			name, cluster.ErrRenderedNotFound, apierrors.NewNotFound(mcfgv1.Resource("machineconfigs"), name), err)
	}
	var mc mcfgv1.MachineConfig
	if err := decodeBytes(data, &mc); err != nil {
		return nil, fmt.Errorf("failed to decode MachineConfig %q from %s: %w", name, p, err)
	}
	if mc.Name == "" {
		mc.Name = name
	}
	klog.V(4).Info("loaded MachineConfig from must-gather")
	return &mc, nil
}

func (g *ClusterGetter) ListMachineConfigPools(ctx context.Context) ([]*mcfgv1.MachineConfigPool, error) {
	_ = ctx
	if g == nil || g.mg == nil {
		return nil, fmt.Errorf("must-gather getter is not configured")
	}
	files, err := g.mg.listClusterObjects("machineconfiguration.openshift.io", "machineconfigpools")
	if err != nil {
		return nil, fmt.Errorf("failed to list MachineConfigPools from must-gather: %w", err)
	}
	out := make([]*mcfgv1.MachineConfigPool, 0, len(files))
	for _, f := range files {
		var pool mcfgv1.MachineConfigPool
		if err := decodeBytes(f.data, &pool); err != nil {
			return nil, fmt.Errorf("failed to decode MachineConfigPool %s: %w", f.name, err)
		}
		if pool.Name == "" {
			pool.Name = f.name
		}
		out = append(out, &pool)
	}
	return out, nil
}

type clusterFile struct {
	name string
	data []byte
}

func (m *MustGather) findClusterObject(group, resource, name string) ([]byte, string, error) {
	if err := validateObjectName(name); err != nil {
		return nil, "", err
	}
	dirs, err := m.scopedDirs()
	if err != nil {
		return nil, "", err
	}
	var tried []string
	for _, scoped := range dirs {
		base := filepath.Join(scoped, group, resource)
		for _, ext := range []string{".yaml", ".yml", ".json"} {
			candidate := filepath.Join(base, name+ext)
			tried = append(tried, candidate)
			data, _, ok, err := m.readRegular(candidate)
			if err != nil {
				return nil, "", err
			}
			if ok {
				return data, candidate, nil
			}
		}
	}
	return nil, "", fmt.Errorf("%w (looked in %v)", errObjectNotFound, tried)
}

func (m *MustGather) listClusterObjects(group, resource string) ([]clusterFile, error) {
	dirs, err := m.scopedDirs()
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	var files []clusterFile
	for _, scoped := range dirs {
		dir := filepath.Join(scoped, group, resource)
		entries, err := m.readDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := filepath.Ext(e.Name())
			if ext != ".yaml" && ext != ".yml" && ext != ".json" {
				continue
			}
			name := strings.TrimSuffix(e.Name(), ext)
			if _, ok := seen[name]; ok {
				continue
			}
			candidate := filepath.Join(dir, e.Name())
			data, _, ok, err := m.readRegular(candidate)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			seen[name] = struct{}{}
			files = append(files, clusterFile{name: name, data: data})
		}
	}
	return files, nil
}

func decodeBytes(data []byte, into any) error {
	return yaml.Unmarshal(data, into)
}
