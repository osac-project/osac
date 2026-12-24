import { fileURLToPath } from 'url';

import type { StorybookConfig } from '@storybook/react-vite';

const here = fileURLToPath(new URL('.', import.meta.url));

const config: StorybookConfig = {
  stories: ['../src/**/*.stories.@(ts|tsx)'],
  addons: ['@storybook/addon-docs'],
  managerHead: (head) => `${head}<title>golden-patterns</title>`,
  framework: {
    name: '@storybook/react-vite',
    options: {},
  },
  viteFinal: async (config) => {
    config.resolve = config.resolve ?? {};
    config.resolve.alias = [
      ...(Array.isArray(config.resolve.alias) ? config.resolve.alias : []),
      {
        find: /^@osac\/ui-components\/(.+)$/,
        replacement: `${here}../src/$1`,
      },
      { find: /^@osac\/types$/, replacement: `${here}../../types/src/index.ts` },
      {
        find: /^@osac\/types\/private$/,
        replacement: `${here}../../types/src/index-private.ts`,
      },
      { find: /^@osac\/types\/(.+)$/, replacement: `${here}../../types/src/$1` },
    ];
    return config;
  },
};

export default config;
