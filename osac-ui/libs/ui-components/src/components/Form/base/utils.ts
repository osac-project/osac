export const NON_NEGATIVE_NUMBER_INPUT_PATTERN = /^\s*\d*\s*$/;
export const INVALID_NUMBER_INPUT_KEYS = new Set(['.', ',', 'e', 'E', '+', '-']);

export const parseBigInt = (value: string): bigint | undefined => {
  try {
    return BigInt(value);
  } catch {
    return undefined;
  }
};
