import Foundation
import Testing
@testable import PersonaKit

/// Bold and italics next to CJK punctuation (#3863): CommonMark leaves a bold label with a full-width colon and no space
/// after it open, so the asterisks showed; the punctuation moves outside the pair before the reply is parsed, only where
/// CommonMark would leave it open.
struct CJKEmphasisTests {
    /// The web's fixture (`web/src/ui/remark-gfm-parse.test.tsx`, remark-cjk-friendly): bold around 「」, italics around
    /// （）, and `__…__` that CommonMark already reads.
    private static let web = "这是**「强调」**的文字，*（斜体）*也是，__下划线__（括号）"

    @Test func theWebFixtureReadsAsTheWebReadsIt() throws {
        let out = CJKEmphasis.apply(Self.web)
        #expect(out == "这是「**强调**」的文字，（*斜体*）也是，__下划线__（括号）")
        // Parsed by CommonMark, as the chat's renderer parses it: before, both stayed literal asterisks.
        #expect(try shown(Self.web).contains("**"))
        #expect(try shown(out) == "这是「强调」的文字，（斜体）也是，下划线（括号）")
        #expect(try runs(out, .stronglyEmphasized) == ["强调", "下划线"])
        #expect(try runs(out, .emphasized) == ["斜体"])
        // The web's streaming test.
        #expect(try runs(CJKEmphasis.apply("这是**「重要」**的事"), .stronglyEmphasized) == ["重要"])
    }

    @Test func aBoldLabelBeforeItsText() throws {
        #expect(CJKEmphasis.apply("**注意：**后文") == "**注意**：后文")
        #expect(CJKEmphasis.apply("**完成。**下一步") == "**完成**。下一步")
        #expect(CJKEmphasis.apply("**注意：**一，**提示：**二") == "**注意**：一，**提示**：二")
        #expect(CJKEmphasis.apply("***注意：***后") == "***注意***：后")
        #expect(CJKEmphasis.apply("- **注意：**后文") == "- **注意**：后文")
        #expect(CJKEmphasis.apply("#### **注意：**后文") == "#### **注意**：后文")
        // An ASCII colon in Chinese text: the letter after it is CJK.
        #expect(CJKEmphasis.apply("**注意:**后文") == "**注意**:后文")
        #expect(try runs(CJKEmphasis.apply("**注意：**后文"), .stronglyEmphasized) == ["注意"])
    }

    /// Brackets or quotes around the words go out together, even when only one side was open; other punctuation inside
    /// stays where it is.
    @Test func bracketsMoveOutWhole() {
        #expect(CJKEmphasis.apply("**「强调」**的") == "「**强调**」的")
        #expect(CJKEmphasis.apply("**“引号”**中文") == "“**引号**”中文")
        #expect(CJKEmphasis.apply("**（1）注意：**后") == "**（1）注意**：后")
        #expect(CJKEmphasis.apply("* 这是*（斜体）*也是") == "* 这是（*斜体*）也是") // a list's marker is no pair
        #expect(CJKEmphasis.apply("**「方案（推荐）」：**后") == "「**方案（推荐）**」：后")
    }

    /// A bracket whose partner stays inside the bold stays with it: only what is past it moves, and with nothing past it
    /// the pair is left as written rather than bolded with half a bracket.
    @Test func aBracketStaysWithItsPartner() throws {
        #expect(CJKEmphasis.apply("**方案 A（推荐）：**使用") == "**方案 A（推荐）**：使用")
        #expect(try runs(CJKEmphasis.apply("**方案 A（推荐）：**使用"), .stronglyEmphasized) == ["方案 A（推荐）"])
        #expect(CJKEmphasis.apply("**第一步（可选）：**安装依赖") == "**第一步（可选）**：安装依赖")
        #expect(CJKEmphasis.apply("**注意（重要）。**后") == "**注意（重要）**。后")
        #expect(CJKEmphasis.apply("**a（b「c」）：**后") == "**a（b「c」）**：后")
    }

