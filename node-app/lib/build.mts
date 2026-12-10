import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { prepareRuntime } from './prepare-runtime.mts';

export const COREPACK_VERSION = '0.36.0';
const PNPM_PACKAGE_MANAGER = /^pnpm@\d+\.\d+\.\d+([+-].+)?$/;

interface PackageManifest {
  packageManager?: unknown;
}

export function readPackageManager(cwd = process.cwd()): string {
  const pkg = JSON.parse(fs.readFileSync(path.join(cwd, 'package.json'), 'utf8')) as PackageManifest;
  if (typeof pkg.packageManager !== 'string' || !PNPM_PACKAGE_MANAGER.test(pkg.packageManager)) {
    throw new Error('Set packageManager to an exact pnpm version');
  }
  return pkg.packageManager;
}

function readCachedKey(tomlPath: string): string | null {
  if (!fs.existsSync(tomlPath)) return null;
  const match = fs.readFileSync(tomlPath, 'utf8').match(/^cache_key\s*=\s*("(?:[^"\\]|\\.)*")\s*$/m);
  return match?.[1] ? (JSON.parse(match[1]) as string) : null;
}

export function ensureCorepack(layersDir: string, packageManager: string): {
  toolLayer: string;
  corepackBin: string;
  corepackHome: string;
} {
  const toolLayer = path.join(layersDir, 'corepack');
  const toolToml = `${toolLayer}.toml`;
  const corepackBin = path.join(toolLayer, 'node_modules', '.bin');
  const cacheKey = `corepack@${COREPACK_VERSION} ${process.version} ${process.arch} ${packageManager}`;

  if (readCachedKey(toolToml) !== cacheKey || !fs.existsSync(path.join(corepackBin, 'corepack'))) {
    fs.rmSync(toolLayer, { recursive: true, force: true });
    fs.mkdirSync(toolLayer, { recursive: true });
    execFileSync(
      'npm',
      ['install', '--prefix', toolLayer, '--no-audit', '--no-fund', `corepack@${COREPACK_VERSION}`],
      { stdio: 'inherit' },
    );
  }

  fs.writeFileSync(
    toolToml,
    `[types]\nbuild = false\ncache = true\nlaunch = false\n\n[metadata]\ncache_key = ${JSON.stringify(cacheKey)}\n`,
  );

  return { toolLayer, corepackBin, corepackHome: path.join(toolLayer, 'home') };
}

function main(): void {
  const layersDir = process.env.CNB_LAYERS_DIR || process.argv[2];
  if (!layersDir) throw new Error('Missing CNB_LAYERS_DIR');
  const filter = process.env.BP_PNPM_FILTER;
  if (!filter) throw new Error('Set BP_PNPM_FILTER');

  const resolvedLayersDir = path.resolve(layersDir);
  const packageManager = readPackageManager();
  const { corepackBin, corepackHome } = ensureCorepack(resolvedLayersDir, packageManager);

  const storeLayer = path.join(resolvedLayersDir, 'store');
  fs.mkdirSync(storeLayer, { recursive: true });
  fs.writeFileSync(`${storeLayer}.toml`, '[types]\nbuild = false\ncache = true\nlaunch = false\n');

  const env: NodeJS.ProcessEnv = {
    ...process.env,
    PATH: `${corepackBin}${path.delimiter}${process.env.PATH ?? ''}`,
    COREPACK_HOME: corepackHome,
    CI: 'true',
  };

  execFileSync(
    'corepack',
    ['pnpm', '--filter', `${filter}...`, 'install', '--store-dir', storeLayer, '--frozen-lockfile', '--prod=false'],
    { env, stdio: 'inherit' },
  );
  execFileSync('corepack', ['pnpm', '--filter', filter, 'build'], { env, stdio: 'inherit' });

  const selectedFile = path.join(resolvedLayersDir, 'selected.json');
  const selectedJson = execFileSync('corepack', ['pnpm', '--filter', filter, 'list', '--depth', '-1', '--json'], {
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
