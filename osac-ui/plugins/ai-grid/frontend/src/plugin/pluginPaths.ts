import { generatePath, matchPath, parsePath } from 'react-router-dom';
import { SUBSCRIPTION_NOTIFICATION_SOURCE } from '../notifications/fulfillmentSubscriptionWatch';
import { MODEL_NOTIFICATION_SOURCE } from '../notifications/fulfillmentModelWatch';
import type { NotificationLink } from '../notifications/useNotifications';

export const AI_GRID_PATH = '/extensions/ai-grid';

export const pluginSections = {
  overview: 'overview',
  monitoring: 'monitoring',
  clusters: 'clusters',
  models: 'models',
  subscriptions: 'subscriptions',
} as const;

export const pluginSectionPath = (section: keyof typeof pluginSections) => `${AI_GRID_PATH}/${pluginSections[section]}`;

export const pluginModelRoutes = {
  deploy: `${pluginSections.models}/deploy`,
  view: `${pluginSections.models}/view/:id`,
  viewDetails: `${pluginSections.models}/view/:id/details`,
  edit: `${pluginSections.models}/edit/:id`,
  legacyEditView: `${pluginSections.models}/view/edit`,
} as const;

// The legacy edit bookmark for model "view" occupies the usual details URL for model "edit".
const modelViewRoute = (id: string) =>
  id.toLowerCase() === 'edit' ? pluginModelRoutes.viewDetails : pluginModelRoutes.view;

export const pluginModelPaths = {
  modelDeployPath: `${AI_GRID_PATH}/${pluginModelRoutes.deploy}`,
  modelViewPath: (id: string) => generatePath(`${AI_GRID_PATH}/${modelViewRoute(id)}`, { id }),
  modelEditPath: (id: string) => generatePath(`${AI_GRID_PATH}/${pluginModelRoutes.edit}`, { id }),
};

const otherActionRoutes = [
  ...Object.values(pluginSections).map((section) => `/${section}`),
  `/${pluginSections.clusters}/:name`,
  `/${pluginSections.subscriptions}/create`,
  `/${pluginSections.subscriptions}/view/:id`,
  `/${pluginSections.subscriptions}/edit/:id`,
];

export const pluginActionPath = ({ to, modelView }: NotificationLink) => {
  const { pathname = '', search = '', hash = '' } = parsePath(to);
  const mounted = pathname.startsWith(`${AI_GRID_PATH}/`);
  const relative = mounted ? pathname.slice(AI_GRID_PATH.length) : pathname;
  const sourceKey = matchPath('/models/*', relative)
    ? MODEL_NOTIFICATION_SOURCE
    : matchPath('/subscriptions/*', relative)
      ? SUBSCRIPTION_NOTIFICATION_SOURCE
      : undefined;
  const source =
    sourceKey && !new URLSearchParams(search).has(sourceKey) ? `${search ? '&' : '?'}${sourceKey}=provider` : '';
  const suffix = `${search}${source}${hash}`;

  if (matchPath(`/${pluginModelRoutes.deploy}`, relative)) {
    return `${modelView === true ? pluginModelPaths.modelViewPath('deploy') : pluginModelPaths.modelDeployPath}${suffix}`;
  }
  if (matchPath(`/${pluginModelRoutes.legacyEditView}`, relative)) {
    return `${pluginModelPaths.modelEditPath('view')}${suffix}`;
  }

  const canonicalModel = [pluginModelRoutes.view, pluginModelRoutes.viewDetails, pluginModelRoutes.edit].some((route) =>
    matchPath(`/${route}`, relative),
  );
  if (!mounted || !canonicalModel) {
    const legacyEdit = /^\/models\/([^/]+)\/edit\/?$/.exec(relative)?.[1];
    if (legacyEdit) return `${AI_GRID_PATH}/${pluginModelRoutes.edit.replace(':id', () => legacyEdit)}${suffix}`;

    const legacyView = /^\/models\/([^/]+)\/?$/.exec(relative)?.[1];
    if (legacyView) return `${AI_GRID_PATH}/${modelViewRoute(legacyView).replace(':id', () => legacyView)}${suffix}`;
  }

  if (canonicalModel || otherActionRoutes.some((route) => matchPath(route, relative))) {
    return `${AI_GRID_PATH}${relative}${suffix}`;
  }

  return undefined;
};

export const storedPluginActionPath = (action: NotificationLink) => {
  const { pathname = '', search = '', hash = '' } = parsePath(action.to);
  const previousView = matchPath(`${AI_GRID_PATH}/${pluginModelRoutes.view}`, pathname)?.params.id;
  // Stored actions can use either meaning of the old mounted /models/view/edit path.
  if (previousView?.toLowerCase() === 'edit' && action.title !== 'Edit model') {
    return pluginActionPath({ ...action, to: `${pluginModelPaths.modelViewPath(previousView)}${search}${hash}` });
  }
  return pluginActionPath({ ...action, modelView: action.title === 'View model' ? true : action.modelView });
};
