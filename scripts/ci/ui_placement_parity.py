"""Compare public Core placement IDs in the Go recommendation and live client registries (#28869)."""
from collections import defaultdict
import re


CATALOG = "server/internal/assistant/uiplacements/uiplacementshttp/"
WEB = "web/src/lib/ui-placements-registry.ts"
WEB_VIEWS = "web/src/views/"
APPLE = "apple/Packages/PersonaModuleAPI/Sources/PersonaModuleAPI/"
APPLE_HEADER = APPLE + "ConversationHeaderPlacement.swift"
APPLE_ACTIONS = APPLE + "ConversationActionPlacements.swift"
APPLE_PROCESS = APPLE + "MessageProcessPlacement.swift"
APPLE_SECONDARY = APPLE + "SecondaryPagePlacements.swift"
APPLE_READERS = {"ios": "apple/Persona/App/HubLinks.swift", "macos": "apple/Mac/Sources/PersonaMac/AppController.swift"}
ANDROID_CHAT = "android/feature/chat/src/main/kotlin/persona/feature/chat/"
ANDROID_HEADER = ANDROID_CHAT + "ConversationHeaderPlacement.kt"
ANDROID_ACTIONS = ANDROID_CHAT + "ChatActionPlacement.kt"
ANDROID_SECONDARY = "android/core/moduleapi/src/main/kotlin/persona/core/moduleapi/SecondaryPlacement.kt"
HARMONY = "harmony/entry/src/main/ets/core/"
HARMONY_CHAT = HARMONY + "ConversationPlacements.ts"
HARMONY_SECONDARY = HARMONY + "SecondaryPlacements.ts"
SOURCES = {WEB, APPLE_HEADER, APPLE_ACTIONS, APPLE_PROCESS, APPLE_SECONDARY, *APPLE_READERS.values(),
           ANDROID_HEADER, ANDROID_ACTIONS, ANDROID_SECONDARY, HARMONY_CHAT, HARMONY_SECONDARY}
HOSTS = ("web", "ios", "macos", "android", "harmony")
STRING = r'''["']([^"']+)["']'''
VALUE = r'''(?:["'][\w./-]+["']|\w+)'''
DELIMITERS = re.compile(r'''"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`[^`]*`|[{}()\[\],;\n]''')


class PlacementError(ValueError):
    """A placement declaration or guard configuration could not be read."""


def web_binding(path):
    return path.startswith(WEB_VIEWS) and path.endswith("-placements.ts")


def catalog_source(path):
    return (path.startswith(CATALOG + "recommendation") and "/" not in path[len(CATALOG):]
            and path.endswith(".go") and not path.endswith("_test.go"))


def required(pattern, text):
    match = re.search(pattern, text)
    if not match:
        raise PlacementError(f"UI placement parity: cannot read declaration matching {pattern}")
    return match[1]


def boundaries(text, start, separators=","):
    """Visit separators and the closing delimiter outside nested expressions and strings."""
    depth = 0
    for token in DELIMITERS.finditer(text, start):
        if token[0] in ("{", "(", "["):
            depth += 1
        elif token[0] in ("}", ")", "]"):
            if depth == 0:
                yield token
                return
            depth -= 1
        elif token[0] in separators and depth == 0:
            yield token


def blocks(pattern, text):
    """Read the balanced body after a declaration ending with its opening delimiter."""
    for match in re.finditer(pattern, text):
        end = next((token.start() for token in boundaries(text, match.end()) if token[0] != ","), None)
        if end is None:
            raise PlacementError(f"UI placement parity: unclosed {match[0]}")
        yield match, text[match.end():end]


def body(pattern, text):
    for _, content in blocks(pattern, text):
        return content
    raise PlacementError(f"UI placement parity: cannot find {pattern}")


def parts(text, separators=","):
    """Split a literal, argument list or declaration block only at its own separators."""
    start = 0
    for token in boundaries(text + separators[0], 0, separators):
        if item := text[start:token.start()].strip():
            yield item
        start = token.end()


def resolve(value, constants):
    if value.startswith(('"', "'")):
        return value[1:-1]
    if value not in constants:
        raise PlacementError(f"UI placement parity: unknown ID {value}")
    return constants[value]


def catalog_constants(declarations):
    return dict(re.findall(r'\b(\w+)\s*(?:assistantwire\.UIPlacement\w+|string)?\s*=\s*' + STRING,
                           "\n".join(item for item in declarations if item.startswith("const"))))


