package internal_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/buildpacks/libcnb/v2"
	"github.com/buildpacks/libcnb/v2/log"
	"github.com/jlzhjp/buildpacks/bun/internal"
	"github.com/jlzhjp/buildpacks/internal/pkgmanager"
)

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertResolvedVersion(t *testing.T, dir string, getenv func(string) string, want string) {
	t.Helper()
	got, err := internal.ResolveVersion(dir, getenv, "1.3.5")
	if err != nil || got != want {
		t.Fatalf("ResolveVersion() = (%q, %v), want %q", got, err, want)
	}
}

func TestResolveVersion(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }

	assertResolvedVersion(t, dir, getenv, "1.3.5")

	mustWriteFile(
		t,
		filepath.Join(dir, "package.json"),
		`{"packageManager":"bun@1.2.10+sha512.`+strings.Repeat("ab", 64)+`"}`,
	)
	assertResolvedVersion(t, dir, getenv, "1.2.10")

	mustWriteFile(t, filepath.Join(dir, ".bun-version"), "v1.2.15\n")
	assertResolvedVersion(t, dir, getenv, "1.2.15")

	env["BP_BUN_VERSION"] = "bun-v1.3.1"
	assertResolvedVersion(t, dir, getenv, "1.3.1")

	env["BP_BUN_VERSION"] = "^1.3.0"
	if _, err := internal.ResolveVersion(dir, getenv, "1.3.5"); err == nil {
		t.Fatal("expected error for semver range")
	}

	devDir := t.TempDir()
	mustWriteFile(
		t,
		filepath.Join(devDir, "package.json"),
		`{"packageManager":"bun@1.2.10","devEngines":{"packageManager":{"name":"bun","version":"1.3.2"}}}`,
	)
	assertResolvedVersion(t, devDir, func(string) string { return "" }, "1.3.2")

	arrDir := t.TempDir()
	mustWriteFile(
		t,
		filepath.Join(arrDir, "package.json"),
		`{"devEngines":{"packageManager":[{"name":"pnpm","version":"12.6.0"},{"name":"bun","version":"1.3.4"}]}}`,
	)
	assertResolvedVersion(t, arrDir, func(string) string { return "" }, "1.3.4")

	noVerDir := t.TempDir()
	mustWriteFile(t, filepath.Join(noVerDir, "package.json"), `{"devEngines":{"packageManager":{"name":"bun"}}}`)
	assertResolvedVersion(t, noVerDir, func(string) string { return "" }, "1.3.5")

	otherDir := t.TempDir()
	mustWriteFile(t, filepath.Join(otherDir, "package.json"), `{"devEngines":{"packageManager":{"name":"pnpm"}}}`)
	assertResolvedVersion(t, otherDir, func(string) string { return "" }, "1.3.5")

	rangeDir := t.TempDir()
	mustWriteFile(
		t,
		filepath.Join(rangeDir, "package.json"),
		`{"devEngines":{"packageManager":{"name":"bun","version":"^1.3.0"}}}`,
	)
	if _, err := internal.ResolveVersion(rangeDir, func(string) string { return "" }, "1.3.5"); err == nil {
		t.Fatal("expected error for semver range in devEngines.packageManager")
	}
}

