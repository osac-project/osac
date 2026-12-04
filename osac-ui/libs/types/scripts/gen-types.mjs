import { copyFileSync, cpSync, mkdtempSync, readFileSync, readdirSync, rmSync, unlinkSync, writeFileSync } from 'node:fs';
import { spawnSync } from 'node:child_process';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const typesDirectory = dirname(dirname(fileURLToPath(import.meta.url)));
const sourceDirectory = join(typesDirectory, 'src');
const bufConfigTemplatePath = join(typesDirectory, 'buf.gen.yaml.template');
const bufApiVersionPath = join(typesDirectory, '.buf-api-version');
const protoDirectory = join(typesDirectory, '../../..', 'proto');
const storageBackendProto = 'osac/private/v1/storage_backend_type.proto';
const storageBackendBinding = 'osac/private/v1/storage_backend_type_pb.ts';

const readApiVersion = () => {
  const lines = readFileSync(bufApiVersionPath, 'utf8').split(/\r?\n/);
  if (lines.at(-1) === '') {
    lines.pop();
  }

  const [version] = lines;
  if (lines.length !== 1) {
    throw new Error(`Expected one valid API version in ${bufApiVersionPath}`);
  }

  return version;
};

const renderBufConfig = () => {
  const template = readFileSync(bufConfigTemplatePath, 'utf8');
  const placeholder = '__OSAC_API_VERSION__';
  const placeholderCount = template.split(placeholder).length - 1;

  if (placeholderCount !== 2) {
    throw new Error(`Expected two ${placeholder} placeholders in ${bufConfigTemplatePath}`);
  }

  return template.replaceAll(placeholder, readApiVersion());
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

const generate = (args) => {
  const result = spawnSync('buf', ['generate', ...args], {
    cwd: typesDirectory,
    stdio: 'inherit',
  });
  if (result.error) {
    throw result.error;
  }
  return result.status ?? 1;
};

let tempDirectory;
try {
  tempDirectory = mkdtempSync(join(tmpdir(), 'osac-buf-generate-'));
  const bufConfigPath = join(tempDirectory, 'buf.gen.yaml');
  const bufConfig = renderBufConfig();
  writeFileSync(bufConfigPath, bufConfig);
  const pinnedOutput = join(tempDirectory, 'pinned');
  process.exitCode = generate(['--template', bufConfigPath, '--output', pinnedOutput]);
  if (process.exitCode === 0) {
    // Generate the changed StorageBackend schema from this checkout until it
    // is included in the published API pin. Keep the pinned inputs for the
    // rest of the bindings and use the same plugin for both steps.
    const localConfigPath = join(tempDirectory, 'local.buf.gen.yaml');
    writeFileSync(localConfigPath, bufConfig.split('\ninputs:\n', 1)[0]);
    process.exitCode = generate([
      protoDirectory,
      '--template', localConfigPath,
      '--path', join(protoDirectory, 'private', storageBackendProto),
      '--output', tempDirectory,
    ]);
    if (process.exitCode === 0) {
      copyFileSync(
        join(tempDirectory, 'src', storageBackendBinding),
        join(pinnedOutput, 'src', storageBackendBinding),
      );
      removeGeneratedBindings(sourceDirectory);
      cpSync(join(pinnedOutput, 'src'), sourceDirectory, { recursive: true });
    }
  }
} catch (error) {
  process.stderr.write(`${error instanceof Error ? error.message : String(error)}\n`);
  process.exitCode = 1;
} finally {
  if (tempDirectory) {
    rmSync(tempDirectory, { force: true, recursive: true });
  }
}
