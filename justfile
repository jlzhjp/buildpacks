default:
    @just --list

check:
    bash -n pnpm-assets/bin/detect pnpm-assets/bin/build node-app/bin/detect node-app/bin/build
    python3 tests/check.py
    python3 tests/node-app.py

check-image image:
    python3 tests/image.py {{quote(image)}}

package:
    pack buildpack package shared/pnpm-assets:0.1.3 --config pnpm-assets/package.toml --target linux/amd64 --target linux/arm64
    pack buildpack package shared/go-web:0.1.4 --config go-web/package.toml --target linux/amd64 --target linux/arm64
    pack buildpack package shared/node-app:0.1.4 --config node-app/package.toml --target linux/amd64 --target linux/arm64

publish registry:
    pack buildpack package {{quote(registry + "/pnpm-assets:0.1.3")}} --config pnpm-assets/package.toml --target linux/amd64 --target linux/arm64 --publish
    pack buildpack package {{quote(registry + "/go-web:0.1.4")}} --config go-web/package.toml --target linux/amd64 --target linux/arm64 --publish
    pack buildpack package {{quote(registry + "/node-app:0.1.4")}} --config node-app/package.toml --target linux/amd64 --target linux/arm64 --publish
