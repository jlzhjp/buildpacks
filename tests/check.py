"""Check buildpack metadata, detection, and node-app runtime preparation."""

import json
import pathlib
import subprocess
import tempfile
import tomllib

root = pathlib.Path(__file__).resolve().parents[1]
manifests = {
    name: tomllib.loads((root / name / "buildpack.toml").read_text())
    for name in ("pnpm-assets", "go-web", "node-app")
}
for name, manifest in manifests.items():
    assert manifest["buildpack"]["id"].startswith("aliceworks/"), f"{name} missing aliceworks/ prefix"

component = manifests["pnpm-assets"]
composite = manifests["go-web"]
package = tomllib.loads((root / "go-web/package.toml").read_text())
group = composite["order"][0]["group"]
assert group[1]["id"] == component["buildpack"]["id"]
assert group[1]["version"] == component["buildpack"]["version"]
assert package["dependencies"][0]["uri"] == "docker://paketobuildpacks/node-engine:" + group[0]["version"]
assert package["dependencies"][1]["uri"].endswith("/pnpm-assets:" + group[1]["version"])
assert package["dependencies"][2]["uri"] == "docker://paketobuildpacks/go:" + group[2]["version"]

with tempfile.TemporaryDirectory() as directory:
    app = pathlib.Path(directory)
    plan = app / "plan.toml"
    detect = root / "pnpm-assets/bin/detect"
    assert subprocess.run([detect, directory, plan], cwd=app).returncode == 100
    (app / "package.json").write_text("{}")
    assert subprocess.run([detect, directory, plan], cwd=app).returncode == 100
    (app / "pnpm-lock.yaml").touch()
    subprocess.run([detect, directory, plan], cwd=app, check=True)
    requirements = tomllib.loads(plan.read_text())["requires"]
    assert {item["name"] for item in requirements} == {"node", "npm"}
    assert all(item["metadata"] == {"build": True, "launch": False} for item in requirements)

with tempfile.TemporaryDirectory() as directory:
    base = pathlib.Path(directory)
    app = base / "app"
    package_dir = app / "apps/example"
    (package_dir / "dist/node_modules").mkdir(parents=True)
    (package_dir / "dist/main.mjs").write_text("")
    (package_dir / "dist/migrate.mjs").write_text("")
    (package_dir / "dist/node_modules/runtime").write_text("runtime")
    (app / "src").mkdir()
    (app / "src/private").write_text("source")
    (app / "node_modules").mkdir()
    (app / "node_modules/dev").write_text("dev")

    metadata = {
        "scripts": {"buildpack:main": "node apps/example/dist/main.mjs", "buildpack:migrate": "node apps/example/dist/migrate.mjs"},
        "buildpack": {"include": ["../outside"]},
    }
    (package_dir / "package.json").write_text(json.dumps(metadata))
    selected, launch = base / "selected.json", base / "launch.toml"
    selected.write_text(json.dumps([{"path": str(package_dir)}]))
    script = root / "node-app/lib/prepare-runtime.cjs"

    assert subprocess.run(["node", script, launch, selected], cwd=app, capture_output=True).returncode != 0
    assert (app / "src/private").exists()
    metadata["buildpack"]["include"] = ["apps/example/dist"]
    (package_dir / "package.json").write_text(json.dumps(metadata))
    subprocess.run(["node", script, launch, selected], cwd=app, check=True)

    processes = tomllib.loads(launch.read_text())["processes"]
    assert [(p["type"], p["default"]) for p in processes] == [("main", True), ("migrate", False)]
    assert processes[1]["command"] == ["node", "apps/example/dist/migrate.mjs"]
    assert (package_dir / "dist/node_modules/runtime").exists()
    assert not (app / "src").exists() and not (app / "node_modules").exists() and not (package_dir / "package.json").exists()

print("All buildpack checks passed")
