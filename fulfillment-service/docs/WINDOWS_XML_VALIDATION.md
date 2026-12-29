# Windows user-data XML validation

The [PRD](https://github.com/osac-project/enhancement-proposals/blob/1645427140c9f948d892dbc1ecc6478f422355d4/enhancements/OSAC-6781-windows-user-data-secret-type/prd.md)
and [design](https://github.com/osac-project/enhancement-proposals/blob/1645427140c9f948d892dbc1ecc6478f422355d4/enhancements/OSAC-6781-windows-user-data-secret-type/design.md)
require XML format validation without Microsoft schema or namespace validation.
For user-facing examples and restrictions, see
[Managing Secrets](../../docs/guides/secrets-guide.md#windows-user-data-windows-user-data).
This document explains the implementation and its validation boundaries.

## Accepted XML profile

The [Secrets guide](../../docs/guides/secrets-guide.md#windows-user-data-windows-user-data)
defines the accepted XML profile, size limit, and Secret restrictions.
[`isPureXMLNoDTD`](../internal/servers/user_data_validation.go) validates the
XML syntax without changing the submitted bytes or performing external I/O.

## Why a dedicated parser

The design proposes supplementing Go's `encoding/xml.Decoder`. The decoder
rejects some legal XML 1.0 fifth-edition names, including names with multiple
colons and newer Unicode ranges. It also accepts forbidden literal characters
in comments and processing instructions, and replaces surrogate character
references before callers can validate them. Using it as a final gate would
both reject allowed input and accept prohibited input.

The lexical parser therefore validates the document directly, using only the
standard library and the [XML 1.0 fifth-edition grammar](https://www.w3.org/TR/2008/REC-xml-20081126/).
An iterative stack tracks open element names without building a DOM or using
recursive descent. Separate helpers check declarations, names, characters,
references, and markup. Errors contain typed reason codes, never input text
or parser tokens.

## Callers and lifecycle

For `WINDOWS_USER_DATA` Secret creation,
[`validateSecretData`](../internal/servers/private_secrets_server.go) checks the
required data key, then `validateWindowsUserDataSecret` checks the size before
calling the parser. Generic `USER_DATA` Secret creation does not use it.

Windows ComputeInstance admission uses the same XML helper only for inline
user data, which has no Secret-creation validation boundary. For a Secret
source, admission resolves the reference within the ComputeInstance's tenant
and project, enforces the image-specific Secret type, required `userdata` key,
and 65,536-byte limit, and stores the canonical reference. It does not parse
the resolved Secret contents again because `WINDOWS_USER_DATA` XML was checked
at Secret creation and both its type and data are immutable.

Create and updates that select the user-data source enforce the same exact
type requirement: Windows images require `WINDOWS_USER_DATA`; Linux and
unspecified images require `USER_DATA`. BareMetalInstances require `USER_DATA`.
An unchanged selected reference receives the full type, tenant/project,
non-shared, required-key, and size checks.

ComputeInstance Create accepts `user_data_source: {}` to explicitly request no user data,
including for Windows images. It overrides an editable catalog default and is distinct from
`inline: ""`, which still fails Windows XML validation. Locked catalog fields reject this override.
On Update, an empty message can replace inline data but cannot clear an existing Secret reference.

Update validation runs on the candidate produced by applying the mask to the
stored instance. Parent `spec`, exact `spec.user_data_source`, and child paths
select the source. A private API request with a nil mask replaces the object;
a public API request with an omitted mask infers selected fields from the
body. An explicit non-nil empty mask changes nothing. The CI handler skips source
resolution and XML validation when the source is unselected. Earlier generic
reference validation still checks supplied references and may reject the request,
even with an empty or unrelated mask. Selected absent or empty sources do not
bypass validation or immutability checks.

A set Secret reference cannot be replaced, removed, or switched to inline
data. The handler checks immutability before its Secret resolution and pins a
matching name-only reference to the stored Secret identity. Earlier reference
or schema validation can reject the request first. Inline Windows content may be
edited or switched to a fully validated Secret. The update-safe DiskImage lookup
allows inline edits after the image becomes obsolete. The XML helper itself
imposes no byte limit; callers own size validation.

The API, fulfillment-service, and clients must support `WINDOWS_USER_DATA`
together. In-place upgrades, downgrades, and client/server version skew are
unsupported.

## Test boundaries

The parser tests exercise the accepted and rejected XML profiles directly.
HTTP and Linux file-access observers include positive controls to verify that
the no-external-resolution checks can detect access. Handler tests call the
servers in-process with real PostgreSQL and controlled Vault. Public Secret
server tests check mapping and delegation through a mocked private server;
public ComputeInstance tests exercise Create and Update through the real
private server and PostgreSQL with controlled tenancy. These tests do not
exercise the deployed transport.

The deployed [`it/it_windows_user_data_secret_test.go`](../it/it_windows_user_data_secret_test.go)
suite exercises the CLI and authenticated API, persistence, scope isolation, and
response/log redaction. Its serial ComputeInstance admission test temporarily
enables debug body logging and restores the original settings during cleanup;
successful response bodies confirm logging is active. BareMetal coverage runs
when BMaaS is enabled. These checks require a service built from the checkout;
compilation alone does not verify deployed behavior. See
[Fulfillment integration testing](../../docs/INTEGRATION-TESTING.md#fulfillment-service).
