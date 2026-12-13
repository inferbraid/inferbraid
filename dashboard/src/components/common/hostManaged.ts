/** The host-owned telemetry observer is never a user-declared mount. */
export function isHostManagedMount(active: string): boolean {
  return active.toLowerCase().startsWith('telemetry@builtin')
}
