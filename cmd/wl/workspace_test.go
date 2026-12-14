package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"golang.org/x/sys/unix"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func project(t *testing.T, conf string) string {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "a.txt"), "original")
	write(t, filepath.Join(root, "src", "b.txt"), "nested")
	write(t, filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/main\n")
	if conf != "" {
		write(t, filepath.Join(root, configFile), conf)
	}
	return root
}

func TestCreateIsolatesSource(t *testing.T) {
	root := project(t, "[create]\nrun = echo \"$WL_NAME\" > hook.txt\n")
	if err := create(root, "feature/test"); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(spacePath(root), "feature", "test")

	if got := read(t, filepath.Join(ws, "src", "b.txt")); got != "nested" {
		t.Fatalf("cloned file = %q", got)
	}
	write(t, filepath.Join(ws, "a.txt"), "changed")
	write(t, filepath.Join(ws, "src", "b.txt"), "changed")
	if read(t, filepath.Join(root, "a.txt")) != "original" || read(t, filepath.Join(root, "src", "b.txt")) != "nested" {
		t.Fatal("writing in the workspace changed the source")
	}
	if got := read(t, filepath.Join(ws, "hook.txt")); got != "feature/test\n" {
		t.Fatalf("hook output = %q", got)
	}
	for _, path := range []string{legacySpaceDir, filepath.Join(".git", "info")} {
		if _, err := os.Stat(filepath.Join(root, path)); err == nil {
			t.Fatalf("create wrote %s in the source project", path)
		}
	}

	if err := create(root, "other"); err != nil {
		t.Fatal(err)
	}

	names, err := list(root)
	if err != nil || !reflect.DeepEqual(names, []string{"feature/test", "other"}) {
		t.Fatalf("list = %v, %v", names, err)
	}
}

func TestCreateFailingHookLeavesNothing(t *testing.T) {
	root := project(t, "[create]\nrun = exit 3\n")
	if err := create(root, "feature/x"); err == nil {
		t.Fatal("expected error")
	}
	if _, err := os.Stat(filepath.Join(spacePath(root), "feature")); err == nil {
		t.Fatal("partial workspace left behind")
	}
}

func TestCreateRejects(t *testing.T) {
	root := project(t, "")
	if err := create(root, "a"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "/abs", "../out", "x/../../out", "x//y", "./x", "x/", "a", "a/inner"} {
		if err := create(root, name); err == nil {
			t.Errorf("create(%q) succeeded", name)
		}
	}
}

func TestRemove(t *testing.T) {
	root := project(t, "[remove]\nrun = touch \"$WL_SOURCE/removed-hook\"\n")
	if err := create(root, "feature/test"); err != nil {
		t.Fatal(err)
	}
	if err := remove(root, "feature"); err == nil {
		t.Fatal("removed an intermediate folder")
	}
	if err := remove(root, "feature/test"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "removed-hook")); err != nil {
		t.Fatal("remove hook did not run")
	}
	if _, err := os.Stat(filepath.Join(spacePath(root), "feature")); err == nil {
		t.Fatal("empty parent folder left behind")
	}
	if read(t, filepath.Join(root, "a.txt")) != "original" {
		t.Fatal("source changed")
	}
}

func TestRemoveFailingHookKeepsWorkspace(t *testing.T) {
	root := project(t, "[remove]\nrun = false\n")
	if err := create(root, "w"); err != nil {
		t.Fatal(err)
	}
	if err := remove(root, "w"); err == nil {
		t.Fatal("expected error")
	}
	if !isWorkspace(filepath.Join(spacePath(root), "w")) {
		t.Fatal("workspace deleted despite failing hook")
	}
}

