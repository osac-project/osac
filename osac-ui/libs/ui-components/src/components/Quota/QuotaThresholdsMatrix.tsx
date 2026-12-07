import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Alert,
  Button,
  Content,
  Flex,
  FlexItem,
  Gallery,
  GalleryItem,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  NumberInput,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { QuotaScope, type QuotaThreshold } from '@osac/types';
import {
  useCreateQuotaThreshold,
  useDeleteQuotaThreshold,
  useQuotaThresholds,
  useUpdateQuotaThreshold,
} from '@osac/ui-components/api/v1/quota';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import type { QuotaDimensionInfo } from './quotaDimensions';
import {
  describeQuotaDimensions,
  quotaDimensionCatalog,
  quotaResourceName,
} from './quotaDimensions';

const SAVE_DEBOUNCE_MS = 700;
const DEFAULT_PERCENT = 80;
const RESET_TITLE_ID = 'quota-thresholds-reset-title';

interface QuotaThresholdsMatrixProps {
  tenant: string;
  dimensions?: readonly QuotaDimensionInfo[];
}

const clampPercent = (value: number): number => Math.min(100, Math.max(1, Math.round(value)));

/** The service area a dimension belongs to, as the threshold matrix names it. */
const dimensionContext = (t: (key: string) => string, domain: string, label: string): string => {
  if (domain === 'Bare metal' && label.toLowerCase().includes('bare metal')) {
    return '';
  }
  if (domain === 'Compute') {
    return t('Virtual machines');
  }
  if (domain === 'Storage') {
    return t('Block storage');
  }
  return domain;
};

const dimensionLabel = (t: (key: string) => string, info: QuotaDimensionInfo): string => {
  const context = dimensionContext(t, info.domain, info.label);
  return context && context !== info.label ? `${info.label} (${context})` : info.label;
};

