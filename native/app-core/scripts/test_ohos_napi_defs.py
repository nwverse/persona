"""The NAPI definition drift check preserves the exact callback and byte-buffer contract (#7414)."""

import copy
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

CORE = Path(__file__).resolve().parents[1]
SCRIPT = CORE / "scripts/ohos-napi-defs.py"
SPEC = importlib.util.spec_from_file_location("ohos_napi_defs_under_test", SCRIPT)
GENERATOR = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(GENERATOR)

RECORDS = [
    "function coreCreate(config: Uint8Array, changed: ((arg: number) => void), effects: ((arg: Uint8Array) => void)): number",
    "function coreCreateWithChat(config: Uint8Array, changed: ((arg: number) => void), changedChat: ((arg0: string, arg1: number) => void), effects: ((arg: Uint8Array) => void)): number",
    "function coreDispatch(handle: number, action: Uint8Array): boolean",
    "function coreDrain(handle: number, chat: string): Uint8Array",
    "function coreFlush(handle: number, timeoutMillis: number): boolean",
    "function coreClose(handle: number): void",
    "function coreConfig(): Uint8Array",
    "function coreSync(handle: number, command: Uint8Array): Uint8Array",
    "function coreDrainLaunch(handle: number, scope: string): Uint8Array",
    "function coreProjectSort(input: string): string",
    "function coreProjectAgentViews(input: string): string",
    "function coreProjectNeedsYou(input: string): string",
    "function coreProjectEntries(input: string): string",
    "function coreProjectTriage(input: string): string",
    "function coreProjectSidebarChats(input: string): string",
    "function coreProjectFoldChanges(input: string): string",
    "function coreProjectFoldSources(input: string): string",
    "function coreProjectBackgroundFold(input: string): string",
    "function coreProjectSessionSearch(input: string): string",
    "function coreProjectChatSearch(input: string): string",
    "function coreProjectInbox(input: string): string",
    "function coreProjectDeepLinks(input: string): string",
    "function coreProjectSideFold(input: string): string",
    "function coreProjectCardActions(input: string): string",
    "function coreProjectLinkRouting(input: string): string",
    "function coreProjectPermissionTitle(input: string): string",
    "function coreProjectInjected(input: string): string",
    "function coreProjectStarPrompt(input: string): string",
    "function coreProjectModelNames(input: string): string",
    "function coreProjectFileKinds(input: string): string",
    "function coreProjectCountsViews(input: string): string",
    "function coreProjectTokenCount(input: string): string",
    "function coreProjectToolNames(input: string): string",
    "function coreProjectReplyLanguage(input: string): string",
    "function coreProjectLookColors(rgba: Uint8Array): string",
    "function coreProjectNavigation(input: string): string",
    "function coreProjectUsageWindows(input: string): string",
    "function coreProjectAgentNames(input: string): string",
    "function coreProjectForward(input: string): string",
    "function coreProjectTimeRule(input: string): string",
    "function coreProjectInputClip(input: string): string",
    "function coreProjectRewindEdit(input: string): string",
    "function coreProjectGraphLayout(input: string): string",
    "function coreProjectMinutesWait(input: string): string",
    "function coreProjectPromptCache(input: string): string",
    "function coreProjectSessionInfo(input: string): string",
    "function coreProjectProviderImportLink(input: string): string",
    "function coreProjectInboxSources(input: string): string",
    "function coreProjectBotSessions(input: string): string",
    "function coreProjectPassedUpCards(input: string): string",
    "function coreProjectChatExport(input: string): string",
    "function coreProjectDueGroups(input: string): string",
    "function coreProjectAttentionDecay(input: string): string",
    "function coreProjectScreenInput(input: string): string",
    "function coreProjectApprovalPolicy(input: string): string",
    "function coreProjectScreenLink(input: string): string",
    "function coreProjectScreenVideo(input: string): string",
    "function coreProjectScreenTierLadder(input: string): string",
    "function coreProjectScreenTierSignals(input: string): string",
    "function coreProjectScreenTierPolicy(input: string): string",
    "function coreProjectTodoWrites(input: string): string",
    "function coreProjectComments(input: string): string",
    "function coreProjectMapTiles(input: string): string",
    "function coreProjectMeetingEcho(input: string): string",
    "function coreProjectMeetingTranscriptionProblems(input: string): string",
    "function coreProjectCapabilityMatrix(input: string): string",
    "function coreProjectSpeakersAlign(input: string): string",
    "function coreProjectAgentHighlights(input: string): string",
    "function coreProjectTodoPush(input: string): string",
    "function coreProjectPeopleLookupBounds(input: string): string",
    "function coreProjectMainChatBackground(input: string): string",
    "function coreProjectOnboardPresets(input: string): string",
    "function coreProjectPreviewHandoff(input: string): string",
    "function coreProjectPlanContinuation(input: string): string",
    "function coreProjectPersonaCards(input: string): string",
    "function coreProjectPortHalfclose(input: string): string",
    "function coreProjectHandoffTodoSync(input: string): string",
    "function coreProjectPlanSnapshot(input: string): string",
    "function coreProjectTaskRepositories(input: string): string",
    "function coreProjectQuestionReview(input: string): string",
    "function coreProjectRuntimePolicyRotation(input: string): string",
    "function coreProjectTodoCounts(input: string): string",
    "function coreProjectPrefScope(input: string): string",
    "function coreProjectFileTypesExt(input: string): string",
    "function coreProjectFileTypes(head: Uint8Array): string",
    "function coreProjectAnswer(input: string): string",
    "function coreDisplayAnswer(label: string): string",
    "function coreProjectStreamChunks(input: string): string",
    "function coreProjectStreamRepair(input: string): string",
    "function coreProjectPlainOpenFence(input: string): string",
    "function coreProjectViewedImages(input: string): string",
    "function coreProjectRecents(input: string): string",
    "function coreProjectTaskIndex(input: string): string",
    "function coreProjectTurns(input: string): string",
    "function coreProjectMarkdown(input: string): string",
    "function coreProjectAgentBots(input: string): string",
    "function coreProjectAttention(input: string): string",
]


