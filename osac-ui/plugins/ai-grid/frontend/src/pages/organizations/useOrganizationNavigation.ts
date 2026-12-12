import { useNavigate } from 'react-router-dom';
import { useNotifications, type NotifyInput } from '../../notifications/useNotifications';
import { STANDALONE_ORGANIZATION_LIST, useOrganizationListPath } from './organizationPaths';

export const useOrganizationNavigation = () => {
  const navigate = useNavigate();
  const { notify } = useNotifications();
  const listPath = useOrganizationListPath();

  return (path: string, notice: NotifyInput, options?: { replace: boolean }) => {
    // OSAC remounts the remote when the pathname changes. Deliver its toast on the destination.
    if (listPath !== STANDALONE_ORGANIZATION_LIST) {
      void navigate(path, { ...options, state: { notice: notice.title } });
      return;
    }
    notify(notice);
    void navigate(path, options);
  };
};
