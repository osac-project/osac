import { expect, test } from '@playwright/test';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';

import { readVncText } from '../../../libs/test-utils/src/vnc_ocr';

const image = Buffer.from('synthetic screenshot');

test('returns OCR text for the screenshot passed to Tesseract', async () => {
  const directory = await mkdtemp(path.join(tmpdir(), 'osac-ocr-'));
  try {
    const executable = path.join(directory, 'tesseract');
    await writeFile(executable, '#!/bin/sh\n[ "$*" = "stdin stdout --psm 11" ] || exit 2\ncat\n', {
      mode: 0o700,
    });
    await expect(readVncText(image, { executable })).resolves.toBe('synthetic screenshot');
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

for (const [scenario, script, message] of [
  ['nonzero exit', 'exit 2', 'Tesseract could not read the VNC canvas.'],
  ['timeout', 'while :; do :; done', 'Tesseract timed out reading the VNC canvas.'],
  ['missing binary', '', 'Install Tesseract with English language data for VNC checks.'],
  ['non-executable binary', 'exit 0', 'Tesseract OCR process failed (EACCES).'],
] as const) {
  test(`reports a Tesseract ${scenario}`, async () => {
    const directory = await mkdtemp(path.join(tmpdir(), 'osac-ocr-'));
    try {
      const executable = path.join(directory, 'tesseract');
      if (script) {
        const mode = scenario === 'non-executable binary' ? 0o600 : 0o700;
        await writeFile(executable, `#!/bin/sh\n${script}\n`, { mode });
      }
      await expect(
        readVncText(image, { executable, timeoutMs: scenario === 'timeout' ? 100 : 5_000 }),
      ).rejects.toThrow(message);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  });
}
