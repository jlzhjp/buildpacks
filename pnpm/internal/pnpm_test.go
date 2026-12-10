package internal_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/buildpacks/libcnb/v2"
	"github.com/buildpacks/libcnb/v2/log"
	"github.com/jlzhjp/buildpacks/internal/pkgmanager"
	"github.com/jlzhjp/buildpacks/pnpm/internal"
)

func mustWriteFile(t *testing.T, filePath, content string) {
	t.Helper()
	if err := os.WriteFile(filePath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func makePnpmTarball(t *testing.T, version string) ([]byte, string, string) {
	t.Helper()

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	files := map[string]string{
		"package/package.json": fmt.Sprintf(
			`{"name":"pnpm","version":%q,"bin":{"pnpm":"bin/pnpm.mjs","pnpx":"bin/pnpx.mjs"}}`,
			version,
		),
		"package/bin/pnpm.mjs": "#!/usr/bin/env node\nconsole.log('pnpm');\n",
		"package/bin/pnpx.mjs": "#!/usr/bin/env node\nconsole.log('pnpx');\n",
	}

	for name, body := range files {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}

	tgz := buf.Bytes()
	sum := sha512.Sum512(tgz)
	sri := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
	return tgz, sri, hex.EncodeToString(sum[:])
}

type fakeTarball struct {
	data []byte
	sri  string
}

func newFakeRegistry(
	t *testing.T,
	versions map[string]fakeTarball,
	serveBadIntegrity *atomic.Bool,
	hits *atomic.Int32,
) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/pnpm" {
			payload := struct {
				Versions map[string]any `json:"versions"`
			}{Versions: map[string]any{}}
			for ver, item := range versions {
				payload.Versions[ver] = map[string]any{
					"version": ver,
					"dist": map[string]any{
						"tarball":   fmt.Sprintf("%s/pnpm/-/pnpm-%s.tgz", srv.URL, ver),
						"integrity": item.sri,
					},
				}
			}
			_ = json.NewEncoder(w).Encode(payload)
			return
		}

		for ver, item := range versions {
			switch r.URL.Path {
			case "/pnpm/" + ver:
				sri := item.sri
				if serveBadIntegrity.Load() {
					sri = "sha512-" + base64.StdEncoding.EncodeToString(make([]byte, sha512.Size))
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"version": ver,
					"bin":     map[string]string{"pnpm": "bin/pnpm.mjs", "pnpx": "bin/pnpx.mjs"},
					"dist": map[string]any{
						"tarball":   fmt.Sprintf("%s/pnpm/-/pnpm-%s.tgz", srv.URL, ver),
						"integrity": sri,
					},
				})
				return
			case fmt.Sprintf("/pnpm/-/pnpm-%s.tgz", ver):
				_, _ = w.Write(item.data)
				return
			}
		}

		http.NotFound(w, r)
	}))
	return srv
}

func assertInstalledPnpm(t *testing.T, layer libcnb.Layer) {
	t.Helper()
	for _, cmd := range []string{"pnpm", "pnpx"} {
		binPath := filepath.Join(layer.Path, "bin", cmd)
		linkTarget, err := os.Readlink(binPath)
		if err != nil {
			t.Fatalf("Readlink(%s) err=%v", binPath, err)
		}
		wantRel := filepath.Join("..", "package", "bin", cmd+".mjs")
		if linkTarget != wantRel {
			t.Fatalf("symlink %s = %q, want %q", cmd, linkTarget, wantRel)
		}
		targetAbs := filepath.Join(layer.Path, "package", "bin", cmd+".mjs")
		info, statErr := os.Stat(targetAbs)
		if statErr != nil || info.Mode()&0o111 == 0 {
			t.Fatalf("expected executable target %s, err=%v mode=%v", targetAbs, statErr, info)
		}
	}
}

func assertDetectPnpmVersion(t *testing.T, dir string, env map[string]string, wantVer, wantSource string) {
	t.Helper()
	res, err := internal.Detect(libcnb.DetectContext{
		ApplicationPath: dir,
		Platform:        libcnb.Platform{Environment: env},
		Logger:          log.NewDiscard(),
	})
	if err != nil || !res.Pass || len(res.Plans[0].Requires) != 2 {
		t.Fatalf("unexpected detect result: (%+v, %v)", res, err)
	}
	meta := res.Plans[0].Requires[1].Metadata
	if meta["version"] != wantVer || meta["version-source"] != wantSource {
		t.Fatalf("unexpected pnpm metadata: %+v, want (%q, %q)", meta, wantVer, wantSource)
	}
}

