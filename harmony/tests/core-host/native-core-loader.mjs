// Load the production registry and generated codecs. Substitute only device APIs, with the same asynchronous
// structured-clone boundary as the session snapshot tasks. Tests supply the NAPI functions they exercise.
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';
import { resolveArkTSImport } from '../support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'libpersona_core_ohos.so') return { url: 'host-native-core:', shortCircuit: true };
    if (context.parentURL?.endsWith('/NativeCore.ets')) {
      if (specifier === '@kit.BasicServicesKit') return { url: 'host-clock:', shortCircuit: true };
      if (specifier === '@kit.ArkTS') return { url: new URL('../support/session-snapshot-taskpool.mjs', import.meta.url).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/PersonaCore.ts') && specifier === '../generated/Wire') {
      return resolveArkTSImport('./rustcore/Wire', context.parentURL);
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'host-native-core:') return { format: 'module', shortCircuit: true, source: 'export default {};' };
    if (url === 'host-clock:') return { format: 'module', shortCircuit: true,
      source: 'export const systemDateTime = { TimeType: { STARTUP: 1 }, getUptime: () => 1234 };' };
    if (!url.endsWith('.ets') && !url.endsWith('.ts')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '').replace(/^@Concurrent\s*$/gm, '');
    return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(source, { mode: 'transform' }) };
  },
});

export const { default: native } = await import('libpersona_core_ohos.so');
export const registry = await import('../../entry/src/main/ets/platform/NativeCore.ets');
