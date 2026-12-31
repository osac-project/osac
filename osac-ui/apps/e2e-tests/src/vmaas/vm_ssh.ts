/**
 * Verifies SSH access to the exact VM created by the happy flow through a KubeVirt tunnel.
 * OSAC_VM_KUBECONFIG identifies the cluster hosting the KubeVirt VM.
 * OSAC_HUB_KUBECONFIG identifies the cluster holding the ComputeInstance and defaults
 * to OSAC_VM_KUBECONFIG when both resources are on the same cluster.
 */
import { expect } from '@playwright/test';
import { type ExecFileException, execFile } from 'node:child_process';
import { access, constants, mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { promisify } from 'node:util';

const run = promisify(execFile);

interface HubComputeInstance {
  status?: {
    virtualMachineReference?: { kubeVirtVirtualMachineName?: string; namespace?: string };
  };
}

/**
 * Resolve one KubeVirt VM reference to a tunnel target.
 * Accept only Kubernetes DNS names because OpenSSH passes ProxyCommand to a shell.
 */
export const vmTunnelTarget = (items: HubComputeInstance[]): string => {
  const { kubeVirtVirtualMachineName: name, namespace } =
    items[0]?.status?.virtualMachineReference ?? {};
  const label = /^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$/;
  if (
    items.length !== 1 ||
    typeof name !== 'string' ||
    typeof namespace !== 'string' ||
    !label.test(namespace) ||
    !name.split('.').every((part) => label.test(part))
  ) {
    throw new Error('Expected one ComputeInstance with a valid KubeVirt VM reference.');
  }
  return `vm/${name}/${namespace}`;
};

const oc = async (config: string, args: string[]): Promise<string> => {
  try {
    const { stdout } = await run('oc', ['--kubeconfig', config, ...args], { timeout: 15_000 });
    return stdout;
  } catch {
    throw new Error(
      'VM SSH lookup failed. Check oc, kubeconfig and ComputeInstance read permissions.',
    );
  }
};

/** Paths to the retained private key and the TLS-verified hub and KubeVirt kubeconfigs. */
interface VmSshContext {
  key: string;
  hub: string;
  guest: string;
}

/** Check that the private key is readable and both kubeconfigs require API TLS verification. */
export const vmSshContext = async (key: string): Promise<VmSshContext> => {
  const guest = process.env.OSAC_VM_KUBECONFIG;
  if (!guest) {
    throw new Error('Set OSAC_VM_KUBECONFIG for KubeVirt SSH access.');
  }
  await access(key, constants.R_OK).catch(() => {
    throw new Error('VM SSH key unavailable. Run the happy flow with tenant setup.');
  });
  const hub = process.env.OSAC_HUB_KUBECONFIG || guest;
  for (const config of new Set([hub, guest])) {
    const settings = await oc(config, [
      'config',
      'view',
      '--minify',
      '-o',
      'jsonpath={.clusters[0].cluster.server}{"|"}{.clusters[0].cluster.insecure-skip-tls-verify}',
    ]);
    const [server, insecure] = settings.split('|');
    if (!server.startsWith('https://') || insecure === 'true') {
      throw new Error('VM SSH requires TLS-verified Kubernetes API access.');
    }
  }
  return { key, hub, guest };
};

/** Map SSH failures to fixed messages without exposing hostnames, users or key paths. */
export const sshFailureReason = ({
  code,
  stderr: message = '',
  killed,
}: Pick<ExecFileException, 'code' | 'stderr' | 'killed'>): string => {
  if (code === 'ENOENT') {
    throw new Error('OpenSSH client is required for VM login.');
  }
  if (/host key verification failed|remote host identification has changed/i.test(message)) {
    return 'SSH host key verification failed';
  }
  if (/load key |identity file .* not accessible|unprotected private key file/i.test(message)) {
    return 'SSH could not load the private key';
  }
  if (/permission denied \([^)]*publickey/i.test(message)) {
    return 'SSH authentication rejected; check the guest username and registered key';
  }
  if (/connection refused/i.test(message)) {
    return 'SSH connection refused on port 22';
  }
  if (/no route to host|network is unreachable/i.test(message)) {
    return 'SSH network path to the VM is unreachable';
  }
  if (killed || /timed out/i.test(message)) {
    return 'SSH timed out; check the KubeVirt tunnel and guest readiness';
  }
  return 'SSH command failed';
};

/** Log in to the VM for the CLI-verified UUID and confirm the guest user with `whoami`. */
export const expectVmSshLogin = async (
  id: string,
  { key, hub, guest }: VmSshContext,
): Promise<void> => {
  if (!/^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/i.test(id)) {
    throw new Error('Expected a ComputeInstance UUID for VM SSH.');
  }
  // Resolve the UUID through the hub ComputeInstance to find the KubeVirt VM.
  const instances = await oc(hub, [
    'get',
    'computeinstance',
    '-n',
    'osac',
    '-l',
    `osac.openshift.io/computeinstance-uuid=${id}`,
    '-o',
    'json',
  ]);
  const { items } = JSON.parse(instances) as { items: HubComputeInstance[] };
  const target = vmTunnelTarget(items);
  const user = process.env.OSAC_VM_SSH_USER || 'fedora';
  const directory = await mkdtemp(join(tmpdir(), 'osac-vm-ssh-'));
  try {
    // Tunnel SSH to the VM through virtctl.
    // Trust the new guest on first contact and pin its host key across retries.
    const args = [
      '-F',
      '/dev/null',
      '-oBatchMode=yes',
      '-oIdentityAgent=none',
      '-oIdentitiesOnly=yes',
      '-oPreferredAuthentications=publickey',
      '-oConnectTimeout=5',
      `-oProxyCommand=virtctl port-forward --stdio=true ${target} 22`,
      '-oStrictHostKeyChecking=accept-new',
      `-oUserKnownHostsFile="${join(directory, 'known_hosts')}"`,
      '-i',
      key,
      '-l',
      user,
      id,
      'whoami',
    ];
    // Cloud-init can still be installing the key after the VM reports Running.
    await expect
      .poll(
        async () => {
          try {
            const { stdout } = await run('ssh', args, {
              timeout: 10_000,
              env: { ...process.env, KUBECONFIG: guest, LC_ALL: 'C' },
            });
            return stdout.trim() === user ? 'authenticated' : 'unexpected guest user';
          } catch (error) {
            return sshFailureReason(error as ExecFileException);
          }
        },
        { timeout: 120_000, intervals: [5_000], message: 'Verify SSH login as the VM guest user' },
      )
      .toBe('authenticated');
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
};