func TestDetectEmptyAndLockfile(t *testing.T) {
	t.Parallel()

	res, err := internal.Detect(libcnb.DetectContext{
		ApplicationPath: t.TempDir(),
		Logger:          log.NewDiscard(),
	})
	if err != nil || !res.Pass || len(res.Plans) != 1 || len(res.Plans[0].Requires) != 1 {
		t.Fatalf("unexpected empty detect result: (%+v, %v)", res, err)
	}
	if res.Plans[0].Requires[0].Name != "node" {
		t.Fatalf("expected node requirement, got %+v", res.Plans[0].Requires)
	}

	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "pnpm-lock.yaml"), "lockfileVersion: '9.0'\n")
	resLock, err := internal.Detect(libcnb.DetectContext{ApplicationPath: dir, Logger: log.NewDiscard()})
	if err != nil || !resLock.Pass || len(resLock.Plans[0].Requires) != 2 {
		t.Fatalf("unexpected lockfile detect result: (%+v, %v)", resLock, err)
	}
	pnpmReq := resLock.Plans[0].Requires[1]
	if pnpmReq.Name != "pnpm" || pnpmReq.Metadata["build"] != true {
		t.Fatalf("unexpected pnpm requirement: %+v", pnpmReq)
	}
	if _, hasVer := pnpmReq.Metadata["version"]; hasVer {
		t.Fatalf("expected no version in lockfile-only requirement: %+v", pnpmReq)
	}
}

func TestDetectDevEngines(t *testing.T) {
	t.Parallel()

	dirObj := t.TempDir()
	mustWriteFile(
		t,
		filepath.Join(dirObj, "package.json"),
		`{"devEngines":{"packageManager":{"name":"pnpm","version":"11.14.0"}}}`,
	)
	assertDetectPnpmVersion(t, dirObj, nil, "11.14.0", pkgmanager.SourceDevEngines)

	dirArr := t.TempDir()
	mustWriteFile(
		t,
		filepath.Join(dirArr, "package.json"),
		`{"devEngines":{"packageManager":[{"name":"npm","version":"10.0.0"},{"name":"pnpm","version":"^12.0.0"}]}}`,
	)
	assertDetectPnpmVersion(t, dirArr, nil, "^12.0.0", pkgmanager.SourceDevEngines)
}

func TestDetectLegacyPackageManager(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "package.json"), `{"packageManager":"pnpm@10.12.1+sha512.`+
		`0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef`+
		`0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`)
	assertDetectPnpmVersion(t, dir, nil, "10.12.1", pkgmanager.SourcePackageManager)

	dirBad := t.TempDir()
	mustWriteFile(t, filepath.Join(dirBad, "package.json"), `{"packageManager":"pnpm@^10.0.0"}`)
	if _, err := internal.Detect(
		libcnb.DetectContext{ApplicationPath: dirBad, Logger: log.NewDiscard()},
	); err == nil {
		t.Fatal("expected error for SemVer range in legacy packageManager")
	}
}

func TestDetectConflictAndOverride(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "package.json"), `{"devEngines":{"packageManager":{"name":"bun"}}}`)
	res, err := internal.Detect(libcnb.DetectContext{ApplicationPath: dir, Logger: log.NewDiscard()})
	if err != nil || res.Pass {
		t.Fatalf("expected Pass=false for bun manager, got (%+v, %v)", res, err)
	}

	assertDetectPnpmVersion(t, dir, map[string]string{"BP_PNPM_VERSION": "12.6.0"}, "12.6.0", "BP_PNPM_VERSION")
}

