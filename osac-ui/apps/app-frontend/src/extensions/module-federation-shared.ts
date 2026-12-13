export const moduleFederationShared: Record<
  string,
  { singleton?: boolean; requiredVersion: string }
> = {
  react: { singleton: true, requiredVersion: '^19.2.4' },
  'react/': { singleton: true, requiredVersion: '^19.2.4' },
  'react-dom': { singleton: true, requiredVersion: '^19.2.4' },
  'react-dom/': { singleton: true, requiredVersion: '^19.2.4' },
  'react-router': { singleton: true, requiredVersion: '^7.18.0' },
  'react-router-dom': { singleton: true, requiredVersion: '^7.18.0' },
  '@patternfly/react-core': { requiredVersion: '^6.0.0' },
  '@patternfly/react-core/': { requiredVersion: '^6.0.0' },
  '@patternfly/react-icons': { requiredVersion: '^6.0.0' },
  '@patternfly/react-icons/': { requiredVersion: '^6.0.0' },
  '@patternfly/react-table': { requiredVersion: '^6.0.0' },
  '@patternfly/react-table/': { requiredVersion: '^6.0.0' },
};
