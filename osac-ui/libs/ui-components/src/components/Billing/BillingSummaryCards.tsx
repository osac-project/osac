import { Card, CardBody, CardTitle, Flex, FlexItem, Grid, GridItem } from '@patternfly/react-core';
import CheckCircleIcon from '@patternfly/react-icons/dist/esm/icons/check-circle-icon';
import UsersIcon from '@patternfly/react-icons/dist/esm/icons/users-icon';

import { useTranslation } from '../../hooks/useTranslation';

interface BillingSummaryCardsProps {
  providerName: string;
  activeAccountCount?: number;
  linkedTenantCount?: number;
}

const formatCount = (count?: number) => (count === undefined ? '—' : String(count));

const BillingSummaryCards = ({
  providerName,
  activeAccountCount,
  linkedTenantCount,
}: BillingSummaryCardsProps) => {
  const { t } = useTranslation();
  const cards = [
    {
      label: t('Active {{provider}} accounts', { provider: providerName }),
      value: formatCount(activeAccountCount),
      Icon: CheckCircleIcon,
    },
    {
      label: t('Linked OSAC tenants'),
      value: formatCount(linkedTenantCount),
      Icon: UsersIcon,
    },
  ];

  return (
    <Grid hasGutter>
      {cards.map((card) => (
        <GridItem key={card.label} md={6}>
          <Card component="article" aria-label={card.label} isFullHeight>
            <CardTitle>
              <Flex alignItems={{ default: 'alignItemsCenter' }}>
                <FlexItem>
                  <card.Icon aria-hidden />
                </FlexItem>
                <FlexItem>{card.label}</FlexItem>
              </Flex>
            </CardTitle>
            <CardBody>{card.value}</CardBody>
          </Card>
        </GridItem>
      ))}
    </Grid>
  );
};

export default BillingSummaryCards;
