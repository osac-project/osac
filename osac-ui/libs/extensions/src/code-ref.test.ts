import { afterEach, describe, expect, expectTypeOf, it, vi } from 'vitest';

const loadRemote = vi.hoisted(() => vi.fn());

vi.mock('@module-federation/runtime', () => ({ loadRemote }));

import {
  type CodeRef,
  type DecodedCodeRefs,
  type EncodedCodeRef,
  type ResolvedCodeRefs,
  createCodeRef,
} from './code-ref';

it('preserves tuple positions, arrays, and callbacks when mapping nested code refs', () => {
  type Properties<Ref> = {
    route: readonly [path: string, component: Ref];
    fallbacks?: Ref[];
    onNavigate: (path: string) => void;
  };
  type Component = () => string;
  type Decoded = DecodedCodeRefs<Properties<EncodedCodeRef<Component>>>;

  expectTypeOf<Decoded>().toEqualTypeOf<Properties<CodeRef<Component>>>();
  expectTypeOf<ResolvedCodeRefs<Decoded>>().toEqualTypeOf<Properties<Component>>();
});

describe('createCodeRef', () => {
  afterEach(() => {
    vi.useRealTimers();
    loadRemote.mockReset();
  });

  it('loads the requested export and clears the deadline timer', async () => {
    vi.useFakeTimers();
    const component = () => undefined;
    loadRemote.mockResolvedValue({ default: component });

    await expect(createCodeRef('inventory', { $codeRef: 'App' })()).resolves.toBe(component);

    expect(loadRemote).toHaveBeenCalledWith('inventory/App');
    expect(vi.getTimerCount()).toBe(0);
  });

  it('rejects a stalled module load when its deadline expires', async () => {
    vi.useFakeTimers();
    loadRemote.mockReturnValue(new Promise(() => undefined));
    const load = createCodeRef('inventory', { $codeRef: 'App' })();
    const rejection = expect(load).rejects.toThrow(
      'Federated module load timed out after 10000 ms',
    );

    await vi.advanceTimersByTimeAsync(10_000);
    await rejection;

    expect(vi.getTimerCount()).toBe(0);
  });
});
