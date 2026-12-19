import { useCallback, useState } from 'react';

/**
 * Passes each user edit's trimmed value to setValue immediately, so validation
 * sees trimmed text. By default the input shows the supplied value, so caller
 * updates take precedence over the draft. `preserveDraft` keeps the raw text
 * until blur, which signed-number fields need for intermediate values such as
 * a lone '-'. Values supplied by the caller are never trimmed.
 */
interface TrimmedInputOptions {
  /**
   * Keep the raw draft visible until blur. Signed-number fields need this for
   * intermediate values such as a lone '-', which has no parsed form yet.
   */
  preserveDraft?: boolean;
}

export const useTrimmedInput = (
  value: string | undefined,
  setValue: (value: string) => void,
  options: TrimmedInputOptions = {},
) => {
  const [draft, setDraft] = useState<string>();

  const onChange = (nextValue: string) => {
    setDraft(nextValue);
    setValue(nextValue.trim());
  };

  const onBlur = useCallback(() => {
    setDraft(undefined);
  }, []);

  const visibleValue =
    options.preserveDraft && draft !== undefined
      ? draft
      : ((draft?.trim() === value ? draft : value) ?? '');

  return {
    value: visibleValue,
    onChange,
    onBlur,
  };
};
