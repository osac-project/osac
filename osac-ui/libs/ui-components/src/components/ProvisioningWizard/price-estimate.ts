import type { MessageInitShape } from '@bufbuild/protobuf';
import { BinaryReader, WireType } from '@bufbuild/protobuf/wire';
import { ConnectError } from '@connectrpc/connect';
import { useQuery } from '@tanstack/react-query';

import { PriceEstimates, PriceEstimatesCreateRequestSchema } from '@osac/types';

import { useApiFetch } from '../../api/api-context';

export const priceEstimateErrorReason = (error: unknown): string | undefined => {
  if (!(error instanceof ConnectError)) {
    return undefined;
  }

  for (const detail of error.details) {
    const info = detail as unknown as { type?: string; value?: unknown };
    if (info.type !== 'google.rpc.ErrorInfo' || !(info.value instanceof Uint8Array)) {
      continue;
    }

    // Read without a schema: the raw google.rpc.ErrorInfo bytes carry the reason in field 1.
    try {
      const reader = new BinaryReader(info.value);
      while (reader.pos < reader.len) {
        const [fieldNumber, wireType] = reader.tag();
        if (fieldNumber === 1 && wireType === WireType.LengthDelimited) {
          return reader.string();
        }
        reader.skip(wireType, fieldNumber);
      }
    } catch {
      return undefined;
    }
  }

  return undefined;
};

export const usePriceEstimate = (
  request: MessageInitShape<typeof PriceEstimatesCreateRequestSchema> | undefined,
  requestKey: string | undefined,
  enabled: boolean,
) => {
  const client = useApiFetch(PriceEstimates);
  const query = useQuery({
    queryKey: ['price-estimate', requestKey ?? ''],
    queryFn: ({ signal }) => {
      if (!request) {
        throw new Error('Price estimate requested without a configuration');
      }
      return client.create(request, { signal });
    },
    enabled: enabled && !!request && !!requestKey,
    refetchInterval: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: false,
  });

  return {
    data: query.data,
    error: query.error,
    isPending: enabled && !!request && !!requestKey && query.isPending,
  };
};
