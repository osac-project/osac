import {
  Card,
  CardBody,
  CardHeader,
  CardTitle,
  Divider,
  Flex,
  FlexItem,
  Label,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import CatalogItemCardFooter from '@osac/ui-components/components/catalog/CatalogItemCardFooter';
import CatalogItemPrice from '@osac/ui-components/components/catalog/CatalogItemPrice';
import type { CatalogItemResourceLookups } from '@osac/ui-components/components/catalog/catalogItemResourceLookups';
import CatalogItemResources from '@osac/ui-components/components/catalog/CatalogItemResources';
import ResourceNameField from '@osac/ui-components/components/Resource/ResourceNameField';
import { useSession } from '@osac/ui-components/hooks/use-session';

import CatalogItemActionsMenu from './CatalogItemActionsMenuForItem';
import { CatalogItem, catalogItemDetailsPath, getCatalogItemKind } from './catalogItemDisplay';
import { useTranslation } from '../../hooks/useTranslation';
import { CatalogItemIcon } from '../../icons';

import './CatalogItemCard.css';

export interface CatalogItemCardSelection {
  selected: boolean;
  onSelect: () => void;
}

interface CatalogItemCardProps {
  item: CatalogItem;
  selection?: CatalogItemCardSelection;
  resourceLookups: CatalogItemResourceLookups;
}

const CatalogItemCard = ({ item, selection, resourceLookups }: CatalogItemCardProps) => {
  const { t } = useTranslation();
  const { role, tenantId } = useSession();
  const isWizardMode = Boolean(selection);
  const pricing =
    item.$typeName === 'osac.public.v1.ComputeInstanceCatalogItem' ||
    item.$typeName === 'osac.public.v1.ClusterCatalogItem'
      ? item.pricing
      : undefined;
  const cardId = `catalog-item-card-${item.id}`;
  const titleId = `${cardId}-title`;

  return (
    <Card
      id={cardId}
      ouiaId={`catalog-item-option-${item.id}`}
      variant={item.published ? 'default' : 'secondary'}
      isSelectable={isWizardMode}
      isSelected={selection?.selected}
      isDisabled={isWizardMode && !item.published}
      isFullHeight
    >
      <CardHeader
        className="catalog-item-card-header"
        actions={{
          actions: !isWizardMode ? (
            <Flex flexWrap={{ default: 'nowrap' }} spaceItems={{ default: 'spaceItemsSm' }}>
              <FlexItem>
                {item.published ? (
                  <Label color="green">{t('Live')}</Label>
                ) : (
                  <Label>{t('Unpublished')}</Label>
                )}
              </FlexItem>
              {!isWizardMode ? (
                <FlexItem>
                  <CatalogItemActionsMenu item={item} role={role} tenantId={tenantId} />
                </FlexItem>
              ) : null}
            </Flex>
          ) : null,
        }}
        selectableActions={
          isWizardMode && selection
            ? {
                variant: 'single',
                name: 'selectedCatalogItem',
                selectableActionId: `selectedCatalogItem-${item.id}`,
                selectableActionAriaLabel: item.metadata?.name,
                hasNoOffset: true,
                onChange: () => {
                  selection.onSelect();
                },
              }
            : undefined
        }
      >
        <CatalogItemIcon kind={getCatalogItemKind(item)} isActive />
      </CardHeader>
      <CardTitle id={titleId}>
        <ResourceNameField
          resource={item}
          detailsUrl={isWizardMode ? undefined : catalogItemDetailsPath(item)}
        />
      </CardTitle>
      <Divider />
      <CardBody>
        <Stack hasGutter>
          <StackItem>
            <CatalogItemResources catalogItem={item} resourceLookups={resourceLookups} />
          </StackItem>
          {pricing ? (
            <StackItem>
              <CatalogItemPrice pricing={pricing} />
            </StackItem>
          ) : null}
        </Stack>
      </CardBody>
      <Divider />
      <CatalogItemCardFooter catalogItem={item} role={role} isWizardMode={isWizardMode} />
    </Card>
  );
};

export default CatalogItemCard;
