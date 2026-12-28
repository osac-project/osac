/**
 * Seed values for the Secret UI tests.
 *
 * The name is unique per run: the instance index plus a random suffix, so a
 * leftover Secret from an interrupted run can never collide with a new one. The
 * suffix is generated once per process; the teardown reads the recorded id, not
 * the name.
 */
import { randomBytes } from 'node:crypto';

import { resolveInstance } from '../shared/json_run_state';

/** DNS-label name (RFC 1035): starts with a letter, lowercase, 17 characters. */
export const windowsUserDataSecretName = `pw-wud-${resolveInstance()}-${randomBytes(4).toString('hex')}`;

/**
 * Non-sensitive Windows answer file, on one line without leading or trailing
 * whitespace, so the UI's input trimming cannot change it and the reveal can be
 * compared exactly. It contains no credentials or product keys.
 */
export const windowsUserDataXml =
  '<?xml version="1.0" encoding="utf-8"?>' +
  '<unattend xmlns="urn:schemas-microsoft-com:unattend">' +
  '<settings pass="specialize">' +
  '<component name="Microsoft-Windows-Shell-Setup" processorArchitecture="amd64" ' +
  'publicKeyToken="31bf3856ad364e35" language="neutral" versionScope="nonSxS">' +
  '<ComputerName>qe-win</ComputerName>' +
  '</component>' +
  '</settings>' +
  '</unattend>';
