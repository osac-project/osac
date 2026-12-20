import * as Yup from 'yup';

export type PluginExtension<T extends string = string, P extends object = object> = {
  type: T;
  properties: P;
};

const warnedExtensions = new WeakSet<object>();

export const validatePluginExtension = <Extension extends PluginExtension>(
  extension: PluginExtension,
  expectedType: string,
  schema: Yup.ObjectSchema<Record<string, unknown>, Extension, Record<string, unknown>, ''>,
): extension is Extension => {
  if (extension.type !== expectedType) {
    return false;
  }

  try {
    schema.validateSync(extension, { abortEarly: false, strict: true });
    return true;
  } catch (error) {
    if (!Yup.ValidationError.isError(error)) {
      throw error;
    }

    if (!warnedExtensions.has(extension)) {
      warnedExtensions.add(extension);
      const extensionId =
        'id' in extension && typeof extension.id === 'string' ? ` (${extension.id})` : '';
      const invalidFields = Array.from(
        new Set(
          error.inner
            .map(({ path }) => path)
            .filter((path): path is string => typeof path === 'string' && path.length > 0),
        ),
      );
      const details = invalidFields.length
        ? `invalid fields: ${invalidFields.join(', ')}`
        : 'schema validation failed';

      // eslint-disable-next-line no-console -- Report invalid plugin descriptors to the console.
      console.warn(`Ignoring invalid plugin extension "${expectedType}"${extensionId}: ${details}`);
    }

    return false;
  }
};
