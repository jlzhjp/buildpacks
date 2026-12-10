import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { prepareRuntime } from './prepare-runtime.mts';

function main(): void {
  const layersDir = process.env.CNB_LAYERS_DIR || process.argv[2];
  if (!layersDir) throw new Error('Missing CNB_LAYERS_DIR');
  const filter = process.env.BP_PNPM_FILTER;
  if (!filter) throw new Error('Set BP_PNPM_FILTER');

  const resolvedLayersDir = path.resolve(layersDir);

  const storeLayer = path.join(resolvedLayersDir, 'store');
  fs.mkdirSync(storeLayer, { recursive: true });
  fs.writeFileSync(`${storeLayer}.toml`, '[types]\nbuild = false\ncache = true\nlaunch = false\n');

  const env: NodeJS.ProcessEnv = {
    ...process.env,
    CI: 'true',
  };

  execFileSync(
    'pnpm',
    ['--filter', `${filter}...`, 'install', '--store-dir', storeLayer, '--frozen-lockfile', '--prod=false'],
    { env, stdio: 'inherit' },
  );
  execFileSync('pnpm', ['--filter', filter, 'build'], { env, stdio: 'inherit' });

  const selectedFile = path.join(resolvedLayersDir, 'selected.json');
  const selectedJson = execFileSync('pnpm', ['--filter', filter, 'list', '--depth', '-1', '--json'], {
    env,
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'inherit'],
  });
  fs.writeFileSync(selectedFile, selectedJson);

  prepareRuntime(path.join(resolvedLayersDir, 'launch.toml'), selectedFile);
}

if (process.argv[1] && pathToFileURL(path.resolve(process.argv[1])).href === import.meta.url) {
  main();
}
