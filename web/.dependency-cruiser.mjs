export default {
  forbidden: [
    { name: 'no-circular', severity: 'error', from: {}, to: { circular: true } },
    {
      name: 'no-orphans',
      severity: 'error',
      from: { orphan: true, pathNot: ['\\.d\\.ts$', '\\.test\\.tsx?$'] },
      to: {},
    },
    // The engine is reached through src/api only; the domain names the types of its contract.
    {
      name: 'schema-in-one-place',
      severity: 'error',
      from: { pathNot: ['^src/api/', '^src/domain/types\\.ts$'] },
      to: { path: '^src/api/schema' },
    },
    {
      name: 'engine-through-api',
      severity: 'error',
      from: { pathNot: '^src/api/' },
      to: { path: '^node_modules/openapi-fetch/' },
    },
    {
      name: 'domain-pure',
      severity: 'error',
      from: { path: '^src/domain/', pathNot: ['^src/domain/types\\.ts$', '\\.test\\.ts$'] },
      to: { pathNot: '^src/domain/' },
    },
    {
      name: 'domain-types-pure',
      severity: 'error',
      from: { path: '^src/domain/types\\.ts$' },
      to: { pathNot: ['^src/domain/', '^src/api/schema'] },
    },
    {
      name: 'ui-through-desk',
      severity: 'error',
      from: { path: '^src/ui/' },
      to: { path: '^src/api/' },
    },
  ],
  options: {
    doNotFollow: { path: 'node_modules' },
    tsConfig: { fileName: 'tsconfig.json' },
    tsPreCompilationDeps: true,
    enhancedResolveOptions: {
      exportsFields: ['exports'],
      conditionNames: ['import', 'require', 'node', 'default', 'types'],
    },
  },
};