func TestInitAndFindRoot(t *testing.T) {
	root := project(t, "")
	sub := filepath.Join(root, "src")
	if _, err := findRoot(sub); err == nil {
		t.Fatal("found a root before init")
	}
	if err := initProject(root); err != nil {
		t.Fatal(err)
	}
	if err := initProject(root); err == nil {
		t.Fatal("init overwrote an existing workleaf.conf")
	}
	if cfg, err := loadConfig(root); err != nil || len(cfg.hooks) != 0 || !reflect.DeepEqual(cfg.ignore, []string{".git"}) || cfg.ignoreGitignored {
		t.Fatalf("template config = %+v, %v", cfg, err)
	}
	if got, err := findRoot(sub); err != nil || got != root {
		t.Fatalf("findRoot(sub) = %q, %v", got, err)
	}

	// From inside a workspace, the cloned workleaf.conf is skipped: the main project wins.
	if err := create(root, "feature/test"); err != nil {
		t.Fatal(err)
	}
	inWs := filepath.Join(spacePath(root), "feature", "test", "src")
	if got, err := findRoot(inWs); err != nil || got != root {
		t.Fatalf("findRoot(in workspace) = %q, %v", got, err)
	}
	if err := run(inWs, []string{"create", "other"}); err != nil {
		t.Fatal(err)
	}
	if !isWorkspace(filepath.Join(spacePath(root), "other")) {
		t.Fatal("create from inside a workspace did not target the main project")
	}
	if got, err := findRoot(filepath.Join(spacePath(root), "feature")); err != nil || got != root {
		t.Fatalf("findRoot(workspaces folder) = %q, %v", got, err)
	}
}

func TestFindRootRejectsLegacyLayout(t *testing.T) {
	root := project(t, "")
	if err := initProject(root); err != nil {
		t.Fatal(err)
	}
	if err := create(root, "w"); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(spacePath(root), "w")
	if err := os.Mkdir(filepath.Join(root, legacySpaceDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := findRoot(root); err == nil {
		t.Fatal("accepted a project that still has workleaf-space inside")
	}
	if err := run(filepath.Join(ws, "src"), []string{"create", "other"}); err == nil {
		t.Fatal("created a workspace despite the legacy folder in the source project")
	}
	if _, err := os.Lstat(filepath.Join(spacePath(root), "other")); !os.IsNotExist(err) {
		t.Fatalf("expected no new workspace, got %v", err)
	}
	if err := os.Remove(filepath.Join(root, legacySpaceDir)); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(ws, markerAttr, []byte("1"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := findRoot(ws); err == nil {
		t.Fatal("accepted a workspace marker without a project path")
	}
}

func TestAliases(t *testing.T) {
	root := project(t, "")
	if err := initProject(root); err != nil {
		t.Fatal(err)
	}
	if err := run(root, []string{"add", "w"}); err != nil {
		t.Fatal(err)
	}
	if !isWorkspace(filepath.Join(spacePath(root), "w")) {
		t.Fatal("wl add did not create the workspace")
	}
	if err := run(root, []string{"list"}); err != nil {
		t.Fatal(err)
	}
	if err := run(root, []string{"remove", "w"}); err != nil {
		t.Fatal(err)
	}
	if isWorkspace(filepath.Join(spacePath(root), "w")) {
		t.Fatal("wl remove did not delete the workspace")
	}
}

func TestWorkspacePath(t *testing.T) {
	root := project(t, "[create]\n")
	if err := create(root, "group/space"); err != nil {
		t.Fatal(err)
	}
	base := spacePath(root)
	for alias, target := range map[string]string{"alias": "group", "linked": "group/space"} {
		if err := os.Symlink(target, filepath.Join(base, alias)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"alias/space", "linked", "group", "group/space/src"} {
		if _, err := workspacePath(root, name); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
	unreadable := filepath.Join(base, "private")
	if err := os.Mkdir(unreadable, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(unreadable, 0o700) })
	if got, err := workspacePath(root, "group/space"); err != nil || got != filepath.Join(base, "group/space") {
		t.Fatalf("workspacePath = %q, %v", got, err)
	}
}
