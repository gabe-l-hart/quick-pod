package home

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDirRespectsEnv(t *testing.T) {
	t.Setenv(EnvKey, "/tmp/custom-home")
	if got := Dir(); got != "/tmp/custom-home" {
		t.Fatalf("Dir() = %q, want /tmp/custom-home", got)
	}
}

func TestDirDefaultsToPlatform(t *testing.T) {
	t.Setenv(EnvKey, "")
	got := Dir()
	if got == "" {
		t.Fatal("Dir() empty")
	}
	if !strings.Contains(got, "quick-pod") {
		t.Fatalf("Dir() = %q, should contain quick-pod", got)
	}
	// Should be under UserConfigDir or home fallback
	def := DefaultDir()
	if got != def {
		t.Fatalf("Dir() = %q, DefaultDir() = %q, should match when env unset", got, def)
	}
}

func TestDefaultDirIsAbsoluteOrHomeRelative(t *testing.T) {
	t.Setenv(EnvKey, "")
	dir := DefaultDir()
	if dir == "" {
		t.Fatal("DefaultDir empty")
	}
	// On any platform, DefaultDir should be absolute or start with .
	if !filepath.IsAbs(dir) && !strings.HasPrefix(dir, ".") {
		t.Fatalf("DefaultDir %q unexpected", dir)
	}
}

func TestOutputDirInsideHome(t *testing.T) {
	t.Setenv(EnvKey, "/tmp/myhome")
	if got := OutputDir(); got != filepath.Join("/tmp/myhome", "out") {
		t.Fatalf("OutputDir = %q", got)
	}
	if got := CacheDir(); got != filepath.Join("/tmp/myhome", "cache") {
		t.Fatalf("CacheDir = %q", got)
	}
	if got := ConfigPath(); got != filepath.Join("/tmp/myhome", "podcasts.yaml") {
		t.Fatalf("ConfigPath = %q", got)
	}
}

func TestConfigSearchPathsPriority(t *testing.T) {
	t.Setenv(EnvKey, "/tmp/home-xyz")
	paths := ConfigSearchPaths()
	if len(paths) < 2 {
		t.Fatalf("paths = %v, want >=2", paths)
	}
	if paths[0] != filepath.Join("/tmp/home-xyz", "podcasts.yaml") {
		t.Fatalf("first search path = %q, want home config", paths[0])
	}
	// Second should be ./podcasts.yaml
	if paths[1] != "podcasts.yaml" {
		t.Fatalf("second search path = %q, want podcasts.yaml", paths[1])
	}
}

func TestEnsureCreatesDirs(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv(EnvKey, tmp)
	if err := Ensure(); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	for _, p := range []string{Dir(), OutputDir(), CacheDir()} {
		if st, err := os.Stat(p); err != nil || !st.IsDir() {
			t.Fatalf("Ensure did not create %q: %v", p, err)
		}
	}
}

func TestEnvTrimSpace(t *testing.T) {
	t.Setenv(EnvKey, "  /tmp/spacey  ")
	if got := Dir(); got != "/tmp/spacey" {
		t.Fatalf("Dir() = %q, want /tmp/spacey", got)
	}
}
