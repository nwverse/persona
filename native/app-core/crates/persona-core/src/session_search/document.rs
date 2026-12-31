//! Searchable fields of a complete runtime row, not a truncated list summary. Keep the raw model
//! and launcher in the operator index, separate from what the row says in free text.

use std::cell::LazyCell;

use serde::Deserialize;

use super::{Context, Query, Record, Time, markdown, valid_machine};
use crate::agent_view_wire::{AgentPhase, AgentReason, AgentView};
use crate::ids_wire::{MachineID, SessionID};
use crate::state::{AgentState, LegacySession, infer_view};

#[derive(Debug, Default, Deserialize)]
#[serde(default)]
pub(super) struct Session {
    pub machine_id: MachineID,
    pub session_id: SessionID,
    pub updated_at: Option<Time>,
    state_since: Option<Time>,
    state: Option<String>,
    status: Option<String>,
    view: Option<Record<AgentView>>,
    #[serde(rename = "locallySeen")]
    locally_seen: bool,
    assistant: bool,
    hidden_by_directory: bool,
    session_hidden: bool,
    hidden_in_agents: bool,
    archived: bool,
    bot: Option<Record<Bot>>,
    title: Option<String>,
    cwd: String,
    repo_root: String,
    workspace_cwd: String,
    space_name: String,
    space_kind: Option<String>,
    host: Option<String>,
    slot_id: Option<String>,
    tab_id: Option<String>,
    slot_name: Option<String>,
    branch: String,
    activity: String,
    agent: String,
    agent_label: String,
    agent_name: String,
    source_kind: String,
    launcher: String,
    model: String,
    pending_interactions: u32,
    start_error: Option<String>,
    start_error_code: Option<String>,
    turn_error: Option<String>,
    turn_error_kind: Option<String>,
    failure_reason: String,
    attention_reason: String,
    asks: String,
    goal: Option<Record<Goal>>,
    todo: Option<Record<Todo>>,
    last_text: String,
    work: Option<Record<Work>>,
}

#[derive(Debug, Deserialize)]
struct Bot {
    #[serde(default)]
    untitled: bool,
}

#[derive(Debug, Deserialize)]
struct Goal {
    #[serde(default)]
    objective: String,
}

#[derive(Debug, Deserialize)]
struct Todo {
    #[serde(default)]
    title: String,
}

#[derive(Debug, Deserialize)]
struct Work {
    phase: String,
    #[serde(default)]
    line: String,
    closeout: Option<Record<Closeout>>,
}

#[derive(Debug, Deserialize)]
struct Closeout {
    status: String,
    #[serde(default)]
    waiting: String,
    #[serde(default)]
    missing: String,
}

fn first<const N: usize>(fields: [&str; N]) -> &str {
    fields.into_iter().map(str::trim).find(|s| !s.is_empty()).unwrap_or("")
}

// Only a Windows drive or UNC path interprets a backslash as a separator. Keep a root of `/`.
fn base(path: &str) -> &str {
    let windows = matches!(path.as_bytes(), [b'a'..=b'z' | b'A'..=b'Z', b':', b'/' | b'\\', ..])
        || path.starts_with("\\\\")
        || path.starts_with("//");
    let separator = |c| c == '/' || (windows && c == '\\');
    let trimmed = path.trim_end_matches(separator);
    if trimmed.is_empty() {
        path
    } else {
        trimmed.rsplit(separator).next().unwrap_or("")
    }
}

// ECMAScript trim includes the byte-order mark, but not NEXT LINE.
fn web_trim(s: &str) -> &str {
    s.trim_matches(|c: char| c == '\u{feff}' || (c != '\u{85}' && c.is_whitespace()))
}

// Web's SHELL_PROMPT_TITLE on an already trimmed title. A space or tab after the colon
// must therefore have text after it; only '/' and '~' can stand on their own.
fn shell_prompt(title: &str) -> bool {
    fn name(s: &str) -> bool {
        let mut bytes = s.bytes();
        bytes.next().is_some_and(|b| b.is_ascii_alphanumeric() || b == b'_')
            && bytes.all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'.' | b'-'))
    }
    let Some((identity, path)) = title.split_once(':') else {
        return false;
    };
    let Some((user, host)) = identity.split_once('@') else {
        return false;
    };
    name(user) && name(host) && path.starts_with(['/', '~', ' ', '\t']) && !path.contains(['\r', '\n'])
}

fn any(targets: &[&str], fields: &[&str]) -> bool {
    targets.is_empty() || targets.iter().any(|t| fields.iter().any(|field| field.contains(t)))
}

impl Session {
    pub(super) fn valid(&self) -> bool {
        valid_machine(self.machine_id.as_str())
            && !self.session_id.as_str().trim().is_empty()
            && (self.view.is_some()
                || self.state.as_ref().is_some_and(|s| !s.trim().is_empty())
                || self.status.as_ref().is_some_and(|s| !s.trim().is_empty()))
    }

