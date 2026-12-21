"""Check ArkUI ownership and compare component mounts with the branch point.

Use the native slot inventory and its ArkTS lexer. The Git parent supplies existing
mounts, so there is no second list of feature exceptions to maintain.
"""
import argparse
from collections import Counter
from pathlib import Path
import posixpath
import sys

ROOT = Path(__file__).resolve().parents[2]
ETS = 'harmony/entry/src/main/ets/'
sys.path.insert(0, str(ROOT / 'scripts/ci'))
from changed_ratchets import Repository
from ui_governance import native_host_guard as native, slots

CATALOG = slots.local()
SURFACES = {'navigation', 'conversation-row', 'conversation-header', 'hover-deck', 'message-actions', 'conversation-tools'}
HOSTS = {path.removeprefix(ETS).removesuffix('.ets') for (path, _), roles in CATALOG.locations.items()
         if path.startswith(ETS) and any(surface in SURFACES for _, surface, _, _ in roles)}
# Composition and controller files with no independent action slots of their own.
HOSTS.update({'pages/IndexRouteHelpers', 'components/ShellOverlayHost', 'components/ConversationControllers',
              'components/ConversationVoiceHost', 'components/ConversationFallbackSlot', 'components/AssistantWelcome',
              'components/ShellNeedsYou', 'components/ConversationArchivedBanner', 'components/ConversationAsideProvenanceBanner',
              'components/ConversationDesktopWaitCard', 'components/ConversationSpaceCategoriesStrip'})

CONVERSATION = 'components/Conversation.ets'
FRAGMENT_NAME = 'ConversationTranscriptList'
FRAGMENT = 'components/' + FRAGMENT_NAME
TRANSCRIPT = FRAGMENT + '.ets'
WIRING = Counter({(scope, FRAGMENT, FRAGMENT_NAME): 1 for scope in ('import', 'readingPane')})
HOSTS.add(FRAGMENT)

# Mixed files also export ordinary controls and helpers. A named import of these
# never grants access to the menu builders or the sidebar itself.
SHARED = {
    'components/RemovalActions': {'canDeleteConversationRecord', 'confirmAndDeleteAssistantConversation',
                                   'MachineRemoveSection', 'LookSheetScope'},
    'components/SidebarConversationGroups': {'sidebarGroupColor'},
    'components/WorkspacePlacementTabs': {'WorkspacePlacementTabs'},
}


def imports(source):
    """Yield relative dependencies and original/local names, including re-exports."""
    w = source.words
    for i, token in enumerate(w[:-1]):
        if token not in ('import', 'export', 'require') or (i and w[i - 1] == '.'):
            continue
        j = i + 1
        names = {}
        if w[j] == '(':
            j += 1
        elif w[j][0] not in "'\"`":
            j += w[j] == 'type'
            if token == 'import' and w[j] not in ('{', '*'):
                names[w[j]] = 'default'
                j += 1
                j += w[j] == ','
            if w[j] == '{':
                for a, b in source.arguments(j):
                    names[w[b - 1]] = w[a + 1] if w[a] == 'type' and a + 1 < b else w[a]
                j = source.ends[j] + 1
            elif w[j] == '*':
                j += 3 if w[j + 1] == 'as' else 1
            if w[j:j + 1] != ['from']:
                continue
            j += 1
        target = native.literal(w[j:j + 1])
        if target and target.startswith('.'):
            yield target, names, w[i:j + 1]


def dependencies(path, source):
    for specifier, names, declaration in imports(source):
        target = posixpath.normpath(posixpath.join(posixpath.dirname(path), specifier))
        yield target.removesuffix('.ets').removesuffix('.ts'), names, declaration


