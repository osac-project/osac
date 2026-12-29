import { spawn } from 'node:child_process';

export const readVncText = async (
  png: Buffer,
  { executable = 'tesseract', timeoutMs = 5_000 }: { executable?: string; timeoutMs?: number } = {},
): Promise<string> => {
  return new Promise((resolve, reject) => {
    const ocr = spawn(executable, ['stdin', 'stdout', '--psm', '11'], {
      stdio: ['pipe', 'pipe', 'ignore'],
    });
    let output = '';
    const timeout = setTimeout(() => {
      ocr.kill('SIGKILL');
      reject(new Error('Tesseract timed out reading the VNC canvas.'));
    }, timeoutMs);
    ocr.stdout.setEncoding('utf8');
    ocr.stdout.on('data', (chunk: string) => {
      output += chunk;
    });
    ocr.stdin.on('error', () => {});
    ocr.on('error', (error: NodeJS.ErrnoException) => {
      clearTimeout(timeout);
      const code = error.code && /^[A-Z][A-Z0-9_]*$/.test(error.code) ? error.code : 'UNKNOWN';
      if (!ocr.pid && code === 'ENOENT') {
        reject(new Error('Install Tesseract with English language data for VNC checks.'));
      } else {
        reject(new Error(`Tesseract OCR process failed (${code}).`));
      }
    });
    ocr.on('close', (code) => {
      clearTimeout(timeout);
      if (code === 0) {
        resolve(output);
      } else {
        reject(new Error('Tesseract could not read the VNC canvas.'));
      }
    });
    ocr.stdin.end(png);
  });
};
