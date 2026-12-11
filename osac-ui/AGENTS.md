# osac-ui

Never edit this file except for minor corrections. Do not append new content.

React/PatternFly browser applications, shared UI packages and a Go API proxy.

## Critical Rules

- Align new dependencies with the existing stack and license policy; prefer
  patterns already present in the target package.
- Use PatternFly 6 components, tokens and utilities; avoid routine custom CSS
  and inline styles except values that cannot be expressed in CSS.
- TypeScript is strict: no enums; use string unions/const maps and interfaces
  for public props. Use expression-style functions as enforced by ESLint,
  default exports for React components and named exports otherwise.
- Keep one meaningful component per file and pages focused on composition.
  Use accessible labels/roles, keyboard focus and async error announcements.
- Use `OsacForm` for PatternFly forms. Formik callers use Yup for schema
  validation and the shared fields in `libs/ui-components/src/components/Form/`.
  Add missing field primitives in that directory's `base/` before building a field.
- Trim only user-entered text through `useTrimmedInput` in the shared field.
  Preserve API strings, IDs, option values and programmatically supplied values.
  Use the field value as supplied in callers, validation and submit handlers.
- Use deep ESM imports for PatternFly icons/tokens and `lodash-es/<function>`;
  follow `eslint.config.js` restrictions. ESLint disallows `console` calls.
- Preserve authorization and proxy trust boundaries; no credentials in source,
  fixtures or logs. Insecure TLS flags are development-only.

## Dev Environment

- Run from `osac-ui/` with the toolchain in the [quick start](README.md#quick-start).
  Use `pnpm install --frozen-lockfile` to match CI.
- Set `FULFILLMENT_API_URL` to the running API endpoint, then run `pnpm dev` for the Go proxy and Vite.
  `pnpm dev:proxy` starts only the proxy when frontend tooling is separate.
- For protected reflection, follow [README.md](README.md#quick-start)'s
  cluster/OIDC setup. There is no local Fulfillment mock server.

## Validation

Run from `osac-ui/`. After string edits, run `pnpm i18n` before the checks below:
its `extract --ci` writes locale updates and exits nonzero when files change.
Review the diff, fix real errors and rerun until clean; do not add another `--ci`.

For UI code changes:

```bash
pnpm run typecheck
pnpm lint
pnpm test
```

- Vitest and production builds do not replace checking test-file types.
- Lint runs rev-dep, ESLint, Prettier and the i18n synchronization check.
  Use `pnpm format` for formatting fixes.
- Run `pnpm build` for build/config or cross-package import changes. For a
  frontend-only build, use `pnpm --filter @osac/app-frontend run build`.
- For proxy changes, also run `make -C proxy test lint`.
- For container inputs, run `make image-build` from `osac-ui/` to use the
  repository root context. Set `IMG` to override the default image tag.

## Architecture

### API access

- For routing, list filters, forms and permission-aware actions, follow the
  [UI architecture guide](UI-ARCHITECTURE.md).
- Browser Connect JSON at `/api/fulfillment/*` passes through
  `proxy/bridge/connectjson.go` to native gRPC using reflection, not proxy stubs.
- In shared UI components, use the [resource hooks](libs/ui-components/src/api/use-resource.ts)
  for standard reads, writes and cache invalidation. Use `useListResource` for
  ordinary lists and show only the first page until shared pagination controls
  are available. Use `useListAllResources` only when the view cannot use a
  paginated response, as with the project hierarchy.
  See the [API query guide](docs/api-query-arch.md) for pagination, mutations and custom RPCs.

### Translations

- Use `@osac/ui-components/hooks/useTranslation`, not `react-i18next` directly.
- Use literal English keys (`t('Save')`), never dynamic keys. Pure utilities
  receive `t: TFunction`.
- Commit generated `libs/i18n/locales/en/translation.json` with source strings;
  never hand-edit it. Extraction cannot discover dynamic keys.

### Generated API bindings

- Never hand-edit generated `libs/types/src/**/*_pb.ts` bindings. Export barrels
  `libs/types/src/index.ts` and `index-private.ts` are maintained manually.
- AI agents may advance the API baseline only on an explicit user request for
  a UI API-version bump; dedicated API-release automation may also bump it.
- When authorized, change `libs/types/.buf-api-version`, run `pnpm gen-types`
  and submit the pin and regenerated bindings together in a dedicated types-update
  PR. Put UI changes that use the new types in a separate feature PR. Never
  regenerate merely to make unrelated code compile. CI checks the generated files
  against the pin.

## Test Boundaries

- Vitest/React Testing Library use the app-frontend runner for app and shared
  component tests. Pass `createMockConnectTransport` through `ApiProvider`;
  do not mock fetch/REST endpoints. These are not deployed-service evidence.
- Pass a filename to the app runner for a focused unit run, for example
  `pnpm --filter @osac/app-frontend run test use-resource.test.tsx`.
- Committed browser journeys live in `apps/e2e-tests/src/`. Select a deployed
  suite from the [E2E README](apps/e2e-tests/README.md). For isolated browser
  helper tests, run `pnpm --filter @osac/e2e-tests run test:browser`.
- `apps/playwright/` hosts browser projects and live manual verification. Keep
  throwaway specs in gitignored `apps/playwright/scratch/` and remove them
  after use. Do not add feature specs under its `src/` or count scratch runs
  as persisted regression coverage. See its [README](apps/playwright/README.md).
- Memoization requires measured production-profiler evidence, not correctness
  workarounds; prefer state locality and stable, narrow props first.

## Live browser harness

From `osac-ui/`, with browser binaries, deployment access and a test identity
prepared as described in [the harness README](apps/playwright/README.md):

```bash
pnpm playwright
```

This runs smoke and Chromium projects with their setup dependencies. For a
Chromium-only split run, use `pnpm playwright:setup`, then `pnpm playwright:run`;
the latter omits smoke, skips dependency projects and requires existing auth state.
These commands target a live environment, not the hermetic unit gate.
