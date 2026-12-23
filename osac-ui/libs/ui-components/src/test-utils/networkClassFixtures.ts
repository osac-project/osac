import { type MessageInitShape, create } from '@bufbuild/protobuf';

import { NetworkClassSchema } from '@osac/types/private';

/** Builds a NetworkClass message for mock API fixtures. */
export const makeNetworkClass = (init: MessageInitShape<typeof NetworkClassSchema> = {}) =>
  create(NetworkClassSchema, init);
