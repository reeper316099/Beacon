// The desktop bridge: implements window.beacon and the search port on top of the Wails runtime, so
// the UI code is the same as it was under Electron. Calls go to the Go service
// beacon/internal/desktop.Bridge; events from Go arrive as "beacon:<name>".
// @ts-expect-error -- served by the Wails app at runtime, not bundled
import * as wails from '/wails/runtime.js'
import type { BeaconApi } from './global'

const SERVICE = 'beacon/internal/desktop.Bridge'
const invoke = (name: string, ...args: unknown[]): Promise<unknown> =>
  wails.Call.ByName(`${SERVICE}.Invoke`, name, args)
const fire = (name: string, ...args: unknown[]): void => void invoke(name, ...args).catch(() => {})
const on = (name: string, cb: (data: never) => void): (() => void) =>
  wails.Events.On(`beacon:${name}`, (ev: { data: unknown }) => cb(ev.data as never))

const api: BeaconApi = {
  hide: () => fire('hide'),
  rebuildFiles: () => fire('rebuildFiles'),
  listProviders: () => invoke('listProviders') as never,
  setProvider: (id, enabled) => invoke('setProvider', id, enabled) as never,
  getFileRoots: () => invoke('getFileRoots') as never,
  setFileRoots: (roots) => invoke('setFileRoots', roots) as never,
  pickFolder: () => invoke('pickFolder') as never,
  detectIntegrations: () => invoke('detectIntegrations') as never,
  setIntegration: (id, enabled) => invoke('setIntegration', id, enabled) as never,
  finishOnboarding: () => invoke('finishOnboarding') as never,
  openOnboarding: () => fire('openOnboarding'),
  onLauncherShown: (cb) => on('launcher-shown', cb),
  onLauncherTyped: (cb) => on('launcher-typed', cb),
  listWorkflows: () => invoke('listWorkflows') as never,
  saveWorkflow: (file, raw) => invoke('saveWorkflow', file, raw) as never,
  deleteWorkflow: (file) => invoke('deleteWorkflow', file) as never,
  listExtensions: () => invoke('listExtensions') as never,
  extensionAction: (op, id) => invoke('extensionAction', op, id) as never,
  openScriptsFolder: () => invoke('openScriptsFolder') as never,
  openSettings: () => fire('openSettings'),
  getSettings: () => invoke('getSettings') as never,
  setSettings: (patch) => invoke('setSettings', patch) as never,
  getStatus: () => invoke('getStatus') as never,
  getIcon: (path) => invoke('getIcon', path) as never,
  reportShown: (t) => fire('reportShown', t),
  reportKeystroke: (commit, paint) => fire('reportKeystroke', commit, paint),
  onShown: (cb) => on('shown', cb),
  onSetQuery: (cb) => on('set-query', cb),
  onSettings: (cb) => on('settings', cb),
}
window.beacon = api
// End-to-end tests evaluate code in the launcher and get the result back here (ignored otherwise).
;(window as unknown as Record<string, unknown>)['__beaconE2E'] = (
  id: number,
  v: unknown,
  e: string | null,
) => fire('e2eResult', id, v, e)

// The launcher talks to the engine through a MessagePort, as it did under Electron: hand the page one
// end and relay the other to Go.
if (location.hash !== '#settings' && location.hash !== '#onboarding') {
  const { port1, port2 } = new MessageChannel()
  port1.onmessage = (e) => void wails.Call.ByName(`${SERVICE}.Send`, e.data).catch(() => {})
  wails.Events.On('beacon:port', (ev: { data: unknown }) => port1.postMessage(ev.data))
  const hand = () => window.postMessage('beacon-port', '*', [port2])
  if (document.readyState === 'complete') queueMicrotask(hand)
  else window.addEventListener('load', hand, { once: true })
}
