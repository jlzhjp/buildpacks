# Buildpacks

Reusable Cloud Native Buildpacks under the `aliceworks/` namespace:

- `aliceworks/pnpm-assets`: installs Corepack and pnpm from `packageManager`, installs locked dependencies, runs the build script, and removes `node_modules` (`launch = false`).
- `aliceworks/go-web`: composes Paketo Node Engine, `aliceworks/pnpm-assets`, and Paketo Go so only the compiled Go binary ships at runtime.
- `aliceworks/node-app`: selects a pnpm workspace package via `BP_PNPM_FILTER`, builds it, registers `buildpack:<name>` processes, and keeps only `buildpack.include` paths.
- `aliceworks/bun`: installs and caches the Bun runtime (`bun` and `bunx`), providing it at build and/or launch via the Build Plan.
- `aliceworks/bun-app`: installs Bun dependencies, optionally selects a workspace package via `BP_BUN_FILTER`, builds, registers `buildpack:<name>` processes, and keeps only `buildpack.include` paths.

> `aliceworks/pnpm-assets` and `aliceworks/node-app` run native TypeScript build scripts and require Node.js ≥ 22.18 (for example `BP_NODE_VERSION = "24.*"`).

## `go-web` usage

In an application's `project.toml`:

```toml
[_]
schema-version = "0.2"

[io.buildpacks]
builder = "paketobuildpacks/ubuntu-resolute-builder-buildpackless"
exclude = [".git", "node_modules", "static", "dist"]

[[io.buildpacks.group]]
uri = "docker://aliceworks/go-web:0.2.0"

[[io.buildpacks.build.env]]
name = "BP_NODE_VERSION"
value = "24.*"

[[io.buildpacks.build.env]]
name = "BP_GO_BUILD_FLAGS"
value = "-tags=release -trimpath"
```

| Setting | Purpose |
| --- | --- |
| `packageManager` | Exact `pnpm@<version>` in `package.json` (required by `pnpm-assets`). |
| `BP_PNPM_BUILD_SCRIPT` | Package script to run; defaults to `build`. |
| `BP_NODE_VERSION` | Node version constraint for Paketo Node Engine. |
| `BP_GO_BUILD_FLAGS` / `BP_GO_TARGETS` | Passed through to Paketo Go. |

## `node-app` usage

Include Paketo Node Engine before `aliceworks/node-app` and set `BP_PNPM_FILTER`. Define `buildpack:main` (default) and optional `buildpack:<name>` scripts as `node <path>` commands relative to the workspace root, along with `buildpack.include` paths to retain:

```json
{
  "scripts": { "buildpack:main": "node apps/server/dist/main.mjs" },
  "buildpack": { "include": ["apps/server/dist"] }
}
```

## `bun` & `bun-app` usage

Include `aliceworks/bun` before `aliceworks/bun-app`. Version resolution checks `BP_BUN_VERSION`, `.bun-version`, `package.json` `packageManager` (`bun@<version>`), then the buildpack default.

| Setting | Purpose |
| --- | --- |
| `BP_BUN_VERSION` | Exact Bun version (e.g. `1.3.5`). |
| `BP_BUN_BASELINE` | Set to `true` on `amd64` for CPUs without AVX2. |
| `BP_BUN_LIBC` | Set to `musl` for Alpine/musl targets (auto-detected when distro is `alpine`). |
| `BP_BUN_FILTER` | Optional workspace package name or relative path for `bun-app`. |
| `BP_BUN_BUILD_SCRIPT` | Package script to run before preparing runtime; defaults to `build` if present. |

Define `buildpack:main` (default) and optional `buildpack:<name>` scripts as `bun <path>` commands relative to the workspace root, along with `buildpack.include` paths to retain:

```json
{
  "scripts": { "buildpack:main": "bun apps/server/dist/main.js" },
  "buildpack": { "include": ["apps/server/dist"] }
}
```

## Development & releases

```sh
just check
just package
```

Push a `<buildpack>/v<version>` tag matching `buildpack.toml` (e.g. `bun/v0.1.0`) to publish multi-arch images to GHCR via `.github/workflows/publish.yml`.
