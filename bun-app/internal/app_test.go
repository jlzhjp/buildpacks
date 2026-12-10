package internal_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/buildpacks/libcnb/v2"
	"github.com/buildpacks/libcnb/v2/log"
	"github.com/jlzhjp/buildpacks/bun-app/internal"
)

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustMkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func assertExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected %s to exist: %v", path, err)
	}
}

func assertNotExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be deleted", path)
	}
}

func TestDetect(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	ctx := libcnb.DetectContext{ApplicationPath: dir, Logger: log.NewDiscard()}

	if res, err := internal.Detect(ctx); err != nil || res.Pass {
		t.Fatalf("expected fail without package.json/lockfile, got %+v err=%v", res, err)
	}

	mustWriteFile(t, filepath.Join(dir, "package.json"), `{"scripts":{"build":"bun build"}}`)
	mustWriteFile(t, filepath.Join(dir, "bun.lock"), "{}")
	if res, err := internal.Detect(ctx); err != nil || res.Pass {
		t.Fatalf("expected fail without buildpack:main or BP_BUN_FILTER, got %+v err=%v", res, err)
	}

	ctx.Platform.Environment = map[string]string{"BP_BUN_FILTER": "api"}
	res, err := internal.Detect(ctx)
	if err != nil || !res.Pass || len(res.Plans) != 1 || len(res.Plans[0].Requires) != 1 {
		t.Fatalf("expected pass with BP_BUN_FILTER, got %+v err=%v", res, err)
	}
	req := res.Plans[0].Requires[0]
	if req.Name != "bun" || req.Metadata["build"] != true || req.Metadata["launch"] != true {
		t.Fatalf("unexpected requirement: %+v", req)
	}

	ctx.Platform.Environment = nil
	mustWriteFile(t, filepath.Join(dir, "package.json"), `{"scripts":{"buildpack:main":"bun dist/main.js"}}`)
	if rootRes, rootErr := internal.Detect(ctx); rootErr != nil || !rootRes.Pass {
		t.Fatalf("expected pass for root buildpack:main, got %+v err=%v", rootRes, rootErr)
	}
}

func TestResolveSelectedPackage(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	got, err := internal.ResolveSelectedPackage(dir, "")
	if err != nil || got != dir {
		t.Fatalf("empty filter = (%q,%v), want %q", got, err, dir)
	}

	mustWriteFile(t, filepath.Join(dir, "package.json"), `{"workspaces":{"packages":["apps/*","!apps/ignored"]}}`)
	serverDir := filepath.Join(dir, "apps/server")
	ignoredDir := filepath.Join(dir, "apps/ignored")
	mustMkdirAll(t, serverDir)
	mustMkdirAll(t, ignoredDir)
	mustWriteFile(t, filepath.Join(serverDir, "package.json"), `{"name":"@app/server"}`)
	mustWriteFile(t, filepath.Join(ignoredDir, "package.json"), `{"name":"@app/ignored"}`)

	for _, filter := range []string{"@app/server", "apps/server", "./apps/server/"} {
		selected, selErr := internal.ResolveSelectedPackage(dir, filter)
		if selErr != nil || selected != serverDir {
			t.Fatalf("ResolveSelectedPackage(%q) = (%q,%v), want %q", filter, selected, selErr, serverDir)
		}
	}

	if _, ignErr := internal.ResolveSelectedPackage(dir, "@app/ignored"); ignErr == nil {
		t.Fatal("expected negated workspace to be excluded")
	}
	if _, missErr := internal.ResolveSelectedPackage(dir, "missing"); missErr == nil {
		t.Fatal("expected error for unknown package")
	}
}

func setupRuntimeFixture(t *testing.T) (string, string) {
	t.Helper()

	app := t.TempDir()
	pkgDir := filepath.Join(app, "apps/example")
	for _, rel := range []string{"apps/example/dist/node_modules", "apps/example/public", "src", "node_modules"} {
		mustMkdirAll(t, filepath.Join(app, rel))
	}
	for rel, content := range map[string]string{
		"apps/example/dist/main.js":              "",
		"apps/example/dist/migrate.js":           "",
		"apps/example/dist/node_modules/runtime": "runtime",
		"apps/example/public/app.css":            "body{}",
		"src/private":                            "source",
		"node_modules/dev":                       "dev",
	} {
		mustWriteFile(t, filepath.Join(app, rel), content)
	}
	if err := os.Symlink(
		filepath.Join(app, "apps/example/dist/main.js"),
		filepath.Join(app, "apps/example/dist/link.js"),
	); err != nil {
		t.Fatal(err)
	}
	return app, pkgDir
}

func TestPrepareRuntimeRejectsUnsafePaths(t *testing.T) {
	t.Parallel()

	app, pkgDir := setupRuntimeFixture(t)
	pkgFile := filepath.Join(pkgDir, "package.json")

	mustWriteFile(
		t,
		pkgFile,
		`{"scripts":{"buildpack:main":"bun apps/example/dist/main.js"},"buildpack":{"include":["../outside"]}}`,
	)
	if _, err := internal.PrepareRuntime(app, pkgDir); err == nil {
		t.Fatal("expected traversal error")
	}
	assertExists(t, filepath.Join(app, "src/private"))

	mustWriteFile(
		t,
		pkgFile,
		`{"scripts":{"buildpack:main":"bun apps/example/dist/link.js"},"buildpack":{"include":["apps/example/dist"]}}`,
	)
	if _, err := internal.PrepareRuntime(app, pkgDir); err == nil {
		t.Fatal("expected symlink entrypoint error")
	}
	assertExists(t, filepath.Join(app, "src/private"))
}

func TestPrepareRuntime(t *testing.T) {
	t.Parallel()

	app, pkgDir := setupRuntimeFixture(t)
	validPkg := `{"scripts":{"buildpack:main":"bun apps/example/dist/main.js","buildpack:migrate":"bun apps/example/dist/migrate.js"},"buildpack":{"include":["apps/example/dist","apps/example/public/"]}}`
	mustWriteFile(t, filepath.Join(pkgDir, "package.json"), validPkg)

	procs, err := internal.PrepareRuntime(app, pkgDir)
	if err != nil {
		t.Fatal(err)
	}
	want := []libcnb.Process{
		{Type: "main", Command: []string{"bun", "apps/example/dist/main.js"}, Default: true},
		{Type: "migrate", Command: []string{"bun", "apps/example/dist/migrate.js"}, Default: false},
	}
	if !reflect.DeepEqual(procs, want) {
		t.Fatalf("processes = %+v, want %+v", procs, want)
	}

	assertExists(t, filepath.Join(app, "apps/example/dist/node_modules/runtime"))
	assertExists(t, filepath.Join(app, "apps/example/public/app.css"))
	assertNotExists(t, filepath.Join(app, "src"))
	assertNotExists(t, filepath.Join(app, "node_modules"))
	assertNotExists(t, filepath.Join(app, "apps/example/package.json"))
}
