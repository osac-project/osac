import {
  Card,
  CardBody,
  CardTitle,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Grid,
  GridItem,
  Label,
  List,
  ListItem,
} from '@patternfly/react-core';

import type { AddOnOperator } from '@osac/types/private';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

interface AddOnOperatorDetailsProps {
  operator: AddOnOperator;
}

const AddOnOperatorDetails = ({ operator }: AddOnOperatorDetailsProps) => {
  const { t } = useTranslation();

  return (
    <Card className="pf-v6-u-mt-md">
      <CardTitle>{t('Details')}</CardTitle>
      <CardBody>
        <Grid hasGutter>
          <GridItem md={6}>
            <DescriptionList isCompact>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Status')}</DescriptionListTerm>
                <DescriptionListDescription>
                  <Label color={operator.published ? 'green' : undefined}>
                    {operator.published ? t('Live') : t('Unpublished')}
                  </Label>
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Minimum OpenShift version')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {operator.minOcpVersion || '—'}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Maximum OpenShift version')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {operator.maxOcpVersion || '—'}
                </DescriptionListDescription>
              </DescriptionListGroup>
            </DescriptionList>
          </GridItem>
          <GridItem md={6}>
            <DescriptionList isCompact>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Dependencies')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {operator.dependencies.length > 0 ? (
                    <List>
                      {operator.dependencies.map((dependency, index) => (
                        <ListItem key={`${dependency.id}-${index}`}>{dependency.name}</ListItem>
                      ))}
                    </List>
                  ) : (
                    '—'
                  )}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Exclusions')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {operator.exclusions.length > 0 ? (
                    <List>
                      {operator.exclusions.map((exclusion, index) => (
                        <ListItem key={`${exclusion.id}-${index}`}>{exclusion.name}</ListItem>
                      ))}
                    </List>
                  ) : (
                    '—'
                  )}
                </DescriptionListDescription>
              </DescriptionListGroup>
            </DescriptionList>
          </GridItem>
        </Grid>
      </CardBody>
    </Card>
  );
};

export default AddOnOperatorDetails;
