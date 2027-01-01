import { createRequire } from 'node:module';
import path from 'node:path';
import { Worker } from 'node:worker_threads';

const require = createRequire(import.meta.url);
const bundledModelDirectory = path.join(
  path.dirname(require.resolve('@tesseract.js-data/eng/package.json')),
  '4.0.0_best_int',
);

export const createVncOcr = ({ modelDirectory = bundledModelDirectory } = {}) => {
  let worker: Worker | undefined;

  const close = async () => {
    const instance = worker;
    worker = undefined;
    await instance?.terminate();
  };

  return {
    read: async (png: Buffer): Promise<string> => {
      worker ??= new Worker(new URL('../worker/vnc_ocr.mjs', import.meta.url), {
        workerData: { modelDirectory },
      });
      const instance = worker;
      let timeout: ReturnType<typeof setTimeout> | undefined;
      try {
        const text = await new Promise<string | null>((resolve, reject) => {
          instance.once('message', resolve);
          instance.once('error', reject);
          instance.once('exit', () => reject(new Error('OCR worker exited.')));
          timeout = setTimeout(() => reject(new Error('OCR timed out.')), 5_000);
          instance.postMessage(png);
        });
        if (text === null) {
          throw new Error('OCR worker reported a failure.');
        }
        return text;
      } catch {
        if (worker === instance) {
          await close();
        }
        throw new Error('OCR could not read the VNC canvas.');
      } finally {
        clearTimeout(timeout);
        instance.removeAllListeners('message');
        instance.removeAllListeners('error');
        instance.removeAllListeners('exit');
        // An idle worker can fail between reads. Keep it from crashing the runner.
        instance.on('error', () => {});
      }
    },
    close,
  };
};