def catalog_literal(contents, ids, expand):
    fields = {}
    for field in parts(contents):
        key, _, value = field.partition(":")
        fields[key.strip()] = value.strip()
    if {"Scope", "RegionID", "Entries"} <= fields.keys():
        return resolve(fields["Scope"], ids), resolve(fields["RegionID"], ids), expand(fields["Entries"])
    if "ID" not in fields:
        raise PlacementError(f"{CATALOG}: incomplete placement literal: {contents[:80]}")
    hosts = None
    if fields.get("Binding", "nil") != "nil":
        hosts = [resolve(host, ids) for host in parts(body(r"Hosts:\s*\[\]string\s*\{", fields["Binding"]))]
    return resolve(fields["ID"], ids), hosts


def public_catalog(sources):
    """Follow only the static builders reachable from publicRecommendation, never private or unused buckets."""
    declarations = [item for path, text in sources.items() if catalog_source(path) for item in parts(text, "\n;")]
    constants = catalog_constants(declarations)
    functions = {match[1]: body(r"\{", item) for item in declarations
                 if (match := re.match(r"func\s+(\w+)\s*\(", item))}
    variables = {match[1]: match[2] for item in declarations
                 if (match := re.fullmatch(r"var\s+(\w+)\s*=\s*(.*)", item, re.S))}

    def build(name):
        if name in variables:
            statements = ["return " + variables[name]]
        elif name in functions:
            statements = list(parts(functions[name], "\n;"))
        else:
            raise PlacementError(f"{CATALOG}: missing builder {name}")
        ids = {**constants, **catalog_constants(statements)}
        values = {}
        helpers = dict(functions)

        def expand(expr):
            expr = expr.removesuffix("...").strip()
            if expr in values:
                return values[expr]
            if expr in variables:
                return build(expr)
            if items := re.fullmatch(r"\[\]assistantwire\.UIPlacement(?:Bucket|Entry)\s*\{(.*)\}", expr, re.S):
                return [value for item in parts(items[1]) for value in expand(item)]
            if literal := re.fullmatch(r"(?:assistantwire\.UIPlacement(?:Bucket|Entry)\s*)?\{(.*)\}", expr, re.S):
                return [catalog_literal(literal[1], ids, expand)]
            invocation = re.fullmatch(r"([\w.]+)\s*\((.*)\)", expr, re.S)
            if not invocation:
                raise PlacementError(f"{CATALOG}: unknown placement expression in {name}: {expr[:80]}")
            call, args = invocation[1], list(parts(invocation[2]))
            if call in ("recommendation", "append", "slices.Concat"):
                return [value for arg in args for value in expand(arg)]
            if not args:
                return build(call)
            if call == "hostedPlacement":
                hosts = args[2:]
            elif call in helpers:
                hosts = list(parts(body(r"return\s+hostedPlacement\s*\(", helpers[call])))[2:]
            else:
                raise PlacementError(f"{CATALOG}: unknown entry builder {call}")
            return [(resolve(args[0], ids), [resolve(host, ids) for host in hosts])]

        for statement in statements:
            if re.match(r"const\b", statement):
                continue
            if returned := re.match(r"return\s+", statement):
                return expand(statement[returned.end():])
            if empty := re.fullmatch(r"var\s+(\w+)\s+\[\]assistantwire\.UIPlacement(?:Bucket|Entry)", statement):
                values[empty[1]] = []
                continue
            assignment = re.fullmatch(r"(?:var\s+)?(\w+)\s*:?=\s*(.*)", statement, re.S)
            if not assignment:
                raise PlacementError(f"{CATALOG}: unsupported declaration in {name}: {statement[:80]}")
            key, expr = assignment.groups()
            if re.match(r"func\s*\(", expr):
                helpers[key] = body(r"\{", expr)
            else:
                values[key] = expand(expr)
        raise PlacementError(f"{CATALOG}: missing return in {name}")

    return build("publicRecommendation")


