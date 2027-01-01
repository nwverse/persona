//! Visible words for `textfmt.SearchMarkdown`. HTML blocks, unlike Markdown inline tags, separate
//! adjacent text nodes. A script/style outside code stays hidden across Markdown node boundaries.

mod html;

use crate::search_card::Card;

use comrak::nodes::NodeValue;
use comrak::{Arena, Options, parse_document};

pub(super) fn words(source: &str) -> String {
    if source.is_empty() {
        return String::new();
    }
    let mut options = Options::default();
    options.extension.table = true;
    options.extension.tasklist = true;
    options.extension.cjk_friendly_emphasis = true;
    let mut text = Visible::default();
    text.markdown(source, &options, true);
    text.plain.to_lowercase()
}

// A clipped answer can leave a script open. The caller starts fresh for each independent field.
#[derive(Default)]
struct Visible {
    plain: String,
    hidden: Option<&'static str>,
}

impl Visible {
    fn markdown(&mut self, source: &str, options: &Options<'_>, expand_cards: bool) {
        let arena = Arena::new();
        for node in parse_document(&arena, source, options).descendants() {
            let value = &node.data().value;
            if value.block() {
                self.plain.push('\n');
            }
            match value {
                NodeValue::HtmlBlock(block) => self.html(&block.literal, true),
                NodeValue::HtmlInline(raw) => self.html(raw, false),
                _ if self.hidden.is_some() => (),
                NodeValue::Text(t) => self.prose(t),
                NodeValue::Code(code) => self.plain.push_str(&code.literal),
                NodeValue::SoftBreak | NodeValue::LineBreak => self.plain.push(' '),
                NodeValue::CodeBlock(block) => {
                    if expand_cards && let Some(card) = Card::from_info(&block.info) {
                        // A card's visible fallback is itself Markdown. Do not evaluate nested cards.
                        let label = card.label(&block.literal);
                        self.markdown(label.as_deref().unwrap_or(Card::UNREADABLE), options, false);
                    } else {
                        self.plain.push_str(&block.literal);
                    }
                }
                _ => (),
            }
        }
    }

    fn prose(&mut self, text: &str) {
        // A clipped preview can lose its closing emphasis marks or code delimiter.
        let mut chars = text.chars().peekable();
        while let Some(c) = chars.next() {
            if c == '`' || (matches!(c, '*' | '_' | '~') && chars.peek() == Some(&c)) {
                while chars.next_if_eq(&c).is_some() {}
            } else {
                self.plain.push(c);
            }
        }
    }
}
