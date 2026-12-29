// Shift wall time while preserving elapsed time and real timers.
// Explicit Vitest clock mocks can still override this Date.
const RealDate = globalThis.Date;
const offset = RealDate.parse("2100-01-15T12:00:00Z") - RealDate.now();
const now = () => RealDate.now() + offset;
function shiftedDate(...args) {
  if (!new.target) return new RealDate(now()).toString();
  return Reflect.construct(RealDate, args.length === 0 ? [now()] : args, new.target);
}

// Keep Date.now writable so a suite can replace it with its own clock spy.
const descriptors = Object.getOwnPropertyDescriptors(RealDate);
descriptors.now.value = now;
Object.defineProperties(shiftedDate, descriptors);

// Module-scope fixtures and per-test fixtures must see the same clock.
globalThis.Date = shiftedDate;
beforeEach(() => { globalThis.Date = shiftedDate; });
afterEach(() => { globalThis.Date = RealDate; });