def records():
    result = []
    for definition in RECORDS:
        name = definition.split("(", 1)[0].removeprefix("function ")
        result.append({"kind": "fn", "name": name, "js_doc": "", "def": definition})
    return result


class OhosNapiDefinitionsTests(unittest.TestCase):
    def test_rejects_node_buffer_at_every_binary_boundary(self):
        for index, old in [(0, "config: Uint8Array"), (1, "arg: Uint8Array"), (2, "action: Uint8Array"),
                           (3, "): Uint8Array"), (6, "): Uint8Array"), (7, "command: Uint8Array"),
                           (7, "): Uint8Array"), (8, "): Uint8Array"),
                           (next(i for i, d in enumerate(RECORDS) if "coreProjectLookColors" in d), "rgba: Uint8Array"),
                           (next(i for i, d in enumerate(RECORDS) if "coreProjectFileTypes(" in d), "head: Uint8Array")]:
            with self.subTest(definition=index, boundary=old):
                changed = records()
                changed[index]["def"] = changed[index]["def"].replace(old, old.replace("Uint8Array", "Buffer"))
                with self.assertRaises(GENERATOR.DefinitionError):
                    GENERATOR.generate(changed)

    def test_real_generator_shape_matches_committed_declaration(self):
        declaration = CORE.parent.parent / "harmony/entry/src/main/cpp/types/libpersona_core/index.d.ts"
        self.assertEqual(GENERATOR.generate(records()), declaration.read_text(encoding="utf-8"))

    def test_rejects_error_first_or_numeric_array_callbacks(self):
        for old, new in [
            ("changed: ((arg: number) => void)", "changed: ((err: Error | null, arg: number) => void)"),
            ("effects: ((arg: Uint8Array) => void)", "effects: ((arg: Array<number>) => void)"),
            ("effects: ((arg: Uint8Array) => void)", "effects: ((err: Error | null, arg: Uint8Array) => void)"),
        ]:
            with self.subTest(new=new):
                changed = records()
                changed[0]["def"] = changed[0]["def"].replace(old, new)
                with self.assertRaises(GENERATOR.DefinitionError):
                    GENERATOR.generate(changed)

    def test_rejects_tuple_instead_of_two_targeted_arguments(self):
        changed = records()
        changed[1]["def"] = changed[1]["def"].replace(
            "changedChat: ((arg0: string, arg1: number) => void)",
            "changedChat: ((arg: [string, number]) => void)",
        )
        with self.assertRaisesRegex(GENERATOR.DefinitionError, "unsupported callback parameter type"):
            GENERATOR.generate(changed)

    def test_rejects_removed_required_callback_parameters(self):
        for index, old in [(0, ", changed: ((arg: number) => void)"),
                           (1, ", changedChat: ((arg0: string, arg1: number) => void)")]:
            with self.subTest(index=index):
                changed = records()
                changed[index]["def"] = changed[index]["def"].replace(old, "")
                with self.assertRaisesRegex(GENERATOR.DefinitionError, "incomplete or changed positional"):
                    GENERATOR.generate(changed)

    def test_rejects_callback_return_and_missing_or_duplicate_exports(self):
        changed = records()
        changed[0]["def"] = changed[0]["def"].replace("=> void", "=> unknown")
        with self.assertRaisesRegex(GENERATOR.DefinitionError, "return void"):
            GENERATOR.generate(changed)
        with self.assertRaisesRegex(GENERATOR.DefinitionError, "unexpected NAPI function set"):
            GENERATOR.generate(records()[:-1])
        with self.assertRaisesRegex(GENERATOR.DefinitionError, "once"):
            GENERATOR.generate(records() + [copy.deepcopy(records()[0])])

    def test_check_mode_fails_on_drift_and_generation_is_repeatable(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            record_file = root / "records.jsonl"
            declaration = root / "index.d.ts"
            record_file.write_text("".join(json.dumps(record, separators=(",", ":")) + "\n" for record in records()))
            declaration.write_text(GENERATOR.generate(records()))
            command = ["python3", "-I", str(SCRIPT), "--records", str(record_file), "--declaration", str(declaration)]
            subprocess.run(command + ["--check"], check=True, capture_output=True, text=True)
            original = declaration.read_text()
            for old, new in [("Uint8Array", "Array<number>"),
                             ("changed(version: number): void", "changed(version: string): void"),
                             ("run(effect: Uint8Array): void", "run(effect: Array<number>): void")]:
                with self.subTest(declaration_drift=old):
                    declaration.write_text(original.replace(old, new))
                    mismatch = subprocess.run(command + ["--check"], capture_output=True, text=True)
                    self.assertNotEqual(mismatch.returncode, 0)
                    self.assertIn("declaration differs", mismatch.stderr)
            declaration.write_text(original.replace("Uint8Array", "Array<number>"))
            mismatch = subprocess.run(command + ["--check"], capture_output=True, text=True)
            self.assertNotEqual(mismatch.returncode, 0)
            self.assertIn("declaration differs", mismatch.stderr)
            subprocess.run(command, check=True, capture_output=True, text=True)
            first = declaration.read_bytes()
            subprocess.run(command, check=True, capture_output=True, text=True)
            self.assertEqual(first, declaration.read_bytes())
            self.assertEqual(first.decode(), GENERATOR.generate(records()))


if __name__ == "__main__":
    unittest.main()
