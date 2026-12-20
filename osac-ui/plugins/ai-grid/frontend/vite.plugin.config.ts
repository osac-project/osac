import { federation } from '@module-federation/vite';
import react from '@vitejs/plugin-react';
import { defineConfig } from 'vite';
import { persesDevAliases } from './vite.perses';

const port = Number(process.env.FRONTEND_PORT ?? 9000);

export default defineConfig(({ command }) => {
  return {
    base: command === 'serve' ? '/' : './',
    publicDir: 'plugin-manifest',
    resolve: { alias: command === 'serve' ? persesDevAliases : [] },
    server: {
      port,
      strictPort: true,
      cors: true,
      origin: `http://localhost:${port}`,
    },
    optimizeDeps: {
      // Federation adds these imports after Vite's initial dependency scan.
      include: ['@module-federation/runtime', '@module-federation/runtime/helpers'],
    },
    plugins: [
      react(),
      federation({
        name: 'ai-grid-provider-console',
        manifest: true,
        // Resolve the production remote and styles relative to the manifest on the AI Grid Route.
        publicPath: command === 'build' ? 'auto' : undefined,
        dts: false,
        exposes: {
          './AIGridRoutes': './src/plugin/AIGridRoutes.tsx',
          './AIGridContextProvider': './src/plugin/AIGridContextProvider.tsx',
        },
        shared: {
          react: { singleton: true },
          'react/': { singleton: true },
          'react-dom': { singleton: true },
          'react-dom/': { singleton: true },
          'react-router': { singleton: true },
          'react-router-dom': { singleton: true },
        },
      }),
    ],
    build: {
      outDir: 'dist',
      emptyOutDir: true,
    },
  };
});
