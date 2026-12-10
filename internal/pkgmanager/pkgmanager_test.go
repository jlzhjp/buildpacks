package pkgmanager_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jlzhjp/buildpacks/internal/pkgmanager"
)

func writePackageJSON(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestResolveMissingPackageJSON(t *testing.T) {
	t.Parallel()

	spec, err := pkgmanager.Resolve(t.TempDir(), "pnpm")
	if err != nil {
		t.Fatalf("Resolve() unexpected error: %v", err)
	}
	if spec != (pkgmanager.Spec{}) {
		t.Fatalf("Resolve() = %+v, want zero Spec", spec)
	}
}

func TestResolveDevEngines(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		manager string
		body    string
		want    pkgmanager.Spec
	}{
		{
			name:    "object exact version takes precedence over packageManager",
			manager: "pnpm",
			body: `{
				"packageManager": "pnpm@10.12.1",
				"devEngines": {
					"packageManager": { "name": "pnpm", "version": "11.14.0", "onFail": "download" }
				}
			}`,
			want: pkgmanager.Spec{Found: true, Version: "11.14.0", Source: pkgmanager.SourceDevEngines},
		},
		{
			name:    "object range",
			manager: "pnpm",
			body:    `{"devEngines":{"packageManager":{"name":"pnpm","version":">=11.0.0 <13.0.0"}}}`,
			want:    pkgmanager.Spec{Found: true, Version: ">=11.0.0 <13.0.0", Source: pkgmanager.SourceDevEngines},
		},
		{
			name:    "object omitted version",
			manager: "bun",
			body:    `{"devEngines":{"packageManager":{"name":"bun"}}}`,
			want:    pkgmanager.Spec{Found: true, Version: "", Source: pkgmanager.SourceDevEngines},
		},
		{
			name:    "array matching entry",
			manager: "pnpm",
			body: `{
				"devEngines": {
					"packageManager": [
						{ "name": "npm", "version": ">=10.0.0" },
						{ "name": "pnpm", "version": "^12.0.0" }
					]
				}
			}`,
			want: pkgmanager.Spec{Found: true, Version: "^12.0.0", Source: pkgmanager.SourceDevEngines},
		},
		{
			name:    "array non-matching does not fall back to packageManager",
			manager: "pnpm",
			body: `{
				"packageManager": "pnpm@10.12.1",
				"devEngines": {
					"packageManager": [
						{ "name": "yarn", "version": "4.5.0" },
						{ "name": "npm", "version": "10.0.0" }
					]
				}
			}`,
			want: pkgmanager.Spec{Found: false, OtherManager: "yarn"},
		},
		{
			name:    "null falls back to packageManager",
			manager: "pnpm",
			body:    `{"packageManager":"pnpm@10.12.1","devEngines":{"packageManager":null}}`,
			want:    pkgmanager.Spec{Found: true, Version: "10.12.1", Source: pkgmanager.SourcePackageManager},
		},
		{
			name:    "empty array falls back to packageManager",
			manager: "pnpm",
			body:    `{"packageManager":"pnpm@10.12.1","devEngines":{"packageManager":[]}}`,
			want:    pkgmanager.Spec{Found: true, Version: "10.12.1", Source: pkgmanager.SourcePackageManager},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := writePackageJSON(t, tc.body)
			got, err := pkgmanager.Resolve(dir, tc.manager)
			if err != nil || got != tc.want {
				t.Fatalf("Resolve() = (%+v, %v), want (%+v, nil)", got, err, tc.want)
			}
		})
	}
}

func TestResolveLegacyPackageManager(t *testing.T) {
	t.Parallel()

	validHex := strings.Repeat("a1", 64)
	dir := writePackageJSON(t, `{"packageManager":"pnpm@10.12.1+sha512.`+validHex+`"}`)
	got, err := pkgmanager.Resolve(dir, "pnpm")
	want := pkgmanager.Spec{
		Found:     true,
		Version:   "10.12.1",
		SHA512Hex: validHex,
		Source:    pkgmanager.SourcePackageManager,
	}
	if err != nil || got != want {
		t.Fatalf("Resolve() = (%+v, %v), want (%+v, nil)", got, err, want)
	}

	dirOther := writePackageJSON(t, `{"packageManager":"npm@10.9.0"}`)
	gotOther, err := pkgmanager.Resolve(dirOther, "pnpm")
	wantOther := pkgmanager.Spec{Found: false, OtherManager: "npm"}
	if err != nil || gotOther != wantOther {
		t.Fatalf("Resolve() = (%+v, %v), want (%+v, nil)", gotOther, err, wantOther)
	}
}

func TestResolveErrors(t *testing.T) {
	t.Parallel()

	badCases := []struct {
		name string
		body string
	}{
		{"invalid json", `{`},
		{"devEngines string", `{"devEngines":{"packageManager":"pnpm@12.0.0"}}`},
		{"devEngines empty object", `{"devEngines":{"packageManager":{}}}`},
		{"devEngines array empty name", `{"devEngines":{"packageManager":[{"name":""}]}}`},
		{"packageManager missing @", `{"packageManager":"pnpm"}`},
		{"packageManager missing version", `{"packageManager":"pnpm@"}`},
		{"packageManager empty version before plus", `{"packageManager":"pnpm@+sha512.abc"}`},
		{"packageManager bad sha512 len", `{"packageManager":"pnpm@10.0.0+sha512.abcd"}`},
		{"packageManager bad sha512 hex", `{"packageManager":"pnpm@10.0.0+sha512.` + strings.Repeat("z", 128) + `"}`},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := writePackageJSON(t, tc.body)
			if _, err := pkgmanager.Resolve(dir, "pnpm"); err == nil {
				t.Fatalf("expected error for %s (%s)", tc.name, tc.body)
			}
		})
	}
}
