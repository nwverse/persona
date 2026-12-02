import Foundation
import MarkdownUI
import SwiftUI
import Testing
@testable import Persona

/// Column bounds of a reply's table (`TablePlan`): a table that fits keeps each column between its narrowest piece and its
/// one-line width (the Grid shares the width between them, `ReplyBlockHeightTests`); one whose narrowest columns do not
/// fit scrolls, each column fixed at its one-line width, capped.
struct TablePlanTests {
    @Test func fitsAsIs() {
        let p = TablePlan.fit(natural: [20, 80, 100], minimum: [20, 30, 30], available: 300)
        #expect(p == TablePlan(minimum: [20, 30, 30], maximum: [20, 80, 100], scrolls: false))
    }

    /// 「# / 事项 / 裁定」 with a long 「裁定」: it fits, the long column narrowing as far as its words allow.
    @Test func longColumnWraps() {
        let p = TablePlan.fit(natural: [16, 120, 900], minimum: [16, 30, 30], available: 300)
        #expect(p == TablePlan(minimum: [16, 30, 30], maximum: [16, 120, 900], scrolls: false))
    }

    /// A column's narrowest is never more than its one-line width (a short header measured whole).
    @Test func minimumIsAtMostNatural() {
        let p = TablePlan.fit(natural: [16, 40], minimum: [20, 90], available: 300)
        #expect(p.minimum == [16, 40] && !p.scrolls)
    }

    /// Too many columns for the screen: it scrolls, each column fixed and capped so long text still wraps.
    @Test func scrollsWhenNothingFits() {
        let p = TablePlan.fit(natural: Array(repeating: 60, count: 6) + [500], minimum: Array(repeating: 50, count: 7), available: 300)
        #expect(p.scrolls && p.minimum == p.maximum && p.maximum.last == TablePlan.scrollCap && p.maximum.first == 60)
    }

    /// Before the width is known the table fits: it is drawn as the Grid shares whatever width it is offered.
    @Test func fitsBeforeTheWidthIsKnown() {
        let p = TablePlan.fit(natural: Array(repeating: 60, count: 6) + [500], minimum: Array(repeating: 50, count: 7), available: nil)
        #expect(!p.scrolls && p.maximum.last == 500)
    }

    /// The cells' padding and rules beside the words: what the columns' text width is taken from.
    @Test func chromeOfFourColumns() {
        #expect(TablePlan.chrome(columns: 4) == 4 * (TablePlan.cellPadding + TablePlan.border) + 3 * TablePlan.border)
    }

    /// MarkdownUI draws `<br>` in a cell as a line break: the cell is as wide as its widest line, and the break is no word.
    @Test func aBrokenCellIsAsWideAsItsWidestLine() {
        let broken = MarkdownTableText.measure("| t |\n| --- |\n| 约 0.5–1.5 小时<br>（后半部分较慢） |", fontSize: 15)
        let first = MarkdownTableText.measure("| t |\n| --- |\n| 约 0.5–1.5 小时 |", fontSize: 15)
        let second = MarkdownTableText.measure("| t |\n| --- |\n| （后半部分较慢） |", fontSize: 15)
        let whole = MarkdownTableText.measure("| t |\n| --- |\n| 约 0.5–1.5 小时（后半部分较慢） |", fontSize: 15)
        #expect(broken.natural[0] == max(first.natural[0], second.natural[0]))
        #expect(broken.natural[0] < whole.natural[0])
        #expect(MarkdownTableText.rows("| a<br/>b | c<BR> |")[0] == ["a\nb", "c\n"])
    }

    @Test func rowsOfMarkdown() {
        let rows = MarkdownTableText.rows("| # | 事项 | 裁定 |\n| --- | :-: | ---: |\n| 1 | **小组件** | 见 [文档](https://x) 和 `a\\|b` |")
        #expect(rows == [["#", "事项", "裁定"], ["1", "小组件", "见 文档 和 a|b"]])
    }

    /// Each column's alignment from the delimiter row, as GFM reads it (#3863): `--:` trailing, `:-:` centered, `:--`
    /// and `---` leading.
    @Test func alignmentsOfTheDelimiterRow() {
        #expect(MarkdownTableText.alignments("| # | 事项 | 金额 | 备注 |\n| --- | :-: | ---: | :-- |\n| 1 | 甲 | 12.50 | 乙 |")
            == [.leading, .center, .trailing, .leading])
        // Without the outer pipes, with longer runs and spaces.
        #expect(MarkdownTableText.alignments("a | b | c\n:----: |----:| ---\n1 | 2 | 3") == [.center, .trailing, .leading])
        // As MarkdownUI writes a table back out, which is what `FittedTable` measures.
        let rendered = MarkdownContent("| a | b | c | d |\n|:-|:-:|-:|-|\n| 1 | 2 | 3 | 4 |").renderMarkdown()
        #expect(MarkdownTableText.alignments(rendered) == [.leading, .center, .trailing, .leading])
        #expect(MarkdownTableText.measure(rendered, fontSize: 15).alignments == [.leading, .center, .trailing, .leading])
        // No delimiter row: none, and every cell is leading.
        #expect(MarkdownTableText.alignments("| a | b |\n| 1 | 2 |").isEmpty)
    }

    /// Digits are measured as the cells draw them, tabular, so a right-aligned column of numbers lines up and a number
    /// never wraps for a digit wider than measured: six 1s are as wide as six 8s.
    @Test func digitsAreMeasuredTabular() {
        let ones = MarkdownTableText.measure("| n |\n| --: |\n| 111111 |", fontSize: 15).natural
        let eights = MarkdownTableText.measure("| n |\n| --: |\n| 888888 |", fontSize: 15).natural
        #expect(ones == eights)
    }
}
