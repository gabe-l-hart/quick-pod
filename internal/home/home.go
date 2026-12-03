// Package home manages the QUICK_POD_HOME directory.
//
// QUICK_POD_HOME is the single root for all persistent state: config,
// episode output, and cache. It defaults to a platform-compliant app
// storage location:
//
//   - macOS: $HOME/Library/Application Support/quick-pod
//   - Linux: $XDG_CONFIG_HOME/quick-pod or $HOME/.config/quick-pod
//   - Windows: %AppData%\quick-pod
//
// The location can be overridden with the QUICK_POD_HOME environment
// variable. All paths returned are cleaned but not necessarily created
// on disk; callers should call Ensure() or MkdirAll as needed.
package home

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	// EnvKey is the environment variable that overrides the home location.
	EnvKey = "QUICK_POD_HOME"

	// appName is the subdirectory appended to the platform config dir.
	appName = "quick-pod"
)

// DefaultDir returns the platform-compliant default home directory
// without consulting the environment. It uses os.UserConfigDir() which
// is already platform-aware. If that fails, it falls back to
// $HOME/.quick-pod.
func DefaultDir() string {
	if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
		// UserConfigDir on macOS is $HOME/Library/Application Support,
		// on Linux $XDG_CONFIG_HOME or $HOME/.config, on Windows %AppData%.
		return filepath.Join(cfgDir, appName)
	}
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return filepath.Join(h, "."+appName)
	}
	// Ultimate fallback: relative directory (should rarely happen)
	return filepath.Join(".", appName)
}

// Dir returns the effective home directory, respecting the
// QUICK_POD_HOME environment variable. The result is cleaned.
// An empty environment value is ignored and DefaultDir is used.
func Dir() string {
	if v := strings.TrimSpace(os.Getenv(EnvKey)); v != "" {
		return filepath.Clean(v)
	}
	return DefaultDir()
}

// ConfigPath returns the default config file path inside the home.
func ConfigPath() string {
	return filepath.Join(Dir(), "podcasts.yaml")
}

// OutputDir returns the default episode output directory inside the home.
func OutputDir() string {
	return filepath.Join(Dir(), "out")
}

// CacheDir returns the default cache directory inside the home.
func CacheDir() string {
	return filepath.Join(Dir(), "cache")
}

// ExpandPath expands a leading ~/ and cleans the path. If p is empty
// it is returned unchanged.
func ExpandPath(p string) string {
	if p == "" {
		return p
	}
	if strings.HasPrefix(p, "~/") || p == "~" {
		if h, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return h
			}
			return filepath.Join(h, p[2:])
		}
	}
	return filepath.Clean(p)
}

// Ensure creates the home directory and its default subdirectories
// if they do not exist. It is safe to call multiple times.
func Ensure() error {
	dirs := []string{Dir(), OutputDir(), CacheDir()}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// ConfigSearchPaths returns the ordered list of paths to search for a
// config file when no explicit --config is given. The first existing
// file is used.
//
// Priority (highest first):
//  1. $QUICK_POD_HOME/podcasts.yaml (or platform default)
//  2. ./podcasts.yaml (project-local, backwards compat)
//  3. $HOME/.config/podcasts/podcasts.yaml (legacy)
func ConfigSearchPaths() []string {
	var paths []string
	homeCfg := ConfigPath()
	if homeCfg != "" {
		paths = append(paths, homeCfg)
	}
	paths = append(paths, "podcasts.yaml")
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		legacy := filepath.Join(h, ".config", "podcasts", "podcasts.yaml")
		// Avoid duplicate if legacy == homeCfg
		if legacy != homeCfg {
			paths = append(paths, legacy)
		}
	}
	return paths
}
