package internal

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/buildpacks/libcnb/v2"
	"github.com/jlzhjp/buildpacks/internal/pkgmanager"
)

const (
	defaultHTTPTimeout    = 5 * time.Minute
	sourceBPVersion       = "BP_PNPM_VERSION"
	priorityBPVersion     = 3
	priorityDevEngines    = 2
	priorityPkgManager    = 1
	disableSelfManageName = "npm_config_manage_package_manager_versions"
)

func boolMeta(m map[string]any, key string) bool {
	v, ok := m[key].(bool)
	return ok && v
}

func resolvePlanFlags(entries []libcnb.BuildpackPlanEntry) (bool, bool) {
	var buildLayer, launchLayer bool
	for _, entry := range entries {
		if entry.Name != pnpmDependency {
			continue
		}
		if boolMeta(entry.Metadata, "build") {
			buildLayer = true
		}
		if boolMeta(entry.Metadata, "launch") {
			launchLayer = true
		}
	}
	return buildLayer, launchLayer
}

func sourcePriority(source string) int {
	switch source {
	case sourceBPVersion:
		return priorityBPVersion
	case pkgmanager.SourceDevEngines:
		return priorityDevEngines
	case pkgmanager.SourcePackageManager:
		return priorityPkgManager
	default:
		return 0
	}
}

func resolvePlanVersion(entries []libcnb.BuildpackPlanEntry) (string, string, error) {
	var bestVersion, bestSource string
	bestPrio := -1

	for _, entry := range entries {
		if entry.Name != pnpmDependency {
			continue
		}
		ver, _ := entry.Metadata["version"].(string)
		ver = strings.TrimSpace(ver)
		if ver == "" {
			continue
		}
		source, _ := entry.Metadata["version-source"].(string)
		prio := sourcePriority(source)
		if prio > bestPrio {
			bestPrio = prio
			bestVersion = ver
			bestSource = source
		}
	}

	if bestVersion == "" {
		return "", "", nil
	}
	spec, err := ValidateVersionSpec(bestVersion, bestSource != pkgmanager.SourcePackageManager)
	if err != nil {
		return "", "", err
	}
	return spec, bestSource, nil
}

func pickVersionSpec(
	buildCtx libcnb.BuildContext,
	getenv func(string) string,
	pm pkgmanager.Spec,
) (string, error) {
	if raw := strings.TrimSpace(getenv(sourceBPVersion)); raw != "" {
		return ValidateVersionSpec(raw, true)
	}
	planVer, _, planErr := resolvePlanVersion(buildCtx.Plan.Entries)
	if planErr != nil {
		return "", planErr
	}
	if planVer != "" {
		return planVer, nil
	}
	if pm.Found && pm.Version != "" {
		return ValidateVersionSpec(pm.Version, pm.Source == pkgmanager.SourceDevEngines)
	}
	defaultVer, _ := buildCtx.Buildpack.Metadata["default-version"].(string)
	return ValidateVersionSpec(defaultVer, false)
}

func resolveBuildVersionSpec(
	buildCtx libcnb.BuildContext,
	getenv func(string) string,
) (string, string, error) {
	pm, pmErr := pkgmanager.Resolve(buildCtx.ApplicationPath, pnpmDependency)
	if pmErr != nil {
		return "", "", pmErr
	}

	spec, err := pickVersionSpec(buildCtx, getenv, pm)
	if err != nil {
		return "", "", err
	}

	var expectedSHA512 string
	pmExact, ok := IsExactVersion(pm.Version)
	if pm.Found && pm.SHA512Hex != "" && ok && pmExact == spec {
		expectedSHA512 = pm.SHA512Hex
	}
	return spec, expectedSHA512, nil
}

func matchesExpectedSHA512(integrity, expectedSHA512Hex string) bool {
	if expectedSHA512Hex == "" {
		return true
	}
	sri, ok := strings.CutPrefix(integrity, "sha512-")
	if !ok {
		return false
	}
	rawSum, err := base64.StdEncoding.DecodeString(sri)
	if err != nil {
		return false
	}
	return strings.EqualFold(hex.EncodeToString(rawSum), expectedSHA512Hex)
}

func isLayerReusable(layer libcnb.Layer, versionSpec, expectedSHA512Hex string) bool {
	if _, err := os.Stat(filepath.Join(layer.Path, "bin", pnpmDependency)); err != nil {
		return false
	}

	integrity, _ := layer.Metadata["integrity"].(string)
	if !matchesExpectedSHA512(integrity, expectedSHA512Hex) {
		return false
	}

	cachedVersion, _ := layer.Metadata["version"].(string)
	cachedSpec, _ := layer.Metadata["spec"].(string)
	if exact, ok := IsExactVersion(versionSpec); ok {
		return cachedVersion == exact
	}
	if cachedSpec != versionSpec || cachedVersion == "" {
		return false
	}

	constraint, err := semver.NewConstraint(versionSpec)
	if err != nil {
		return false
	}
	sv, err := semver.StrictNewVersion(cachedVersion)
	if err != nil {
		return false
	}
	return constraint.Check(sv)
}

func populatePnpmLayer(
	ctx context.Context,
	layer libcnb.Layer,
	registryURL, versionSpec, expectedSHA512Hex string,
) (libcnb.Layer, error) {
	if isLayerReusable(layer, versionSpec, expectedSHA512Hex) {
		return layer, nil
	}

	resetLayer, err := layer.Reset()
	if err != nil {
		return libcnb.Layer{}, fmt.Errorf("reset pnpm layer: %w", err)
	}

	client := &http.Client{Timeout: defaultHTTPTimeout}
	release, err := ResolveRelease(ctx, client, registryURL, versionSpec)
	if err != nil {
		return libcnb.Layer{}, err
	}
	if dlErr := DownloadAndExtractPnpm(ctx, client, release, expectedSHA512Hex, resetLayer.Path); dlErr != nil {
		return libcnb.Layer{}, dlErr
	}

	resetLayer.Metadata = map[string]any{
		"version":   release.Version,
		"spec":      versionSpec,
		"integrity": release.Integrity,
	}
	return resetLayer, nil
}

func resolveRegistryURL(getenv func(string) string) string {
	for _, key := range []string{"BP_PNPM_REGISTRY_URL", "npm_config_registry"} {
		if raw := strings.TrimSpace(getenv(key)); raw != "" {
			return raw
		}
	}
	return defaultRegistryURL
}

// Build installs or reuses the cached pnpm runtime layer according to the merged Build Plan.
func Build(buildCtx libcnb.BuildContext) (libcnb.BuildResult, error) {
	getenv := envGetter(buildCtx.Platform.Environment)

	versionSpec, expectedSHA512Hex, err := resolveBuildVersionSpec(buildCtx, getenv)
	if err != nil {
		return libcnb.BuildResult{}, err
	}

	layer, err := buildCtx.Layers.Layer(pnpmDependency)
	if err != nil {
		return libcnb.BuildResult{}, fmt.Errorf("load pnpm layer: %w", err)
	}

	layer, err = populatePnpmLayer(
		context.Background(),
		layer,
		resolveRegistryURL(getenv),
		versionSpec,
		expectedSHA512Hex,
	)
	if err != nil {
		return libcnb.BuildResult{}, err
	}

	layer.Build, layer.Launch = resolvePlanFlags(buildCtx.Plan.Entries)
	layer.Cache = true
	layer.BuildEnvironment.Default(disableSelfManageName, "false")

	result := libcnb.NewBuildResult()
	result.Layers = append(result.Layers, layer)
	return result, nil
}
