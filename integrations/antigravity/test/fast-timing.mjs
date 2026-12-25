// Opt-in for the runtime's short integration-test timing profile.
//
// Import this first in a test file whose fake ACP processes do not assert the
// production recovery/settle windows. It only sets PERSONA_AGY_TEST_FAST;
// createAgyRuntime merges the profile below explicit options, so a test can
// still override any interval. Files that drive their own clocks or exercise
// the default windows must not import this module.
process.env.PERSONA_AGY_TEST_FAST = '1'