func TestResolveAsset(t *testing.T) {
	t.Parallel()

	cases := []struct {
		os, arch       string
		baseline, musl bool
		want           string
		wantErr        bool
	}{
		{"linux", "amd64", false, false, "bun-linux-x64.zip", false},
		{"linux", "amd64", true, false, "bun-linux-x64-baseline.zip", false},
		{"linux", "amd64", false, true, "bun-linux-x64-musl.zip", false},
		{"linux", "amd64", true, true, "bun-linux-x64-musl-baseline.zip", false},
		{"linux", "arm64", false, false, "bun-linux-aarch64.zip", false},
		{"linux", "arm64", true, true, "bun-linux-aarch64-musl.zip", false},
		{"darwin", "arm64", false, false, "", true},
		{"linux", "386", false, false, "", true},
	}

	for _, tc := range cases {
		got, err := internal.ResolveAsset(tc.os, tc.arch, tc.baseline, tc.musl)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Fatalf("ResolveAsset(%q,%q,%v,%v) = (%q,%v), want (%q,err=%v)",
				tc.os, tc.arch, tc.baseline, tc.musl, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestDetect(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	res, err := internal.Detect(libcnb.DetectContext{
		ApplicationPath: dir,
		Logger:          log.NewDiscard(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pass || len(res.Plans) != 1 || len(res.Plans[0].Requires) != 0 {
		t.Fatalf("unexpected empty-app detect result: %+v", res)
	}

	mustWriteFile(t, filepath.Join(dir, "bun.lock"), "{}")
	res, err = internal.Detect(libcnb.DetectContext{
		ApplicationPath: dir,
		Logger:          log.NewDiscard(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Pass || len(res.Plans) != 2 || len(res.Plans[1].Requires) != 1 {
		t.Fatalf("unexpected bun.lock detect result: %+v", res)
	}

	devObjDir := t.TempDir()
	mustWriteFile(
		t,
		filepath.Join(devObjDir, "package.json"),
		`{"devEngines":{"packageManager":{"name":"bun","version":"1.3.2"}}}`,
	)
	resObj, err := internal.Detect(libcnb.DetectContext{ApplicationPath: devObjDir, Logger: log.NewDiscard()})
	if err != nil || !resObj.Pass || len(resObj.Plans) != 2 {
		t.Fatalf("unexpected devEngines object detect result: (%+v, %v)", resObj, err)
	}
	meta := resObj.Plans[1].Requires[0].Metadata
	if meta["version"] != "1.3.2" || meta["version-source"] != pkgmanager.SourceDevEngines {
		t.Fatalf("unexpected metadata for devEngines bun object: %+v", meta)
	}

	devArrDir := t.TempDir()
	mustWriteFile(
		t,
		filepath.Join(devArrDir, "package.json"),
		`{"devEngines":{"packageManager":[{"name":"npm","version":"10.0.0"},{"name":"bun","version":"1.3.4"}]}}`,
	)
	resArr, err := internal.Detect(libcnb.DetectContext{ApplicationPath: devArrDir, Logger: log.NewDiscard()})
	if err != nil || !resArr.Pass || len(resArr.Plans) != 2 {
		t.Fatalf("unexpected devEngines array detect result: (%+v, %v)", resArr, err)
	}
	if resArr.Plans[1].Requires[0].Metadata["version"] != "1.3.4" {
		t.Fatalf("unexpected metadata for devEngines bun array: %+v", resArr.Plans[1].Requires[0].Metadata)
	}

	pnpmDir := t.TempDir()
	mustWriteFile(t, filepath.Join(pnpmDir, "package.json"), `{"devEngines":{"packageManager":{"name":"pnpm"}}}`)
	resPnpm, err := internal.Detect(libcnb.DetectContext{ApplicationPath: pnpmDir, Logger: log.NewDiscard()})
	if err != nil || !resPnpm.Pass || len(resPnpm.Plans) != 1 {
		t.Fatalf("expected passive 1-plan detect result for pnpm manager, got (%+v, %v)", resPnpm, err)
	}
}

func makeBunZip(t *testing.T, content []byte) ([]byte, string) {
	t.Helper()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("bun-linux-x64/bun")
	if err != nil {
		t.Fatal(err)
	}
	if _, writeErr := w.Write(content); writeErr != nil {
		t.Fatal(writeErr)
	}
	if closeErr := zw.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	zipBytes := buf.Bytes()
	sum := sha256.Sum256(zipBytes)
	return zipBytes, hex.EncodeToString(sum[:])
}

func newFakeBunServer(
	t *testing.T,
	zipBytes []byte,
	sumHex string,
	serveBadSum *atomic.Bool,
	hits *atomic.Int32,
) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/bun-v1.3.5/SHASUMS256.txt":
			s := sumHex
			if serveBadSum.Load() {
				s = strings.Repeat("0", 64)
			}
			_, _ = fmt.Fprintf(w, "%s  bun-linux-x64.zip\n", s)
		case "/bun-v1.3.5/bun-linux-x64.zip":
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
}

func assertInstalledBun(t *testing.T, layer libcnb.Layer) {
	t.Helper()
	bunPath := filepath.Join(layer.Path, "bin", "bun")
	info, err := os.Stat(bunPath)
	if err != nil || info.Mode()&0o111 == 0 {
		t.Fatalf("expected executable bun at %s, err=%v mode=%v", bunPath, err, info)
	}
	linkTarget, err := os.Readlink(filepath.Join(layer.Path, "bin", "bunx"))
	if err != nil || linkTarget != "bun" {
		t.Fatalf("expected bunx -> bun symlink, got %q err=%v", linkTarget, err)
	}
}

func TestBuildDownloadAndCache(t *testing.T) {
	t.Parallel()

	zipBytes, sumHex := makeBunZip(t, []byte("#!/bin/sh\necho fake-bun\n"))
	var hits atomic.Int32
	var serveBadSum atomic.Bool
	srv := newFakeBunServer(t, zipBytes, sumHex, &serveBadSum, &hits)
	defer srv.Close()

	layersDir := t.TempDir()
	ctx := libcnb.BuildContext{
		ApplicationPath: t.TempDir(),
		Buildpack:       libcnb.Buildpack{Metadata: map[string]any{"default-version": "1.3.5"}},
		Layers:          libcnb.Layers{Path: layersDir},
		Logger:          log.NewDiscard(),
		Plan: libcnb.BuildpackPlan{
			Entries: []libcnb.BuildpackPlanEntry{
				{Name: "bun", Metadata: map[string]any{"build": true, "launch": false}},
				{Name: "bun", Metadata: map[string]any{"build": false, "launch": true}},
			},
		},
		Platform:   libcnb.Platform{Environment: map[string]string{"BP_BUN_DOWNLOAD_BASE_URL": srv.URL}},
		TargetInfo: libcnb.TargetInfo{OS: "linux", Arch: "amd64"},
	}

	serveBadSum.Store(true)
	if _, err := internal.Build(ctx); err == nil {
		t.Fatal("expected checksum mismatch error")
	}

	serveBadSum.Store(false)
	hits.Store(0)
	res, err := internal.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Layers) != 1 || !res.Layers[0].Build || !res.Layers[0].Launch || !res.Layers[0].Cache {
		t.Fatalf("unexpected layers result: %+v", res.Layers)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 HTTP requests on cache miss, got %d", hits.Load())
	}
	assertInstalledBun(t, res.Layers[0])

	tomlContent := fmt.Sprintf(
		"[types]\nbuild = true\ncache = true\nlaunch = true\n\n[metadata]\nversion = %q\nasset = %q\nsha256 = %q\n",
		"1.3.5", "bun-linux-x64.zip", sumHex,
	)
	mustWriteFile(t, filepath.Join(layersDir, "bun.toml"), tomlContent)
	ctx.Plan.Entries = []libcnb.BuildpackPlanEntry{
		{Name: "bun", Metadata: map[string]any{"build": true, "launch": false}},
	}
	hits.Store(0)
	res2, err := internal.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 || !res2.Layers[0].Build || res2.Layers[0].Launch || !res2.Layers[0].Cache {
		t.Fatalf("unexpected cache hit behavior: hits=%d types=%+v", hits.Load(), res2.Layers[0].LayerTypes)
	}
}
