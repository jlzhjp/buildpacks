package internal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/buildpacks/libcnb/v2"
)

const bunDependency = "bun"

func envGetter(env map[string]string) func(string) string {
	return func(key string) string {
		if v, ok := env[key]; ok {
			return v
		}
		return os.Getenv(key)
	}
}

func hasBunMarker(appDir string, getenv func(string) string) bool {
	if strings.TrimSpace(getenv("BP_BUN_VERSION")) != "" {
		return true
	}
	for _, name := range []string{"bun.lock", "bun.lockb", "bunfig.toml"} {
		if _, err := os.Stat(filepath.Join(appDir, name)); err == nil {
			return true
		}
	}
	data, err := os.ReadFile(filepath.Join(appDir, "package.json"))
	if err != nil {
		return false
	}
	var pkg struct {
		PackageManager string `json:"packageManager"`
	}
	if unmarshalErr := json.Unmarshal(data, &pkg); unmarshalErr != nil {
		return false
	}
	return strings.HasPrefix(pkg.PackageManager, "bun@")
}

// Detect always provides bun and adds a standalone build+launch plan when Bun markers are present.
func Detect(context libcnb.DetectContext) (libcnb.DetectResult, error) {
	plans := []libcnb.BuildPlan{
		{
			Provides: []libcnb.BuildPlanProvide{{Name: bunDependency}},
		},
	}

	if hasBunMarker(context.ApplicationPath, envGetter(context.Platform.Environment)) {
		plans = append(plans, libcnb.BuildPlan{
			Provides: []libcnb.BuildPlanProvide{{Name: bunDependency}},
			Requires: []libcnb.BuildPlanRequire{
				{
					Name: bunDependency,
					Metadata: map[string]any{
						"build":  true,
						"launch": true,
					},
				},
			},
		})
	}

	return libcnb.DetectResult{
		Pass:  true,
		Plans: plans,
	}, nil
}
