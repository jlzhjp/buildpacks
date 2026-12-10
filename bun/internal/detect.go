package internal

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/buildpacks/libcnb/v2"
	"github.com/jlzhjp/buildpacks/internal/pkgmanager"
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
	spec, err := pkgmanager.Resolve(appDir, bunDependency)
	return err == nil && spec.Found
}

// Detect always provides bun and adds a standalone build+launch plan when Bun markers are present.
func Detect(context libcnb.DetectContext) (libcnb.DetectResult, error) {
	getenv := envGetter(context.Platform.Environment)
	plans := []libcnb.BuildPlan{
		{
			Provides: []libcnb.BuildPlanProvide{{Name: bunDependency}},
		},
	}

	if hasBunMarker(context.ApplicationPath, getenv) {
		meta := map[string]any{
			"build":  true,
			"launch": true,
		}
		if ver, source, err := resolveVersionWithSource(context.ApplicationPath, getenv); err == nil && ver != "" {
			meta["version"] = ver
			meta["version-source"] = source
		}

		plans = append(plans, libcnb.BuildPlan{
			Provides: []libcnb.BuildPlanProvide{{Name: bunDependency}},
			Requires: []libcnb.BuildPlanRequire{
				{
					Name:     bunDependency,
					Metadata: meta,
				},
			},
		})
	}

	return libcnb.DetectResult{
		Pass:  true,
		Plans: plans,
	}, nil
}
