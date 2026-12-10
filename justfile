pnpm_assets_version := `python3 -c 'import tomllib; print(tomllib.load(open("pnpm-assets/buildpack.toml", "rb"))["buildpack"]["version"], end="")'`
go_web_version := `python3 -c 'import tomllib; print(tomllib.load(open("go-web/buildpack.toml", "rb"))["buildpack"]["version"], end="")'`
node_app_version := `python3 -c 'import tomllib; print(tomllib.load(open("node-app/buildpack.toml", "rb"))["buildpack"]["version"], end="")'`

default:
    @just --list

check:
    bash -n pnpm-assets/bin/detect pnpm-assets/bin/build node-app/bin/detect node-app/bin/build
    python3 tests/check.py

package:
    pack buildpack package aliceworks/pnpm-assets:{{pnpm_assets_version}} --config pnpm-assets/package.toml --target linux/amd64 --target linux/arm64
    pack buildpack package aliceworks/go-web:{{go_web_version}} --config go-web/package.toml --target linux/amd64 --target linux/arm64
    pack buildpack package aliceworks/node-app:{{node_app_version}} --config node-app/package.toml --target linux/amd64 --target linux/arm64

publish registry:
    pack buildpack package {{quote(registry + "/pnpm-assets:" + pnpm_assets_version)}} --config pnpm-assets/package.toml --target linux/amd64 --target linux/arm64 --publish
    pack buildpack package {{quote(registry + "/go-web:" + go_web_version)}} --config go-web/package.toml --target linux/amd64 --target linux/arm64 --publish
    pack buildpack package {{quote(registry + "/node-app:" + node_app_version)}} --config node-app/package.toml --target linux/amd64 --target linux/arm64 --publish