def violations(path, source):
    owner = path.rsplit('.', 1)[0]
    for target, names, declaration in dependencies(path, source):
        if target == FRAGMENT and (path != CONVERSATION or declaration[:-1] != [
                'import', '{', FRAGMENT_NAME, '}', 'from'] or native.literal(declaration[-1:]) != './' + FRAGMENT_NAME):
            yield f'{path}: only Conversation may directly import the named ConversationTranscriptList fragment'
        elif owner.startswith('core/') and target.startswith(('components/', 'pages/', 'modules/', 'features/')):
            yield f'{path}: Core cannot import UI from {target}'
        elif owner not in HOSTS and target in HOSTS:
            if not names or not set(names.values()) <= SHARED.get(target, set()):
                yield f'{path}: {target} is a shell implementation. Use a Core contract or a callback.'
        elif owner in HOSTS and target not in HOSTS and target.startswith(('pages/', 'features/', 'modules/')):
            yield f'{path}: route {target} through Core instead of importing a feature into the shell'
        elif owner in HOSTS and target in ('core/ConversationPlacements', 'core/SecondaryPlacements', 'core/UIPlacementProjection'):
            if not names or set(names.values()) & {'conversationHeaderLayout', 'conversationActionLayout',
                                                  'secondaryPlacementLayout', 'projectUIPlacements', 'nativePlacementActions'}:
                yield f'{path}: use ShellHosts for the owner and window placement projection'


def builder_regions(path, source):
    """Real ArkUI declarations, not calls to a builder or methods with the same spelling."""
    w = source.words
    owner = Path(path).stem
    for i, word in enumerate(w[:-2]):
        if word != 'struct' or w[i + 2] != '{':
            continue
        for j in source.direct(i + 2):
            if w[j + 1:j + 2] != ['('] or (w[j] != 'build' and w[j - 2:j] != ['@', 'Builder']):
                continue
            if w[j] == 'readingPane' and w[j + 1:j + 3] != ['(', ')']:
                continue
            body = source.body(j)
            if body is not None:
                scope = w[j] if w[i + 1] == owner else f'{w[i + 1]}.{w[j]}'
                yield body + 1, source.ends[body], scope


def mounts(path, source):
    """Count calls by provider and slot, even when the file already imports that component elsewhere."""
    split_host = path in (CONVERSATION, TRANSCRIPT)
    providers = {}
    for target, names, _ in dependencies(path, source):
        if not target.startswith(('components/', 'pages/')):
            continue
        if split_host:
            for original in names.values() or ['*']:
                yield 'import', target, original
        else:
            yield 'import', target, 'named' if names else '*'
        for local, original in names.items():
            providers[local] = target, original
    scopes = CATALOG.builders.get(ETS + path, set())
    regions = list(builder_regions(path, source) if split_host else native.regions(ETS + path, source, scopes))
    words = source.words
    for i, name in enumerate(words[:-1]):
        if name in providers and words[i + 1] == '(' and words[i - 1] not in ('.', 'new'):
            target, original = providers[name]
            scope = next((s for a, b, s in regions if a <= i < b), 'shell')
            # The ordinary catalog counts nested hosts once per file. For an extracted
            # shell even those mounts must retain their original builder identity.
            yield ('shell' if target in HOSTS and not split_host else scope), target, original


def split_baselines(old):
    """Partition the original host's inventory without taking any credit from the new files."""
    host = old.copy()
    fragment = Counter()
    overlay = ('readingContent', 'components/ChatEdgeScrubOverlay', 'ChatEdgeScrubOverlay')
    for key, count in old.items():
        scope, target, _ = key
        # Transcript rows move, but nested shell hosts (AssistantWelcome) remain
        # in their host builder. Only the scrub overlay leaves readingContent.
        if key == overlay or (scope == 'transcriptList' and target not in HOSTS):
            fragment[key] = count
            del host[key]
    # A shared provider may need an import in *both* files, but only if each still
    # mounts that exact export. No credit for sibling names from the same module.
    remaining = {(target, name) for (scope, target, name), n in host.items() if scope != 'import' and n}
    moved_symbols = {(target, name) for _, target, name in fragment}
    for target, name in moved_symbols:
        key = 'import', target, name
        if old[key]:
            fragment[key] = 1
            if (target, name) not in remaining:
                host[key] -= 1
    return {CONVERSATION: host + WIRING, TRANSCRIPT: fragment}


