import performanceAndLeaksTests from './PerformanceAndLeaks.test';
import wave30FlagshipE2ETests from './Wave30FlagshipE2E.test';

export default function testsuite(): void {
  performanceAndLeaksTests();
  wave30FlagshipE2ETests();
}