func TestBuildExactAndCache(t *testing.T) {
	t.Parallel()

	tgz, sri, hexSum := makePnpmTarball(t, "12.6.0")
	var hits atomic.Int32
	var badIntegrity atomic.Bool
	srv := newFakeRegistry(t, map[string]fakeTarball{
		"12.6.0": {data: tgz, sri: sri},
	}, &badIntegrity, &hits)
	defer srv.Close()

	appDir := t.TempDir()
	mustWriteFile(t, filepath.Join(appDir, "package.json"), `{"packageManager":"pnpm@12.6.0+sha512.`+hexSum+`"}`)
	layersDir := t.TempDir()

	ctx := libcnb.BuildContext{
		ApplicationPath: appDir,
		Buildpack:       libcnb.Buildpack{Metadata: map[string]any{"default-version": "12.6.0"}},
		Layers:          libcnb.Layers{Path: layersDir},
		Logger:          log.NewDiscard(),
		Plan: libcnb.BuildpackPlan{
			Entries: []libcnb.BuildpackPlanEntry{
				{Name: "pnpm", Metadata: map[string]any{
					"build":          true,
					"version":        "12.6.0",
					"version-source": pkgmanager.SourcePackageManager,
				}},
			},
		},
		Platform: libcnb.Platform{Environment: map[string]string{"BP_PNPM_REGISTRY_URL": srv.URL}},
	}

	badIntegrity.Store(true)
	if _, err := internal.Build(ctx); err == nil {
		t.Fatal("expected SRI integrity mismatch error")
	}

	badIntegrity.Store(false)
	badHex := "0" + hexSum[1:]
	if hexSum[0] == '0' {
		badHex = "1" + hexSum[1:]
	}
	mustWriteFile(t, filepath.Join(appDir, "package.json"), `{"packageManager":"pnpm@12.6.0+sha512.`+badHex+`"}`)
	if _, err := internal.Build(ctx); err == nil {
		t.Fatal("expected packageManager sha512 mismatch error")
	}

	mustWriteFile(t, filepath.Join(appDir, "package.json"), `{"packageManager":"pnpm@v12.6.0+sha512.`+badHex+`"}`)
	if _, err := internal.Build(ctx); err == nil {
		t.Fatal("expected pnpm@v12.6.0+sha512 mismatch error")
	}

	mustWriteFile(t, filepath.Join(appDir, "package.json"), `{"packageManager":"pnpm@12.6.0+sha512.`+hexSum+`"}`)
	hits.Store(0)
	res, err := internal.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Layers) != 1 || !res.Layers[0].Build || res.Layers[0].Launch || !res.Layers[0].Cache {
		t.Fatalf("unexpected layers result: %+v", res.Layers)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 HTTP requests on cache miss, got %d", hits.Load())
	}
	if res.Layers[0].BuildEnvironment["npm_config_manage_package_manager_versions.default"] != "false" {
		t.Fatalf("expected npm_config_manage_package_manager_versions default=false, got %+v",
			res.Layers[0].BuildEnvironment)
	}
	assertInstalledPnpm(t, res.Layers[0])

	tomlContent := fmt.Sprintf(
		"[types]\nbuild = true\ncache = true\nlaunch = false\n\n"+
			"[metadata]\nversion = %q\nspec = %q\nintegrity = %q\n",
		"12.6.0", "12.6.0", sri,
	)
	mustWriteFile(t, filepath.Join(layersDir, "pnpm.toml"), tomlContent)
	hits.Store(0)
	resCached, err := internal.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests on cache hit, got %d", hits.Load())
	}
	if resCached.Layers[0].Metadata["version"] != "12.6.0" {
		t.Fatalf("unexpected cached metadata: %+v", resCached.Layers[0].Metadata)
	}

	mustWriteFile(t, filepath.Join(appDir, "package.json"), `{"packageManager":"pnpm@12.6.0+sha512.`+badHex+`"}`)
	if _, err = internal.Build(ctx); err == nil {
		t.Fatal("expected changed sha512 hash to invalidate cached layer and fail verification")
	}
}

func TestBuildSemverRangeAndCache(t *testing.T) {
	t.Parallel()

	tgz11, sri11, _ := makePnpmTarball(t, "11.14.0")
	tgz12, sri12, _ := makePnpmTarball(t, "12.5.0")
	tgzPre, sriPre, _ := makePnpmTarball(t, "12.6.0-beta.1")
	tgz13, sri13, _ := makePnpmTarball(t, "13.0.0")

	var hits atomic.Int32
	var badIntegrity atomic.Bool
	srv := newFakeRegistry(t, map[string]fakeTarball{
		"11.14.0":       {data: tgz11, sri: sri11},
		"12.5.0":        {data: tgz12, sri: sri12},
		"12.6.0-beta.1": {data: tgzPre, sri: sriPre},
		"13.0.0":        {data: tgz13, sri: sri13},
	}, &badIntegrity, &hits)
	defer srv.Close()

	appDir := t.TempDir()
	mustWriteFile(
		t,
		filepath.Join(appDir, "package.json"),
		`{"devEngines":{"packageManager":{"name":"pnpm","version":">=11.0.0 <13.0.0"}}}`,
	)
	layersDir := t.TempDir()

	ctx := libcnb.BuildContext{
		ApplicationPath: appDir,
		Buildpack:       libcnb.Buildpack{Metadata: map[string]any{"default-version": "12.6.0"}},
		Layers:          libcnb.Layers{Path: layersDir},
		Logger:          log.NewDiscard(),
		Plan: libcnb.BuildpackPlan{
			Entries: []libcnb.BuildpackPlanEntry{
				{Name: "pnpm", Metadata: map[string]any{
					"build":          true,
					"version":        ">=11.0.0 <13.0.0",
					"version-source": pkgmanager.SourceDevEngines,
				}},
			},
		},
		Platform: libcnb.Platform{Environment: map[string]string{"BP_PNPM_REGISTRY_URL": srv.URL}},
	}

	res, err := internal.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Layers[0].Metadata["version"] != "12.5.0" {
		t.Fatalf("expected highest non-prerelease 12.5.0, got %+v", res.Layers[0].Metadata)
	}
	assertInstalledPnpm(t, res.Layers[0])

	tomlContent := fmt.Sprintf(
		"[types]\nbuild = true\ncache = true\nlaunch = false\n\n"+
			"[metadata]\nversion = %q\nspec = %q\nintegrity = %q\n",
		"12.5.0", ">=11.0.0 <13.0.0", sri12,
	)
	mustWriteFile(t, filepath.Join(layersDir, "pnpm.toml"), tomlContent)
	hits.Store(0)
	if _, err = internal.Build(ctx); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests on range cache hit, got %d", hits.Load())
	}
}
