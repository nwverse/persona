//! The input-only rows in `ToolPresentation.subject`. Client-specific summaries that need
//! a machine roster, plug-in state or rendered widgets are not part of this projection.

use std::fmt::Write;

use serde_json::Value;
use unicode_normalization::UnicodeNormalization;
use unicode_segmentation::UnicodeSegmentation;

use super::Projection::{self, Text};
use super::arguments::{basename, scalar, subject, trim};
use super::names::humanize;
use crate::apple_text::trim_whitespaces;

pub(super) fn command_line(name: &str, input: &Value) -> Option<String> {
    let command = || scalar(&input["command"]);
    match name {
        "Bash" => Some(format!("$ {}", command().unwrap_or_default())),
        "PowerShell" => Some(format!("PS> {}", command().unwrap_or_default())),
        "Monitor" => command()
            .map(|s| format!("$ {s}"))
            .or_else(|| scalar(&input["ws"]["url"])),
        _ => None,
    }
}

fn field(input: &Value, key: &str) -> Option<String> {
    scalar(&input[key]).filter(|s| !s.is_empty())
}

fn pair(a: Option<String>, b: Option<String>, separator: &str) -> String {
    [a, b].into_iter().flatten().collect::<Vec<_>>().join(separator)
}

// Both known rows and plan titles split on a standalone LF, not on the CRLF grapheme.
// Unlike ToolNaming.firstLine, ToolPresentation.firstLine keeps whitespace-only lines.
fn row_lines(mut s: &str) -> impl Iterator<Item = &str> {
    std::iter::from_fn(move || {
        s = s.trim_start_matches('\n');
        if s.is_empty() {
            return None;
        }
        let end = s
            .match_indices('\n')
            .find(|(i, _)| !s[..*i].ends_with('\r'))
            .map_or(s.len(), |(i, _)| i);
        let (line, rest) = s.split_at(end);
        s = rest;
        Some(line)
    })
}

fn first_line(s: String) -> String {
    row_lines(&s).next().unwrap_or(&s).to_owned()
}

// Swift's regex uses Unicode word boundaries and whitespace. An ASCII `\b` would
// read `name:` inside an identifier and miss a name after non-ASCII spacing.
fn meta_name(script: &str) -> Option<&str> {
    const QUOTES: [char; 3] = ['\'', '"', '`'];
    script.split_word_bound_indices().find_map(|(start, word)| {
        if word != "name" {
            return None;
        }
        let rest = script[start..]
            .strip_prefix("name:")?
            .trim_start()
            .strip_prefix(QUOTES)?;
        let end = rest.find(QUOTES)?;
        let name = &rest[..end];
        (!name.is_empty() && !name.graphemes(true).any(|c| c == "\n")).then_some(name)
    })
}

fn workflow(input: &Value) -> String {
    if let Some(name) = field(input, "name") {
        return name;
    }
    if let Some(found) = input["script"].as_str().and_then(meta_name) {
        return found.to_owned();
    }
    let path = field(input, "scriptPath").unwrap_or_default();
    let file = path.rsplit(['/', '\\']).next().unwrap_or_default();
    let base = file.strip_suffix(".js").unwrap_or(file);
    base.split_once("-wf_")
        .filter(|(prefix, _)| !prefix.is_empty())
        .map_or(base, |(prefix, _)| prefix)
        .to_owned()
}

fn first_array<'a>(input: &'a Value, keys: &[&str]) -> &'a [Value] {
    keys.iter()
        .find_map(|key| input.get(key))
        .and_then(Value::as_array)
        .map_or(&[], Vec::as_slice)
}

fn sent_files(input: &Value) -> String {
    let listed = first_array(input, &["files", "file_paths", "paths"])
        .iter()
        .filter_map(|f| {
            scalar(f)
                .or_else(|| scalar(&f["path"]))
                .or_else(|| scalar(&f["file_path"]))
        });
    let paths = listed
        .chain(field(input, "file_path"))
        .chain(field(input, "path"))
        .collect::<Vec<_>>();
    if paths.is_empty() {
        return field(input, "caption")
            .map(first_line)
            .unwrap_or_else(|| subject(input));
    }
    paths.iter().map(|p| basename(p)).collect::<Vec<_>>().join(", ")
}

