//! Localization pick for a bare permission card, not an approval or a replacement
//! for a hub-written summary. The client supplies the words in its own language.

#![forbid(unsafe_code)]

use serde::{Deserialize, Serialize};

use crate::projection_input::{Record, web_whitespace};

#[derive(Default, Deserialize)]
#[serde(default, deny_unknown_fields)]
struct Input {
    tool_name: String,
    command: String,
}

/// Only the fallback can carry interpolation data, and it always has a `what`.
#[derive(Debug, Eq, PartialEq, Serialize)]
#[serde(tag = "key", content = "values")]
pub enum PermissionTitleKey<'a> {
    #[serde(rename = "")]
    Empty,
    #[serde(rename = "permission_todo_complete")]
    TodoComplete,
    #[serde(rename = "permission_todo_create")]
    TodoCreate,
    #[serde(rename = "permission_todo_update")]
    TodoUpdate,
    #[serde(rename = "permission_mail_send")]
    MailSend,
    #[serde(rename = "permission_message_send")]
    MessageSend,
    #[serde(rename = "permission_reminder_set")]
    ReminderSet,
    #[serde(rename = "permission_routine_set")]
    RoutineSet,
    #[serde(rename = "permission_knowledge_write")]
    KnowledgeWrite,
    #[serde(rename = "permission_calendar_event_add")]
    CalendarEventAdd,
    #[serde(rename = "permission_run_fallback")]
    RunFallback { what: &'a str },
}

pub fn pick<'a>(tool_name: &'a str, command: &'a str) -> PermissionTitleKey<'a> {
    use PermissionTitleKey::*;

    let tool = tool_name.trim_matches(web_whitespace);
    match tool {
        "personal_todo_complete" | "todo_complete" => TodoComplete,
        "personal_todo_create" | "todo_create" => TodoCreate,
        "personal_todo_update" | "todo_update" => TodoUpdate,
        "mail_send" => MailSend,
        "message_send" | "conversation_send" => MessageSend,
        "schedule_followup" => ReminderSet,
        "schedule_routine" => RoutineSet,
        "kb_update" => KnowledgeWrite,
        _ => {
            let command = command.trim_matches(web_whitespace);
            if let Some(key) = ol_key(command) {
                return key;
            }
            let first = command
                .split_once('\n')
                .map_or(command, |(line, _)| line)
                .trim_matches(web_whitespace);
            match if first.is_empty() { tool } else { first } {
                "" => Empty,
                what => RunFallback { what },
            }
        }
    }
}

// Match only the first three tokens, not a command elsewhere in the text. An id
// is one nonempty segment. Allow one terminal slash without collapsing empty ids.
fn ol_key(command: &str) -> Option<PermissionTitleKey<'static>> {
    let mut words = command.split(web_whitespace).filter(|word| !word.is_empty());
    if words.next()? != "ol" {
        return None;
    }
    let method = words.next()?;
    let path = words.next()?;
    let path = path.strip_suffix('/').unwrap_or(path);
    let mut parts = path.strip_prefix('/')?.split('/');
    match (method, parts.next()?, parts.next(), parts.next(), parts.next()) {
        ("POST", "calendar", Some("events"), None, None) => Some(PermissionTitleKey::CalendarEventAdd),
        ("POST", "todos", None, None, None) => Some(PermissionTitleKey::TodoCreate),
        ("PATCH", "todos", Some(id), None, None) if !id.is_empty() => Some(PermissionTitleKey::TodoUpdate),
        ("POST", "conversations", Some(id), Some("messages"), None) if !id.is_empty() => {
            Some(PermissionTitleKey::MessageSend)
        }
        // GET, PUT and DELETE have no paths in the shared table.
        _ => None,
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input: Record<Input> = serde_json::from_str(json).map_err(|_| "permission_title: invalid input")?;
    serde_json::to_string(&pick(&input.tool_name, &input.command)).map_err(|_| "permission_title: invalid result")
}
