import importlib.util
import json
import os
from pathlib import Path
import struct
import subprocess
import tempfile
import unittest
from unittest.mock import patch
import zipfile

ROOT = Path(__file__).resolve().parents[3]
SPEC = importlib.util.spec_from_file_location('package_report', ROOT / 'native/app-core/scripts/android-package-report.py')
report = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(report)
RUNNER = importlib.util.spec_from_file_location('device_runner', ROOT / 'native/app-core/scripts/android-device-test.py')
runner = importlib.util.module_from_spec(RUNNER)
RUNNER.loader.exec_module(runner)


GUARD = importlib.util.spec_from_file_location('jni_guard', ROOT / 'native/app-core/scripts/check-android-sort-shadow.py')
guard = importlib.util.module_from_spec(GUARD)
GUARD.loader.exec_module(guard)


class AndroidPackageReportTests(unittest.TestCase):
    def test_release_dependency_graph_excludes_host_idna(self):
        # Match the packaged library and notices, not the dev/test feature union.
        for target in ('aarch64-linux-android', 'x86_64-linux-android'):
            command = ['cargo', 'tree', '--locked', '--offline', '-p', 'persona-core-ffi',
                       '--target', target, '-e', 'normal,build', '--prefix', 'none', '--format', '{p}|{f}',
                       '--no-default-features', '--features', 'release-android']
            tree = subprocess.check_output(command, cwd=ROOT / 'native/app-core', text=True, timeout=60)
            packages = {line.split()[0] for line in tree.splitlines() if line.strip()}
            self.assertIn('persona-core', packages)
            self.assertNotIn('idna', packages, target)
            self.assertNotIn('unicode-normalization', packages, target)
            # Even a reader without new dependencies can add exception tables after its exports are removed.
            for line in tree.splitlines():
                if line.startswith('persona-core '):
                    features = line.rsplit('|', 1)[1].removesuffix(' (*)').split(',')
                    self.assertNotIn('meeting-echo', features, target)
                    self.assertNotIn('status-replay', features, target)
                    self.assertNotIn('snapshot-replay', features, target)
                    self.assertNotIn('lookup-background-presets', features, target)
                    self.assertNotIn('handoff-replay', features, target)
                    self.assertNotIn('halfclose-handoff-plan', features, target)
                    self.assertNotIn('task-review-replay', features, target)

    def test_release_rejects_extra_or_missing_jni_and_partial_abis(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for abi in report.ABIS:
                (root / abi).mkdir()
                (root / abi / 'libpersona_core.so').touch()
            symbols = ' '.join(guard.RELEASE_JNI)
            with patch('sys.argv', ['guard', str(root), 'llvm-readelf']), patch.object(subprocess, 'check_output') as read:
                read.return_value = symbols
                guard.main()
                self.assertEqual(read.call_count, 2)
                for changed in (symbols + ' Java_persona_core_rustcore_NativeBridge_storageShadow',
                                symbols + ' Java_persona_core_rustcore_NativeDiagnostics_enableDiagnostics',
                                symbols.replace('Java_persona_core_rustcore_NativeBridge_drainLaunch', ''),
                                symbols + ' persona_core_project_entries'):
                    read.side_effect = [symbols, changed]
                    with self.assertRaises(SystemExit):
                        guard.main()
                (root / report.ABIS[0] / 'libpersona_core.so').unlink()
                with self.assertRaisesRegex(SystemExit, 'arm64-v8a and x86_64'):
                    guard.main()

    def test_only_attribution_accepts_the_instrumented_native_input(self):
        with tempfile.TemporaryDirectory() as directory:
            build = Path(directory) / 'build'
            apk = build / 'outputs/apk/androidTest/release/test.apk'
            apk.parent.mkdir(parents=True)
            for kind in ('releaseJni', 'attributionJni'):
                for abi in report.ABIS:
                    folder = build / 'native' / kind / abi
                    folder.mkdir(parents=True)
                    (folder / 'libpersona_core.so').write_bytes((kind + abi).encode())
            for attribution in (False, True):
                kind = 'attributionJni' if attribution else 'releaseJni'
                with zipfile.ZipFile(apk, 'w') as package:
                    for abi in report.ABIS:
                        package.writestr(f'lib/{abi}/libpersona_core.so', (kind + abi).encode())
                runner.verify_test_libraries(apk, attribution)
                with self.assertRaisesRegex(ValueError, 'unexpected native library'):
                    runner.verify_test_libraries(apk, not attribution)

    def test_release_guard_rejects_sync_exports_in_either_abi_and_missing_abi(self):
        guard_path = ROOT / 'native/app-core/scripts/check-android-sort-shadow.py'
        valid = '\n'.join(sorted(guard.RELEASE_JNI)) + '\n'
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            readelf = root / 'readelf'
            readelf.write_text('#!/bin/sh\nwhile IFS= read -r line; do printf "%s\\n" "$line"; done < "$3"\n')
            readelf.chmod(0o700)
            libs = [root / abi / 'libpersona_core.so' for abi in report.ABIS]

            def run():
                return subprocess.run(['python3', '-I', str(guard_path), str(root), str(readelf)], capture_output=True, text=True)

            for lib in libs:
                lib.parent.mkdir()
                lib.write_text(valid)
            self.assertEqual(run().returncode, 0)
            for lib in libs:
                for symbol in ('Java_persona_core_rustcore_NativeBridge_sync', 'persona_core_sync',
                               'Java_persona_core_rustcore_NativeBridge_projectTriage', 'persona_core_project_triage',
                               'Java_persona_core_rustcore_NativeBridge_projectSidebarChats',
                               'persona_core_project_sidebar_chats',
                               'Java_persona_core_rustcore_NativeBridge_projectFoldChanges',
                               'persona_core_project_fold_changes',
                               'Java_persona_core_rustcore_NativeBridge_projectFoldSources',
                               'persona_core_project_fold_sources',
                               'Java_persona_core_rustcore_NativeBridge_projectBackgroundFold',
                               'persona_core_project_background_fold',
                               'Java_persona_core_rustcore_NativeBridge_projectSessionSearch',
                               'persona_core_project_session_search',
                               'Java_persona_core_rustcore_NativeBridge_projectChatSearch',
                               'persona_core_project_chat_search',
                               'Java_persona_core_rustcore_NativeBridge_projectInbox', 'persona_core_project_inbox',
                               'Java_persona_core_rustcore_NativeBridge_projectDeepLinks', 'persona_core_project_deep_links',
                               'Java_persona_core_rustcore_NativeBridge_projectSideFold', 'persona_core_project_side_fold',
                               'Java_persona_core_rustcore_NativeBridge_projectCardActions', 'persona_core_project_card_actions',
                               'Java_persona_core_rustcore_NativeBridge_projectLinkRouting', 'persona_core_project_link_routing',
                               'Java_persona_core_rustcore_NativeBridge_projectPermissionTitle', 'persona_core_project_permission_title',
                               'Java_persona_core_rustcore_NativeBridge_projectInjected', 'persona_core_project_injected',
                               'Java_persona_core_rustcore_NativeBridge_projectStarPrompt', 'persona_core_project_star_prompt',
                               'Java_persona_core_rustcore_NativeBridge_projectModelNames', 'persona_core_project_model_names',
                               'Java_persona_core_rustcore_NativeBridge_projectFileKinds', 'persona_core_project_file_kinds',
                               'Java_persona_core_rustcore_NativeBridge_projectCountsViews', 'persona_core_project_counts_views',
                               'Java_persona_core_rustcore_NativeBridge_projectTokenCount', 'persona_core_project_token_count',
                               'Java_persona_core_rustcore_NativeBridge_projectToolNames', 'persona_core_project_tool_names',
                               'Java_persona_core_rustcore_NativeBridge_projectReplyLanguage', 'persona_core_project_reply_language',
                               'Java_persona_core_rustcore_NativeBridge_projectLookColors', 'persona_core_project_look_colors',
                               'Java_persona_core_rustcore_NativeBridge_projectNavigation', 'persona_core_project_navigation',
                               'Java_persona_core_rustcore_NativeBridge_projectUsageWindows', 'persona_core_project_usage_windows',
                               'Java_persona_core_rustcore_NativeBridge_projectAgentNames', 'persona_core_project_agent_names',
                               'Java_persona_core_rustcore_NativeBridge_projectForward', 'persona_core_project_forward',
                               'Java_persona_core_rustcore_NativeBridge_projectTimeRule', 'persona_core_project_time_rule',
                               'Java_persona_core_rustcore_NativeBridge_projectInputClip', 'persona_core_project_input_clip',
                               'Java_persona_core_rustcore_NativeBridge_projectRewindEdit', 'persona_core_project_rewind_edit',
                               'Java_persona_core_rustcore_NativeBridge_projectGraphLayout', 'persona_core_project_graph_layout',
                               'Java_persona_core_rustcore_NativeBridge_projectMinutesWait', 'persona_core_project_minutes_wait',
                               'Java_persona_core_rustcore_NativeBridge_projectPromptCache', 'persona_core_project_prompt_cache',
                               'Java_persona_core_rustcore_NativeBridge_projectSessionInfo', 'persona_core_project_session_info',
                               'Java_persona_core_rustcore_NativeBridge_projectProviderImportLink', 'persona_core_project_provider_import_link',
                               'Java_persona_core_rustcore_NativeBridge_projectInboxSources', 'persona_core_project_inbox_sources',
                               'Java_persona_core_rustcore_NativeBridge_projectBotSessions', 'persona_core_project_bot_sessions',
                               'Java_persona_core_rustcore_NativeBridge_projectPassedUpCards', 'persona_core_project_passed_up_cards',
                               'Java_persona_core_rustcore_NativeBridge_projectChatExport', 'persona_core_project_chat_export',
                               'Java_persona_core_rustcore_NativeBridge_projectDueGroups', 'persona_core_project_due_groups',
                               'Java_persona_core_rustcore_NativeBridge_projectAttentionDecay', 'persona_core_project_attention_decay',
                               'Java_persona_core_rustcore_NativeBridge_projectScreenInput', 'persona_core_project_screen_input',
                               'Java_persona_core_rustcore_NativeBridge_projectApprovalPolicy', 'persona_core_project_approval_policy',
                               'Java_persona_core_rustcore_NativeBridge_projectScreenLink', 'persona_core_project_screen_link',
                               'Java_persona_core_rustcore_NativeBridge_projectScreenVideo', 'persona_core_project_screen_video',
                               'Java_persona_core_rustcore_NativeBridge_projectScreenTierLadder', 'persona_core_project_screen_tier_ladder',
                               'Java_persona_core_rustcore_NativeBridge_projectScreenTierSignals', 'persona_core_project_screen_tier_signals',
                               'Java_persona_core_rustcore_NativeBridge_projectScreenTierPolicy', 'persona_core_project_screen_tier_policy',
                               'Java_persona_core_rustcore_NativeBridge_projectTodoWrites', 'persona_core_project_todo_writes',
                               'Java_persona_core_rustcore_NativeBridge_projectComments', 'persona_core_project_comments',
                               'Java_persona_core_rustcore_NativeBridge_projectMapTiles', 'persona_core_project_map_tiles',
                               'Java_persona_core_rustcore_NativeMeetingReplay_projectMeetingEcho', 'persona_core_project_meeting_echo',
                               'Java_persona_core_rustcore_NativeMeetingReplay_projectMeetingTranscriptionProblems',
                               'persona_core_project_meeting_transcription_problems',
                               'Java_persona_core_rustcore_NativeMeetingReplay_projectCapabilityMatrix', 'persona_core_project_capability_matrix',
                               'Java_persona_core_rustcore_NativeBridge_projectSpeakersAlign', 'persona_core_project_speakers_align',
                               'Java_persona_core_rustcore_NativeBridge_projectAgentHighlights', 'persona_core_project_agent_highlights',
                               'Java_persona_core_rustcore_NativeBridge_projectTodoPush', 'persona_core_project_todo_push',
                               'Java_persona_core_rustcore_NativeLookupReplay_projectPeopleLookupBounds', 'persona_core_project_people_lookup_bounds',
                               'Java_persona_core_rustcore_NativeLookupReplay_projectMainChatBackground', 'persona_core_project_main_chat_background',
                               'Java_persona_core_rustcore_NativeLookupReplay_projectOnboardPresets', 'persona_core_project_onboard_presets',
                               'Java_persona_core_rustcore_NativeBridge_projectPreviewHandoff', 'persona_core_project_preview_handoff',
                               'Java_persona_core_rustcore_NativeBridge_projectPlanContinuation', 'persona_core_project_plan_continuation',
                               'Java_persona_core_rustcore_NativeBridge_projectPersonaCards', 'persona_core_project_persona_cards',
                               'Java_persona_core_rustcore_NativeHandoffReplay_projectPortHalfclose', 'persona_core_project_port_halfclose',
                               'Java_persona_core_rustcore_NativeHandoffReplay_projectHandoffTodoSync', 'persona_core_project_handoff_todo_sync',
                               'Java_persona_core_rustcore_NativeHandoffReplay_projectPlanSnapshot', 'persona_core_project_plan_snapshot',
                               'Java_persona_core_rustcore_NativeTaskReviewReplay_projectTaskRepositories', 'persona_core_project_task_repositories',
                               'Java_persona_core_rustcore_NativeTaskReviewReplay_projectQuestionReview', 'persona_core_project_question_review',
                               'Java_persona_core_rustcore_NativeTaskReviewReplay_projectRuntimePolicyRotation',
                               'persona_core_project_runtime_policy_rotation',
                               'Java_persona_core_rustcore_NativeBridge_projectTodoCounts', 'persona_core_project_todo_counts',
                               'Java_persona_core_rustcore_NativeBridge_projectPrefScope', 'persona_core_project_pref_scope',
                               'Java_persona_core_rustcore_NativeBridge_projectFileTypesExt', 'persona_core_project_file_types_ext',
                               'Java_persona_core_rustcore_NativeBridge_projectFileTypes', 'persona_core_project_file_types',
                               'Java_persona_core_rustcore_NativeBridge_projectAgentBots', 'persona_core_project_agent_bots',
                               'Java_persona_core_rustcore_NativeBridge_projectAttention', 'persona_core_project_attention'):
                    lib.write_text(valid + symbol + '\n')
                    result = run()
                    self.assertEqual(result.returncode, 1, (lib.parent.name, symbol, result.stderr))
                    self.assertIn(symbol, result.stdout)
                lib.write_text(valid)
            libs[0].unlink()
            self.assertNotEqual(run().returncode, 0)

    def test_elf_machine_and_every_load_alignment_are_required(self):
        data = bytearray(0x100)
        data[:8] = b'\x7fELF\x02\x01\x01\x00'
        struct.pack_into('<HHIQQQIHHHHHH', data, 16, 2, 62, 1, 0, 0x40, 0, 0, 64, 56, 2, 0, 0, 0)
        struct.pack_into('<IIQQQQQQ', data, 0x40, 1, 0, 0, 0, 0, 0, 0, 0x4000)
        struct.pack_into('<IIQQQQQQ', data, 0x40 + 56, 1, 0, 0, 0, 0, 0, 0, 0x4000)
        self.assertEqual(report.inspect_elf(bytes(data), 'x86_64'), 2)
        with self.assertRaisesRegex(ValueError, 'wrong ELF machine'):
            report.inspect_elf(bytes(data), 'arm64-v8a')
        struct.pack_into('<Q', data, 0x40 + 56 + 48, 4096)
        with self.assertRaisesRegex(ValueError, 'LOAD alignments'):
            report.inspect_elf(bytes(data), 'x86_64')

    def test_apk_must_store_both_libraries_at_aligned_data_offsets(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            apk = root / 'test.apk'
            with zipfile.ZipFile(apk, 'w') as archive:
                for abi in report.ABIS:
                    info = zipfile.ZipInfo(f'lib/{abi}/libpersona_core.so')
                    info.compress_type = zipfile.ZIP_STORED
                    data = bytearray(0x100)
                    data[:8] = b'\x7fELF\x02\x01\x01\x00'
                    struct.pack_into('<HHIQQQIHHHHHH', data, 16, 2, 62 if abi == 'x86_64' else 183,
                                     1, 0, 0x40, 0, 0, 64, 56, 1, 0, 0, 0)
                    struct.pack_into('<IIQQQQQQ', data, 0x40, 1, 0, 0, 0, 0, 0, 0, 0x4000)
                    archive.writestr(info, data)
            # This check uses a test zipalign stand-in; no SDK or build is claimed.
            align = root / 'zipalign'
            align.write_text('#!/bin/sh\nprintf "Verification successful\\n"\n')
            align.chmod(0o700)
            with self.assertRaisesRegex(ValueError, 'data offset'):
                report.inspect_apk(apk, root)


class DeviceBenchmarkGateTests(unittest.TestCase):
    def test_instrumentation_nonzero_is_captured_before_the_budget_failure(self):
        calls = []
        failure = subprocess.CalledProcessError(1, ['am', 'instrument'], output='INSTRUMENTATION_CODE: -1\n',
                                                stderr='FAILURES!!!\n')
        def captures_nonzero(command, **kwargs):
            calls.append(command)
            raise failure
        original = runner.run
        runner.run = captures_nonzero
        try:
            self.assertEqual(runner.instrumentation_output(['am', 'instrument'], 30),
                             'INSTRUMENTATION_CODE: -1\nFAILURES!!!\n')
        finally:
            runner.run = original
        self.assertEqual(calls, [['am', 'instrument']])

    def test_debug_benchmark_apk_is_rejected_before_adb(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            apk = root / 'android/core/rustcore-android/build/outputs/apk/androidTest/debug/rustcore-android-debug-androidTest.apk'
            apk.parent.mkdir(parents=True)
            apk.write_bytes(b'not an installed test')
            result = subprocess.run([
                'python3', '-I', str(ROOT / 'native/app-core/scripts/android-device-test.py'),
                '--serial', 'emulator-test', '--suite', 'benchmark', '--apk', str(apk),
                '--output', str(root / 'result'),
            ], env=dict(os.environ, ANDROID_HOME=str(root)), capture_output=True, text=True, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('non-debuggable release androidTest APK', result.stderr)
            self.assertNotIn('adb', result.stdout)
    def test_release_benchmark_mapping_is_under_outputs(self):
        with tempfile.TemporaryDirectory() as directory:
            apk = Path(directory) / 'build/outputs/apk/androidTest/release/rustcore-android-release-androidTest.apk'
            mapping = apk.parents[3] / 'mapping/releaseAndroidTest/mapping.txt'
            self.assertEqual(mapping, apk.parents[3] / 'mapping/releaseAndroidTest/mapping.txt')
            self.assertNotIn('apk', mapping.parts[-4])

    def test_interrupted_junit_is_rejected(self):
        expected = [('persona.core.rustcore.RustCoreDeviceBenchmark', 'dispatchAndFrameCosts')]
        incomplete = ('INSTRUMENTATION_STATUS: class=persona.core.rustcore.RustCoreDeviceBenchmark\n'
                      'INSTRUMENTATION_STATUS: test=dispatchAndFrameCosts\n'
                      'INSTRUMENTATION_STATUS_CODE: 1\n'
                      'INSTRUMENTATION_CODE: -1\n')
        with self.assertRaisesRegex(ValueError, 'incomplete or unexpected'):
            runner.parse_junit(incomplete, expected)
        complete = incomplete.replace('INSTRUMENTATION_CODE: -1\n', '') + 'INSTRUMENTATION_STATUS_CODE: 0\nINSTRUMENTATION_CODE: -1\n'
        runner.parse_junit(complete, expected)
        with self.assertRaisesRegex(ValueError, 'duplicate JUnit completion'):
            runner.parse_junit(incomplete.replace('INSTRUMENTATION_CODE: -1\n', '')
                               + 'INSTRUMENTATION_STATUS_CODE: 0\nINSTRUMENTATION_STATUS_CODE: 0\n', expected)
        evidence = incomplete.replace('INSTRUMENTATION_CODE: -1\n', '') + '''INSTRUMENTATION_STATUS_CODE: 2
INSTRUMENTATION_STATUS: rustCoreBenchmarkReport={"raw":true}
INSTRUMENTATION_STATUS_CODE: 0
INSTRUMENTATION_CODE: -1
'''
        runner.parse_junit(evidence, expected)
        with self.assertRaisesRegex(ValueError, 'incomplete or unexpected'):
            runner.parse_junit(evidence + 'INSTRUMENTATION_STATUS_CODE: 0\n', expected)

    def test_failed_benchmark_keeps_numeric_raw_samples_and_original_budgets(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory)
            nonce = 'synthetic-nonce'
            dispatch = [1_000] * 1000
            dispatch[-1] = 51_000
            frame = [2_000] * 1000
            report = {
                'nonce': nonce, 'samples': 1000, 'warmUp': 100,
                'model': 'example-emulator', 'abi': 'x86_64', 'api': 35,
                'build': 'example-build', 'kernelPageBytes': 4096,
                'dispatchMicros': {'p50': 1.0, 'p99': 1.0, 'max': 51.0,
                                   'budgetMicros': 50.0, 'passesBudget': True},
                'drainDecodeApplyMicros': {'p50': 2.0, 'p99': 2.0, 'max': 2.0,
                                           'budgetMicros': 1000.0, 'passesBudget': True},
                'rawSamples': {'unit': 'ns', 'dispatch': dispatch, 'drainDecodeApply': frame},
            }
            instrumentation = 'INSTRUMENTATION_STATUS: rustCoreBenchmarkReport=' + json.dumps(report, separators=(',', ':')) + '\r\n'
            class Args:
                suite = 'benchmark'
            Args.output = output
            runner.benchmark_report(instrumentation, nonce, Args, ['adb'], {
                'ro.product.model': 'example-emulator', 'ro.product.cpu.abi': 'x86_64',
                'ro.build.version.sdk': '35', 'ro.build.display.id': 'example-build', 'kernelPageBytes': '4096',
            })
            saved = json.loads((output / 'benchmark.json').read_text())
            self.assertEqual(saved['rawSamples']['dispatch'][-1], 51_000)
            self.assertIsInstance(saved['rawSamples']['dispatch'][-1], int)
            self.assertEqual(saved['dispatchMicros']['budgetMicros'], 50.0)
            report['dispatchMicros']['p99'] = 999.0
            with self.assertRaisesRegex(ValueError, 'aggregates do not match'):
                runner.benchmark_report('INSTRUMENTATION_STATUS: rustCoreBenchmarkReport=' + json.dumps(report) + '\r\n',
                                        nonce, Args, ['adb'], {
                    'ro.product.model': 'example-emulator', 'ro.product.cpu.abi': 'x86_64',
                    'ro.build.version.sdk': '35', 'ro.build.display.id': 'example-build', 'kernelPageBytes': '4096',
                })
            report['dispatchMicros']['p99'] = 1.0
            report['dispatchMicros']['budgetMicros'] = 100.0
            with self.assertRaisesRegex(ValueError, 'original budget'):
                runner.benchmark_report('INSTRUMENTATION_STATUS: rustCoreBenchmarkReport=' + json.dumps(report) + '\r\n',
                                        nonce, Args, ['adb'], {
                    'ro.product.model': 'example-emulator', 'ro.product.cpu.abi': 'x86_64',
                    'ro.build.version.sdk': '35', 'ro.build.display.id': 'example-build', 'kernelPageBytes': '4096',
                })

    def test_control_requires_complete_raw_arrays_and_matching_aggregates(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory)
            samples = [1_000] * 1000
            report = {
                'nonce': 'synthetic-control', 'samples': 1000, 'warmUp': 100,
                'model': 'example-emulator', 'abi': 'x86_64', 'api': 35,
                'build': 'example-build', 'kernelPageBytes': 4096,
                'cpuLoopMicros': {'p50': 1.0, 'p99': 1.0, 'max': 1.0},
                'encodingMicros': {'p50': 1.0, 'p99': 1.0, 'max': 1.0},
                'dispatchMicros': {'p50': 1.0, 'p99': 1.0, 'max': 1.0},
                'drainDecodeApplyMicros': {'p50': 1.0, 'p99': 1.0, 'max': 1.0},
                'rawSamples': {'unit': 'ns', 'cpu': samples, 'encoding': samples,
                               'dispatch': samples, 'drainDecodeApply': samples},
            }
            class Args:
                suite = 'control'
            Args.output = output
            props = {'ro.product.model': 'example-emulator', 'ro.product.cpu.abi': 'x86_64',
                     'ro.build.version.sdk': '35', 'ro.build.display.id': 'example-build', 'kernelPageBytes': '4096'}
            runner.benchmark_report('INSTRUMENTATION_STATUS: rustCoreControlReport=' + json.dumps(report) + '\r\n',
                                    'synthetic-control', Args, ['adb'], props)
            report['cpuLoopMicros']['p99'] = 0.0
            with self.assertRaisesRegex(ValueError, 'control aggregates do not match'):
                runner.benchmark_report('INSTRUMENTATION_STATUS: rustCoreControlReport=' + json.dumps(report) + '\r\n',
                                        'synthetic-control', Args, ['adb'], props)
            report['cpuLoopMicros']['p99'] = 1.0
            report['rawSamples']['cpu'] = samples[:999]
            with self.assertRaisesRegex(ValueError, '1000 raw nanosecond'):
                runner.benchmark_report('INSTRUMENTATION_STATUS: rustCoreControlReport=' + json.dumps(report) + '\r\n',
                                        'synthetic-control', Args, ['adb'], props)

    def test_fixture_names_are_validated_like_the_device_reader(self):
        with tempfile.TemporaryDirectory() as directory:
            apk = Path(directory) / 'fixtures.apk'
            with zipfile.ZipFile(apk, 'w') as package:
                package.writestr('assets/continuity/a.json',
                                 '{"version":1,"cases":[{"name":"same"},{"name":"same"}]}')
            with self.assertRaisesRegex(ValueError, 'duplicate packaged continuity'):
                runner.fixture_identities(apk)
            with zipfile.ZipFile(apk, 'w') as package:
                package.writestr('assets/continuity/a.json', '{broken')
            with self.assertRaisesRegex(ValueError, 'invalid packaged continuity'):
                runner.fixture_identities(apk)

    def test_truncated_elf_is_a_bounded_failure(self):
        data = bytearray(64)
        data[:8] = b'\x7fELF\x02\x01\x01\x00'
        struct.pack_into('<HHIQQQIHHHHHH', data, 16, 2, 62, 1, 0, 0x40, 0, 0, 64, 56, 2, 0, 0, 0)
        with self.assertRaisesRegex(ValueError, 'truncated ELF'):
            report.inspect_elf(bytes(data), 'x86_64')


if __name__ == '__main__':
    unittest.main()
