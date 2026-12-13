import { externalIpName, externalIpPoolName } from './test_data';
import { createJsonRunStateStore } from '../shared/json_run_state';

/**
 * Non-sensitive run state, so cleanup only deletes the resources this instance
 * created. Deleting by name alone can remove a pre-existing External IP or pool
 * that happens to use the configured name.
 */
interface ExternalIpRunState {
  ip?: { name: string; id: string };
  pool?: { name: string; id: string };
}

const store = createJsonRunStateStore<ExternalIpRunState>('osac-external-ip-state');

/** Record the External IP this run created, replacing any earlier record. */
export const recordCreatedExternalIp = (id: string): void => {
  store.write({ ...store.read({}), ip: { name: externalIpName, id } });
};

/** Forget the recorded External IP, before attempting to create a new one. */
export const forgetCreatedExternalIp = (): void => {
  const { ip: _ip, ...rest } = store.read({});
  store.write(rest);
};

/** Record the pool this run created, replacing any earlier record. */
export const recordCreatedExternalIpPool = (id: string): void => {
  store.write({ ...store.read({}), pool: { name: externalIpPoolName, id } });
};

/** Forget the recorded pool, before attempting to create a new one. */
export const forgetCreatedExternalIpPool = (): void => {
  const { pool: _pool, ...rest } = store.read({});
  store.write(rest);
};

/** The External IP id this run created, when it recorded one. */
export const createdExternalIpId = (): string | undefined => store.read({}).ip?.id;

/** The pool id this run created, when it recorded one. */
export const createdExternalIpPoolId = (): string | undefined => store.read({}).pool?.id;
