import { useState } from 'react';
import {
  Alert,
  Button,
  Content,
  Flex,
  FlexItem,
  Gallery,
  GalleryItem,
  NumberInput,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import type { TFunction } from 'i18next';

import type { QuotaDefaultLimit } from '@osac/types';
import {
  useCreateQuotaDefaultLimit,
  useDeleteQuotaDefaultLimit,
  useQuotaDefaults,
  useUpdateQuotaDefaultLimit,
} from '@osac/ui-components/api/v1/quota';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import type { QuotaDimensionInfo } from './quotaDimensions';
import { quotaResourceName } from './quotaDimensions';

interface QuotaDefaultsMatrixProps {
  dimensions: readonly QuotaDimensionInfo[];
}

interface QuotaDefaultsGroup {
  domain: string;
  dimensions: QuotaDimensionInfo[];
}

const DOMAIN_RANK: Record<string, number> = {
  'Bare metal': 0,
  Clusters: 1,
  Compute: 2,
  Storage: 3,
  Images: 4,
  Networking: 5,
};

const domainRank = (domain: string): number => DOMAIN_RANK[domain] ?? Number.MAX_SAFE_INTEGER;

/** The service-area heading, using the product names rather than the domain keys. */
const domainHeading = (t: TFunction, domain: string): string => {
  if (domain === 'Bare metal') {
    return t('Bare metal');
  }
  if (domain === 'Clusters') {
    return t('Clusters');
  }
  if (domain === 'Compute') {
    return t('Virtual machines');
  }
  if (domain === 'Storage') {
    return t('Block storage');
  }
  if (domain === 'Images') {
    return t('Images');
  }
  if (domain === 'Networking') {
    return t('Networking');
  }
  return domain;
};

const compareDimensions = (left: QuotaDimensionInfo, right: QuotaDimensionInfo): number => {
  if (left.order !== right.order) {
    return left.order - right.order;
  }
  return left.label.localeCompare(right.label);
};

const groupByDomain = (dimensions: readonly QuotaDimensionInfo[]): QuotaDefaultsGroup[] => {
  const byDomain = new Map<string, QuotaDimensionInfo[]>();
  for (const dimension of dimensions) {
    const group = byDomain.get(dimension.domain);
    if (group) {
      group.push(dimension);
    } else {
      byDomain.set(dimension.domain, [dimension]);
    }
  }
  return [...byDomain.entries()]
    .map(([domain, entries]) => ({ domain, dimensions: [...entries].sort(compareDimensions) }))
    .sort((left, right) => domainRank(left.domain) - domainRank(right.domain));
};

const QuotaDefaultsMatrix = ({ dimensions }: QuotaDefaultsMatrixProps) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const { data, isLoading, error } = useQuotaDefaults();
  const createDefault = useCreateQuotaDefaultLimit();
  const updateDefault = useUpdateQuotaDefaultLimit();
  const deleteDefault = useDeleteQuotaDefaultLimit();
  const [edits, setEdits] = useState<Record<string, number>>({});
  const [saveError, setSaveError] = useState<string>();
  const [isSaving, setIsSaving] = useState(false);

  const defaults = new Map<string, QuotaDefaultLimit>();
  for (const item of data?.items ?? []) {
    const dimension = item.spec?.dimension;
    if (dimension) {
      defaults.set(dimension, item);
    }
  }

  const storedValue = (dimension: string): number =>
    Number(defaults.get(dimension)?.spec?.value ?? 0);

  // 0 means no default: the dimension is blocked for every tenant without an override.
  const currentValue = (dimension: string): number => edits[dimension] ?? storedValue(dimension);

  const groups = groupByDomain(dimensions);
  const changes = dimensions
    .map((info) => ({ info, value: currentValue(info.id) }))
    .filter(({ info, value }) => value !== storedValue(info.id));
  const isDirty = changes.length > 0;

  const setDimensionValue = (dimension: string, next: number) => {
    const value = Math.max(0, Math.round(next));
    setEdits((current) => ({ ...current, [dimension]: value }));
    setSaveError(undefined);
  };

  const discard = () => {
    setEdits({});
    setSaveError(undefined);
  };

  const save = async () => {
    setSaveError(undefined);
    setIsSaving(true);
    try {
      for (const { info, value } of changes) {
        const existing = defaults.get(info.id);
        if (existing && value > 0) {
          await updateDefault.mutateAsync({
            object: {
              id: existing.id,
              metadata: {
                name: existing.metadata?.name ?? quotaResourceName(info.id),
                version: existing.metadata?.version,
              },
              spec: { dimension: info.id, value: BigInt(value) },
            },
            updateMask: { paths: ['spec.value'] },
            lock: true,
          });
        } else if (existing) {
          await deleteDefault.mutateAsync({ id: existing.id });
        } else if (value > 0) {
          await createDefault.mutateAsync({
            object: {
              metadata: { name: quotaResourceName(info.id) },
              spec: { dimension: info.id, value: BigInt(value) },
            },
          });
        }
      }
      setEdits({});
      addToast({ title: t('Default limits saved'), variant: 'success' });
    } catch (caught) {
      setSaveError(getErrorMessage(caught));
    } finally {
      setIsSaving(false);
    }
  };

  if (isLoading) {
    return <Content component="p">{t('Loading default limits…')}</Content>;
  }

  if (error) {
    return (
      <Content component="p">
        {t('Failed to load default limits: {{error}}', { error: getErrorMessage(error) })}
      </Content>
    );
  }

  return (
    <Stack hasGutter>
      <StackItem>
        <Flex
          justifyContent={{ default: 'justifyContentSpaceBetween' }}
          alignItems={{ default: 'alignItemsCenter' }}
          gap={{ default: 'gapMd' }}
        >
          <FlexItem>
            <Content component="p">
              {t(
                'Default limits apply to every tenant that has no override. A dimension at 0 is blocked.',
              )}
            </Content>
          </FlexItem>
          <FlexItem>
            <Flex gap={{ default: 'gapSm' }}>
              <FlexItem>
                <Button
                  variant="primary"
                  onClick={() => void save()}
                  isDisabled={!isDirty || isSaving}
                  isLoading={isSaving}
                >
                  {t('Save')}
                </Button>
              </FlexItem>
              <FlexItem>
                <Button variant="secondary" onClick={discard} isDisabled={!isDirty || isSaving}>
                  {t('Discard')}
                </Button>
              </FlexItem>
            </Flex>
          </FlexItem>
        </Flex>
      </StackItem>
      {saveError ? (
        <StackItem>
          <Alert variant="danger" isInline title={t('Failed to save the default limits')}>
            {saveError}
          </Alert>
        </StackItem>
      ) : null}
      {groups.map((group) => (
        <StackItem key={group.domain}>
          <Stack hasGutter>
            <StackItem>
              <Content component="h3">{domainHeading(t, group.domain)}</Content>
            </StackItem>
            <StackItem>
              <Gallery hasGutter minWidths={{ default: '260px' }} maxWidths={{ default: '1fr' }}>
                {group.dimensions.map((info) => {
                  const value = currentValue(info.id);
                  return (
                    <GalleryItem key={info.id}>
                      <Stack>
                        <StackItem>
                          <Content component="h4">{`${info.label} (${info.unit})`}</Content>
                        </StackItem>
                        <StackItem>
                          <NumberInput
                            value={value}
                            min={0}
                            widthChars={6}
                            isDisabled={isSaving}
                            inputAriaLabel={t('{{label}} default limit', { label: info.label })}
                            minusBtnAriaLabel={t('Decrease {{label}} default', {
                              label: info.label,
                            })}
                            plusBtnAriaLabel={t('Increase {{label}} default', {
                              label: info.label,
                            })}
                            onMinus={() => setDimensionValue(info.id, value - 1)}
                            onPlus={() => setDimensionValue(info.id, value + 1)}
                            onChange={(event) => {
                              const next = Number(event.currentTarget.value);
                              if (Number.isFinite(next)) {
                                setDimensionValue(info.id, next);
                              }
                            }}
                          />
                        </StackItem>
                      </Stack>
                    </GalleryItem>
                  );
                })}
              </Gallery>
            </StackItem>
          </Stack>
        </StackItem>
      ))}
    </Stack>
  );
};

export default QuotaDefaultsMatrix;
