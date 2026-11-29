import { create } from '@bufbuild/protobuf';

import {
  Architecture,
  type DiskImage,
  DiskImageLifecycle,
  DiskImageSchema,
  GuestOSFamily,
  SourceType,
} from '@osac/types';

/** amd64/arm64 disk images for architecture-compat wizard and field tests. */
export const architectureDiskImages: DiskImage[] = [
  create(DiskImageSchema, {
    id: 'rhcos-amd64',
    metadata: { name: 'rhcos-4-22-amd64' },
    spec: {
      sourceType: SourceType.REGISTRY,
      sourceRef: 'quay.io/rhcos:4.22-amd64',
      guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX,
      architecture: [Architecture.AMD64],
      lifecycle: DiskImageLifecycle.AVAILABLE,
    },
  }),
  create(DiskImageSchema, {
    id: 'rhcos-arm64',
    metadata: { name: 'rhcos-4-22-arm64' },
    spec: {
      sourceType: SourceType.REGISTRY,
      sourceRef: 'quay.io/rhcos:4.22-arm64',
      guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX,
      architecture: [Architecture.ARM64],
      lifecycle: DiskImageLifecycle.AVAILABLE,
    },
  }),
];
