package internal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/buildpacks/libcnb/v2"
)

type vendorPackageJSON struct {
	Name                string            `json:"name"`
	Private             bool              `json:"private"`
	Dependencies        map[string]string `json:"dependencies"`
	TrustedDependencies []string          `json:"trustedDependencies,omitempty"`
	Overrides           map[string]string `json:"overrides,omitempty"`
}

func computeCacheKey(
	deps []string,
	versions map[string]string,
	trusted []string,
	overrides map[string]string,
) (string, error) {
	payload := struct {
		OS        string            `json:"os"`
		Arch      string            `json:"arch"`
		Deps      []string          `json:"deps"`
		Versions  map[string]string `json:"versions"`
		Trusted   []string          `json:"trusted,omitempty"`
		Overrides map[string]string `json:"overrides,omitempty"`
	}{
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		Deps:      deps,
		Versions:  versions,
		Trusted:   slices.Clone(trusted),
		Overrides: overrides,
	}
	slices.Sort(payload.Trusted)
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal cache key: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func bunInstallEnv(cacheDir string) []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if key == "NODE_ENV" || key == "BUN_INSTALL_CACHE_DIR" || key == "CI" {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "BUN_INSTALL_CACHE_DIR="+cacheDir, "CI=true")
}

func runBunInstall(ctx context.Context, dir string, env []string) error {
	cmd := exec.CommandContext(ctx, "bun", "install", "--production", "--no-save")
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// Build installs locked external dependencies into a launch layer and exports NODE_PATH.
func Build(buildCtx libcnb.BuildContext) (libcnb.BuildResult, error) {
	getenv := envGetter(buildCtx.Platform.Environment)
	deps, err := ResolveExternalDeps(buildCtx.ApplicationPath, getenv)
	if err != nil {
		return libcnb.BuildResult{}, err
	}
	if len(deps) == 0 {
		return libcnb.NewBuildResult(), nil
	}

	versions, err := ResolveLockedVersions(filepath.Join(buildCtx.ApplicationPath, "bun.lock"), deps)
	if err != nil {
		return libcnb.BuildResult{}, err
	}
	rootPkg, err := readRootPackageJSON(buildCtx.ApplicationPath)
	if err != nil {
		return libcnb.BuildResult{}, err
	}

	cacheKey, err := computeCacheKey(deps, versions, rootPkg.TrustedDependencies, rootPkg.Overrides)
	if err != nil {
		return libcnb.BuildResult{}, err
	}

	vendorLayer, err := buildCtx.Layers.Layer("external-deps")
	if err != nil {
		return libcnb.BuildResult{}, fmt.Errorf("load external-deps layer: %w", err)
	}
	nodeModulesDir := filepath.Join(vendorLayer.Path, "node_modules")

	result := libcnb.NewBuildResult()
	if prevKey, ok := vendorLayer.Metadata["cache-key"].(string); ok && prevKey == cacheKey {
		if _, statErr := os.Stat(nodeModulesDir); statErr == nil {
			fmt.Printf("Reusing cached external dependencies (%s)\n", strings.Join(deps, ", "))
			vendorLayer.Launch = true
			vendorLayer.Cache = true
			vendorLayer.Build = false
			vendorLayer.LaunchEnvironment.Prepend("NODE_PATH", ":", nodeModulesDir)
			result.Layers = append(result.Layers, vendorLayer)
			return result, nil
		}
	}

	cacheLayer, err := buildCtx.Layers.Layer("install-cache")
	if err != nil {
		return libcnb.BuildResult{}, fmt.Errorf("load install-cache layer: %w", err)
	}
	cacheLayer.Cache = true
	cacheLayer.Build = false
	cacheLayer.Launch = false
	if mkdirErr := os.MkdirAll(cacheLayer.Path, 0o750); mkdirErr != nil {
		return libcnb.BuildResult{}, fmt.Errorf("create install-cache dir: %w", mkdirErr)
	}

	if rmErr := os.RemoveAll(vendorLayer.Path); rmErr != nil {
		return libcnb.BuildResult{}, fmt.Errorf("reset external-deps layer: %w", rmErr)
	}
	if mkdirErr := os.MkdirAll(vendorLayer.Path, 0o750); mkdirErr != nil {
		return libcnb.BuildResult{}, fmt.Errorf("create external-deps layer: %w", mkdirErr)
	}

	manifest := vendorPackageJSON{
		Name:                "bun-external-vendor",
		Private:             true,
		Dependencies:        versions,
		TrustedDependencies: rootPkg.TrustedDependencies,
		Overrides:           rootPkg.Overrides,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return libcnb.BuildResult{}, fmt.Errorf("marshal vendor package.json: %w", err)
	}
	vendorPkgPath := filepath.Join(vendorLayer.Path, "package.json")
	if writeErr := os.WriteFile(vendorPkgPath, manifestBytes, 0o600); writeErr != nil {
		return libcnb.BuildResult{}, fmt.Errorf("write vendor package.json: %w", writeErr)
	}

	fmt.Printf("Installing external dependencies into vendor layer: %s\n", strings.Join(deps, ", "))
	if installErr := runBunInstall(context.Background(), vendorLayer.Path, bunInstallEnv(cacheLayer.Path)); installErr != nil {
		return libcnb.BuildResult{}, fmt.Errorf("bun install failed: %w", installErr)
	}

	_ = os.Remove(vendorPkgPath)
	_ = os.Remove(filepath.Join(vendorLayer.Path, "bun.lock"))

	vendorLayer.Launch = true
	vendorLayer.Cache = true
	vendorLayer.Build = false
	vendorLayer.Metadata = map[string]any{"cache-key": cacheKey}
	vendorLayer.LaunchEnvironment.Prepend("NODE_PATH", ":", nodeModulesDir)

	result.Layers = append(result.Layers, vendorLayer, cacheLayer)
	return result, nil
}
