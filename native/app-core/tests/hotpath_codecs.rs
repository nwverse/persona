//! Host work inside the adapters. Measure the shared production codecs on identical inputs,
//! not a VM, foreign call, exception handler or transfer of buffer ownership.

#![forbid(unsafe_code)]

#[path = "hotpath_corpus.rs"]
mod inputs;

use std::hint::black_box;

use super::{domain, meter};
use domain::{agent_names, injected, look_colors, navigation, reply_language, star_prompt, usage_windows};
use serde_json::Value;

type Project = fn(&str) -> Result<String, &'static str>;

pub(super) fn measure<T: AsRef<[u8]>>(prefix: &str, call: impl Fn(Project, &str) -> T) {
    let corpus = |name: &str, requests: &[Value], project: Project| {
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
    };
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
