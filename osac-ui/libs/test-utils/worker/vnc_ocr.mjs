// Run Tesseract inside an owner that can be terminated even if its startup hangs.
import { parentPort, workerData } from 'node:worker_threads';
import tesseract from 'tesseract.js';

const port = parentPort;
if (!port) {
  throw new Error('OCR worker requires a message port.');
}

const { modelDirectory } = workerData;

const initialize = async () => {
  const worker = await tesseract.createWorker('eng', tesseract.OEM.LSTM_ONLY, {
    langPath: modelDirectory,
    cacheMethod: 'none',
    // Tesseract may reject a language-loading job without settling startup.
    errorHandler: () => port.postMessage(null),
  });
  await worker.setParameters({ tessedit_pageseg_mode: tesseract.PSM.SPARSE_TEXT });
  return worker;
};

let engine;
const recognize = async (image) => {
  try {
    engine ??= initialize();
    const worker = await engine;
    const result = await worker.recognize(Buffer.from(image));
    port.postMessage(result.data.text);
  } catch {
    port.postMessage(null);
  }
};

port.on('message', (image) => {
  void recognize(image);
});
