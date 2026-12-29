import { type ReactNode, useContext, useEffect, useState } from 'react';
import { Navigate, Route, Routes, useLocation } from 'react-router-dom';
import {
  Bullseye,
  Page,
  PageContext,
  PageSection,
  SkipToContent,
  Spinner,
} from '@patternfly/react-core';

import { isRoute, useExtensions } from '@osac/extensions';
import { ServiceTier } from '@osac/types';
import AddOnOperatorDetailsPage from '@osac/ui-components/components/AddOnOperator/AddOnOperatorDetailsPage';
import AddOnOperatorsPage from '@osac/ui-components/components/AddOnOperator/AddOnOperatorsPage';
import BareMetalCatalogLaunchPage from '@osac/ui-components/components/BareMetalInstance/CreateWizard/BareMetalCatalogLaunchPage';
import BareMetalInstanceCatalogItemDetailPage from '@osac/ui-components/components/BareMetalInstanceCatalogItem/Details/BareMetalInstanceCatalogItemDetailPage';
import { BillingPage } from '@osac/ui-components/components/Billing/BillingPage';
import { CatalogItemCreatePage } from '@osac/ui-components/components/CatalogItem/CatalogItemCreatePage';
import CatalogItemEditPage from '@osac/ui-components/components/CatalogItem/CatalogItemEditPage';
import ClusterCatalogLaunchPage from '@osac/ui-components/components/Cluster/CreateWizard/ClusterCatalogLaunchPage';
import ClusterCatalogItemDetailPage from '@osac/ui-components/components/ClusterCatalogItem/Details/ClusterCatalogItemDetailPage';
import ErrorBoundary from '@osac/ui-components/components/ErrorBoundary/ErrorBoundary';
import ExternalIpRoutes from '@osac/ui-components/components/ExternalIp/ExternalIpRoutes';
import { ExternalIpPoolRoutes } from '@osac/ui-components/components/ExternalIpPool/ExternalIpPoolRoutes';
import IdentityProviderRoutes from '@osac/ui-components/components/IdentityProvider/IdentityProviderRoutes';
import NotificationSubscriptionWizard from '@osac/ui-components/components/Notification/CreateWizard/NotificationSubscriptionWizard';
import NotificationCenter from '@osac/ui-components/components/Notification/drawer/NotificationCenter';
import NotificationDetailPage from '@osac/ui-components/components/Notification/NotificationDetailPage';
import ProviderNotificationsPage from '@osac/ui-components/components/Notification/ProviderNotificationsPage';
import TenantNotificationsPage from '@osac/ui-components/components/Notification/TenantNotificationsPage';
import ProjectRoutes from '@osac/ui-components/components/Project/ProjectRoutes';
import ProjectMembershipRoutes from '@osac/ui-components/components/ProjectMembership/ProjectMembershipRoutes';
import RoleBindingRoutes from '@osac/ui-components/components/RoleBinding/RoleBindingRoutes';
import SecretRoutes from '@osac/ui-components/components/Secret/SecretRoutes';
import VmCatalogLaunchPage from '@osac/ui-components/components/vm/CreateWizard/VmCatalogLaunchPage';
import VMCatalogItemDetailPage from '@osac/ui-components/components/VMCatalogItem/Details/VMCatalogItemDetailPage';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import ProviderQuotasPage from '@osac/ui-components/pages/admin/ProviderQuotasPage';
import NatGatewayCreatePage from '@osac/ui-components/pages/networking/NatGatewayCreatePage';
import NatGatewaysListPage from '@osac/ui-components/pages/networking/NatGatewaysListPage';
import { SecurityGroupCreatePage } from '@osac/ui-components/pages/networking/SecurityGroupCreatePage';
import { SecurityGroupDetailPage } from '@osac/ui-components/pages/networking/SecurityGroupDetailPage';
import { SecurityGroupsListPage } from '@osac/ui-components/pages/networking/SecurityGroupsListPage';
import { SubnetCreatePage } from '@osac/ui-components/pages/networking/SubnetCreatePage';
import { SubnetDetailPage } from '@osac/ui-components/pages/networking/SubnetDetailPage';
import { SubnetsListPage } from '@osac/ui-components/pages/networking/SubnetsListPage';
import { VirtualNetworkDetailPage } from '@osac/ui-components/pages/networking/VirtualNetworkDetailPage';
import { VirtualNetworksListPage } from '@osac/ui-components/pages/networking/VirtualNetworksListPage';
import { BareMetalRoutes } from '@osac/ui-components/pages/tenant/BareMetalRoutes';
import CatalogPage from '@osac/ui-components/pages/tenant/CatalogPage';
import { ClusterRoutes } from '@osac/ui-components/pages/tenant/ClusterRoutes';
import TenantQuotasPage from '@osac/ui-components/pages/tenant/TenantQuotasPage';
import { VmRoutes } from '@osac/ui-components/pages/tenant/VmRoutes';
import { VolumeRoutes } from '@osac/ui-components/pages/tenant/VolumeRoutes';