    /// Where nothing can be moved across a `**` and the web still reads it (#39811): a hair space on its CJK side lets
    /// CommonMark open or close it, the brackets and marks staying inside the bold, as on the web.
    @Test func aBoldNothingCanMoveAcrossGetsAGap() throws {
        let g = String(CJKEmphasis.gap)
        #expect(CJKEmphasis.apply("**注意（重要）**后") == "**注意（重要）**" + g + "后")
        #expect(CJKEmphasis.apply("这是**（重要）说明**的") == "这是" + g + "**（重要）说明**的")
        #expect(CJKEmphasis.apply("这是**“重要”说明**的") == "这是" + g + "**“重要”说明**的")
        #expect(CJKEmphasis.apply("而**通道 #3 (代号 A1)**在") == "而**通道 #3 (代号 A1)**" + g + "在")
        #expect(try runs(CJKEmphasis.apply("而**通道 #3 (代号 A1)**在"), .stronglyEmphasized) == ["通道 #3 (代号 A1)"])
        #expect(try runs(CJKEmphasis.apply("而**第三个通道（编号 B2）**的"), .stronglyEmphasized) == ["第三个通道（编号 B2）"])
        #expect(try runs(CJKEmphasis.apply("很**%的**比例"), .stronglyEmphasized) == ["%的"])
        // Both sides in one bold, and a second pass changes nothing.
        let both = CJKEmphasis.apply("是**（甲）乙（丙）**的")
        #expect(try runs(both, .stronglyEmphasized) == ["（甲）乙（丙）"])
        #expect(CJKEmphasis.apply(both) == both)
    }

    /// The web's reading of the same sentences (remark-parse, remark-gfm, remark-math and remark-cjk-friendly, as
    /// `web/src/ui/markdown-compile.ts` reads a reply, written down from its output): what it bolds, the phone bolds; what
    /// it does not, the phone does not. Where the phone moves punctuation out instead, its bold is the web's words without
    /// that punctuation (`movedOut`).
    private static let webStrong: [(String, [String])] = [
        ("而**异常子通道 #3 (代号 SIG0804_1MS)**在 SSE 帧上同时暴露了异常", ["异常子通道 #3 (代号 SIG0804_1MS)"]),
        ("而**第三个通道（编号 PH-27）**的问题集中在三处", ["第三个通道（编号 PH-27）"]),
        ("这是**“引号里的话”**之后的内容", ["“引号里的话”"]),
        ("日本語の**「重要な点」**です", ["「重要な点」"]),
        ("版本号是**v1.2.3.**之后的那一版", ["v1.2.3."]),
        ("成功率**达到 100%**左右", ["达到 100%"]),
        ("**(全部)**完成了", ["(全部)"]),
        ("**注意：**后面的文字", ["注意："]),
        ("a**「强调」**b", ["「强调」"]),
        ("价格是 2*3*4 元", []),
        ("* 列表里的一项", []),
        ("代码 `**不是加粗**` 里的", []),
        ("单独的 **星号 没有配对", []),
        ("The **(old)**value stays", []),
        ("公式 $x**2 + y**2$ 里的", []),
        ("前后 ** 有空格 ** 的不算", []),
        ("3 * 4 * 5 = 60", []),
        ("*（附注）*后面的话", []),
        ("很**重要（一定）**的", ["重要（一定）"]),
        ("这是**（重要）说明**的", ["（重要）说明"]),
        ("这是**“重要”说明**的", ["“重要”说明"]),
        ("在**(注意)事项**里", ["(注意)事项"]),
        ("很**%的**比例", ["%的"]),
        ("The **(old)** value **stays**", ["(old)", "stays"]),
        ("中文**（注意）!**[链接](https://example.com)", ["（注意）!"]),
        ("**注意\\!**后", ["注意!"]),
    ]

    /// The sentences of `webStrong` whose edge punctuation moves outside the bold, and the phone's bold for each.
    private static let movedOut: [String: [String]] = [
        "这是**“引号里的话”**之后的内容": ["引号里的话"],
        "日本語の**「重要な点」**です": ["重要な点"],
        "版本号是**v1.2.3.**之后的那一版": ["v1.2.3"],
        "**注意：**后面的文字": ["注意"],
        "a**「强调」**b": ["强调"],
    ]

