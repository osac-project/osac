import { BinaryReader, WireType } from '@bufbuild/protobuf/wire';
import { Code, ConnectError } from '@connectrpc/connect';

export const operatorFieldViolation = (error: unknown): string | undefined => {
  const connectError = ConnectError.from(error);
  if (connectError.code !== Code.InvalidArgument) {
    return undefined;
  }

  for (const detail of connectError.details) {
    if (!('type' in detail) || detail.type !== 'google.rpc.BadRequest') {
      continue;
    }
    try {
      const request = new BinaryReader(detail.value);
      while (request.pos < request.len) {
        const [number, wireType] = request.tag();
        if (number !== 1 || wireType !== WireType.LengthDelimited) {
          request.skip(wireType, number);
          continue;
        }
        const violation = new BinaryReader(request.bytes());
        let field = '';
        let description = '';
        while (violation.pos < violation.len) {
          const [violationNumber, violationType] = violation.tag();
          if (violationNumber === 1 && violationType === WireType.LengthDelimited) {
            field = violation.string();
          } else if (violationNumber === 2 && violationType === WireType.LengthDelimited) {
            description = violation.string();
          } else {
            violation.skip(violationType, violationNumber);
          }
        }
        const operatorField = field.startsWith('object.') ? field.slice('object.'.length) : field;
        if (
          operatorField === 'spec.add_on_operators' ||
          operatorField.startsWith('spec.add_on_operators[')
        ) {
          return description || connectError.rawMessage;
        }
      }
    } catch {
      continue;
    }
  }
  return undefined;
};
