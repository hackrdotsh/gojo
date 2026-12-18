package vcs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestFindRoot(t *testing.T) {
	base := t.TempDir()
	mkdir := func(parts ...string) string {
		t.Helper()
		dir := filepath.Join(append([]string{base}, parts...)...)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	mkdir("jjrepo", ".jj")
	mkdir("jjrepo", "nested", ".butter")
	mkdir("both", ".jj")
	mkdir("both", ".butter")
	deep := mkdir("jjrepo", "nested", "src", "pkg")
	mkdir("plain")
	if err := os.WriteFile(filepath.Join(base, "plain", ".butter"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		dir     string
		root    string
		backend Backend
	}{
		{deep, filepath.Join(base, "jjrepo", "nested"), Butter},
		{filepath.Join(base, "jjrepo"), filepath.Join(base, "jjrepo"), JJ},
		{filepath.Join(base, "both"), filepath.Join(base, "both"), JJ},
	} {
		root, backend, err := FindRoot(tc.dir)
		if err != nil || root != tc.root || backend != tc.backend {
			t.Errorf("FindRoot(%s) = %s, %s, %v; want %s, %s", tc.dir, root, backend, err, tc.root, tc.backend)
		}
	}
	// A .butter file, not directory, is not a repository.
	plain := filepath.Join(base, "plain")
	if root, _, err := FindRoot(plain); root == plain || (err != nil && !errors.Is(err, ErrNoRepo)) {
		t.Errorf("FindRoot(plain) = %q, %v", root, err)
	}
}
