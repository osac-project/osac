# Working on the AI Grid frontend

Follow the [OSAC UI guidance](../../../AGENTS.md) and the
[AI Grid console conventions](docs/CONVENTIONS.md) for pages, components, and
wording.

- Use the [plugin README](../README.md) for local setup, API access, and builds.
- Import the local Zod wrapper and follow the [form validation guide](src/validation/README.md)
  when changing schemas or field messages.
- Run `pnpm typecheck`, `pnpm lint`, and the relevant Vitest suites from this
  directory. Use the plugin build command from the README for changes to its
  bundle or OSAC integration.
