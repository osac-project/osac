import { expect, test } from '@playwright/test';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';

import { runOsacCommand } from '../../../libs/osac-cli/src/cli';

test('forwards user data through stdin without adding it to CLI arguments', async () => {
  const directory = await mkdtemp(path.join(tmpdir(), 'osac-cli-input-'));
  const previousCli = process.env.OSAC_CLI_PATH;
  try {
    const cli = path.join(directory, 'osac');
    await writeFile(
      cli,
      '#!/bin/sh\n[ "$*" = "create secret --from-file=userdata=-" ] || exit 2\ncat\n',
      {
        mode: 0o700,
      },
    );
    process.env.OSAC_CLI_PATH = cli;
    const input = '#cloud-config\nsynthetic user data\n';
    const result = await runOsacCommand(['create', 'secret', '--from-file=userdata=-'], '', input);
    expect(result.exitCode).toBe(0);
    expect(result.stdout).toBe(input);
  } finally {
    if (previousCli === undefined) {
      delete process.env.OSAC_CLI_PATH;
    } else {
      process.env.OSAC_CLI_PATH = previousCli;
    }
    await rm(directory, { recursive: true, force: true });
  }
});
