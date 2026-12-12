export const BARE_METAL_CPU_ARCHITECTURES = ['amd64', 'arm64', 's390x'] as const;

export type BareMetalCpuArchitecture = (typeof BARE_METAL_CPU_ARCHITECTURES)[number];
