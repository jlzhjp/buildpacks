package internal

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/buildpacks/libcnb/v2"
)

func buildEnv(cacheDir string, stripNodeEnv bool) []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if stripNodeEnv && key == "NODE_ENV" {
			continue
		}
		if key == "BUN_INSTALL_CACHE_DIR" || key == "CI" {
			continue
		}
		env = append(env, entry)
	}
	return append(env, "BUN_INSTALL_CACHE_DIR="+cacheDir, "CI=true")
}

func runCommand(ctx context.Context, dir string, env []string, args ...string) error {
	cmd := exec.CommandContext(ctx, "bun", args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func resolveBuildScript(pkgDir string, getenv func(string) string) (string, error) {
	if buildScript := strings.TrimSpace(getenv("BP_BUN_BUILD_SCRIPT")); buildScript != "" {
		return buildScript, nil
	}
	pkgBytes, err := os.ReadFile(filepath.Join(pkgDir, "package.json"))
	if err != nil {
		return "", fmt.Errorf("read selected package.json: %w", err)
	}
	var pkg packageJSON
	if unmarshalErr := json.Unmarshal(pkgBytes, &pkg); unmarshalErr != nil {
		return "", fmt.Errorf("parse selected package.json: %w", unmarshalErr)
	}
	if _, ok := pkg.Scripts["build"]; ok {
		return "build", nil
	}
	return "", nil
}

// Build installs Bun dependencies, runs the build script, prepares launch processes, and prunes non-runtime files.
func Build(buildCtx libcnb.BuildContext) (libcnb.BuildResult, error) {
	getenv := envGetter(buildCtx.Platform.Environment)
	filter := strings.TrimSpace(getenv("BP_BUN_FILTER"))

	pkgDir, err := ResolveSelectedPackage(buildCtx.ApplicationPath, filter)
	if err != nil {
		return libcnb.BuildResult{}, err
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

	ctx := context.Background()
	installArgs := []string{"install", "--frozen-lockfile"}
	if filter != "" {
		installArgs = append(installArgs, "--filter", filter)
	}
	if installErr := runCommand(
		ctx,
		buildCtx.ApplicationPath,
		buildEnv(cacheLayer.Path, true),
		installArgs...,
	); installErr != nil {
		return libcnb.BuildResult{}, fmt.Errorf("bun install failed: %w", installErr)
	}

	buildScript, err := resolveBuildScript(pkgDir, getenv)
	if err != nil {
		return libcnb.BuildResult{}, err
	}
	if buildScript != "" {
		runArgs := []string{"run"}
		if filter != "" {
			runArgs = append(runArgs, "--filter", filter)
		}
		runArgs = append(runArgs, buildScript)
		if runErr := runCommand(
			ctx,
			buildCtx.ApplicationPath,
			buildEnv(cacheLayer.Path, false),
			runArgs...,
		); runErr != nil {
			return libcnb.BuildResult{}, fmt.Errorf("bun run %s failed: %w", buildScript, runErr)
		}
	}

	processes, err := PrepareRuntime(buildCtx.ApplicationPath, pkgDir)
	if err != nil {
		return libcnb.BuildResult{}, err
	}

	result := libcnb.NewBuildResult()
	result.Layers = append(result.Layers, cacheLayer)
	result.Processes = processes
	return result, nil
}
