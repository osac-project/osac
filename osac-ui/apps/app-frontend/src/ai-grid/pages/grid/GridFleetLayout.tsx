import type { ReactNode } from 'react';
import {
  Card,
  Drawer,
  DrawerContent,
  DrawerContentBody,
  DrawerHead,
  DrawerPanelBody,
  DrawerPanelContent,
  Grid,
  Stack,
} from '@patternfly/react-core';

import './grid-fleet.css';

type Props = {
  summaryColumns: 3 | 6;
  summary: ReactNode;
  drawerHead: ReactNode;
  drawerBody: ReactNode;
  children: ReactNode;
};

export const GridFleetLayout = ({
  summaryColumns,
  summary,
  drawerHead,
  drawerBody,
  children,
}: Props) => (
  <Stack hasGutter>
    <Grid hasGutter md={summaryColumns} role="region" aria-label="AI grid summary">
      {summary}
    </Grid>
    <Card className="fleet-region" role="region" aria-label="AI grid map and drawer">
      <Drawer isExpanded isInline isStatic>
        <DrawerContent
          panelContent={
            <DrawerPanelContent widths={{ default: 'width_33' }} className="fleet-drawer">
              <DrawerHead>{drawerHead}</DrawerHead>
              <DrawerPanelBody>{drawerBody}</DrawerPanelBody>
            </DrawerPanelContent>
          }
        >
          <DrawerContentBody>
            <div className="fleet-map-area">{children}</div>
          </DrawerContentBody>
        </DrawerContent>
      </Drawer>
    </Card>
  </Stack>
);