def server_scopes(sources):
    """Mirror Scope.layers and combine: visibility-only entries leave the inherited binding intact."""
    layers = defaultdict(dict)
    inherited = set()
    for scope, region, entries in public_catalog(sources):
        for entry, hosts in entries:
            if region.startswith("core/") and entry.startswith("core/"):
                if hosts is None:
                    inherited.add((scope, region, entry))
                else:
                    layers[scope][region, entry] = hosts
    for scope, region, entry in sorted(inherited):
        if not any((region, entry) in layers[layer] for layer in ("global", scope.split(":")[-1])):
            raise PlacementError(f"{CATALOG}: {scope} {region}: {entry} has no binding to inherit")
    for host in HOSTS:
        for size in (("regular",) if host == "macos" else ("compact", "regular")):
            scope = f"{host}:{size}"
            effective = {**layers["global"], **layers[size], **layers[scope]}
            yield scope, {pair for pair, hosts in effective.items() if host in hosts}


def web_runtime(sources):
    """Typed bindings also identify live regions in otherwise pending Web inventory areas."""
    for path, text in sources.items():
        if not web_binding(path):
            continue
        constants = dict(re.findall(r"\bconst\s+(\w+)\s*=\s*" + STRING, text))
        for _, binding in blocks(r"\bconst\s+\w+PlacementBinding\s*=\s*\{", text):
            region = resolve(required(r"\bregion:\s*(" + VALUE + ")", binding), constants)
            named = re.search(r"\bentries:\s*(\w+)", binding)
            entries = (body(r"\bconst\s+" + named[1] + r"\b[^=]*=\s*\{", text) if named
                       else body(r"\bentries:\s*\{", binding))
            for field in parts(entries):
                key = required(r"^\[?(" + VALUE + r")\]?\s*:", field)
                yield region, resolve(key, constants)


def web_registry(text, live):
    registry = body(r"\bWEB_UI_PLACEMENT_REGISTRY\s*=\s*\{", text)
    for _, area in blocks(STRING + r"\s*:\s*\[", registry):
        for declaration in parts(area):
            if "migratedHosts" not in declaration and not declaration.startswith("items"):
                continue
            call = re.search(r"\b(items|surface)\s*\(", declaration)
            if not call:
                raise PlacementError(f"{WEB}: unrecognized live region {declaration[:80]}")
            args = parts(body(r"\(", declaration))
            region = required(STRING, next(args))
            if region not in live and "migratedHosts" not in declaration:
                continue
            if call[1] == "surface":
                args = parts(body(r"\bentries:\s*\[", declaration))
            for entry in args:
                yield region, required(r"^(?:managed\(\s*)?" + STRING, entry)


def swift_cases(text):
    return dict(re.findall(r"\bcase\s+(\w+)\s*=\s*" + STRING, text))


def hosted_cases(cases, predicate):
    predicate = predicate.strip()
    if predicate in ("true", "false"):
        return set(cases) if predicate == "true" else set()
    if re.fullmatch(r"self\s*!=\s*\.\w+", predicate):
        return set(cases) - {predicate.split(".")[-1]}
    return {required(r"^self\s*==\s*\.(\w+)$", term.strip()) for term in predicate.split("||")}


def apple_registry(sources, host):
    reader = body(r"UIPlacementReader\s*\(", sources[APPLE_READERS[host]])
    mac = host == "macos"
    for path in (APPLE_HEADER, APPLE_ACTIONS, APPLE_PROCESS):
        for match, enum in blocks(r"\benum\s+(\w+)[^{]*\{", sources[path]):
            if not re.search(r"\b" + match[1] + r"\.(?:region\b|registration\()", reader):
                continue
            region = required(r"UIPlacementRegionID\(\s*" + STRING, enum)
            cases = swift_cases(enum)
            if path == APPLE_HEADER:
                predicates = dict(re.findall(r"case\s+\.(\w+):\s*([^}\n]+)", body(r"func isHosted\b[^{]*\{", enum)))
                devices = ("mac",) if mac else ("iPhone", "iPad")
                entries = [cases[name] for device in devices for name in hosted_cases(cases, predicates[device])]
            elif path == APPLE_PROCESS and mac:
                selected = body(r"scope\s*==\s*\.mac\s*\?\s*\[", enum)
                entries = [cases[name] for name in re.findall(r"\.(\w+)", selected)]
            elif re.search(r"entries:\s*\[", enum):
                ids = dict(re.findall(r"let\s+(\w+)\s*=\s*UIPlacementID\(\s*" + STRING, enum))
                entries = [ids[name] for name in parts(body(r"entries:\s*\[", enum))]
            else:
                entries = cases.values()
            for entry in entries:
                yield region, entry
    if "SecondaryPlacementRegion.registrations(" not in reader:
        return
    enums = {match[1]: enum for match, enum in blocks(r"\benum\s+(\w+)[^{]*\{", sources[APPLE_SECONDARY])}
    secondary = enums["SecondaryPlacementRegion"]
    regions = swift_cases(secondary)
    for key, name in re.findall(r"case\s+\.(\w+):\s*(\w+)\.allCases", secondary):
        enum = enums[name]
        cases = swift_cases(enum)
        names = cases.keys()
        if mac:
            predicate = re.search(r"var isHostedOnMac:\s*Bool\s*\{([^}]+)\}", enum)
            names = hosted_cases(cases, predicate[1]) if predicate else []
        for action in names:
            yield regions[key], cases[action]


