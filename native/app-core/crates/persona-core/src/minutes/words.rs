//! Fixed document vocabulary, not UI copy. Replays must use the language stored with the
//! document, never the host's locale. Punctuation and spaces are part of the byte contract.

pub(super) struct Words {
    pub when: &'static str,
    pub location: &'static str,
    pub attendees: &'static str,
    pub separator: &'static str,
    pub points: &'static str,
    pub decisions: &'static str,
    pub actions: &'static str,
    pub open: &'static str,
    pub owner_suffix: &'static str,
    pub left: &'static str,
    pub right: &'static str,
    pub photo: &'static str,
    pub conclusions: &'static str,
    pub decided: &'static str,
    pub debates: &'static str,
    pub unresolved: &'static str,
    pub settled: &'static str,
    pub outcome: &'static str,
    pub partial: &'static str,
    pub ai_note: &'static str,
}

const EN: Words = Words {
    when: "When: ",
    location: "Location: ",
    attendees: "Attendees: ",
    separator: ", ",
    points: "Key points",
    decisions: "Decisions",
    actions: "Action items",
    open: "Open questions",
    owner_suffix: ": ",
    left: " (",
    right: ")",
    photo: "photo ",
    conclusions: "Core conclusions",
    decided: "Decided: ",
    debates: "Disagreements",
    unresolved: "still disagreed",
    settled: "settled",
    outcome: "Outcome: ",
    partial: "The transcript was too long: its end is not in these minutes.",
    ai_note: "AI-generated from the recording. Check anything important.",
};

// i18n-ignore: the exact zh-Hans document labels in the shared Markdown contract.
const ZH_HANS: Words = Words {
    when: "时间：",
    location: "地点：",
    attendees: "参会：",
    separator: "、",
    points: "讨论要点",
    decisions: "结论与决定",
    actions: "待办",
    open: "未决问题",
    owner_suffix: "：",
    left: "（",
    right: "）",
    photo: "照片 ",
    conclusions: "核心结论",
    decided: "已决定：",
    debates: "分歧",
    unresolved: "仍有分歧",
    settled: "已谈拢",
    outcome: "结果：",
    partial: "转写太长，结尾部分没有整理进纪要。",
    ai_note: "由 AI 根据录音生成，重要内容请核对。",
};

// i18n-ignore: the exact ja document labels in the shared Markdown contract.
const JA: Words = Words {
    when: "日時：",
    location: "場所：",
    attendees: "参加者：",
    separator: "、",
    points: "要点",
    decisions: "決定事項",
    actions: "アクション項目",
    open: "未解決の質問",
    owner_suffix: "：",
    left: "（",
    right: "）",
    photo: "写真 ",
    conclusions: "主な結論",
    decided: "決定：",
    debates: "意見の相違",
    unresolved: "未合意",
    settled: "合意済み",
    outcome: "結果：",
    partial: "文字起こしが長すぎたため、最後の部分は議事録に入っていません。",
    ai_note: "録音から AI が作成しました。重要な内容は確認してください。",
};

pub(super) fn for_language(language: &str) -> &'static Words {
    match language.get(..2) {
        Some(code) if code.eq_ignore_ascii_case("en") => &EN,
        Some(code) if code.eq_ignore_ascii_case("ja") => &JA,
        _ => &ZH_HANS,
    }
}
