// Drive the OSAC UI's noVNC dependency against a CLI proxy without a public listener.
import { existsSync } from 'node:fs';
import { createRequire } from 'node:module';
import { createConnection } from 'node:net';
import { dirname, resolve, sep } from 'node:path';
import { createInterface } from 'node:readline';

const ui = new URL('../../../../osac-ui/', import.meta.url);
const playwright = createRequire(new URL('apps/playwright/package.json', ui));
const uiComponents = createRequire(new URL('libs/ui-components/package.json', ui));
const origin = 'http://vnc.test';

const send = (message) => process.stdout.write(JSON.stringify(message) + '\n');

async function run() {
  let chromium;
  let rfbRoot;
  try {
    ({ chromium } = playwright('@playwright/test'));
    rfbRoot = dirname(dirname(uiComponents.resolve('@novnc/novnc')));
  } catch {
    send({ error: 'Install the osac-ui workspace dependencies before running CLI VNC.' });
    return;
  }
  if (!existsSync(chromium.executablePath())) {
    send({ error: 'Install Playwright Chromium before running CLI VNC.' });
    return;
  }
  if (process.argv[2] === '--check') {
    send({ ok: true });
    return;
  }

  const port = Number(process.argv[2]);
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    send({ error: 'Invalid loopback VNC proxy port.' });
    return;
  }
  const browser = await chromium.launch();
  let tcp;
  try {
    const page = await browser.newPage({ deviceScaleFactor: 2 });
    await page.route(origin + '/**', async (route) => {
      const pathname = new URL(route.request().url()).pathname;
      if (pathname === '/') {
        await route.fulfill({ contentType: 'text/html', body: '<div id="screen"></div>' });
        return;
      }
      if (!pathname.startsWith('/novnc/')) {
        await route.abort();
        return;
      }
      const file = resolve(rfbRoot, pathname.slice('/novnc/'.length));
      if (!file.startsWith(rfbRoot + sep) || !file.endsWith('.js')) {
        await route.abort();
        return;
      }
      await route.fulfill({ contentType: 'text/javascript', path: file });
    });
    await page.routeWebSocket('ws://vnc.test/rfb', (ws) => {
      tcp = createConnection({ host: '127.0.0.1', port });
      ws.onMessage((message) => tcp.write(message));
      ws.onClose(() => tcp.destroy());
      tcp.on('data', (data) => ws.send(data));
      tcp.on('error', () => ws.close());
      tcp.on('end', () => ws.close());
    });
    await page.goto(origin);
    await page.evaluate(async () => {
      const { default: RFB } = await import('/novnc/core/rfb.js');
      await new Promise((resolve, reject) => {
        const socket = new WebSocket('ws://vnc.test/rfb', ['binary']);
        // The routed socket inherits native methods. noVNC checks only own
        // properties and the immediate prototype of its raw channel.
        const channel = {
          send: (data) => socket.send(data),
          close: () => socket.close(),
          get protocol() { return socket.protocol; },
          get readyState() { return socket.readyState; },
        };
        for (const name of ['binaryType', 'onerror', 'onmessage', 'onopen', 'onclose']) {
          Object.defineProperty(channel, name, {
            enumerable: true,
            get: () => socket[name],
            set: (value) => { socket[name] = value; },
          });
        }
        const rfb = new RFB(document.getElementById('screen'), channel);
        window.rfb = rfb;
        rfb.addEventListener('connect', resolve, { once: true });
        rfb.addEventListener('disconnect', () => reject(new Error('VNC disconnected')), { once: true });
      });
    });
    send({ ok: true });
    for await (const line of createInterface({ input: process.stdin, crlfDelay: Infinity })) {
      const command = JSON.parse(line);
      if (command.action === 'screen') {
        const image = await page.locator('#screen canvas').screenshot({ timeout: 10_000 });
        send({ image: image.toString('base64') });
      } else if (command.action === 'enter') {
        await page.evaluate(async (text) => {
          if (!/^[a-z0-9 ]*$/.test(text)) {
            throw new Error('Unsupported VNC fixture input');
          }
          for (const character of text) {
            const code = /[a-z]/.test(character)
              ? 'Key' + character.toUpperCase()
              : /[0-9]/.test(character)
                ? 'Digit' + character
                : 'Space';
            window.rfb.sendKey(character.charCodeAt(0), code);
            // Use the same pacing as the OSAC UI's VNC clipboard input.
            await new Promise((resolve) => setTimeout(resolve, 10));
          }
          window.rfb.sendKey(0xff0d, 'Enter');
        }, command.text);
        send({ ok: true });
      } else if (command.action === 'clear') {
        await page.evaluate(() => {
          window.rfb.sendKey(0xffe3, 'ControlLeft', true);
          window.rfb.sendKey(0x6c, 'KeyL');
          window.rfb.sendKey(0xffe3, 'ControlLeft', false);
        });
        send({ ok: true });
      } else {
        throw new Error('Unknown viewer command');
      }
    }
    await page.evaluate(() => window.rfb.disconnect());
  } finally {
    tcp?.destroy();
    await browser.close();
  }
}

try {
  await run();
} catch {
  // Playwright failure details can contain browser input. Keep this channel generic.
  send({ error: 'The headless noVNC viewer could not complete the operation.' });
}