    @Test func readsBoldAsTheWebDoesOnTheSameSentences() throws {
        for (text, web) in Self.webStrong {
            // In the chat's order: CJK emphasis, then formulas made formulas (`MathMarkdown`), then the parser.
            let phone = try runs(MathMarkdown.rewrite(CJKEmphasis.apply(text)), .stronglyEmphasized)
            #expect(phone == (Self.movedOut[text] ?? web), "\(text): phone \(phone), web \(web)")
        }
        // A moved bold is the web's words without their edge punctuation.
        for (text, phone) in Self.movedOut {
            let web = try #require(Self.webStrong.first { $0.0 == text }?.1, "\(text) is not one of the web's sentences")
            #expect(phone.count == web.count && zip(phone, web).allSatisfy { $1.contains($0) && $1 != $0 }, "\(text)")
        }
    }

    /// Asterisks that are not bold stay as they are: a multiplication, a list's marker, code, an unpaired run, English,
    /// a formula, and runs with spaces around them.
    @Test func asterisksThatAreNotBoldStay() {
        for text in ["价格是 2*3*4 元", "* 列表里的一项", "代码 `**不是加粗**` 里的", "单独的 **星号 没有配对",
                     "The **(old)**value stays", "公式 $x**2 + y**2$ 里的", "前后 ** 有空格 ** 的不算", "3 * 4 * 5 = 60"] {
            #expect(CJKEmphasis.apply(text) == text, "\(text)")
        }
    }

    /// What is drawn from the parsed words (an HTML copy) loses the gaps; a reply with hair spaces of its own keeps them.
    @Test func gapsLeaveWhatIsDrawnFromTheWords() {
        let g = String(CJKEmphasis.gap)
        #expect(CJKEmphasis.withoutGaps("<strong>通道（B2）</strong>" + g + "的", source: "**通道（B2）**的") == "<strong>通道（B2）</strong>的")
        #expect(CJKEmphasis.withoutGaps("a" + g + "b", source: "a" + g + "b") == "a" + g + "b")
    }

    /// An image's `!` stays before its `[`, and an escaped character stays where it is: nothing moves across them, so
    /// where the web reads the bold the gap opens or closes it (#39811), as `aBoldNothingCanMoveAcrossGetsAGap`.
    @Test func imagesAndEscapesStay() {
        let g = String(CJKEmphasis.gap)
        #expect(CJKEmphasis.apply("**![图](https://example.com/a.png)：**后") == "**![图](https://example.com/a.png)**：后")
        #expect(CJKEmphasis.apply("中文**![图](https://example.com/a.png)：**后") == "中文" + g + "**![图](https://example.com/a.png)**：后")
        #expect(CJKEmphasis.apply("中文**（注意）!**[链接](https://example.com)") == "中文" + g + "**（注意）!**[链接](https://example.com)")
        #expect(CJKEmphasis.apply("**注意\\!**后") == "**注意\\!**" + g + "后")
    }

    /// What CommonMark already reads, and what is not about CJK, stays exactly as it is.
    @Test func whatAlreadyReadsIsUntouched() {
        for text in ["**注意**：后文", "**注意：** 后文", "前文**注意：**", "**结论**完成", "plain *a* text", "**Note:**after",
                     "2*3*（4）中", "**注意：*后*文**", "| a | b |\n| - | - |\n| **注意**：后 | 1 |", "没有星号：只是文字"] {
            #expect(CJKEmphasis.apply(text) == text, "\(text)")
        }
    }

