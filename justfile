default:
    @just --list

check:
    bash -n pnpm-assets/bin/detect pnpm-assets/bin/build node-app/bin/detect node-app/bin/build
    python3 tests/check.py

package:
    pack buildpack package aliceworks/pnpm-assets:0.1.3 --config pnpm-assets/package.toml --target linux/amd64 --target linux/arm64
    pack buildpack package aliceworks/go-web:0.1.4 --config go-web/package.toml --target linux/amd64 --target linux/arm64
    pack buildpack package aliceworks/node-app:0.1.4 --config node-app/package.toml --target linux/amd64 --target linux/arm64

publish registry:
    pack buildpack package {{quote(registry + "/pnpm-assets:0.1.3")}} --config pnpm-assets/package.toml --target linux/amd64 --target linux/arm64 --publish
    pack buildpack package {{quote(registry + "/go-web:0.1.4")}} --config go-web/package.toml --target linux/amd64 --target linux/arm64 --publish
    pack buildpack package {{quote(registry + "/node-app:0.1.4")}} --config node-app/package.toml --target linux/amd64 --target linux/arm64 --publish