const QuotaThresholdsMatrix = ({ tenant, dimensions }: QuotaThresholdsMatrixProps) => {
  const { t } = useTranslation();
  const { data, isLoading, error: loadError } = useQuotaThresholds(tenant);
  const createThreshold = useCreateQuotaThreshold();
  const updateThreshold = useUpdateQuotaThreshold();
  const deleteThreshold = useDeleteQuotaThreshold();

  const [percents, setPercents] = useState<Record<string, number>>({});
  const [applyPercent, setApplyPercent] = useState(DEFAULT_PERCENT);
  const [saveError, setSaveError] = useState<string>();
  const [isApplying, setIsApplying] = useState(false);
  const [resetOpen, setResetOpen] = useState(false);
  const [isResetting, setIsResetting] = useState(false);
  const savedThresholds = useRef(new Map<string, QuotaThreshold>());
  const saveTimers = useRef(new Map<string, ReturnType<typeof setTimeout>>());

  const serverThresholds = useMemo(() => {
    const thresholds = new Map<string, QuotaThreshold>();
    for (const threshold of data?.items ?? []) {
      const dimension = threshold.spec?.dimension;
      if (!dimension || (threshold.metadata?.project ?? '') !== '') {
        continue;
      }
      thresholds.set(dimension, threshold);
    }
    return thresholds;
  }, [data?.items]);

  const dimensionList = useMemo(() => {
    const ids = new Set(quotaDimensionCatalog().map((entry) => entry.id));
    for (const entry of dimensions ?? []) {
      ids.add(entry.id);
    }
    for (const dimension of serverThresholds.keys()) {
      ids.add(dimension);
    }
    return describeQuotaDimensions(ids);
  }, [dimensions, serverThresholds]);

  useEffect(() => {
    savedThresholds.current.clear();
    for (const timer of saveTimers.current.values()) {
      clearTimeout(timer);
    }
    saveTimers.current.clear();
    setPercents({});
  }, [tenant]);

  useEffect(
    () => () => {
      for (const timer of saveTimers.current.values()) {
        clearTimeout(timer);
      }
      saveTimers.current.clear();
    },
    [],
  );

  const percentFor = (dimension: string): number =>
    percents[dimension] ??
    savedThresholds.current.get(dimension)?.spec?.percent ??
    serverThresholds.get(dimension)?.spec?.percent ??
    DEFAULT_PERCENT;

  const persist = useCallback(
    async (dimension: string, percent: number) => {
      const existing = savedThresholds.current.get(dimension) ?? serverThresholds.get(dimension);
      if (existing) {
        const response = await updateThreshold.mutateAsync({
          object: {
            id: existing.id,
            metadata: {
              name: existing.metadata?.name ?? quotaResourceName(dimension),
              tenant,
              project: '',
              version: existing.metadata?.version,
            },
            spec: { dimension, percent, scope: QuotaScope.TENANT },
          },
          updateMask: { paths: ['spec.percent'] },
          lock: true,
        });
        if (response.object) {
          savedThresholds.current.set(dimension, response.object);
        }
        return;
      }

      const response = await createThreshold.mutateAsync({
        object: {
          metadata: { name: quotaResourceName(dimension), tenant, project: '' },
          spec: { dimension, percent, scope: QuotaScope.TENANT },
        },
      });
      if (!response.object) {
        throw new Error(`Create response missing a threshold for ${dimension}`);
      }
      savedThresholds.current.set(dimension, response.object);
    },
    [createThreshold, serverThresholds, tenant, updateThreshold],
  );

  const persistRef = useRef(persist);
  persistRef.current = persist;

  const clearPendingSaves = () => {
    for (const timer of saveTimers.current.values()) {
      clearTimeout(timer);
    }
    saveTimers.current.clear();
  };

  const changePercent = (dimension: string, next: number) => {
    const percent = clampPercent(next);
    setPercents((current) => ({ ...current, [dimension]: percent }));
    setSaveError(undefined);

    const pending = saveTimers.current.get(dimension);
    if (pending !== undefined) {
      clearTimeout(pending);
    }
    saveTimers.current.set(
      dimension,
      setTimeout(() => {
        saveTimers.current.delete(dimension);
        void persistRef.current(dimension, percent).catch((caught: unknown) => {
          setSaveError(getErrorMessage(caught));
        });
      }, SAVE_DEBOUNCE_MS),
    );
  };

  const applyToAll = async () => {
    clearPendingSaves();
    setSaveError(undefined);
    setIsApplying(true);
    const percent = clampPercent(applyPercent);
    setPercents(Object.fromEntries(dimensionList.map((entry) => [entry.id, percent])));
    try {
      for (const entry of dimensionList) {
        await persist(entry.id, percent);
      }
    } catch (caught) {
      setSaveError(getErrorMessage(caught));
    } finally {
      setIsApplying(false);
    }
  };

  const resetDefaults = async () => {
    clearPendingSaves();
    setSaveError(undefined);
    setIsResetting(true);
    const targets = new Map<string, QuotaThreshold>(serverThresholds);
    for (const [dimension, threshold] of savedThresholds.current) {
      targets.set(dimension, threshold);
    }
    try {
      for (const threshold of targets.values()) {
        await deleteThreshold.mutateAsync({ id: threshold.id });
      }
      savedThresholds.current.clear();
      setPercents({});
      setResetOpen(false);
    } catch (caught) {
      setSaveError(getErrorMessage(caught));
    } finally {
      setIsResetting(false);
    }
  };

  if (isLoading) {
    return <Content component="p">{t('Loading warning thresholds…')}</Content>;
  }

  if (loadError) {
    return (
      <Content component="p">
        {t('Failed to load warning thresholds: {{error}}', {
          error: getErrorMessage(loadError),
        })}
      </Content>
    );
  }

  return (
    <Stack hasGutter>
      {saveError ? (
        <StackItem>
          <Alert variant="danger" isInline title={t('Failed to save the warning threshold')}>
            {saveError}
          </Alert>
        </StackItem>
      ) : null}
      <StackItem>
        <Content component="h2">{t('Warning thresholds')}</Content>
        <Content component="p">
          {t('Trigger in-console alerts when usage crosses each threshold. The default is 80%.')}
        </Content>
      </StackItem>
      <StackItem>
        <Stack>
          <StackItem>
            <Content component="h3">{t('Apply to all dimensions')}</Content>
          </StackItem>
          <StackItem>
            <Flex alignItems={{ default: 'alignItemsCenter' }} gap={{ default: 'gapSm' }}>
              <FlexItem>
                <NumberInput
                  value={applyPercent}
                  min={1}
                  max={100}
                  widthChars={2}
                  unit="%"
                  isDisabled={isApplying || isResetting}
                  inputAriaLabel={t('Apply to all dimensions warning threshold percent')}
                  minusBtnAriaLabel={t('Decrease apply-to-all threshold')}
                  plusBtnAriaLabel={t('Increase apply-to-all threshold')}
                  onMinus={() => setApplyPercent((current) => clampPercent(current - 1))}
                  onPlus={() => setApplyPercent((current) => clampPercent(current + 1))}
                  onChange={(event) => {
                    const next = Number(event.currentTarget.value);
                    if (Number.isFinite(next)) {
                      setApplyPercent(clampPercent(next));
                    }
                  }}
                />
              </FlexItem>
              <FlexItem>
                <Button
                  variant="secondary"
                  onClick={() => void applyToAll()}
                  isDisabled={isApplying || isResetting}
                  isLoading={isApplying}
                >
                  {t('Apply to all')}
                </Button>
              </FlexItem>
              <FlexItem>
                <Button
                  variant="link"
                  onClick={() => setResetOpen(true)}
                  isDisabled={isApplying || isResetting}
                >
                  {t('Reset defaults')}
                </Button>
              </FlexItem>
            </Flex>
          </StackItem>
        </Stack>
      </StackItem>
      <StackItem>
        <Gallery hasGutter minWidths={{ default: '220px' }} maxWidths={{ default: '1fr' }}>
          {dimensionList.map((info) => {
            const percent = percentFor(info.id);
            return (
              <GalleryItem key={info.id}>
                <Stack>
                  <StackItem>
                    <Content component="h4">{dimensionLabel(t, info)}</Content>
                  </StackItem>
                  <StackItem>
                    <NumberInput
                      value={percent}
                      min={1}
                      max={100}
                      widthChars={2}
                      unit="%"
                      isDisabled={isApplying || isResetting}
                      inputAriaLabel={t('{{label}} warning threshold percent', {
                        label: info.label,
                      })}
                      minusBtnAriaLabel={t('Decrease {{label}} threshold', {
                        label: info.label,
                      })}
                      plusBtnAriaLabel={t('Increase {{label}} threshold', {
                        label: info.label,
                      })}
                      onMinus={() => changePercent(info.id, percent - 1)}
                      onPlus={() => changePercent(info.id, percent + 1)}
                      onChange={(event) => {
                        const next = Number(event.currentTarget.value);
                        if (Number.isFinite(next)) {
                          changePercent(info.id, next);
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
      <Modal
        variant="small"
        isOpen={resetOpen}
        onClose={isResetting ? undefined : () => setResetOpen(false)}
        aria-labelledby={RESET_TITLE_ID}
      >
        <ModalHeader
          title={t('Reset warning thresholds?')}
          titleIconVariant="warning"
          labelId={RESET_TITLE_ID}
        />
        <ModalBody>
          {t(
            'This deletes every tenant-level warning threshold and returns all dimensions to the 80% default.',
          )}
        </ModalBody>
        <ModalFooter>
          <Button
            variant="danger"
            onClick={() => void resetDefaults()}
            isDisabled={isResetting}
            isLoading={isResetting}
          >
            {t('Reset defaults')}
          </Button>
          <Button variant="link" onClick={() => setResetOpen(false)} isDisabled={isResetting}>
            {t('Cancel')}
          </Button>
        </ModalFooter>
      </Modal>
    </Stack>
  );
};

export default QuotaThresholdsMatrix;
