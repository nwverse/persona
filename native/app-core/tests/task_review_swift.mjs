// Compile QuestionForm's actual methods and footer closures. The older Go fixture
// loader predates the split into QuestionFormViews.swift; reuse its click driver,
// not its source locations. Stand-ins record delivery and never run SwiftUI.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

function block(source, marker) {
  const start = source.indexOf(marker);
  assert.notEqual(start, -1, marker);
  let depth = 0;
  for (let i = source.indexOf('{', start); i >= 0 && i < source.length; ++i) {
    if (source[i] === '{') ++depth;
    if (source[i] === '}' && --depth === 0) return source.slice(start, i + 1);
  }
  throw new Error(`incomplete source: ${marker}`);
}

export function swiftReviews(root, dir, inputs) {
  const read = path => readFileSync(join(root, path), 'utf8');
  const view = name => read(`apple/Persona/Views/Interactions/${name}.swift`);
  const form = block(view('QuestionFormViews'), 'extension QuestionForm {');
  const steps = view('QuestionSteps');
  assert.equal(block(view('ScreenStepsLogic'), 'static var enabled: Bool').replace(/\s+/g, ' '),
    'static var enabled: Bool { #if os(iOS) true #else false #endif }');
  assert.match(block(view('ScreenReview'), 'struct ScreenReviewFooter:'), /\.disabled\(sending != nil\)/);
  const footer = form.match(/ScreenReviewFooter\([\s\S]*?submit: \{ send\(\) \}, answer: nil,/)[0];
  const go = read('server/internal/proto/resolution_fixtures_test.go');
  const driver = go.match(/const swiftQuestionRun = `[\s\S]*?\n( page = op\[[\s\S]*?)\n let opened =/)[1];
  const fields = go.match(/const swiftQuestionFields = `([\s\S]*?)`/)[1];
  const swift = `import Foundation
${block(go, '@propertyWrapper struct State<Value>').slice(0, -1)} var projectedValue: Self { self } }
enum Theme { enum Motion { static let standard = 0, state = 1 } }
enum Haptics { static func tap() {} }
func withAnimation(_ animation: Int, _ body: () -> Void) { body() }
struct QuestionOption: Decodable { let label: String }
struct Question: Decodable { let question: String; let options: [QuestionOption]; let multiSelect: Bool }
struct Interaction: Decodable {
    let questions: [Question]?
    func isLocalChoice(_ option: QuestionOption, in q: Question) -> Bool { fatalError() }
    func isLocalResolution(_ resolution: Resolution) -> Bool { fatalError() }
}
struct Resolution { let answers: [String: String] }
final class Spy { var result: Resolution? }
struct InteractionAnswerState {
    static func resolve(_ state: State<InteractionAnswerState>, interaction: Interaction,
                        resolution: Resolution, in model: Spy, cardLocked: Bool, then: () -> Void) {
        precondition(!cardLocked && model.result == nil)
        model.result = resolution
        then()
    }
}
enum ScreenStepsLogic { static var enabled = true }
enum QuestionSteps {
${['static func enabled(', 'static var pause:', '@MainActor static func step(replacing', 'static func next(after'].map(m => block(steps, m)).join('\n')}
}
@MainActor struct QuestionProbe {
${fields}
    let localOnly = false, cardLocked = false
    @State var answerState = InteractionAnswerState()
    var isSending: Bool { sending }
    ${['var questions:', 'var stepped:', 'func pick(', 'var isLast:', 'func advance(', 'func answer(',
      'var allAnswered:', 'var canAdvance:', 'func allowed(', 'func dropRefused(', 'func submit(', 'func send(']
      .map(m => block(form, m)).join('\n')}
    func reviewBack() ${block(footer, 'back: {').slice('back: '.length)}
    func reviewSubmit() ${block(footer, 'submit: {').slice('submit: '.length)}
    func run(_ op: [String: Any]) async -> [String: Any] {
${driver}
        await pendingStep?.value
        var out: [String: Any] = ["allowed":allowed, "reviewing":reviewing, "resolution":NSNull(),
            "page":page, "picks":picks.mapValues { $0.sorted() }, "other":other]
        if let result = model.result { out["resolution"] = ["answers":result.answers] }
        return out
    }
}
@main struct Main {
    @MainActor static func main() async throws {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        let raw = try Data(contentsOf: URL(fileURLWithPath: CommandLine.arguments[1]))
        let inputs = try JSONSerialization.jsonObject(with: raw) as! [[String:Any]]
        var out = [[String:Any]]()
        for input in inputs {
            ScreenStepsLogic.enabled = input["steps_enabled"] as? Bool ?? true
            let card = try decoder.decode(Interaction.self, from: JSONSerialization.data(withJSONObject: input["interaction"]!))
            out.append(await QuestionProbe(card).run(input["operation"] as! [String:Any]))
        }
        FileHandle.standardOutput.write(try JSONSerialization.data(withJSONObject: out))
    }
}`;
  const source = join(dir, 'QuestionProbe.swift');
  const program = join(dir, 'probe');
  const cases = join(dir, 'review.json');
  writeFileSync(source, swift);
  writeFileSync(cases, JSON.stringify(inputs));
  execFileSync(process.env.SWIFTC_BIN || 'swiftc', ['-parse-as-library', source, '-o', program], { timeout: 120000 });
  return JSON.parse(execFileSync(program, [cases], { timeout: 120000, maxBuffer: 64 * 1024 * 1024 }));
}
