import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { describe, expect, it } from 'vitest';

import { BadRequestSchema, LocalizedMessageSchema } from '@osac/types';

import {
  getBadRequestFieldViolationDescriptions,
  getErrorMessage,
  parseHttpErrorBody,
} from './error';

const badRequestError = () =>
  new ConnectError('INCOMPATIBLE_SECURE_BOOT_DECLARATIONS', Code.InvalidArgument, undefined, [
    {
      desc: BadRequestSchema,
      value: create(BadRequestSchema, {
        fieldViolations: [
          {
            field: 'spec.instance_type',
            description: '  Instance type does not support Secure Boot  ',
          },
          { field: 'spec.disk_image', description: '  ' },
          { field: 'spec.disk_image', description: 'Disk image is not Secure Boot compatible' },
        ],
      }),
    },
  ]);

describe('parseHttpErrorBody', () => {
  it('extracts message from gRPC-gateway JSON errors', () => {
    expect(
      parseHttpErrorBody(
        `{"code":3, "message":"field 'user_data' is required but no value was provided and no default is defined"}`,
      ),
    ).toBe("field 'user_data' is required but no value was provided and no default is defined");
  });

  it('returns plain text bodies unchanged', () => {
    expect(parseHttpErrorBody('upstream unavailable')).toBe('upstream unavailable');
  });
});

describe('getErrorMessage', () => {
  it('leaves ordinary ConnectError raw messages unchanged', () => {
    expect(
      getErrorMessage(new ConnectError('cannot change GPU configuration', Code.FailedPrecondition)),
    ).toBe('cannot change GPU configuration');
  });
});

describe('getBadRequestFieldViolationDescriptions', () => {
  it('returns every non-empty violation description in server order', () => {
    expect(getBadRequestFieldViolationDescriptions(badRequestError())).toEqual([
      '  Instance type does not support Secure Boot  ',
      'Disk image is not Secure Boot compatible',
    ]);
  });

  it('ignores unrelated details and ordinary errors', () => {
    const unrelated = new ConnectError('invalid request', Code.InvalidArgument, undefined, [
      {
        desc: LocalizedMessageSchema,
        value: create(LocalizedMessageSchema, { locale: 'en', message: 'Localized copy' }),
      },
    ]);

    expect(getBadRequestFieldViolationDescriptions(unrelated)).toEqual([]);
    expect(getBadRequestFieldViolationDescriptions(new Error('ordinary failure'))).toEqual([]);
  });

  it('ignores malformed BadRequest details', () => {
    const malformed = new ConnectError('invalid request', Code.InvalidArgument);
    malformed.details = [
      {
        type: 'google.rpc.BadRequest',
        value: new Uint8Array([255]),
      },
    ];

    expect(getBadRequestFieldViolationDescriptions(malformed)).toEqual([]);
  });
});