    // Web's activityOf reads a nonempty explicit state directly, otherwise it reads the
    // view. Let the shared old-hub decoder decide which errors outrank the host status.
    fn activity_state(&self) -> AgentState {
        let inferred;
        let view: &AgentView = if let Some(view) = &self.view {
            view
        } else if let Some(state) = self.state.as_deref().filter(|s| !s.is_empty()) {
            return AgentState::from_client(Some(state), None);
        } else {
            inferred = infer_view(&LegacySession {
                state: self.state.clone(),
                status: self.status.clone(),
                pending_interactions: Some(self.pending_interactions.into()),
                start_error: self.start_error.clone(),
                start_error_code: self.start_error_code.clone(),
                turn_error: self.turn_error.clone(),
                turn_error_kind: self.turn_error_kind.clone(),
                ..LegacySession::default()
            });
            &inferred
        };
        match view.phase {
            AgentPhase::Working => AgentState::Working,
            AgentPhase::NeedsYou => AgentState::NeedsYou,
            AgentPhase::Done if self.locally_seen => AgentState::Idle,
            AgentPhase::Unknown(_) => AgentState::Unknown,
            _ => match &view.reason {
                Some(AgentReason::Unseen(_)) => AgentState::Unread,
                Some(AgentReason::Asks(asks)) if asks.unseen == Some(true) => AgentState::Unread,
                Some(AgentReason::NotRunning(_)) => AgentState::Offline,
                Some(AgentReason::HostUnknown(_)) => AgentState::Unknown,
                _ => AgentState::Idle,
            },
        }
    }

    // sessionTitle with preferTab=false. The palette searches the original title as well,
    // even when the tab replaces it. Localized placeholders are not part of the snapshot.
    fn display_title(&self) -> &str {
        if self.bot.as_ref().is_some_and(|bot| bot.untitled) {
            return "";
        }
        let title = web_trim(self.title.as_deref().unwrap_or_default());
        let tab = web_trim(self.slot_name.as_deref().unwrap_or_default());
        let kind = self
            .space_kind
            .as_deref()
            .filter(|s| !s.is_empty())
            .or(self.host.as_deref());
        if !tab.is_empty()
            && matches!(kind, None | Some("" | "herdr" | "herdr-core"))
            && self.slot_id.iter().chain(&self.tab_id).any(|id| !id.is_empty())
            && (title.is_empty() || shell_prompt(title))
        {
            return tab;
        }
        if title.is_empty() { base(&self.cwd) } else { title }
    }

    fn failure(&self, state: AgentState) -> &str {
        if state == AgentState::Working {
            return "";
        }
        self.failure_reason
            .trim_start_matches(|c: char| c.is_whitespace() || matches!(c, '⚠' | '\u{fe0f}'))
    }

    fn has_error(&self, state: AgentState, context: &Context<'_>) -> bool {
        if let Some(view) = &self.view {
            return matches!(view.phase, AgentPhase::NeedsYou | AgentPhase::Error);
        }
        state == AgentState::NeedsYou
            || self.pending_interactions > 0
            || self.start_error.as_ref().is_some_and(|s| !s.is_empty())
            || self.turn_error.as_ref().is_some_and(|s| !s.is_empty())
            || !self.attention_reason.is_empty()
            || !self.failure(state).is_empty()
            || self.work.as_ref().is_some_and(|work| work.phase == "blocked")
            || context.pending.contains(&(&self.machine_id, &self.session_id))
    }

    fn shown_work(&self, state: AgentState) -> &str {
        let Some(work) = &self.work else { return "" };
        // A blocked line is also error evidence. A previous turn's preview is not current work.
        if work.phase == "blocked" && !work.line.is_empty() {
            return &work.line;
        }
        if state == AgentState::Working || work.phase == "working" {
            return "";
        }
        if !work.line.is_empty() {
            return &work.line;
        }
        match &work.closeout {
            Some(closeout) if closeout.status == "blocked" => &closeout.waiting,
            Some(closeout) if closeout.status == "not_done" => &closeout.missing,
            _ => "",
        }
    }