fn wakeup(input: &Value) -> Projection {
    if let Some(reason) = field(input, "reason") {
        return Text(first_line(reason));
    }
    let delay = &input["delaySeconds"];
    let seconds = delay.as_f64().or_else(|| delay.as_str()?.parse().ok());
    match seconds {
        Some(s) if s.is_finite() && s < -(i64::MIN as f64) => Projection::WakeupSeconds(s as u64),
        _ => Text(String::new()),
    }
}

fn plan(input: &Value) -> Projection {
    let mut pending = None;
    let mut running = None;
    let mut total = 0;
    for todo in first_array(input, &["todos"]) {
        let Some(content) = field(todo, "content").or_else(|| field(todo, "activeForm")) else {
            continue;
        };
        total += 1;
        match todo["status"].as_str() {
            Some("completed") => (),
            Some("in_progress") => {
                running.get_or_insert((total, content));
            }
            _ => {
                pending.get_or_insert((total, content));
            }
        }
    }
    match running.or(pending) {
        Some((step, current)) => Projection::PlanStep { step, total, current },
        None if total == 0 => Text(String::new()),
        None => Text(format!("{total}/{total}")),
    }
}

// Display the host only; this does not parse a navigation target or resolve an address.
fn web_host(url: &str) -> Option<String> {
    let rest = if let Some(rest) = url.strip_prefix("//") {
        rest
    } else {
        let (scheme, rest) = url.split_once("://")?;
        if !scheme.as_bytes().first()?.is_ascii_alphabetic()
            || !scheme.bytes().all(|b| b.is_ascii_alphanumeric() || b"+.-".contains(&b))
        {
            return None;
        }
        rest
    };
    let authority = rest.split(['/', '?', '#']).next()?.rsplit('@').next()?;
    let (host, suffix) = if let Some(ip) = authority.strip_prefix('[') {
        ip.split_once(']')?
    } else {
        authority.split_at(authority.find(':').unwrap_or(authority.len()))
    };
    if host.is_empty() || !suffix.is_empty() && !suffix.strip_prefix(':')?.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    // URL.host() preserves existing percent escapes and percent-encodes international names.
    let mut result = String::new();
    let host = if host.is_ascii() {
        host.to_owned()
    } else {
        host.to_lowercase().nfc().collect()
    };
    for (i, b) in host.bytes().enumerate() {
        if !b.is_ascii() {
            write!(result, "%{b:02X}").expect("write to String");
        } else if b.is_ascii_alphanumeric()
            || b"-._~!$&'()*+,;=:".contains(&b)
            || b == b'%' && host.as_bytes().get(i + 1..i + 3)?.iter().all(u8::is_ascii_hexdigit)
        {
            result.push(b as char);
        } else {
            return None;
        }
    }
    Some(result)
}

