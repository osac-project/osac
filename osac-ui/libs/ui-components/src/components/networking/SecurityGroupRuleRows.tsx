import {
  Button,
  FormSection,
  Grid,
  GridItem,
  HelperText,
  HelperTextItem,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import PlusCircleIcon from '@patternfly/react-icons/dist/esm/icons/plus-circle-icon';
import { FieldArray, useFormikContext } from 'formik';

import { Protocol } from '@osac/types';

import {
  type RuleDirection,
  type SecurityGroupRulesFormValues,
  emptyRuleFormValues,
  protocolOptions,
  showPortRange,
} from './securityGroupRuleUtils';
import { useTranslation } from '../../hooks/useTranslation';
import IntegerField from '../Form/base/IntegerField';
import TextField from '../Form/base/TextField';
import { SelectField } from '../Form/SelectField';
import { SubtleContent } from '../SubtleContent/SubtleContent';

interface SecurityGroupRuleRowsProps {
  direction: RuleDirection;
  icmpRejected?: boolean;
}

export const SecurityGroupRuleRows = ({
  direction,
  icmpRejected = false,
}: SecurityGroupRuleRowsProps) => {
  const { t } = useTranslation();
  const { values } = useFormikContext<SecurityGroupRulesFormValues>();

  const sectionTitle = direction === 'ingress' ? t('Inbound rules') : t('Outbound rules');
  const cidrLabel = direction === 'ingress' ? t('Source IPv4 CIDR') : t('Destination IPv4 CIDR');
  const emptyMessage =
    direction === 'ingress'
      ? t('Inbound traffic is blocked until you add a rule.')
      : t('Outbound traffic is blocked until you add a rule.');
  const rules = values[direction] ?? [];
  const defaultProtocolOptions = protocolOptions(t);
  const icmpProtocolOptions = protocolOptions(t, Protocol.ICMP);

  return (
    <FieldArray name={direction}>
      {(helpers) => (
        <FormSection title={sectionTitle} titleElement="h3">
          <Stack hasGutter>
            {rules.length === 0 && (
              <StackItem>
                <SubtleContent component="p">{emptyMessage}</SubtleContent>
              </StackItem>
            )}

            {rules.map((rule, index) => {
              const rowPrefix = `${direction}-${index}`;
              const needsPorts = showPortRange(rule.protocol);
              return (
                <StackItem key={rowPrefix}>
                  <Grid hasGutter>
                    <GridItem md={3}>
                      <SelectField
                        name={`${direction}.${index}.protocol`}
                        label={t('Protocol')}
                        fieldId={`${rowPrefix}-protocol`}
                        isRequired
                        options={
                          rule.protocol === Protocol.ICMP
                            ? icmpProtocolOptions
                            : defaultProtocolOptions
                        }
                      />
                    </GridItem>
                    {needsPorts && (
                      <>
                        <GridItem md={2}>
                          <IntegerField
                            name={`${direction}.${index}.portFrom`}
                            label={t('Port from')}
                            fieldId={`${rowPrefix}-port-from`}
                            isRequired
                          />
                        </GridItem>
                        <GridItem md={2}>
                          <IntegerField
                            name={`${direction}.${index}.portTo`}
                            label={t('Port to')}
                            fieldId={`${rowPrefix}-port-to`}
                            isRequired
                          />
                        </GridItem>
                      </>
                    )}
                    <GridItem md={needsPorts ? 3 : 5}>
                      <TextField
                        name={`${direction}.${index}.ipv4Cidr`}
                        label={cidrLabel}
                        fieldId={`${rowPrefix}-ipv4-cidr`}
                        isRequired
                        placeholder="0.0.0.0/0"
                      />
                    </GridItem>
                    <GridItem md={2}>
                      <Button variant="link" isInline onClick={() => helpers.remove(index)}>
                        {t('Remove')}
                      </Button>
                    </GridItem>
                  </Grid>
                  {icmpRejected && rule.protocol === Protocol.ICMP && (
                    <HelperText>
                      <HelperTextItem variant="error">
                        {t(
                          'This ICMP rule was rejected. Remove it or use All, which also allows TCP and UDP.',
                        )}
                      </HelperTextItem>
                    </HelperText>
                  )}
                </StackItem>
              );
            })}

            <StackItem>
              <Button
                variant="link"
                isInline
                icon={<PlusCircleIcon />}
                onClick={() => helpers.push(emptyRuleFormValues())}
              >
                {t('Add rule')}
              </Button>
            </StackItem>
          </Stack>
        </FormSection>
      )}
    </FieldArray>
  );
};

export default SecurityGroupRuleRows;