def transcript_controls(source):
    # No action budget migrates with the mounts. Check even an unchanged child:
    # a shallow checkout must not grandfather a button (including dismiss-only).
    w = source.words
    for i, word in enumerate(w[:-1]):
        if (w[i + 1] in ('(', '{') and (word in native.CONTROLS or native.extra_control(word))
                and not native.in_type_position(w, i) and native.control(source, i, strict=True)[1] is None):
            yield f'{TRANSCRIPT}: keep {word} in Conversation'
    for _, kind, name, _ in native.page_actions(source, set(), strict=True):
        yield f'{TRANSCRIPT}: keep page action {kind} {name} in Conversation'
    for kind, name in native.display_edges(source):
        yield f'{TRANSCRIPT}: keep shell display rule {kind} {name} in Conversation'
    for _, kind, name, _ in native.actions(ETS + TRANSCRIPT, source, 0, len(w), 'fragment', strict=True):
        yield f'{TRANSCRIPT}: keep shell action {kind} {name} in Conversation'


def check(files, before):
    split = TRANSCRIPT in files and TRANSCRIPT not in before
    baselines = {}
    if split:
        if CONVERSATION not in before:
            yield f'{TRANSCRIPT}: missing original Conversation for split comparison'
        old = native.Source(before.get(CONVERSATION, ''), 'ets')
        baselines = split_baselines(Counter(mounts(CONVERSATION, old)))
    if TRANSCRIPT in files and CONVERSATION not in files:
        yield f'{TRANSCRIPT}: missing Conversation host'
    if TRANSCRIPT in before and TRANSCRIPT not in files:
        yield f'{TRANSCRIPT}: missing governed fragment'
    for path, text in files.items():
        source = native.Source(text, path.rsplit('.', 1)[1])
        yield from violations(path, source)
        if path == TRANSCRIPT:
            yield from transcript_controls(source)
        if path.removesuffix('.ets') not in HOSTS:
            continue
        current = Counter(mounts(path, source))
        if path == CONVERSATION:
            wiring = Counter({key: count for key, count in current.items() if key[1] == FRAGMENT})
            if wiring != (WIRING if TRANSCRIPT in files else Counter()):
                yield f'{path}: expected one direct ConversationTranscriptList import and one mount in readingPane with its fragment'
            if TRANSCRIPT in files:
                for start, end, scope in builder_regions(path, source):
                    if scope == 'readingPane':
                        for _, kind, name, _ in native.actions(ETS + path, source, start, end, scope, strict=True):
                            yield f'{path}: readingPane wires the fragment, not a shell action {kind} {name}'
        if path not in baselines and text == before.get(path):
            continue
        if path in baselines:
            expected = baselines[path]
            for scope, target, name in expected - current:
                yield f'{path}: split loses {target}.{name} in {scope}'
        else:
            expected = Counter(mounts(path, native.Source(before.get(path, ''), 'ets')))
        for scope, target, name in current - expected:
            yield f'{path}: new {target}.{name} in {scope}. Supply shell entries through Core.'
        full = ETS + path
        yield from native.compare({full: before.get(path, '')}, {full: text}, CATALOG,
                                  moved=(full,) if split and path == CONVERSATION else ())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base', help='Compare mounts from the merge base with this ref (default origin/main)')
    args = parser.parse_args()
    repo = Repository(ROOT)
    # Prefer the branch point even in a shallow clone if the base ref is available.
    # Single-commit native HAP checkouts without that ref still check the worktree.
    if (not args.base and repo.run(['rev-parse', '--is-shallow-repository']).strip() == b'true'
            and not repo.run(['branch', '--remotes', '--list', 'origin/main']).strip()):
        print('Shallow checkout: checking imports and local mounts against HEAD')
        base = 'HEAD'
    else:
        base = repo.merge_base(args.base or 'origin/main', 'HEAD')
    parent = repo.blobs(base, [ETS + name + '.ets' for name in HOSTS])
    before = {path.removeprefix(ETS): data.decode() for path, data in parent.items()}
    root = ROOT / ETS
    files = {path.relative_to(root).as_posix(): path.read_text(encoding='utf-8')
             for path in root.rglob('*') if path.suffix in ('.ets', '.ts')}
    failures = list(check(files, before))
    for error in failures:
        print(error, file=sys.stderr)
    print(f'ArkUI shell boundaries: {len(files)} files, {len(failures)} violations')
    return int(bool(failures))


if __name__ == '__main__':
    sys.exit(main())