    pub(super) fn score(&self, q: &Query<'_>, context: &Context<'_>) -> Option<u8> {
        let state = self.activity_state();
        if self.assistant
            || self.hidden_by_directory
            || self.session_hidden
            || self.hidden_in_agents
            || (q.archived && !self.archived)
            || (!q.states.is_empty() && !q.states.contains(&state))
            || (q.pinned
                && !context
                    .pins
                    .contains(&(self.machine_id.as_str(), self.session_id.as_str())))
            || (q.errors && !self.has_error(state, context))
            || (q.since.is_some() && self.updated_at.or(self.state_since) < q.since)
        {
            return None;
        }
        let machine = self.machine_id.as_str().to_lowercase();
        let name = context.names.get(&self.machine_id).map_or("", String::as_str);
        if !any(&q.machines, &[&machine, name]) {
            return None;
        }
        let project = first([
            base(&self.repo_root),
            &self.space_name,
            base(&self.workspace_cwd),
            base(&self.cwd),
        ])
        .to_lowercase();
        if !q.projects.is_empty() && !any(&q.projects, &[&project, &self.cwd.to_lowercase()]) {
            return None;
        }
        let runtime = LazyCell::new(|| self.runtime());
        if !q.harnesses.is_empty() && !q.harnesses.iter().any(|target| runtime.matches(target)) {
            return None;
        }
        let model = LazyCell::new(|| super::model::label(&self.model, &self.launcher));
        if !q.models.is_empty()
            && !any(
                &q.models,
                &[&model, &self.model.to_lowercase(), &self.launcher.to_lowercase()],
            )
        {
            return None;
        }

        let bonus = if state.is_live() { 5 } else { 0 };
        if q.terms.is_empty() {
            return Some(if q.empty { 1 } else { 30 } + bonus);
        }
        let title = self.display_title().to_lowercase();
        if title.starts_with(&q.phrase) {
            return Some(100 + bonus);
        }
        if title.contains(&q.phrase) {
            return Some(80 + bonus);
        }
        let place = [
            &title,
            self.title.as_deref().unwrap_or_default(),
            &project,
            &machine,
            name,
            &self.space_name,
            self.slot_name.as_deref().unwrap_or_default(),
            base(&self.cwd),
        ]
        .join("\n")
        .to_lowercase();
        // A term cannot straddle fields, but different terms can match in different fields. Parse each
        // Markdown field at most once, only for words not already matched by the cheaper metadata.
        let metadata = LazyCell::new(|| {
            [
                self.cwd.as_str(),
                &self.repo_root,
                &self.branch,
                &runtime.label,
                &model,
                &self.activity,
                if runtime.id == "traex" { "traecli" } else { "" },
                &self.asks,
                self.goal.as_ref().map_or("", |g| &g.objective),
                self.todo.as_ref().map_or("", |t| &t.title),
                self.start_error.as_deref().unwrap_or_default(),
                self.turn_error.as_deref().unwrap_or_default(),
                self.failure(state),
                &self.attention_reason,
            ]
            .join("\n")
            .to_lowercase()
        });
        let answer = LazyCell::new(|| markdown::words(&self.last_text));
        let work = LazyCell::new(|| markdown::words(self.shown_work(state)));
        let mut score = 60;
        for &term in &q.terms {
            if place.contains(term) {
                continue;
            }
            if !metadata.contains(term) && !answer.contains(term) && !work.contains(term) {
                return None;
            }
            score = 40;
        }
        Some(score + bonus)
    }
}

struct Runtime {
    id: String,
    label: String,
}

impl Runtime {
    fn matches(&self, target: &str) -> bool {
        // The desktop and CLI names share a prefix but their exact selectors are disjoint.
        match target {
            "trae" | "traex" => self.id == target,
            _ => self.id.contains(target) || self.label.contains(target),
        }
    }
}

// Web's isTraeCli folds the same separators for selectors, agent IDs and launcher-only rows.
// Never normalize a partial match or turn the distinct desktop selector into a CLI match.
pub(super) fn cli_alias(raw: &str) -> &str {
    let key = raw
        .chars()
        .filter(|&c| !c.is_whitespace() && !matches!(c, '.' | '_' | '-' | '\u{feff}'));
    if key.clone().eq("traex".chars()) || key.eq("traecli".chars()) {
        "traex"
    } else {
        raw
    }
}

fn canonical(raw: &str) -> &str {
    match raw {
        "claude-code" | "claudecode" => "claude",
        "codex-cli" => "codex",
        "gemini-cli" => "gemini",
        "cursor-agent" => "cursor",
        "pi-web" => "pi",
        _ => cli_alias(raw),
    }
}

impl Session {
    fn runtime(&self) -> Runtime {
        let agent = self.agent.trim().to_lowercase();
        let launcher = self.launcher.trim().to_lowercase();
        let provider = match (self.source_kind.as_str(), agent.as_str()) {
            ("codex_app_server" | "codex_history", _) => "codex",
            (_, "" | "paseo") if !launcher.is_empty() => canonical(&launcher),
            _ => canonical(&agent),
        };
        let label = match provider {
            "" | "claude" => "claude code".into(),
            "gemini" => "gemini cli".into(),
            "codex" | "opencode" | "pi" | "cursor" | "trae" => provider.to_owned(),
            "traex" => [&self.agent_label, &self.agent_name]
                .into_iter()
                .map(|s| s.trim().to_lowercase())
                .find(|s| !s.is_empty() && canonical(s) != "traex" && !(agent == "paseo" && s == "paseo"))
                .unwrap_or_else(|| "trae cli".into()),
            _ => first([&self.agent_label, &self.agent_name, provider]).to_lowercase(),
        };
        let id = if agent.is_empty() && !matches!(provider, "codex" | "traex") {
            ["claude", "codex", "opencode", "pi", "gemini", "cursor", "trae"]
                .into_iter()
                .find(|id| launcher.contains(id))
                .unwrap_or("claude")
        } else {
            provider
        };
        Runtime {
            id: id.to_owned(),
            label,
        }
    }
}
