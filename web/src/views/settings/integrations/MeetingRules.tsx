// Auto-join rules under the Feishu bot's Join online meetings (docs/web/web.md "Auto-join rules"): which meetings
// Persona joins without the owner picking each one. Every rule is off until the owner turns it on; with Join online
// meetings off the rows stay, inactive, saying why. A change shows at once and is sent whole (PUT
// /api/v1/meetings/rules); a refusal puts back what the hub keeps. The meetings the rules booked are listed with Skip.
import { useCallback, useEffect, useRef, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { clock } from "../../../lib/format";
import type { MeetingBooking, MeetingRuleKind, MeetingRuleSet } from "../../../lib/meetings-wire";
import { Button, cx, toast } from "../../../ui/atoms";
import { Row, settingsInputClass, Switch } from "../SettingsParts";
import {
  anyRuleOn, keywordsProblem, keywordsText, parseKeywords, readMatches, readRules, ruleOf, saveRules, SHOWN_MATCHES, skipMatch,
  withRule, type RulesRead,
} from "./meeting-rules";

/** How long after a change the matches are read again: the hub may read the calendar first. */
const REREAD_MS = 4_000;

const RULE_TITLE: Record<MeetingRuleKind, string> = {
  organizer: "settings-feishubot.rules_organizer",
  title: "settings-feishubot.rules_title",
  accepted: "settings-feishubot.rules_accepted",
};

const RULE_HINT: Record<MeetingRuleKind, string> = {
  organizer: "settings-feishubot.rules_organizer_hint",
  title: "settings-feishubot.rules_title_hint",
  accepted: "settings-feishubot.rules_accepted_hint",
};

const MATCH_WHY: Record<MeetingRuleKind, string> = {
  organizer: "settings-feishubot.rules_match_organizer",
  title: "settings-feishubot.rules_match_title",
  accepted: "settings-feishubot.rules_match_accepted",
};

export function MeetingRules({ joinOn, busy }: { joinOn: boolean; busy?: boolean }) {
  if (!joinOn) {
    return (
      <Row indented muted wrapHint wrapLabel label={t("settings-feishubot.rules_heading")} hint={t("settings-feishubot.rules_needs_join")} />
    );
  }
  return <RulesEditor busy={busy} />;
}

function RulesEditor({ busy }: { busy?: boolean }) {
  const [read, setRead] = useState<RulesRead | { state: "loading" }>({ state: "loading" });
  const [saving, setSaving] = useState(false);
  const alive = useRef(true);
  const timer = useRef<number | undefined>(undefined);

  const load = useCallback(async (quiet: boolean) => {
    if (!quiet) setRead({ state: "loading" });
    const r = await readRules();
    if (!alive.current) return;
    setRead((cur) => (quiet && r.state !== "ready" ? cur : r));
  }, []);
  const rereadMatches = useCallback(async () => {
    try {
      const matches = await readMatches();
      if (alive.current) setRead((cur) => (cur.state === "ready" ? { ...cur, matches } : cur));
    } catch {
      // the list keeps what it shows; the next visit reads it again
    }
  }, []);

  useEffect(() => {
    alive.current = true;
    void load(false);
    const shown = () => document.visibilityState === "visible" && void load(true);
    document.addEventListener("visibilitychange", shown);
    return () => {
      alive.current = false;
      window.clearTimeout(timer.current);
      document.removeEventListener("visibilitychange", shown);
    };
  }, [load]);

  if (read.state === "hidden") return null;
  if (read.state === "loading") {
    return <Row indented muted label={t("settings-feishubot.rules_heading")} hint={t("settings-feishubot.rules_loading")} />;
  }
  if (read.state === "failed") {
    return (
      <Row indented wrapHint label={t("settings-feishubot.rules_heading")} hint={t("settings-feishubot.rules_failed")}>
        <Button icon="retry" onClick={() => void load(false)}>{t("settings-feishubot.rules_retry")}</Button>
      </Row>
    );
  }

  const set = read.set;
  const save = async (next: MeetingRuleSet) => {
    const before = read;
    setRead({ ...read, set: next }); // shown at once; put back if the hub refuses
    setSaving(true);
    try {
      const kept = await saveRules(next);
      if (!alive.current) return;
      setRead((cur) => (cur.state === "ready" ? { ...cur, set: kept } : cur));
      void rereadMatches();
      window.clearTimeout(timer.current);
      timer.current = window.setTimeout(() => void rereadMatches(), REREAD_MS);
      return true;
    } catch (e) {
      if (alive.current) setRead(before);
      toast(t("settings-feishubot.rules_save_failed", { error: errorText(e) }), "error");
      return false;
    } finally {
      if (alive.current) setSaving(false);
    }
  };
  const skip = async (b: MeetingBooking) => {
    setRead((cur) => (cur.state === "ready" ? { ...cur, matches: cur.matches.filter((m) => m.id !== b.id) } : cur));
    try {
      await skipMatch(b.id);
    } catch (e) {
      toast(t("settings-feishubot.rules_skip_failed", { error: errorText(e) }), "error");
      void rereadMatches();
    }
  };
  const off = busy || saving;

  return (
    <>
      <Row indented wrapHint wrapLabel label={t("settings-feishubot.rules_heading")} hint={t("settings-feishubot.rules_intro")} />
      <RuleRow kind="organizer" set={set} disabled={off} save={save} />
      <TitleRule set={set} disabled={off} save={save} />
      <RuleRow kind="accepted" set={set} disabled={off} save={save} />
      <div data-rules-exclusions="" className="divide-y divide-line pl-7">
        <Row muted label={t("settings-feishubot.rules_never")} hint={t("settings-feishubot.rules_declined")} wrapHint wrapLabel />
        <KeywordsRow
          label={t("settings-feishubot.rules_exclude")}
          hint={t("settings-feishubot.rules_exclude_hint")}
          words={set.exclude_keywords ?? []}
          disabled={off}
          save={(words) => save({ ...set, exclude_keywords: words })}
        />
        <Row wrapHint label={t("settings-feishubot.rules_skip_private")} hint={t("settings-feishubot.rules_skip_private_hint")}>
          <Switch on={!set.include_private} disabled={off} label={t("settings-feishubot.rules_skip_private")}
            onChange={(skipIt) => void save({ ...set, include_private: !skipIt })} />
        </Row>
        <Row wrapHint label={t("settings-feishubot.rules_skip_unanswered")} hint={t("settings-feishubot.rules_skip_unanswered_hint")}>
          <Switch on={!set.include_unanswered} disabled={off} label={t("settings-feishubot.rules_skip_unanswered")}
            onChange={(skipIt) => void save({ ...set, include_unanswered: !skipIt })} />
        </Row>
      </div>
      {anyRuleOn(set) && <Matches matches={read.matches} calendar={read.calendar} skip={skip} />}
    </>
  );
}

function RuleRow({ kind, set, disabled, save }: {
  kind: "organizer" | "accepted";
  set: MeetingRuleSet;
  disabled: boolean;
  save: (next: MeetingRuleSet) => Promise<boolean | undefined>;
}) {
  const title = t(RULE_TITLE[kind]);
  return (
    <Row indented wrapHint label={title} hint={t(RULE_HINT[kind])}>
      <Switch on={ruleOf(set, kind).on ?? false} disabled={disabled} label={title} onChange={(on) => void save(withRule(set, kind, { on }))} />
    </Row>
  );
}

/** The title rule: on only with a keyword, so turning it on without one opens the field first and sends nothing. */
function TitleRule({ set, disabled, save }: { set: MeetingRuleSet; disabled: boolean; save: (next: MeetingRuleSet) => Promise<boolean | undefined> }) {
  const rule = ruleOf(set, "title");
  const words = rule.keywords ?? [];
  const [wanted, setWanted] = useState(false); // turned on, waiting for its first keyword
  const on = (rule.on ?? false) || wanted;
  const title = t(RULE_TITLE.title);
  return (
    <>
      <Row indented wrapHint label={title} hint={t(RULE_HINT.title)}>
        <Switch on={on} disabled={disabled} label={title} onChange={(next) => {
          if (next && words.length === 0) return setWanted(true);
          setWanted(false);
          void save(withRule(set, "title", { on: next }));
        }} />
      </Row>
      {on && (
        <div className="pl-7">
          <KeywordsRow
            label={t("settings-feishubot.rules_keywords")}
            hint={t(wanted ? "settings-feishubot.rules_keywords_needed" : "settings-feishubot.rules_keywords_hint")}
            words={words}
            disabled={disabled}
            autoFocus={wanted}
            save={async (next) => {
              if (next.length === 0) {
                setWanted(false);
                return save(withRule(set, "title", { on: false, keywords: [] }));
              }
              const ok = await save(withRule(set, "title", { on: true, keywords: next }));
              if (ok) setWanted(false);
              return ok;
            }}
          />
        </div>
      )}
    </>
  );
}

/** A keyword list typed in one field, sent with Save (or Enter) once it differs from what is kept. */
function KeywordsRow({ label, hint, words, disabled, save, autoFocus }: {
  label: string;
  hint: string;
  words: readonly string[];
  disabled: boolean;
  save: (words: string[]) => Promise<boolean | undefined>;
  autoFocus?: boolean;
}) {
  const kept = keywordsText(words);
  const [text, setText] = useState(kept);
  const [editing, setEditing] = useState(false);
  useEffect(() => {
    if (!editing) setText(kept);
  }, [kept, editing]);
  const parsed = parseKeywords(text);
  const problem = keywordsProblem(parsed);
  const changed = keywordsText(parsed) !== kept;
  const send = async () => {
    if (!changed || problem || disabled) return;
    if (await save(parsed)) setEditing(false);
  };
  return (
    <Row wrapHint stackOnNarrow label={label}
      hint={problem ? <span className="text-red">{t(`settings-feishubot.rules_keywords_${problem}`)}</span> : hint}>
      <input
        aria-label={label}
        className={cx(settingsInputClass, "sm:w-64")}
        value={text}
        disabled={disabled}
        autoFocus={autoFocus}
        placeholder={t("settings-feishubot.rules_keywords_placeholder")}
        onChange={(e) => {
          setEditing(true);
          setText(e.target.value);
        }}
        onKeyDown={(e) => {
          if (e.key === "Enter") {
            e.preventDefault();
            void send();
          }
        }}
      />
      <Button tone="primary" disabled={!changed || Boolean(problem) || disabled} onClick={() => void send()}>
        {t("settings-feishubot.rules_save")}
      </Button>
    </Row>
  );
}

/** The meetings the rules booked, next first, each with Skip. */
function Matches({ matches, calendar, skip }: {
  matches: MeetingBooking[];
  calendar: "ready" | "needs_grant" | "unknown";
  skip: (b: MeetingBooking) => Promise<void>;
}) {
  const [all, setAll] = useState(false);
  const shown = all ? matches : matches.slice(0, SHOWN_MATCHES);
  const more = matches.length - shown.length;
  return (
    <div data-rules-matches="" className="divide-y divide-line pl-7">
      <Row muted label={t("settings-feishubot.rules_coming_up")} wrapHint
        hint={calendar === "needs_grant" ? <span className="text-orange">{t("settings-feishubot.rules_calendar_needed")}</span>
          : matches.length === 0 ? t("settings-feishubot.rules_no_matches") : t("settings-feishubot.rules_coming_up_hint")} />
      {shown.map((b) => {
        const name = b.title?.trim() || b.meeting_display || t("settings-feishubot.rules_unnamed");
        const why = b.rule ? t(MATCH_WHY[b.rule]) : "";
        const when = clock(b.next?.start);
        return (
          <Row key={b.id} label={name} hint={why ? t("settings-feishubot.rules_match_line", { when, why }) : when} wrapHint>
            <Button onClick={() => void skip(b)} title={t("settings-feishubot.rules_skip_hint")}>
              {t("settings-feishubot.rules_skip")}
            </Button>
          </Row>
        );
      })}
      {more > 0 && (
        <Row label={t("settings-feishubot.rules_more", { count: more })} muted>
          <Button onClick={() => setAll(true)}>{t("settings-feishubot.rules_show_all")}</Button>
        </Row>
      )}
    </div>
  );
}
