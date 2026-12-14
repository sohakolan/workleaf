package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	spaceSuffix    = "-workleaf-space"
	legacySpaceDir = "workleaf-space"
)

// spacePath is next to the project, not inside it, so tools scanning the project never see the
// workspaces. clonefile needs the same volume, which a sibling folder almost always is.
func spacePath(root string) string {
	return root + spaceSuffix
}

func initProject(dir string) error {
	f, err := os.OpenFile(filepath.Join(dir, configFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err // includes "file exists"
	}
	_, err = f.WriteString(confTemplate)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// findRoot returns the nearest directory holding workleaf.conf, like git finds .git.
// Inside a workspace, the project recorded in its marker wins over the cloned configs.
func findRoot(dir string) (string, error) {
	found := ""
	for {
		if isWorkspace(dir) {
			var err error
			found, err = workspaceRoot(dir)
			if err != nil {
				return "", err
			}
			break
		}
		if found == "" {
			if hasConfig(dir) {
				found = dir
			} else if project, ok := strings.CutSuffix(dir, spaceSuffix); ok && hasConfig(project) {
				found = project
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if found == "" {
		return "", errors.New("not a workleaf project (or any parent): run `wl init` at the project root")
	}
	if _, err := os.Lstat(filepath.Join(found, legacySpaceDir)); err == nil {
		return "", fmt.Errorf("workspaces now live in %s: move %s there first (see README)", spacePath(found), filepath.Join(found, legacySpaceDir))
	}
	return found, nil
}

func hasConfig(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, configFile))
	return err == nil
}

// currentWorkspace returns the workspace containing cwd, if any.
func currentWorkspace(root, cwd string) (string, bool) {
	space := spacePath(root)
	for dir := cwd; strings.HasPrefix(dir, space+string(filepath.Separator)); dir = filepath.Dir(dir) {
		if isWorkspace(dir) {
			return dir, true
		}
	}
	return "", false
}

func create(root, name string) (err error) {
	if err := validName(name); err != nil {
		return err
	}
	cfg, err := loadConfig(root)
	if err != nil {
		return err
	}
	space := spacePath(root)
	ws := filepath.Join(space, name)
	if _, err := os.Lstat(ws); err == nil {
		return fmt.Errorf("%s already exists", ws)
	}
	for dir := filepath.Dir(ws); dir != space; dir = filepath.Dir(dir) {
		if isWorkspace(dir) {
			return fmt.Errorf("%q would be inside workspace %q", name, rel(space, dir))
		}
	}
	if err := os.MkdirAll(filepath.Dir(ws), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(ws, 0o755); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(ws)
			removeEmptyParents(space, ws)
		}
	}()
	if err := unix.Setxattr(ws, markerAttr, []byte(root), 0); err != nil {
		return err
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, e := range entries {
		src, dst := filepath.Join(root, e.Name()), filepath.Join(ws, e.Name())
		// Clones whole directory trees in one call; never falls back to a real copy.
		if err := unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW); err != nil {
			return fmt.Errorf("clone %s: %w (workspaces need an APFS volume)", e.Name(), err)
		}
	}

	return runHooks(cfg.hooks["create"], root, ws, name, os.Stdout)
}

func remove(root, name string) error {
	if err := validName(name); err != nil {
		return err
	}
	space := spacePath(root)
	ws := filepath.Join(space, name)
	if !isWorkspace(ws) {
		return fmt.Errorf("no workspace named %q", name)
	}
	cfg, err := loadConfig(root)
	if err != nil {
		return err
	}
	if err := runHooks(cfg.hooks["remove"], root, ws, name, os.Stdout); err != nil {
		return fmt.Errorf("%w (workspace kept)", err)
	}
	if err := os.RemoveAll(ws); err != nil {
		return err
	}
	removeEmptyParents(space, ws)
	return nil
}

// workspacePath follows only real directories and stops at the first workspace marker, like list.
func workspacePath(root, name string) (string, error) {
	if err := validName(name); err != nil {
		return "", err
	}
	space := spacePath(root)
	target := filepath.Join(space, name)
	path := space
	for part := range strings.SplitSeq(name, "/") {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if err != nil || !info.IsDir() {
			break
		}
		if isWorkspace(path) {
			if path == target {
				return path, nil
			}
			break
		}
	}
	return "", fmt.Errorf("no workspace named %q", name)
}

func list(root string) ([]string, error) {
	space := spacePath(root)
	var names []string
	err := filepath.WalkDir(space, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && path == space {
			return nil
		}
		if err != nil || !d.IsDir() || path == space {
			return err
		}
		if isWorkspace(path) {
			names = append(names, rel(space, path))
			return filepath.SkipDir
		}
		return nil
	})
	return names, err
}

// validName keeps names inside the workspaces folder: relative, no "." or ".." segments.
func validName(name string) error {
	if name == "" || filepath.IsAbs(name) || filepath.Clean(name) != name {
		return fmt.Errorf("invalid workspace name %q", name)
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("invalid workspace name %q", name)
		}
	}
	return nil
}

func rel(base, path string) string {
	r, _ := filepath.Rel(base, path)
	return r
}

// removeEmptyParents deletes the now-empty intermediate folders of a name like feature/test.
func removeEmptyParents(space, ws string) {
	for dir := filepath.Dir(ws); dir != space; dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil { // fails when not empty
			return
		}
	}
}
