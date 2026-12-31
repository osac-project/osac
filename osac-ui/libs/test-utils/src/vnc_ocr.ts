import { access } from 'node:fs/promises';
import { createRequire } from 'node:module';
import path from 'node:path';
import { OEM, PSM, createWorker } from 'tesseract.js';

const require = createRequire(import.meta.url);
const modelDirectory = path.join(
  path.dirname(require.resolve('@tesseract.js-data/eng/package.json')),
  '4.0.0_best_int',
);

export const createVncOcr = () => {
  let worker: ReturnType<typeof createWorker> | undefined;
  let active: Awaited<ReturnType<typeof createWorker>> | undefined;

  const initialize = async () => {
    await access(path.join(modelDirectory, 'eng.traineddata.gz'));
    const instance = await createWorker('eng', OEM.LSTM_ONLY, {
      langPath: modelDirectory,
      cacheMethod: 'none',
      errorHandler: () => {},
    });
    try {
      await instance.setParameters({ tessedit_pageseg_mode: PSM.SPARSE_TEXT });
      return instance;
    } catch (error) {
      await instance.terminate();
      throw error;
    }
  };

  const close = async () => {
    const pending = worker;
    const instance = active;
    worker = undefined;
    active = undefined;
    if (instance) {
      await instance.terminate();
    } else if (pending) {
      // Startup may not finish. Terminate a late worker without blocking cleanup.
      void pending.then((late) => late.terminate()).catch(() => {});
    }
  };

  return {
    read: async (png: Buffer): Promise<string> => {
      let timeout: ReturnType<typeof setTimeout> | undefined;
      worker ??= initialize();
      const pending = worker;
      try {
        const result = await Promise.race([
          pending.then((instance) => {
            if (worker !== pending) {
              throw new Error('OCR worker closed.');
            }
            active = instance;
            return instance.recognize(png);
          }),
          new Promise<never>((_, reject) => {
            timeout = setTimeout(() => reject(new Error('OCR timed out.')), 5_000);
          }),
        ]);
        return result.data.text;
      } catch {
        await close();
        throw new Error('OCR could not read the VNC canvas.');
      } finally {
        clearTimeout(timeout);
      }
    },
    close,
  };
};
