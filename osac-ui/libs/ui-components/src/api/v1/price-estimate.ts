import { useEffect, useRef, useState } from 'react';
import type { MessageInitShape } from '@bufbuild/protobuf';
import { BinaryReader, WireType } from '@bufbuild/protobuf/wire';
import { ConnectError } from '@connectrpc/connect';
import { useMutation } from '@tanstack/react-query';

import {
  PriceEstimates,
  PriceEstimatesCreateRequestSchema,
  type PriceEstimatesCreateResponse,
} from '@osac/types';

import { useApiFetch } from '../api-context';

export const priceEstimateErrorReason = (error: unknown): string | undefined => {
  if (!(error instanceof ConnectError)) {
    return undefined;
  }

  for (const detail of error.details) {
    const info = detail as unknown as { type?: string; value?: unknown };
    if (info.type !== 'google.rpc.ErrorInfo' || !(info.value instanceof Uint8Array)) {
      continue;
    }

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

interface PriceEstimateState {
  requestKey: string;
  data?: PriceEstimatesCreateResponse;
  error?: unknown;
  isPending: boolean;
}

export const usePriceEstimate = (
  request: MessageInitShape<typeof PriceEstimatesCreateRequestSchema> | undefined,
  requestKey: string | undefined,
  enabled: boolean,
) => {
  const client = useApiFetch(PriceEstimates);
  const requestRef = useRef(request);
  const requestKeyRef = useRef(requestKey);
  requestRef.current = request;
  requestKeyRef.current = requestKey;
  const [state, setState] = useState<PriceEstimateState>();
  const { mutate } = useMutation({
    mutationFn: ({
      request: createRequest,
      signal,
    }: {
      request: MessageInitShape<typeof PriceEstimatesCreateRequestSchema>;
      signal: AbortSignal;
    }) => client.create(createRequest, { signal }),
    retry: false,
  });

  useEffect(() => {
    const currentRequest = requestRef.current;
    if (!enabled || !requestKey || !currentRequest) {
      setState(undefined);
      return undefined;
    }

    const key = requestKey;
    const controller = new AbortController();
    setState({ requestKey: key, isPending: true });
    mutate(
      { request: currentRequest, signal: controller.signal },
      {
        onSuccess: (data) => {
          if (!controller.signal.aborted && requestKeyRef.current === key) {
            setState({ requestKey: key, data, isPending: false });
          }
        },
        onError: (error) => {
          if (!controller.signal.aborted && requestKeyRef.current === key) {
            setState({ requestKey: key, error, isPending: false });
          }
        },
      },
    );

    return () => controller.abort();
  }, [enabled, mutate, requestKey]);

  const currentState = state?.requestKey === requestKey ? state : undefined;
  return {
    data: currentState?.data,
    error: currentState?.error,
    isPending: enabled && (currentState?.isPending ?? true),
  };
};
