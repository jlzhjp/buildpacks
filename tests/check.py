"""Check buildpack metadata, detection, TypeScript modules, and node-app runtime preparation."""

import json
import os
import pathlib
import subprocess
import tempfile
import tomllib

root = pathlib.Path(__file__).resolve().parents[1]
manifests = {
    name: tomllib.loads((root / name / "buildpack.toml").read_text())
    for name in ("pnpm-assets", "go-web", "node-app", "bun", "bun-app")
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
    env = {**os.environ, "CNB_BUILD_PLAN_PATH": str(plan)}

    pnpm_detect = root / "pnpm-assets/bin/detect"
    node_detect = root / "node-app/bin/detect"

    assert subprocess.run([pnpm_detect], check=False, cwd=app, env=env).returncode == 100
    (app / "package.json").write_text("{}")
    assert subprocess.run([pnpm_detect], check=False, cwd=app, env=env).returncode == 100
    (app / "pnpm-lock.yaml").touch()
    subprocess.run([pnpm_detect], cwd=app, env=env, check=True)
    pnpm_reqs = tomllib.loads(plan.read_text())["requires"]
    assert {item["name"] for item in pnpm_reqs} == {"node", "npm"}
    assert all(item["metadata"] == {"build": True, "launch": False} for item in pnpm_reqs)

    assert subprocess.run([node_detect], check=False, cwd=app, env=env).returncode == 100
    subprocess.run([node_detect], cwd=app, env={**env, "BP_PNPM_FILTER": "example"}, check=True)
    node_reqs = {item["name"]: item["metadata"] for item in tomllib.loads(plan.read_text())["requires"]}
    assert node_reqs == {
        "node": {"build": True, "launch": True},
        "npm": {"build": True, "launch": False},
    }

ts_check = """
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

for (const rel of ['pnpm-assets/lib/build.mts', 'node-app/lib/build.mts']) {
  const mod = await import(pathToFileURL(path.resolve(rel)).href);
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'bp-check-'));
  try {
    fs.writeFileSync(path.join(tmp, 'package.json'), JSON.stringify({ packageManager: 'pnpm@10.12.1' }));
    assert.equal(mod.readPackageManager(tmp), 'pnpm@10.12.1');
    fs.writeFileSync(path.join(tmp, 'package.json'), JSON.stringify({ packageManager: 'pnpm@10.12.1+sha512.abc' }));
    assert.equal(mod.readPackageManager(tmp), 'pnpm@10.12.1+sha512.abc');
    for (const bad of ['pnpm@', 'pnpm@^10', 'npm@10.0.0']) {
      fs.writeFileSync(path.join(tmp, 'package.json'), JSON.stringify({ packageManager: bad }));
      assert.throws(() => mod.readPackageManager(tmp));
    }
    if (mod.removeNodeModules) {
      fs.mkdirSync(path.join(tmp, 'node_modules/pkg'), { recursive: true });
      fs.mkdirSync(path.join(tmp, 'sub/node_modules/pkg'), { recursive: true });
      fs.writeFileSync(path.join(tmp, 'sub/keep.txt'), 'ok');
      mod.removeNodeModules(tmp);
      assert.equal(fs.existsSync(path.join(tmp, 'node_modules')), false);
      assert.equal(fs.existsSync(path.join(tmp, 'sub/node_modules')), false);
      assert.equal(fs.existsSync(path.join(tmp, 'sub/keep.txt')), true);
    }
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
}
"""
subprocess.run(["node", "--input-type=module", "-e", ts_check], cwd=root, check=True)

with tempfile.TemporaryDirectory() as directory:
    base = pathlib.Path(directory)
    app = base / "app"
    package_dir = app / "apps/example"
    (package_dir / "dist/node_modules").mkdir(parents=True)
    (package_dir / "dist/main.mjs").write_text("")
    (package_dir / "dist/migrate.mjs").write_text("")
    (package_dir / "dist/node_modules/runtime").write_text("runtime")
    (package_dir / "public").mkdir(parents=True)
    (package_dir / "public/app.css").write_text("body{}")
    (package_dir / "dist/link.mjs").symlink_to(package_dir / "dist/main.mjs")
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
    script = root / "node-app/lib/prepare-runtime.mts"

    assert subprocess.run(["node", script, launch, selected], check=False, cwd=app, capture_output=True).returncode != 0
    assert (app / "src/private").exists()

    metadata["scripts"]["buildpack:link"] = "node apps/example/dist/link.mjs"
    metadata["buildpack"]["include"] = ["apps/example/dist"]
    (package_dir / "package.json").write_text(json.dumps(metadata))
    assert subprocess.run(["node", script, launch, selected], check=False, cwd=app, capture_output=True).returncode != 0
    assert (app / "src/private").exists()

    del metadata["scripts"]["buildpack:link"]
    metadata["buildpack"]["include"] = ["apps/example/dist", "apps/example/public/"]
    (package_dir / "package.json").write_text(json.dumps(metadata))
    subprocess.run(["node", script, launch, selected], cwd=app, check=True)

    processes = tomllib.loads(launch.read_text())["processes"]
    assert [(p["type"], p["default"]) for p in processes] == [("main", True), ("migrate", False)]
    assert processes[1]["command"] == ["node", "apps/example/dist/migrate.mjs"]
    assert (package_dir / "dist/node_modules/runtime").exists()
    assert (package_dir / "public/app.css").exists()
    assert not (app / "src").exists() and not (app / "node_modules").exists() and not (package_dir / "package.json").exists()

print("All buildpack checks passed")
