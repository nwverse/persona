//! Host work inside the adapters. Measure the shared production codecs on identical inputs,
//! not a VM, foreign call, exception handler or transfer of buffer ownership.

#![forbid(unsafe_code)]

#[path = "hotpath_batches.rs"]
mod batches;
#[path = "hotpath_corpus.rs"]
mod inputs;
#[path = "hotpath_replays.rs"]
mod replays;

use std::hint::black_box;

use super::{domain, meter};
use domain::{agent_names, injected, look_colors, navigation, reply_language, star_prompt, usage_windows};
use serde_json::Value;

type Project = fn(&str) -> Result<String, &'static str>;

fn corpus<T: AsRef<[u8]>>(
    prefix: &str,
    call: &impl Fn(Project, &str) -> T,
    name: &str,
    requests: &[Value],
    project: Project,
) {
    let inputs: Vec<_> = requests.iter().map(Value::to_string).collect();
    for input in &inputs {
        assert!(!call(project, input).as_ref().is_empty());
    }
    meter::bench(&format!("{prefix}.{name}"), meter::SAMPLES, |_, meter| {
        meter.run(|| {
            for input in &inputs {
                black_box(call(project, black_box(input)));
            }
        });
    });
}

pub(super) fn snapshots<T: AsRef<[u8]>>(prefix: &str, call: impl Fn(Project, &str) -> T) {
    use domain::{agent_bots, attention, graph_layout, minutes_wait, prompt_cache, rewind_edit};
    let measure =
        |(name, requests): (&str, Vec<Value>), project: Project| corpus(prefix, &call, name, &requests, project);
    for batch in replays::rewind() {
        measure(batch, rewind_edit::project_json);
    }
    for batch in replays::graphs() {
        measure(batch, graph_layout::project_json);
    }
    for batch in replays::minutes() {
        measure(batch, minutes_wait::project_json);
    }
    for batch in replays::cache() {
        measure(batch, prompt_cache::project_json);
    }
    for batch in replays::bots() {
        measure(batch, agent_bots::project_json);
    }
    for batch in replays::attention() {
        measure(batch, attention::project_json);
    }
}

pub(super) fn message_and_list<T: AsRef<[u8]>>(prefix: &str, call: impl Fn(Project, &str) -> T) {
    use domain::{file_types, forward, input_clip, pref_scope, time_rule, todo_counts};
    let measure = |name: &str, requests: &[Value], project: Project| corpus(prefix, &call, name, requests, project);
    measure("forward_write", &batches::writes(), forward::project_json);
    measure("forward_read", &batches::reads(), forward::project_json);
    measure("time_rule", &batches::times(), time_rule::project_json);
    for encoding in ["go", "sdk"] {
        measure(
            &format!("input_clip_{encoding}"),
            &batches::arguments(encoding),
            input_clip::project_json,
        );
    }
    measure("todo_counts", &batches::filed(), todo_counts::project_json);
    measure("pref_scope", &batches::preferences(), pref_scope::project_json);
    let extensions = batches::EXTENSIONS.map(|ext| serde_json::json!({"ext":ext}));
    measure("file_types_ext", &extensions, file_types::project_ext_json);

    // File probes already contain raw bytes, including NUL and non-UTF-8 samples.
    let probes = batches::probes();
    for (bytes, mime) in &probes {
        assert_eq!(
            file_types::project_json(bytes).unwrap(),
            serde_json::to_string(mime).unwrap()
        );
    }
    meter::bench(&format!("{prefix}.file_types"), meter::SAMPLES, |_, meter| {
        meter.run(|| {
            for (bytes, _) in &probes {
                black_box(file_types::project_json(black_box(bytes)).unwrap());
            }
        });
    });
}

pub(super) fn measure<T: AsRef<[u8]>>(prefix: &str, call: impl Fn(Project, &str) -> T) {
    let corpus = |name: &str, requests: &[Value], project: Project| corpus(prefix, &call, name, requests, project);
    corpus("reply_language", &inputs::replies(), reply_language::project_json);
    corpus("navigation", &inputs::sidebars(), navigation::project_json);
    corpus("aliases", &inputs::aliases(), navigation::project_json);
    corpus("usage_windows", &inputs::usage(), usage_windows::project_json);
    corpus("agent_names", &inputs::names(), agent_names::project_json);
    corpus("injected", &inputs::messages(), injected::project_json);
    corpus("star_prompt", &inputs::prompts(), star_prompt::project_json);

    // Both bindings borrow raw pixels. Do not charge JSON input decoding to this path.
    let crops = inputs::crops();
    for (rgba, expected) in &crops {
        assert_eq!(
            look_colors::project_json(rgba).unwrap(),
            serde_json::to_string(expected).unwrap()
        );
    }
    meter::bench(&format!("{prefix}.look_colors"), meter::SAMPLES, |_, meter| {
        meter.run(|| {
            for (rgba, _) in &crops {
                black_box(look_colors::project_json(black_box(rgba)).unwrap());
            }
        });
    });
}
