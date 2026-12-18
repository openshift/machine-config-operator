package mustgather

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"k8s.io/klog/v2"
)

// errInvalidObjectName is returned when an archive lookup name is not a single
// path component. Names are joined onto the must-gather root, so separators
// and ".." would escape that root.
var errInvalidObjectName = errors.New("invalid object name")

// errObjectNotFound is returned when every candidate manifest is absent.
// Filesystem and path-escape errors are returned separately so callers do not
// report a missing object when the archive could not be read.
var errObjectNotFound = errors.New("object not found in must-gather")

var scopedDirNames = []string{"cluster-scoped-resources", "cluster-scopes"}

// MustGather is an unpacked oc adm must-gather tree.
type MustGather struct {
	// Path is the path the user passed to --must-gather.
	Path string
	// Root is the directory that contains cluster-scoped-resources (possibly a nested image dir).
	Root string
}

// Open verifies dir looks like a must-gather tree and returns an archive handle.
func Open(dir string) (*MustGather, error) {
	if dir == "" {
		return nil, fmt.Errorf("must-gather path must not be empty")
	}
	st, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("failed to open must-gather %q: %w", dir, err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("%q is not a directory; extract the must-gather archive first", dir)
	}

	root, err := resolveRoot(dir)
	if err != nil {
		return nil, err
	}
	klog.V(2).Info("using must-gather archive")
	return &MustGather{Path: dir, Root: root}, nil
}

// Getter returns a cluster.Getter backed by YAML/JSON manifests in the archive.
func (m *MustGather) Getter() *ClusterGetter {
	return &ClusterGetter{mg: m}
}

// NodeReader returns a node.Reader backed by host-file snapshots and on-disk MCD configs.
func (m *MustGather) NodeReader() *NodeReader {
	return &NodeReader{mg: m}
}

func resolveRoot(dir string) (string, error) {
	ok, err := isGatherRoot(dir)
	if err != nil {
		return "", fmt.Errorf("failed to inspect must-gather %q: %w", dir, err)
	}
	if ok {
		return dir, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("failed to read must-gather %q: %w", dir, err)
	}
	var found []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		candidate := filepath.Join(dir, e.Name())
		ok, err := isGatherRoot(candidate)
		if err != nil {
			return "", fmt.Errorf("failed to inspect must-gather %q: %w", candidate, err)
		}
		if ok {
			found = append(found, candidate)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return "", fmt.Errorf("%q does not look like a must-gather (missing cluster-scoped-resources)", dir)
	default:
		// Several plugin images can land in one dest-dir; prefer one that has MCO CRs.
		for _, c := range found {
			ok, err := hasMCOResources(c)
			if err != nil {
				return "", fmt.Errorf("failed to inspect must-gather %q: %w", c, err)
			}
			if ok {
				return c, nil
			}
		}
		return found[0], nil
	}
}

func isGatherRoot(dir string) (bool, error) {
	for _, name := range scopedDirNames {
		ok, err := dirExists(dir, filepath.Join(dir, name))
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

func hasMCOResources(root string) (bool, error) {
	for _, scoped := range scopedDirNames {
		ok, err := dirExists(root, filepath.Join(root, scoped, "machineconfiguration.openshift.io"))
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

func (m *MustGather) scopedDirs() ([]string, error) {
	var dirs []string
	for _, name := range scopedDirNames {
		p := filepath.Join(m.Root, name)
		ok, err := dirExists(m.Root, p)
		if err != nil {
			return nil, err
		}
		if ok {
			dirs = append(dirs, p)
		}
	}
	return dirs, nil
}

// dirExists reports whether path is a directory inside root.
// Symlinks are accepted only when the target stays inside root.
// A missing path is false, nil. Other inspection errors are returned.
func dirExists(root, path string) (bool, error) {
	st, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return false, err
		}
		if err := withinRoot(root, resolved); err != nil {
			return false, err
		}
		st, err = os.Stat(resolved)
		if err != nil {
			return false, err
		}
	}
	return st.IsDir(), nil
}

func validateObjectName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("%w %q", errInvalidObjectName, name)
	}
	return nil
}

func withinRoot(root, candidate string) error {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	candAbs, err := filepath.Abs(candidate)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(filepath.Clean(rootAbs), filepath.Clean(candAbs))
	if err != nil {
		return err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("path %q escapes must-gather root", candidate)
	}
	return nil
}

// readRegular reads candidate when it is a regular file inside the archive.
// The open is confined to the archive root, so a symlink in any path component
// cannot escape it. Content and metadata come from the same file handle.
// A missing path or a non-regular file is false, nil.
func (m *MustGather) readRegular(candidate string) ([]byte, fs.FileInfo, bool, error) {
	if m == nil {
		return nil, nil, false, fmt.Errorf("must-gather archive is not configured")
	}
	rel, err := relWithinRoot(m.Root, candidate)
	if err != nil {
		return nil, nil, false, err
	}
	root, err := os.OpenRoot(m.Root)
	if err != nil {
		return nil, nil, false, err
	}
	defer root.Close()

	f, err := root.Open(rel)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, false, nil
		}
		if isPathEscape(err) {
			return nil, nil, false, fmt.Errorf("path %q escapes must-gather root: %w", candidate, err)
		}
		return nil, nil, false, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, false, nil
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, nil, false, err
	}
	if data == nil {
		data = []byte{}
	}
	return data, info, true, nil
}

func (m *MustGather) readDir(dir string) ([]os.DirEntry, error) {
	rel, err := relWithinRoot(m.Root, dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(m.Root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

func relWithinRoot(root, candidate string) (string, error) {
	if err := withinRoot(root, candidate); err != nil {
		return "", err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	candAbs, err := filepath.Abs(candidate)
	if err != nil {
		return "", err
	}
	return filepath.Rel(filepath.Clean(rootAbs), filepath.Clean(candAbs))
}

func isPathEscape(err error) bool {
	return err != nil && strings.Contains(err.Error(), "escapes from parent")
}
