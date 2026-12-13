import type { ComponentType } from 'react';
import * as yup from 'yup';

import { type EncodedCodeRef, isEncodedCodeRef } from '../code-ref';
import type { PluginExtension } from './base';
import { validatePluginExtension } from './base';

const ROUTE_TYPE = 'osac.ui.extension.v1.Route';
const routeSchema = yup.object<PluginRouteExtension>({
  type: yup.string().oneOf([ROUTE_TYPE]).defined(),
  properties: yup
    .object({
      path: yup.string().defined(),
      component: yup
        .mixed<EncodedCodeRef<ComponentType>>()
        .test('encoded-code-ref', 'must be an encoded code reference', isEncodedCodeRef)
        .defined(),
    })
    .defined(),
});

export type PluginRouteExtension = PluginExtension<
  typeof ROUTE_TYPE,
  {
    path: string;
    component: EncodedCodeRef<ComponentType>;
  }
>;

export const isRoute = (extension: PluginExtension): extension is PluginRouteExtension =>
  validatePluginExtension<PluginRouteExtension>(extension, ROUTE_TYPE, routeSchema);
