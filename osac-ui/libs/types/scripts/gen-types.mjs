import { cpSync, mkdtempSync, readFileSync, readdirSync, rmSync, unlinkSync } from 'node:fs';
import { spawnSync } from 'node:child_process';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const typesDirectory = dirname(dirname(fileURLToPath(import.meta.url)));
const sourceDirectory = join(typesDirectory, 'src');
const bufConfigTemplatePath = join(typesDirectory, 'buf.gen.yaml.template');
const bufApiVersionPath = join(typesDirectory, '.buf-api-version');
const errorDetailsInput = {
  module: 'buf.build/googleapis/googleapis:8ac61b9e502343289c8c42b17aa5b245',
  paths: ['google/rpc/error_details.proto'],
};

const readApiInputs = () => {
  const pin = readFileSync(bufApiVersionPath, 'utf8');
  const match = /^(commit|release):[ \t]+(\S+)[ \t]*(?:\r?\n)?$/.exec(pin);
  if (!match) {
    throw new Error(`Expected 'release: <version>' or 'commit: <sha>' on one line in ${bufApiVersionPath}`);
  }

  const [, kind, version] = match;
  if (kind === 'commit') {
    if (!/^[0-9a-f]{40}$/i.test(version)) {
      throw new Error(`Expected a full 40-character Git commit SHA in ${bufApiVersionPath}`);
    }
    return [
      {
        tarball: `https://github.com/osac-project/osac/archive/${version}.tar.gz`,
        strip_components: 1,
        subdir: 'proto',
        // Buf requires paths inside each module, relative to the proto workspace.
        paths: ['public/osac', 'private/osac'],
      },
      errorDetailsInput,
    ];
  }

  return [
    ...['public', 'private'].map((api) => ({
      module: `buf.build/osac-project/${api}-api:${version}`,
    })),
    errorDetailsInput,
  ];
};

const removeGeneratedBindings = (directory) => {
  for (const entry of readdirSync(directory, { withFileTypes: true })) {
    const entryPath = join(directory, entry.name);

    if (entry.isDirectory()) {
      removeGeneratedBindings(entryPath);
    } else if (entry.isFile() && entry.name.endsWith('_pb.ts')) {
      unlinkSync(entryPath);
    }
  }
};

let tempDirectory;
try {
  tempDirectory = mkdtempSync(join(tmpdir(), 'osac-buf-generate-'));
  const template = readFileSync(bufConfigTemplatePath, 'utf8');
  const bufConfig = `${template}\ninputs: ${JSON.stringify(readApiInputs())}`;
  const result = spawnSync('buf', ['generate', '--template', bufConfig], {
    cwd: tempDirectory,
    stdio: 'inherit',
  });

  if (result.error) {
    throw result.error;
  }

  if (result.status === 0) {
    removeGeneratedBindings(sourceDirectory);
    cpSync(join(tempDirectory, 'src'), sourceDirectory, { recursive: true });
  }
  process.exitCode = result.status ?? 1;
} catch (error) {
  process.stderr.write(`${error instanceof Error ? error.message : String(error)}\n`);
  process.exitCode = 1;
} finally {
  if (tempDirectory) {
    rmSync(tempDirectory, { force: true, recursive: true });
  }
}