pub(super) fn row(name: &str, input: &Value) -> Projection {
    let s = |key| field(input, key);
    let file = |key| s(key).map(|path| basename(&path).to_owned());
    let joined = |a, b| pair(a, b, " · ");
    let line = |key| s(key).map(first_line);
    let result = match name {
        "Bash" | "PowerShell" => s("description").or_else(|| line("command")),
        "Monitor" => s("description")
            .or_else(|| line("command"))
            .or_else(|| scalar(&input["ws"]["url"])),
        "Read" | "Edit" | "MultiEdit" | "Write" | "NotebookEdit" | "NotebookRead" => {
            // NSString.lastPathComponent treats only '/' as a separator.
            s("file_path").or_else(|| s("notebook_path")).map(|path| {
                if path == "/" {
                    path
                } else {
                    path.trim_end_matches('/')
                        .rsplit('/')
                        .next()
                        .unwrap_or_default()
                        .to_owned()
                }
            })
        }
        "Grep" | "Glob" => s("pattern"),
        "WebFetch" => s("url").map(|url| web_host(&url).unwrap_or(url)),
        "WebSearch" | "conversations_list" => s("query"),
        "Task" | "Agent" => s("description"),
        "Skill" => s("skill").or_else(|| s("command")),
        "Workflow" => Some(workflow(input)),
        "ToolSearch" => s("query").map(|q| match q.strip_prefix("select:") {
            Some(tools) => tools
                .split(',')
                .filter(|tool| !tool.is_empty())
                .collect::<Vec<_>>()
                .join(", "),
            None => q,
        }),
        "AskUserQuestion" | "ask_user" => scalar(&input["questions"][0]["question"]),
        "ExitPlanMode" => {
            let plan = s("plan").unwrap_or_default();
            let title = row_lines(&plan)
                .map(|line| trim_whitespaces(line).trim_matches(['#', '*', ' ']))
                .find(|t| !t.is_empty());
            return title.map_or(Projection::Plan, |title| Text(title.to_owned()));
        }
        "TodoWrite" => return plan(input),
        "TaskCreate" => s("subject").or_else(|| line("description")),
        "TaskUpdate" => s("subject")
            .or_else(|| s("activeForm"))
            .or_else(|| s("taskId").map(|id| format!("#{id}"))),
        "TaskGet" => s("taskId").map(|id| format!("#{id}")),
        "TaskList" | "ListAgents" | "CronList" | "ExitWorktree" => None,
        "TaskStop" | "KillShell" | "KillBash" | "TaskOutput" | "BashOutput" => {
            s("task_id").or_else(|| s("shell_id")).or_else(|| s("bash_id"))
        }
        "SendMessage" => {
            let what = s("summary")
                .or_else(|| line("message"))
                .or_else(|| line("content"))
                .or_else(|| scalar(&input["message"]["type"]).map(|kind| humanize(&kind)));
            Some(joined(s("to").or_else(|| s("recipient")), what))
        }
        "ScheduleWakeup" => return wakeup(input),
        "CronCreate" => Some(joined(s("cron"), line("prompt"))),
        "CronDelete" => s("id"),
        "RemoteTrigger" => Some(joined(s("action").map(|action| humanize(&action)), s("trigger_id"))),
        "LSP" => s("query")
            .filter(|_| input["operation"] == "workspaceSymbol")
            .or_else(|| Some(pair(file("filePath"), s("line"), ":"))),
        "EnterWorktree" => s("name").or_else(|| file("path")),
        "SendUserFile" => Some(sent_files(input)),
        "Artifact" => s("title").or_else(|| file("file_path")).or_else(|| s("url")),
        "PushNotification" => line("message"),
        "ReportFindings" => match first_array(input, &["findings"]) {
            [] => None,
            [one] => scalar(&one["short_summary"])
                .or_else(|| scalar(&one["summary"]))
                .map(first_line),
            many => return Projection::Findings(many.len()),
        },
        "WaitForMcpServers" => {
            let servers = first_array(input, &["servers", "server_names"])
                .iter()
                .filter_map(scalar)
                .collect::<Vec<_>>();
            if servers.is_empty() {
                s("server")
            } else {
                Some(servers.join(", "))
            }
        }
        "ListMcpResourcesTool" => s("server"),
        "ReadMcpResourceTool" => s("uri").or_else(|| s("server")),
        "conversation_rename" => Some(pair(s("kind"), s("topic"), " | ")),
        "conversation_new" | "conversation_send" => line("text"),
        "conversation_read" | "conversation_archive" | "conversation_unarchive" => {
            s("id").map(|id| id.graphemes(true).take(8).collect())
        }
        // These are recorded tool identifiers, not lookups or calls into optional modules.
        "iphone_status" => None,
        "iphone_look" => s("phone").or_else(|| s("query")),
        name if name.starts_with("phone_") || name.starts_with("mail_") => Some(
            name.split('_')
                .filter(|part| !part.is_empty())
                .skip(1)
                .collect::<Vec<_>>()
                .join(" "),
        ),
        "secret_run" => {
            if first_array(input, &["commands"])
                .iter()
                .any(|v| v.is_string() || v.is_number() || v.is_boolean())
            {
                ["purpose", "machine_name", "machine"]
                    .into_iter()
                    .find_map(|key| s(key).filter(|v| !trim(v).is_empty()))
            } else {
                None
            }
        }
        _ => Some(subject(input)),
    };
    Text(result.unwrap_or_default())
}
