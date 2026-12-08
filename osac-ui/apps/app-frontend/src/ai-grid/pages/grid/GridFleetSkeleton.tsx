import {
  Card,
  CardBody,
  CardHeader,
  CardTitle,
  Flex,
  Grid,
  Skeleton,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';

import { GridFleetLayout } from './GridFleetLayout';
import { StatCard } from '../../components/StatCard';

export const GridFleetSkeleton = () => (
  <GridFleetLayout
    summaryColumns={6}
    summary={
      <>
        <Card isCompact isFullHeight>
          <CardTitle>Cluster details</CardTitle>
          <CardBody>
            <Grid hasGutter span={4}>
              {['Total', 'Ready'].map((label) => (
                <Stack key={label}>
                  <StackItem>
                    <Skeleton aria-hidden="true" fontSize="2xl" width="2rem" />
                  </StackItem>
                  <StackItem>{label}</StackItem>
                </Stack>
              ))}
            </Grid>
          </CardBody>
        </Card>
        <StatCard label="Sites" value={null} />
      </>
    }
    drawerHead={<Skeleton aria-hidden="true" width="100%" height="2.25rem" />}
    drawerBody={
      <Stack hasGutter>
        <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsSm' }}>
          <Title headingLevel="h2" size="md">
            Clusters
          </Title>
          <Skeleton aria-hidden="true" fontSize="sm" width="1.5rem" />
        </Flex>
        <Skeleton aria-hidden="true" height="2rem" width="85%" />
        <Stack hasGutter aria-hidden="true">
          {[1, 2, 3].map((row) => (
            <Card key={row} isCompact>
              <CardHeader>
                <CardTitle>
                  <Flex
                    justifyContent={{ default: 'justifyContentSpaceBetween' }}
                    flexWrap={{ default: 'nowrap' }}
                  >
                    <Skeleton fontSize="md" width="55%" />
                    <Skeleton fontSize="sm" width="3.5rem" />
                  </Flex>
                </CardTitle>
              </CardHeader>
              <CardBody>
                <Skeleton fontSize="sm" width="75%" />
              </CardBody>
            </Card>
          ))}
        </Stack>
      </Stack>
    }
  >
    <Skeleton aria-hidden="true" height="100%" />
  </GridFleetLayout>
);