def android_registry(sources):
    for path in (ANDROID_HEADER, ANDROID_ACTIONS):
        for _, enum in blocks(r"enum class \w+[^{]*\{", sources[path]):
            declarations = enum.split(";", 1)[0]
            region = required(r"UIPlacementRegionID\(\s*" + STRING, sources[path] if path == ANDROID_HEADER else enum)
            template = re.search(r'UIPlacementID\("([^"]+)\$placementName"', enum)
            for item in parts(declarations):
                yield region, (template[1] if template else "") + required(STRING, item)
    text = sources[ANDROID_SECONDARY]
    surfaces = body(r"enum class SecondaryPlacementRegion\b[^{]*\{", text)
    regions = dict(re.findall(r"(\w+)\(\s*" + STRING, surfaces.split(";", 1)[0]))
    actions = body(r"enum class SecondaryAction\b[^{]*\{", text)
    region_template = required(r"UIPlacementRegionID\(\s*" + STRING, surfaces)
    entry_template = required(r"UIPlacementID\(\s*" + STRING, actions)
    for key, entry in re.findall(r"SecondaryPlacementRegion\.(\w+)\s*,\s*" + STRING, actions):
        namespace = regions[key].split(".", 1)[0]
        region = region_template.replace("$surface", regions[key])
        yield region, entry_template.replace("${surface.namespace}", namespace).replace("$name", entry)


def harmony_registry(sources):
    text = sources[HARMONY_CHAT]
    constants = dict(re.findall(r"\bconst\s+(\w+)(?:\s*:\s*\w+)?\s*=\s*" + STRING, text))
    messages, composer = re.findall(STRING, required(r"id:\s*section\s*===\s*['\"]messages['\"]\s*\?([^,]+)", text))
    sections = {"HEADER_ACTIONS": constants["headerID"], "messageActions": messages, "composerActions": composer}
    for name, region in sections.items():
        actions = body(r"const\s+" + name + r"\b[^=]*=\s*\[", text)
        for value in re.findall(r"\bid:\s*(" + VALUE + ")", actions):
            yield region, resolve(value, constants)
    secondary = body(r"const regions\b[^=]*=\s*\[", sources[HARMONY_SECONDARY])
    for _, declaration in blocks(r"\bregion\(", secondary):
        _, _, region, _, options = parts(declaration)
        for entry in re.findall(r"\boption\(\s*" + STRING, options):
            yield required(STRING, region), entry


def core_pairs(pairs):
    return {(region, entry) for region, entry in pairs if region.startswith("core/") and entry.startswith("core/")}


def failures(sources):
    expected = defaultdict(set)
    for scope, entries in server_scopes(sources):
        expected[scope.split(":")[0]].update(entries)
    runtime = core_pairs(web_runtime(sources))
    registered = {"web": core_pairs(web_registry(sources[WEB], {region for region, _ in runtime})),
                  "android": core_pairs(android_registry(sources)), "harmony": core_pairs(harmony_registry(sources)),
                  **{host: core_pairs(apple_registry(sources, host)) for host in APPLE_READERS}}
    problems = []
    for host in HOSTS:
        for region, entry in sorted(expected[host] - registered[host]):
            problems.append(f"{host}: missing registration for {region}: {entry}")
        for region, entry in sorted(registered[host] - expected[host]):
            problems.append(f"{host}: no server binding for {region}: {entry}")
    for region, entry in sorted(registered["web"] ^ runtime):
        problems.append(f"{WEB}: Web registry and runtime binding disagree for {region}: {entry}")
    return problems
