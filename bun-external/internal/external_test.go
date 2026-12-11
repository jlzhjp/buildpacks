package internal_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/buildpacks/libcnb/v2"
	"github.com/buildpacks/libcnb/v2/log"
	"github.com/jlzhjp/buildpacks/bun-external/internal"
)

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDetect(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	ctx := libcnb.DetectContext{ApplicationPath: dir, Logger: log.NewDiscard()}

	if res, err := internal.Detect(ctx); err != nil || res.Pass {
		t.Fatalf("expected fail without package.json/bun.lock, got %+v err=%v", res, err)
	}

	mustWriteFile(t, filepath.Join(dir, "package.json"), `{"name":"app"}`)
	mustWriteFile(t, filepath.Join(dir, "bun.lock"), `{}`)
	if res, err := internal.Detect(ctx); err != nil || res.Pass {
		t.Fatalf("expected fail without external deps, got %+v err=%v", res, err)
	}

	mustWriteFile(t, filepath.Join(dir, "package.json"), `{"buildpack":{"external":["sharp"]}}`)
	res, err := internal.Detect(ctx)
	if err != nil || !res.Pass || len(res.Plans) != 1 || len(res.Plans[0].Requires) != 1 {
		t.Fatalf("expected pass with buildpack.external, got %+v err=%v", res, err)
	}
	req := res.Plans[0].Requires[0]
	if req.Name != "bun" || req.Metadata["build"] != true {
		t.Fatalf("unexpected requirement: %+v", req)
	}

	mustWriteFile(t, filepath.Join(dir, "package.json"), `{"name":"app"}`)
	ctx.Platform.Environment = map[string]string{"BP_BUN_EXTERNAL_DEPS": "sharp"}
	if envRes, envErr := internal.Detect(ctx); envErr != nil || !envRes.Pass {
		t.Fatalf("expected pass with BP_BUN_EXTERNAL_DEPS, got %+v err=%v", envRes, envErr)
	}
}

func TestResolveExternalDepsOverride(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "package.json"), `{"buildpack":{"external":["sharp","clsx"]}}`)

	deps, err := internal.ResolveExternalDeps(dir, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(deps, []string{"clsx", "sharp"}) {
		t.Fatalf("got %v, want [clsx sharp]", deps)
	}

	deps, err = internal.ResolveExternalDeps(dir, func(k string) string {
		if k == "BP_BUN_EXTERNAL_DEPS" {
			return " @img/sharp-linux-x64, sharp , @img/sharp-linux-x64 "
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(deps, []string{"@img/sharp-linux-x64", "sharp"}) {
		t.Fatalf("override got %v, want [@img/sharp-linux-x64 sharp]", deps)
	}
}

func TestResolveLockedVersions(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	lockPath := filepath.Join(dir, "bun.lock")
	mustWriteFile(t, lockPath, `{
  // JSONC comment with // inside
  "lockfileVersion": 1,
  "packages": {
    "sharp": ["sharp@0.35.5", "", { "url": "https://example.com//a,}" }, "sha512-abc"],
    "@aws-sdk/client-s3": ["@aws-sdk/client-s3@3.1178.0", "", {}, "sha512-def"],
    "apps/web/custom": ["custom@1.2.3", "", {}, "sha512-ghi"], /* block comment */
  },
}`)

	versions, err := internal.ResolveLockedVersions(lockPath, []string{"sharp", "@aws-sdk/client-s3", "custom"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"sharp":              "0.35.5",
		"@aws-sdk/client-s3": "3.1178.0",
		"custom":             "1.2.3",
	}
	if !reflect.DeepEqual(versions, want) {
		t.Fatalf("got %v, want %v", versions, want)
	}

	if _, missErr := internal.ResolveLockedVersions(lockPath, []string{"missing"}); missErr == nil {
		t.Fatal("expected error for missing package")
	}
}

func TestBuildAndCacheReuse(t *testing.T) {
	appDir := t.TempDir()
	layersDir := t.TempDir()
	binDir := t.TempDir()

	mustWriteFile(t, filepath.Join(appDir, "package.json"), `{
  "trustedDependencies": ["sharp"],
  "buildpack": { "external": ["clsx"] }
}`)
	mustWriteFile(t, filepath.Join(appDir, "bun.lock"), `{
  "lockfileVersion": 1,
  "packages": {
    "sharp": ["sharp@0.35.5", "", {}, "sha512-abc"],
    "clsx": ["clsx@2.1.1", "", {}, "sha512-def"],
  }
}`)

	countFile := filepath.Join(binDir, "calls")
	fakeBun := filepath.Join(binDir, "bun")
	mustWriteFile(t, fakeBun, `#!/bin/sh
set -eu
echo "1" >> "`+countFile+`"
cp package.json installed-manifest.json
mkdir -p node_modules/sharp
touch node_modules/sharp/index.js
`)
	if err := os.Chmod(fakeBun, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	buildCtx := libcnb.BuildContext{
		ApplicationPath: appDir,
		Layers:          libcnb.Layers{Path: layersDir},
		Platform:        libcnb.Platform{Environment: map[string]string{"BP_BUN_EXTERNAL_DEPS": "sharp"}},
		Logger:          log.NewDiscard(),
	}

	res, err := internal.Build(buildCtx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Layers) != 2 {
		t.Fatalf("expected 2 layers, got %d", len(res.Layers))
	}
	vendorLayer := res.Layers[0]
	if !vendorLayer.Launch || !vendorLayer.Cache || vendorLayer.Build {
		t.Fatalf("unexpected layer types: launch=%v cache=%v build=%v", vendorLayer.Launch, vendorLayer.Cache, vendorLayer.Build)
	}
	wantNodePath := filepath.Join(layersDir, "external-deps", "node_modules")
	if got := vendorLayer.LaunchEnvironment["NODE_PATH.prepend"]; got != wantNodePath {
		t.Fatalf("NODE_PATH.prepend = %q, want %q", got, wantNodePath)
	}

	manifestBytes, err := os.ReadFile(filepath.Join(layersDir, "external-deps", "installed-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var installed struct {
		Dependencies        map[string]string `json:"dependencies"`
		TrustedDependencies []string          `json:"trustedDependencies"`
	}
	if unmarshalErr := json.Unmarshal(manifestBytes, &installed); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if !reflect.DeepEqual(installed.Dependencies, map[string]string{"sharp": "0.35.5"}) {
		t.Fatalf("installed dependencies = %v, want map[sharp:0.35.5]", installed.Dependencies)
	}
	if !reflect.DeepEqual(installed.TrustedDependencies, []string{"sharp"}) {
		t.Fatalf("trustedDependencies = %v, want [sharp]", installed.TrustedDependencies)
	}

	// Simulate CNB persisting layer metadata to <layers>/external-deps.toml between builds.
	cacheKey, _ := vendorLayer.Metadata["cache-key"].(string)
	mustWriteFile(t, filepath.Join(layersDir, "external-deps.toml"), "[types]\nlaunch = true\ncache = true\n\n[metadata]\ncache-key = \""+cacheKey+"\"\n")

	res2, err := internal.Build(buildCtx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Layers) != 1 || res2.Layers[0].LaunchEnvironment["NODE_PATH.prepend"] != wantNodePath {
		t.Fatalf("expected cached layer reuse with NODE_PATH, got %+v", res2.Layers)
	}
	callsBytes, err := os.ReadFile(countFile)
	if err != nil || string(callsBytes) != "1\n" {
		t.Fatalf("expected bun to be called once, calls=%q err=%v", string(callsBytes), err)
	}
}
