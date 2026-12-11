package internal

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/buildpacks/libcnb/v2"
)

func envGetter(env map[string]string) func(string) string {
	return func(key string) string {
		if v, ok := env[key]; ok {
			return v
		}
		return os.Getenv(key)
	}
}

func parseExternalList(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	return normalizeExternalDeps(fields)
}

func normalizeExternalDeps(deps []string) []string {
	seen := make(map[string]struct{}, len(deps))
	out := make([]string, 0, len(deps))
	for _, dep := range deps {
		trimmed := strings.TrimSpace(dep)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	slices.Sort(out)
	return out
}

type rootPackageJSON struct {
	TrustedDependencies []string          `json:"trustedDependencies,omitempty"`
	Overrides           map[string]string `json:"overrides,omitempty"`
	Buildpack           struct {
		External []string `json:"external"`
	} `json:"buildpack"`
}

func readRootPackageJSON(appDir string) (rootPackageJSON, error) {
	data, err := os.ReadFile(filepath.Join(appDir, "package.json"))
	if err != nil {
		return rootPackageJSON{}, fmt.Errorf("read package.json: %w", err)
	}
	var pkg rootPackageJSON
	if unmarshalErr := json.Unmarshal(data, &pkg); unmarshalErr != nil {
		return rootPackageJSON{}, fmt.Errorf("parse package.json: %w", unmarshalErr)
	}
	return pkg, nil
}

// ResolveExternalDeps returns the deduplicated, sorted list of external dependencies.
// BP_BUN_EXTERNAL_DEPS overrides buildpack.external in package.json when non-empty.
func ResolveExternalDeps(appDir string, getenv func(string) string) ([]string, error) {
	if raw := strings.TrimSpace(getenv("BP_BUN_EXTERNAL_DEPS")); raw != "" {
		return parseExternalList(raw), nil
	}
	pkg, err := readRootPackageJSON(appDir)
	if err != nil {
		return nil, err
	}
	return normalizeExternalDeps(pkg.Buildpack.External), nil
}

// Detect passes when bun.lock and package.json exist and at least one external dependency is configured.
func Detect(context libcnb.DetectContext) (libcnb.DetectResult, error) {
	lockPath := filepath.Join(context.ApplicationPath, "bun.lock")
	if _, err := os.Stat(lockPath); errors.Is(err, os.ErrNotExist) {
		return libcnb.DetectResult{Pass: false}, nil
	}
	pkgPath := filepath.Join(context.ApplicationPath, "package.json")
	if _, err := os.Stat(pkgPath); errors.Is(err, os.ErrNotExist) {
		return libcnb.DetectResult{Pass: false}, nil
	}

	getenv := envGetter(context.Platform.Environment)
	deps, err := ResolveExternalDeps(context.ApplicationPath, getenv)
	if err != nil {
		return libcnb.DetectResult{}, err
	}
	if len(deps) == 0 {
		return libcnb.DetectResult{Pass: false}, nil
	}

	return libcnb.DetectResult{
		Pass: true,
		Plans: []libcnb.BuildPlan{
			{
				Requires: []libcnb.BuildPlanRequire{
					{
						Name: "bun",
						Metadata: map[string]any{
							"build": true,
						},
					},
				},
			},
		},
	}, nil
}
