// Shift wall time while preserving elapsed time and real timers.
// Explicit Vitest clock mocks can still override this Date.
const RealDate = globalThis.Date;
const offset = RealDate.parse("2100-01-15T12:00:00Z") - RealDate.now();
const now = () => RealDate.now() + offset;
const shiftedDate = new Proxy(RealDate, {
  get(target, key, receiver) {
    return key === "now" ? now : Reflect.get(target, key, receiver);
  },
  construct(target, args, newTarget) {
    return Reflect.construct(target, args.length === 0 ? [now()] : args, newTarget);
  },
  apply() {
    return new RealDate(now()).toString();
  },
});

// Module-scope fixtures and per-test fixtures must see the same clock.
globalThis.Date = shiftedDate;
beforeEach(() => { globalThis.Date = shiftedDate; });
afterEach(() => { globalThis.Date = RealDate; });
