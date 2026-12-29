import type { TFunction } from 'i18next';

import { Architecture, GuestOSFamily } from '@osac/types';

export const DISK_IMAGE_NAME_PREVIEW_LENGTH = 32;

export const diskImageSupportsInstanceTypeCpuArchitecture = (
  t: TFunction,
  instanceTypeCpuArchitecture: string,
  imageArchitectures: Architecture[],
): boolean => {
  const labels = architectureLabels(t);
  return (
    Boolean(instanceTypeCpuArchitecture) &&
    imageArchitectures.some((architecture) => labels[architecture] === instanceTypeCpuArchitecture)
  );
};

export const bareMetalTypeDiskImageArchitectureValidationMessage = (
  t: TFunction,
  {
    hasInstanceTypeRef,
    diskImageId,
    typeArchitecture,
    imageArchitectures,
  }: {
    hasInstanceTypeRef: boolean;
    diskImageId: string;
    typeArchitecture: string;
    imageArchitectures: Architecture[];
  },
): string | undefined => {
  if (!hasInstanceTypeRef || !diskImageId) {
    return undefined;
  }

  if (!typeArchitecture || imageArchitectures.length === 0) {
    return t(
      'Instance type and disk image details are still loading. Wait a moment and try again.',
    );
  }

  if (diskImageSupportsInstanceTypeCpuArchitecture(t, typeArchitecture, imageArchitectures)) {
    return undefined;
  }

  const architectureLabel = architectureLabels(t);
  return t(
    'Disk image supports {{imageArchitectures}}, instance type uses {{typeArchitecture}}. Select a compatible disk image.',
    {
      imageArchitectures: imageArchitectures
        .filter((architecture) => architecture !== Architecture.UNSPECIFIED)
        .map((architecture) => architectureLabel[architecture])
        .join(', '),
      typeArchitecture,
    },
  );
};

export const diskImageArchitectureMismatchReason = (
  t: TFunction,
  instanceTypeCpuArchitecture: string,
  imageArchitectures: Architecture[],
): string | undefined => {
  if (
    !instanceTypeCpuArchitecture ||
    imageArchitectures.length === 0 ||
    diskImageSupportsInstanceTypeCpuArchitecture(t, instanceTypeCpuArchitecture, imageArchitectures)
  ) {
    return undefined;
  }

  const architectureLabel = architectureLabels(t);
  return t('Disk image supports {{imageArchitectures}}, instance type uses {{typeArchitecture}}.', {
    imageArchitectures: imageArchitectures
      .filter((architecture) => architecture !== Architecture.UNSPECIFIED)
      .map((architecture) => architectureLabel[architecture])
      .join(', '),
    typeArchitecture: instanceTypeCpuArchitecture,
  });
};

export const architectureLabels = (t: TFunction): Record<Architecture, string> => ({
  [Architecture.UNSPECIFIED]: t('Unspecified'),
  [Architecture.AMD64]: 'amd64',
  [Architecture.ARM64]: 'arm64',
  [Architecture.S390X]: 's390x',
});

export const guestOsFamilyLabels = (t: TFunction): Record<GuestOSFamily, string> => ({
  [GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED]: t('Unspecified'),
  [GuestOSFamily.GUEST_OS_FAMILY_LINUX]: t('Linux'),
  [GuestOSFamily.GUEST_OS_FAMILY_WINDOWS]: t('Windows'),
});
