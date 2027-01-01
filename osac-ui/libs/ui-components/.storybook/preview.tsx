import type { Decorator, Preview } from '@storybook/react';
import { I18nextProvider } from 'react-i18next';
import { MemoryRouter } from 'react-router-dom';
import i18n from 'i18next';

import '@patternfly/patternfly/patternfly.css';
import '@patternfly/patternfly/patternfly-addons.css';

import en from '../../i18n/locales/en/translation.json';

const storybookI18n = i18n.createInstance();
storybookI18n.init({
  initImmediate: false,
  lng: 'en',
  fallbackLng: 'en',
  resources: { en: { translation: en } },
  interpolation: { escapeValue: false },
});

const withProviders: Decorator = (Story) => (
  <I18nextProvider i18n={storybookI18n}>
    <MemoryRouter>
      <Story />
    </MemoryRouter>
  </I18nextProvider>
);

const preview: Preview = {
  decorators: [withProviders],
  parameters: {
    layout: 'centered',
    backgrounds: {
      default: 'light',
      values: [
        { name: 'light', value: '#ffffff' },
        { name: 'dark', value: '#151515' },
      ],
    },
  },
};

export default preview;
