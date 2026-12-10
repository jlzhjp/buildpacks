import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

interface SelectedPackage {
  path: string;
}

interface PackageJson {
  scripts?: Record<string, unknown>;
  buildpack?: {
    include?: unknown;
  };
}

function normalizeRelativePath(entry: unknown): string {
  if (typeof entry !== 'string' || !entry || path.isAbsolute(entry)) {
    throw new Error(`Invalid runtime path: ${String(entry)}`);
  }
  const relative = path.normalize(entry).replace(/\/+$/, '');
  if (!relative || relative === '.' || relative === '..' || relative.startsWith(`..${path.sep}`)) {
    throw new Error(`Invalid runtime path: ${entry}`);
  }
  return relative;
}

function assertNoSymlinks(root: string, relativePath: string, label: string): fs.Stats {
  let current = root;
  let stat: fs.Stats | undefined;
  for (const part of relativePath.split(path.sep)) {
    current = path.join(current, part);
    stat = fs.lstatSync(current);
    if (stat.isSymbolicLink()) {
      throw new Error(`${label} must not traverse a symlink: ${relativePath}`);
    }
  }
  if (!stat) {
    throw new Error(`${label} cannot be empty`);
  }
  return stat;
}

function clean(dir: string, retained: string[], relative = ''): void {
  for (const name of fs.readdirSync(dir)) {
    const child = path.join(relative, name);
    if (retained.some((item) => child === item || child.startsWith(`${item}${path.sep}`))) continue;
    const full = path.join(dir, name);
    if (retained.some((item) => item.startsWith(`${child}${path.sep}`))) clean(full, retained, child);
    else fs.rmSync(full, { recursive: true, force: true });
  }
}

export function prepareRuntime(launchFile: string, selectedFile: string, root = process.cwd()): void {
  const packages = JSON.parse(fs.readFileSync(selectedFile, 'utf8')) as SelectedPackage[];
  const selected = Array.isArray(packages) && packages.length === 1 ? packages[0] : undefined;
  if (!selected) {
    throw new Error('BP_PNPM_FILTER must select exactly one package');
  }
  const pkg = JSON.parse(fs.readFileSync(path.join(selected.path, 'package.json'), 'utf8')) as PackageJson;
  const entries = Object.entries(pkg.scripts || {}).filter(([name]) => name.startsWith('buildpack:'));
  if (!entries.some(([name]) => name === 'buildpack:main')) {
    throw new Error('Missing buildpack:main script');
  }

  const parsedEntries = entries.map(([name, script]) => {
    const type = name.slice('buildpack:'.length);
    if (!/^[a-z][a-z0-9-]*$/.test(type) || typeof script !== 'string' || !/^node [a-zA-Z0-9_./-]+$/.test(script)) {
      throw new Error(`Invalid direct process: ${name}=${String(script)}`);
    }
    return { name, type, script };
  });

  const processes = parsedEntries.map(({ type, script }) => {
    const args = script.split(' ');
    return `[[processes]]\ntype = ${JSON.stringify(type)}\ncommand = [${args.map((arg) => JSON.stringify(arg)).join(', ')}]\ndefault = ${type === 'main'}\n`;
  });

  const includes = pkg.buildpack?.include;
  if (!Array.isArray(includes) || includes.length === 0) {
    throw new Error('buildpack.include must contain runtime paths');
  }

  const retained = includes.map((entry) => {
    const relative = normalizeRelativePath(entry);
    assertNoSymlinks(root, relative, 'Runtime path');
    return relative;
  });

  for (const { name, script } of parsedEntries) {
    const entry = normalizeRelativePath(script.slice('node '.length));
    if (!retained.some((item) => entry === item || entry.startsWith(`${item}${path.sep}`))) {
      throw new Error(`Process ${name} is not included in buildpack.include`);
    }
    const stat = assertNoSymlinks(root, entry, `Process ${name} entrypoint`);
    if (!stat.isFile()) {
      throw new Error(`Process ${name} entrypoint is not a file`);
    }
  }

  fs.writeFileSync(launchFile, processes.join('\n'));
  clean(root, retained);
}

if (process.argv[1] && pathToFileURL(path.resolve(process.argv[1])).href === import.meta.url) {
  const [launchFile, selectedFile] = process.argv.slice(2);
  if (!launchFile || !selectedFile) {
    throw new Error('Usage: prepare-runtime.mts <launchFile> <selectedFile>');
  }
  prepareRuntime(launchFile, selectedFile);
}
