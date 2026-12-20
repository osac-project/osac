import { randomUUID } from 'node:crypto';
import { readFileSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import os from 'node:os';
import path from 'node:path';

const INSTANCE_PATTERN = /^[a-z0-9]{1,8}$/;

/**
 * Resolve OSAC_E2E_INSTANCE to a filename-safe value. The value becomes part of
 * a state file name, so a path separator must never reach the path join.
 */
export const resolveInstance = (): string => {
  const instance = process.env.OSAC_E2E_INSTANCE?.trim() || '1';
  if (!INSTANCE_PATTERN.test(instance)) {
    throw new Error('OSAC_E2E_INSTANCE must be 1-8 lowercase letters or digits.');
  }
  return instance;
};

export interface JsonRunStateStoreOptions {
  /**
   * Environment variable holding a full file path that overrides the default
   * location. Resolved per call, so a test can repoint every read, write and
   * removal at its own store and never touch the real record.
   */
  pathEnv?: string;
}

/**
 * JSON state shared by a suite and its teardown so cleanup only deletes the
 * resources this instance created. Writes go to a unique temporary file and are
 * renamed into place, so an interrupted write cannot truncate the record.
 */
export const createJsonRunStateStore = <T>(
  fileNameBase: string,
  { pathEnv }: JsonRunStateStoreOptions = {},
) => {
  const instance = resolveInstance();
  const statePath = (): string =>
    (pathEnv && process.env[pathEnv]) || path.join(os.tmpdir(), `${fileNameBase}-${instance}.json`);

  const read = (fallback: T): T => {
    let contents: string;
    try {
      contents = readFileSync(statePath(), 'utf8');
    } catch (error) {
      // A missing file is the normal first-run state. Anything else means the
      // record cannot be trusted, so fail instead of silently dropping ids.
      if ((error as NodeJS.ErrnoException).code === 'ENOENT') {
        return fallback;
      }
      throw error;
    }
    return JSON.parse(contents) as T;
  };

  const write = (state: T): void => {
    const target = statePath();
    const temporary = `${target}.${process.pid}.${randomUUID()}.tmp`;
    writeFileSync(temporary, `${JSON.stringify(state, null, 2)}\n`, {
      encoding: 'utf8',
      mode: 0o600,
      flag: 'wx',
    });
    renameSync(temporary, target);
  };

  const remove = (): void => {
    rmSync(statePath(), { force: true });
  };

  return { read, write, remove };
};