import { BareMetalInstanceTypeRoutes } from './BareMetalInstanceTypeRoutes';
import { DiskImageRoutes } from './DiskImageRoutes';
import { InstanceTypeRoutes } from './InstanceTypeRoutes';
import { ServiceRoute } from './ServiceRoute';
import { ShellMasthead } from './ShellMasthead';
import { defaultRouteForRole } from './shellRoutes';
import { ShellSidebar } from './ShellSidebar';
import { StorageRoutes } from './StorageRoutes';
import { TenantRoutes } from './TenantRoutes';
import LazyComponent from '../extensions/LazyComponent';

const MAIN_CONTENT_ID = 'osac-main-content';

const ShellRoute = ({ children }: { children: ReactNode }) => {
  const { pathname } = useLocation();

  return <ErrorBoundary key={pathname}>{children}</ErrorBoundary>;
};

/**
 * PatternFly keeps an expanded mobile sidebar open across route changes, so
 * the page you navigate to renders underneath the overlay: its breadcrumb,
 * heading, and form fields are covered, and the clicks meant for them land on
 * nav items instead — PF only closes the overlay when a mousedown reaches
 * main, and nothing under the sidebar ever does. Close the overlay on every
 * navigation so each destination arrives full-width.
 */
const CollapseMobileSidebarOnNavigate = () => {
  const { pathname } = useLocation();
  const { isMobile, isSidebarOpen, onSidebarToggle } = useContext(PageContext);

  useEffect(() => {
    if (isMobile && isSidebarOpen) {
      onSidebarToggle();
    }
    // Keyed on the route only, deliberately: re-running when the sidebar state
    // changes would immediately close the sidebar the user just opened.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pathname]);

  return null;
};

export const AppShell = ({ logout }: { logout: () => Promise<void> }) => {
  const { role } = useSession();
  const { t } = useTranslation();
  const [federatedRoutes, federatedRoutesLoading] = useExtensions(isRoute);
  const [isNotificationsOpen, setNotificationsOpen] = useState(false);

  const defaultRoute = defaultRouteForRole(role);
  const hasNotificationsRoute =
    role === 'tenant-admin' || role === 'tenant-user' || role === 'admin';

  return (
    <Page
      masthead={
        <ShellMasthead
          onLogout={logout}
          isNotificationsOpen={isNotificationsOpen}
          onNotificationsToggle={() => setNotificationsOpen((current) => !current)}
          showNotifications={hasNotificationsRoute}
        />
      }
      sidebar={<ShellSidebar />}
      notificationDrawer={
        hasNotificationsRoute ? (
          <NotificationCenter
            onClose={() => setNotificationsOpen(false)}
            open={isNotificationsOpen}
          />
        ) : undefined
      }
      isNotificationDrawerExpanded={isNotificationsOpen}
      isManagedSidebar
      mainContainerId={MAIN_CONTENT_ID}
      skipToContent={
        <SkipToContent href={`#${MAIN_CONTENT_ID}`}>{t('Skip to content')}</SkipToContent>
      }
    >
      <CollapseMobileSidebarOnNavigate />
      <Routes>
        <Route
          path="/catalog"
          element={
            <ShellRoute>
              <CatalogPage />
            </ShellRoute>
          }
        />
        {federatedRoutes.map((route) => {
          const { path } = route.properties;
          return (
            <Route
              key={route.id}
              path={path}
              element={
                <LazyComponent
                  codeRef={route.properties.component}
                  componentProps={{}}
                  pluginId={route.pluginId}
                  extensionId={route.id}
                  fallback={
                    <PageSection>
                      <Bullseye>
                        <Spinner aria-label={t('Loading route')} />
                      </Bullseye>
                    </PageSection>
                  }
                />
              }
            />
          );
        })}
        <Route
          path="/catalog/vms"
          element={
            <ShellRoute>
              <ServiceRoute service={ServiceTier.VMAAS}>
                <CatalogPage routeKind="vm" />
              </ServiceRoute>
            </ShellRoute>
          }
        />
        <Route
          path="/catalog/clusters"
          element={
            <ShellRoute>
              <ServiceRoute service={ServiceTier.CAAS}>
                <CatalogPage routeKind="cluster" />
              </ServiceRoute>
            </ShellRoute>
          }
        />
        <Route
          path="/catalog/bare-metal"
          element={
            <ShellRoute>
              <ServiceRoute service={ServiceTier.BMAAS}>
                <CatalogPage routeKind="bm" />
              </ServiceRoute>
            </ShellRoute>
          }
        />
        {(role === 'admin' || role === 'tenant-admin') && (
          <>
            <Route
              path="/catalog/:kind/create"
              element={
                <ShellRoute>
                  <CatalogItemCreatePage />
                </ShellRoute>
              }
            />
            <Route
              path="/catalog/:kind/:id/edit"
              element={
                <ShellRoute>
                  <CatalogItemEditPage />
                </ShellRoute>
              }
            />
          </>
        )}
        {(role === 'tenant-admin' || role === 'tenant-user') && (
          <>
            <Route
              path="/catalog/vms/:id/launch"
              element={
                <ShellRoute>
                  <ServiceRoute service={ServiceTier.VMAAS}>
                    <VmCatalogLaunchPage />
                  </ServiceRoute>
                </ShellRoute>
              }
            />
            <Route
              path="/catalog/clusters/:id/launch"
              element={
                <ShellRoute>
                  <ServiceRoute service={ServiceTier.CAAS}>
                    <ClusterCatalogLaunchPage />
                  </ServiceRoute>
                </ShellRoute>
              }
            />
            <Route
              path="/catalog/bare-metal/:id/launch"
              element={
                <ShellRoute>
                  <ServiceRoute service={ServiceTier.BMAAS}>
                    <BareMetalCatalogLaunchPage />
                  </ServiceRoute>
                </ShellRoute>
              }
            />
          </>
        )}
        <Route
          path="/catalog/vms/:id"
          element={
            <ShellRoute>
              <ServiceRoute service={ServiceTier.VMAAS}>
                <VMCatalogItemDetailPage />
              </ServiceRoute>
            </ShellRoute>
          }
        />
        <Route
          path="/catalog/clusters/:id"
          element={
            <ShellRoute>
              <ServiceRoute service={ServiceTier.CAAS}>
                <ClusterCatalogItemDetailPage />
              </ServiceRoute>
            </ShellRoute>
          }
        />
        <Route
          path="/catalog/bare-metal/:id"
          element={
            <ShellRoute>
              <ServiceRoute service={ServiceTier.BMAAS}>
                <BareMetalInstanceCatalogItemDetailPage />
              </ServiceRoute>
            </ShellRoute>
          }
        />
        <Route
          path="/projects/*"
          element={
            <ShellRoute>
              <ProjectRoutes />
            </ShellRoute>
          }
        />
        <Route
          path="/project-membership/*"
          element={
            <ShellRoute>
              <ProjectMembershipRoutes />
            </ShellRoute>
          }
        />
        <Route
          path="/admin/tenants/*"
          element={
            <ShellRoute>
              <TenantRoutes />
            </ShellRoute>
          }
        />
        <Route
          path="/admin/billing"
          element={
            <ShellRoute>
              <BillingPage />
            </ShellRoute>
          }
        />
        <Route
          path="/admin/infrastructure/storage/*"
          element={
            <ShellRoute>
              <StorageRoutes />
            </ShellRoute>
          }
        />
        <Route
          path="/admin/infrastructure/add-on-operators"
          element={
            <ShellRoute>
              <ServiceRoute service={ServiceTier.CAAS}>
                <AddOnOperatorsPage />
              </ServiceRoute>
            </ShellRoute>
          }
        />
        <Route
          path="/admin/infrastructure/add-on-operators/:operatorId"
          element={
            <ShellRoute>
              <ServiceRoute service={ServiceTier.CAAS}>
                <AddOnOperatorDetailsPage />
              </ServiceRoute>
            </ShellRoute>
          }
        />
        <Route
          path="/admin/infrastructure/instance-types/*"
          element={
            <ShellRoute>
              <ServiceRoute service={ServiceTier.VMAAS}>
                <InstanceTypeRoutes />
              </ServiceRoute>
            </ShellRoute>
          }
        />
        <Route
          path="/admin/infrastructure/baremetal-instance-types/*"
          element={
            <ShellRoute>
              <ServiceRoute service={ServiceTier.BMAAS}>
                <BareMetalInstanceTypeRoutes />
              </ServiceRoute>
            </ShellRoute>
          }
        />
        <Route
          path="/admin/infrastructure/disk-images/*"
          element={
            <ShellRoute>
              <DiskImageRoutes />
            </ShellRoute>
          }
        />
        <Route
          path="/admin/infrastructure/external-ip-pools/*"
          element={
            <ShellRoute>
              <ExternalIpPoolRoutes />
            </ShellRoute>
          }
        />
        <Route
          path="/tenant/identity-provider/*"
          element={
            <ShellRoute>
              <IdentityProviderRoutes />
            </ShellRoute>
          }
        />
        <Route
          path="/tenant/role-binding/*"
          element={
            <ShellRoute>
              <RoleBindingRoutes />
            </ShellRoute>
          }
        />
        {role !== 'admin' && (
          <>
            <Route
              path="/vms/*"
              element={
                <ShellRoute>
                  <ServiceRoute service={ServiceTier.VMAAS}>
                    <VmRoutes />
                  </ServiceRoute>
                </ShellRoute>
              }
            />
            <Route
              path="/clusters/*"
              element={
                <ShellRoute>
                  <ServiceRoute service={ServiceTier.CAAS}>
                    <ClusterRoutes />
                  </ServiceRoute>
                </ShellRoute>
              }
            />
            <Route
              path="/bare-metal/*"
              element={
                <ShellRoute>
                  <ServiceRoute service={ServiceTier.BMAAS}>
                    <BareMetalRoutes />
                  </ServiceRoute>
                </ShellRoute>
              }
            />
          </>
        )}
        {role === 'tenant-admin' && (
          <Route
            path="/storage/volumes/*"
            element={
              <ShellRoute>
                <VolumeRoutes />
              </ShellRoute>
            }
          />
        )}
        <Route
          path="/networking/virtual-networks"
          element={
            <ShellRoute>
              <VirtualNetworksListPage />
            </ShellRoute>
          }
        />
        <Route
          path="/networking/virtual-networks/:id"
          element={
            <ShellRoute>
              <VirtualNetworkDetailPage />
            </ShellRoute>
          }
        />
        <Route
          path="/networking/subnets"
          element={
            <ShellRoute>
              <SubnetsListPage />
            </ShellRoute>
          }
        />
        <Route
          path="/networking/subnets/create"
          element={
            <ShellRoute>
              <SubnetCreatePage />
            </ShellRoute>
          }
        />
        <Route
          path="/networking/subnets/:id"
          element={
            <ShellRoute>
              <SubnetDetailPage />
            </ShellRoute>
          }
        />
        <Route
          path="/networking/security-groups"
          element={
            <ShellRoute>
              <SecurityGroupsListPage />
            </ShellRoute>
          }
        />
        <Route
          path="/networking/security-groups/create"
          element={
            <ShellRoute>
              <SecurityGroupCreatePage />
            </ShellRoute>
          }
        />
        <Route
          path="/networking/security-groups/:id"
          element={
            <ShellRoute>
              <SecurityGroupDetailPage />
            </ShellRoute>
          }
        />
        <Route
          path="/networking/external-ips/*"
          element={
            <ShellRoute>
              <ExternalIpRoutes />
            </ShellRoute>
          }
        />
        <Route
          path="/networking/nat-gateways"
          element={
            <ShellRoute>
              <NatGatewaysListPage />
            </ShellRoute>
          }
        />
        <Route
          path="/networking/nat-gateways/create"
          element={
            <ShellRoute>
              <NatGatewayCreatePage />
            </ShellRoute>
          }
        />
        <Route
          path="/secrets/*"
          element={
            <ShellRoute>
              <SecretRoutes />
            </ShellRoute>
          }
        />
        {role === 'admin' ? (
          <Route
            path="/admin/quotas"
            element={
              <ShellRoute>
                <ProviderQuotasPage />
              </ShellRoute>
            }
          />
        ) : null}
        {role === 'admin' ? (
          <Route
            path="/admin/notifications"
            element={
              <ShellRoute>
                <ProviderNotificationsPage />
              </ShellRoute>
            }
          />
        ) : null}
        {role === 'tenant-admin' ? (
          <Route
            path="/quotas"
            element={
              <ShellRoute>
                <TenantQuotasPage />
              </ShellRoute>
            }
          />
        ) : null}
        {hasNotificationsRoute && (
          <Route
            path="/notifications"
            element={
              <ShellRoute>
                <TenantNotificationsPage />
              </ShellRoute>
            }
          />
        )}
        {hasNotificationsRoute && (
          <Route
            path="/notifications/:id"
            element={
              <ShellRoute>
                <NotificationDetailPage />
              </ShellRoute>
            }
          />
        )}
        {hasNotificationsRoute && (
          <Route
            path="/notifications/subscriptions/create"
            element={
              <ShellRoute>
                <NotificationSubscriptionWizard />
              </ShellRoute>
            }
          />
        )}
        <Route
          path="*"
          element={
            federatedRoutesLoading ? (
              <Spinner aria-label={t('Loading extensions')} />
            ) : (
              <Navigate to={defaultRoute} replace />
            )
          }
        />
      </Routes>
    </Page>
  );
};
