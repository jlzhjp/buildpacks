import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

export function removeNodeModules(dir: string): void {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (!entry.isDirectory()) continue;
    const full = path.join(dir, entry.name);
    if (entry.name === 'node_modules') fs.rmSync(full, { recursive: true, force: true });
    else removeNodeModules(full);
  }
}

function main(): void {
  const layersDir = process.env.CNB_LAYERS_DIR || process.argv[2];
  if (!layersDir) throw new Error('Missing CNB_LAYERS_DIR');
  const resolvedLayersDir = path.resolve(layersDir);

  const storeLayer = path.join(resolvedLayersDir, 'store');
  fs.mkdirSync(storeLayer, { recursive: true });
  fs.writeFileSync(`${storeLayer}.toml`, '[types]\nbuild = false\ncache = true\nlaunch = false\n');

  const env: NodeJS.ProcessEnv = {
    ...process.env,
    CI: 'true',
  };

  execFileSync('pnpm', ['install', '--store-dir', storeLayer, '--frozen-lockfile', '--prod=false'], {
    env,
    stdio: 'inherit',
  });
  execFileSync('pnpm', ['run', process.env.BP_PNPM_BUILD_SCRIPT || 'build'], {
    env,
    stdio: 'inherit',
  });

  // Only generated assets are needed by the subsequent Go build.
  removeNodeModules(process.cwd());
}

if (process.argv[1] && pathToFileURL(path.resolve(process.argv[1])).href === import.meta.url) {
  main();
}
