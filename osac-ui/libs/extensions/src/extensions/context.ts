import type { ComponentType, PropsWithChildren } from 'react';
import * as yup from 'yup';

import { type EncodedCodeRef, isEncodedCodeRef } from '../code-ref';
import type { PluginExtension } from './base';
import { validatePluginExtension } from './base';

const CONTEXT_PROVIDER_TYPE = 'osac.ui.extension.v1.ContextProvider';
const contextProviderSchema = yup.object<PluginContextProviderExtension>({
  type: yup.string().oneOf([CONTEXT_PROVIDER_TYPE]).defined(),
  properties: yup
    .object({
      component: yup
        .mixed<EncodedCodeRef<ComponentType<PropsWithChildren>>>()
        .test('encoded-code-ref', 'must be an encoded code reference', isEncodedCodeRef)
        .defined(),
    })
    .defined(),
});

export type PluginContextProviderExtension = PluginExtension<
  typeof CONTEXT_PROVIDER_TYPE,
  {
    component: EncodedCodeRef<ComponentType<PropsWithChildren>>;
  }
>;

export const isContextProvider = (
  extension: PluginExtension,
): extension is PluginContextProviderExtension =>
  validatePluginExtension<PluginContextProviderExtension>(
    extension,
    CONTEXT_PROVIDER_TYPE,
    contextProviderSchema,
  );