    /// Code, formulas, escapes and URLs are not prose: nothing in them moves.
    @Test func codeFormulasAndLinksStay() {
        #expect(CJKEmphasis.apply("`**注意：**后` 和 **注意：**后") == "`**注意：**后` 和 **注意**：后")
        #expect(CJKEmphasis.apply("```\n**注意：**后\n```\n**注意：**后") == "```\n**注意：**后\n```\n**注意**：后")
        #expect(CJKEmphasis.apply("~~~md\n**注意：**后\n~~~") == "~~~md\n**注意：**后\n~~~")
        #expect(CJKEmphasis.apply("$$\na*（b）*c\n$$") == "$$\na*（b）*c\n$$")
        // A line that is one formula becomes a math fence (`MathMarkdown`).
        #expect(CJKEmphasis.apply("$$总价 = 单价*（1+税率）*数量$$") == "$$总价 = 单价*（1+税率）*数量$$")
        #expect(CJKEmphasis.apply("\\[a*（b）*c\\]") == "\\[a*（b）*c\\]")
        #expect(CJKEmphasis.apply("\\(a*（b）*c\\)中") == "\\(a*（b）*c\\)中")
        #expect(CJKEmphasis.apply("\\*\\*注意：\\*\\*后") == "\\*\\*注意：\\*\\*后")
        #expect(CJKEmphasis.apply("看 https://example.com/a**：**b 吧") == "看 https://example.com/a**：**b 吧")
        #expect(CJKEmphasis.apply("**[链接](https://example.com/a*b)：**后") == "**[链接](https://example.com/a*b)**：后")
        // Four spaces in is code after a blank line or a heading; inside a list, or under a paragraph's line, it is text.
        #expect(CJKEmphasis.apply("前文\n\n    **注意：**后") == "前文\n\n    **注意：**后")
        #expect(CJKEmphasis.apply("## 标题\n    **注意：**后") == "## 标题\n    **注意：**后")
        #expect(CJKEmphasis.apply("- 项\n\n    **注意：**后") == "- 项\n\n    **注意**：后")
        #expect(CJKEmphasis.apply("前文\n    **注意：**后") == "前文\n    **注意**：后")
        // A fence under a list item, however far in, after a list marker, or in a quote; what comes after it is text.
        let listed = "1. 安装：\n\n    ```md\n    **注意：**后文\n    ```\n\n**注意：**后"
        #expect(CJKEmphasis.apply(listed) == "1. 安装：\n\n    ```md\n    **注意：**后文\n    ```\n\n**注意**：后")
        let nested = "- 一\n  - 二\n\n    ```md\n    **注意：**后文\n    ```"
        #expect(CJKEmphasis.apply(nested) == nested)
        #expect(CJKEmphasis.apply("- ```md\n  **注意：**后\n  ```\n- **注意：**后") == "- ```md\n  **注意：**后\n  ```\n- **注意**：后")
        #expect(CJKEmphasis.apply("> ```md\n> **注意：**后\n> ```\n**注意：**后") == "> ```md\n> **注意：**后\n> ```\n**注意**：后")
        // The quote ends without closing its fence: so does the fence.
        #expect(CJKEmphasis.apply("> ```md\n> **注意：**后\n\n**注意：**后") == "> ```md\n> **注意：**后\n\n**注意**：后")
        // CRLF lines are not told apart: left as written.
        #expect(CJKEmphasis.apply("```\r\n**注意：**后\r\n```") == "```\r\n**注意：**后\r\n```")
    }

    /// A table's cells are mended one by one; a pair never reaches across a `|`.
    @Test func tableCells() {
        #expect(CJKEmphasis.apply("| **注意：**后 | x |") == "| **注意**：后 | x |")
        #expect(CJKEmphasis.apply("| a* | *（b） |") == "| a* | *（b） |")
    }

    @Test func mendingTwiceChangesNothing() {
        for text in [Self.web, "**注意：**后文", "**「强调」**的", "* 这是*（斜体）*也是", "**方案 A（推荐）：**使用"] {
            let once = CJKEmphasis.apply(text)
            #expect(CJKEmphasis.apply(once) == once)
        }
    }

    /// The text CommonMark shows (the marks it read gone, the ones it did not left in).
    private func shown(_ markdown: String) throws -> String {
        String(try AttributedString(markdown: markdown, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace)).characters)
    }

    /// The runs CommonMark set with `intent`, in order.
    private func runs(_ markdown: String, _ intent: InlinePresentationIntent) throws -> [String] {
        let parsed = try AttributedString(markdown: markdown, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace))
        return parsed.runs.compactMap { run in
            (run.inlinePresentationIntent ?? []).contains(intent) ? String(parsed[run.range].characters) : nil
        }
    }
}
