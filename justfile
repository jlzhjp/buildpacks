default:
    @just --list

check:
    bash -n pnpm-assets/bin/detect pnpm-assets/bin/build node-app/bin/detect node-app/bin/build
    npm run typecheck
    python3 tests/check.py
    go test ./...

version component:
    @python3 -c 'import sys, tomllib; print(tomllib.load(open(sys.argv[1], "rb"))["buildpack"]["version"])' "{{component}}/buildpack.toml"

build-go component arch:
    mkdir -p .build/{{component}}/linux-{{arch}}/bin
    CGO_ENABLED=0 GOOS=linux GOARCH={{arch}} go build -trimpath -ldflags="-s -w" -o .build/{{component}}/linux-{{arch}}/bin/main ./{{component}}/cmd/main
    ln -sf main .build/{{component}}/linux-{{arch}}/bin/detect
    ln -sf main .build/{{component}}/linux-{{arch}}/bin/build
    cp {{component}}/buildpack.toml .build/{{component}}/linux-{{arch}}/buildpack.toml

package:
    #!/usr/bin/env bash
    set -euo pipefail
    for c in pnpm-assets go-web node-app; do
        v=$({{just_executable()}} version "$c")
        pack buildpack package "aliceworks/$c:$v" --config "$c/package.toml" --target linux/amd64 --target linux/arm64
    done
    host_arch=$(go env GOARCH)
    for c in pnpm bun bun-app bun-external; do
        v=$({{just_executable()}} version "$c")
        {{just_executable()}} build-go "$c" "$host_arch"
        pack buildpack package "aliceworks/$c:$v" --path ".build/$c/linux-$host_arch" --target "linux/$host_arch"
    done

[positional-arguments]
publish-one component registry *flags:
    #!/usr/bin/env bash
    set -euo pipefail
    component="$1"
    registry="$2"
    shift 2
    case "$component" in
        pnpm|pnpm-assets|go-web|node-app|bun|bun-app|bun-external) ;;
        *) echo "Unknown buildpack: $component" >&2; exit 1 ;;
    esac
    v=$({{just_executable()}} version "$component")
    if [[ "$component" == "pnpm" || "$component" == "bun" || "$component" == "bun-app" || "$component" == "bun-external" ]]; then
        for arch in amd64 arm64; do
            {{just_executable()}} build-go "$component" "$arch"
            pack buildpack package "$registry/$component:$v-$arch" \
                --path ".build/$component/linux-$arch" \
                --target "linux/$arch" \
                "$@" \
                --publish
        done
        docker buildx imagetools create -t "$registry/$component:$v" \
            "$registry/$component:$v-amd64" \
            "$registry/$component:$v-arm64"
    else
        pack buildpack package "$registry/$component:$v" \
            --config "$component/package.toml" \
            --target linux/amd64 \
            --target linux/arm64 \
            "$@" \
            --publish
    fi

publish registry:
    #!/usr/bin/env bash
    set -euo pipefail
    for c in pnpm pnpm-assets go-web node-app bun bun-app bun-external; do
        {{just_executable()}} publish-one "$c" {{quote(registry)}}
    done
