// Perses default-imports icons from CommonJS files. Vite's dev optimizer exposes the whole
// CommonJS module as the default, so React receives an object instead of the icon component.
// The production build and Vitest already handle these imports.
export const persesDevAliases = [{ find: /^mdi-material-ui\/(?!esm\/)(.+)$/, replacement: 'mdi-material-ui/esm/$1' }];
