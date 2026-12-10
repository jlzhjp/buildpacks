package internal

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/buildpacks/libcnb/v2"
)

const defaultHTTPTimeout = 5 * time.Minute

func boolMeta(m map[string]any, key string) bool {
	v, ok := m[key].(bool)
	return ok && v
}

func resolvePlanFlags(entries []libcnb.BuildpackPlanEntry) (bool, bool) {
	var buildLayer, launchLayer bool
	for _, entry := range entries {
		if entry.Name != bunDependency {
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

func populateBunLayer(
	ctx context.Context,
	layer libcnb.Layer,
	baseURL, version, asset string,
) (libcnb.Layer, error) {
	bunBin := filepath.Join(layer.Path, "bin", bunDependency)
	cachedVersion, _ := layer.Metadata["version"].(string)
	cachedAsset, _ := layer.Metadata["asset"].(string)
	if _, statErr := os.Stat(bunBin); statErr == nil && cachedVersion == version && cachedAsset == asset {
		return layer, nil
	}

	resetLayer, err := layer.Reset()
	if err != nil {
		return libcnb.Layer{}, fmt.Errorf("reset bun layer: %w", err)
	}

	client := &http.Client{Timeout: defaultHTTPTimeout}
	checksum, err := FetchChecksum(ctx, client, baseURL, version, asset)
	if err != nil {
		return libcnb.Layer{}, err
	}
	if dlErr := DownloadAndExtractBun(
		ctx,
		client,
		baseURL,
		version,
		asset,
		checksum,
		filepath.Join(resetLayer.Path, "bin"),
	); dlErr != nil {
		return libcnb.Layer{}, dlErr
	}

	resetLayer.Metadata = map[string]any{
		"version": version,
		"asset":   asset,
		"sha256":  checksum,
	}
	return resetLayer, nil
}

// Build installs or reuses the cached Bun runtime layer according to the merged Build Plan.
func Build(buildCtx libcnb.BuildContext) (libcnb.BuildResult, error) {
	getenv := envGetter(buildCtx.Platform.Environment)

	osName := buildCtx.TargetInfo.OS
	if osName == "" {
		osName = runtime.GOOS
	}
	arch := buildCtx.TargetInfo.Arch
	if arch == "" {
		arch = runtime.GOARCH
	}

	defaultVersion, _ := buildCtx.Buildpack.Metadata["default-version"].(string)
	version, err := ResolveVersion(buildCtx.ApplicationPath, getenv, defaultVersion)
	if err != nil {
		return libcnb.BuildResult{}, err
	}

	musl := getenv("BP_BUN_LIBC") == "musl" || strings.EqualFold(buildCtx.TargetDistro.Name, "alpine")
	baseline := getenv("BP_BUN_BASELINE") == "true"
	asset, err := ResolveAsset(osName, arch, baseline, musl)
	if err != nil {
		return libcnb.BuildResult{}, err
	}

	baseURL := strings.TrimSpace(getenv("BP_BUN_DOWNLOAD_BASE_URL"))
	if baseURL == "" {
		baseURL = defaultDownloadBaseURL
	}

	layer, err := buildCtx.Layers.Layer(bunDependency)
	if err != nil {
		return libcnb.BuildResult{}, fmt.Errorf("load bun layer: %w", err)
	}
	layer, err = populateBunLayer(context.Background(), layer, baseURL, version, asset)
	if err != nil {
		return libcnb.BuildResult{}, err
	}

	layer.Build, layer.Launch = resolvePlanFlags(buildCtx.Plan.Entries)
	layer.Cache = true

	result := libcnb.NewBuildResult()
	result.Layers = append(result.Layers, layer)
	return result, nil
}
