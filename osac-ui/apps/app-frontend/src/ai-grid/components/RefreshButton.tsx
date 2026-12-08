import { Button, Spinner, Tooltip } from '@patternfly/react-core';
import { SyncAltIcon } from '@patternfly/react-icons/dist/esm/icons/sync-alt-icon';

type Props = {
  onRefresh: () => void;
  isRefreshing?: boolean;
  isDisabled?: boolean;
};

/**
 * Reloads a page's data now. Pages already poll, so this is a plain icon button in the toolbar
 * rather than a prominent action.
 */
export const RefreshButton: React.FC<Props> = ({ onRefresh, isRefreshing, isDisabled }) => (
  <Tooltip content="Refresh">
    <Button
      variant="plain"
      aria-label="Refresh"
      icon={isRefreshing ? <Spinner size="md" aria-label="Refreshing" /> : <SyncAltIcon />}
      isDisabled={isDisabled || isRefreshing}
      onClick={onRefresh}
    />
  </Tooltip>
);
