// Shift wall time while preserving elapsed time and real timers.
// Explicit Vitest clock mocks can still override this Date.
const RealDate = globalThis.Date;
const offset = Number(process.env.MULTICA_TEST_REPLAY_TIME) - RealDate.now();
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
beforeEach(() => {
  // Clearing a Vitest clock can restore the real Date. Leave active clocks in
  // place, including clocks installed once for a whole suite with beforeAll.
  if (globalThis.Date === RealDate) globalThis.Date = shiftedDate;
});
