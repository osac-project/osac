import * as yup from 'yup';

import type { PluginExtension } from './base';
import { validatePluginExtension } from './base';

export type PluginRole = 'admin' | 'tenant-idp-manager' | 'tenant-admin' | 'tenant-user';

const pluginRoles: readonly PluginRole[] = [
  'admin',
  'tenant-idp-manager',
  'tenant-admin',
  'tenant-user',
];

export const navigationRoleAllowed = (
  allowedRoles: PluginRole[] | undefined,
  role: PluginRole,
): boolean => {
  if (allowedRoles === undefined) {
    return true;
  }
  return Array.isArray(allowedRoles) && allowedRoles.length > 0 && allowedRoles.includes(role);
};

const NAVIGATION_SECTION_TYPE = 'osac.ui.extension.v1.NavigationSection';
const navSectionSchema = yup.object<PluginNavigationSectionExtension>({
  type: yup.string().oneOf([NAVIGATION_SECTION_TYPE]).defined(),
  properties: yup
    .object({
      id: yup.string().defined(),
      label: yup.string().defined(),
    })
    .defined(),
});

export type PluginNavigationSectionExtension = PluginExtension<
  typeof NAVIGATION_SECTION_TYPE,
  {
    id: string;
    label: string;
  }
>;

const NAVIGATION_LINK_TYPE = 'osac.ui.extension.v1.NavigationLink';
const navLinkSchema = yup.object<PluginNavigationLinkExtension>({
  type: yup.string().oneOf([NAVIGATION_LINK_TYPE]).defined(),
  properties: yup
    .object({
      id: yup.string().defined(),
      label: yup.string().defined(),
      path: yup.string().defined(),
      section: yup.string().optional(),
      allowedRoles: yup.array(yup.string().oneOf(pluginRoles).defined()).optional(),
    })
    .defined(),
});

export type PluginNavigationLinkExtension = PluginExtension<
  typeof NAVIGATION_LINK_TYPE,
  {
    id: string;
    label: string;
    path: string;
    section?: string;
    allowedRoles?: PluginRole[];
  }
>;

export const isNavSection = (
  extension: PluginExtension,
): extension is PluginNavigationSectionExtension =>
  validatePluginExtension<PluginNavigationSectionExtension>(
    extension,
    NAVIGATION_SECTION_TYPE,
    navSectionSchema,
  );

export const isNavLink = (extension: PluginExtension): extension is PluginNavigationLinkExtension =>
  validatePluginExtension<PluginNavigationLinkExtension>(
    extension,
    NAVIGATION_LINK_TYPE,
    navLinkSchema,
  );
