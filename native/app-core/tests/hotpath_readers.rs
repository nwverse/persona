//! The nine readers expose JSON entry points. Keep exactly the bytes used by the C caller,
//! including tool property order. Never print a request, link or response on failure.

#![forbid(unsafe_code)]

use super::{domain, meter};
use std::hint::black_box;
use std::process::{Command, Stdio};
use std::time::Instant;

pub(super) type Project = fn(&str) -> Result<String, &'static str>;

fn project(name: &str) -> Project {
    match name {
        "session_info" => domain::session_info::project_json,
        "provider_import_link" => domain::provider_import_link::project_json,
        "inbox_sources" => domain::inbox_sources::project_json,
        "bot_sessions" => domain::bot_sessions::project_json,
        "passed_up_cards" => domain::passed_up_cards::project_json,
        "chat_export" => domain::chat_export::project_json,
        "due_groups" => domain::due_groups::project_json,
        "attention_decay" => domain::attention_decay::project_json,
        "screen_input" => domain::screen_input::project_json,
        _ => panic!("unknown reader"),
    }
}

pub(super) fn measure<T: AsRef<[u8]>>(prefix: &str, call: impl Fn(Project, &str) -> T) {
    measure_suite(prefix, "hotpath_readers.py", 9, project, call);
}

pub(super) fn measure_suite<T: AsRef<[u8]>>(
    prefix: &str,
    script: &str,
    expected_readers: usize,
    project: fn(&str) -> Project,
    call: impl Fn(Project, &str) -> T,
) {
    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    let output = Command::new("python3")
        .arg("-I")
        .arg(
            std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
                .join("../../tests")
                .join(script),
        )
        .stderr(Stdio::inherit())
        .output()
        .unwrap();
    assert!(output.status.success());
    let input = std::str::from_utf8(&output.stdout).unwrap();
    let rows: Vec<_> = input.lines().map(|line| line.split_once('\t').unwrap()).collect();
    let batches = rows.chunk_by(|a, b| a.0 == b.0);
    let cold = std::env::var("PERSONA_BENCH_COLD").ok();
    let mut previous = "";
    let mut readers = 0;
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    for batch in batches {
        let (name, first) = batch[0];
        let (reader, _) = name.split_once('.').unwrap();
        let project = project(reader);
        let run = |arg| call(project, black_box(arg));
        let first_use = previous != reader;
        readers += usize::from(first_use);
        previous = reader;
        if let Some(pass) = &cold {
            if first_use {
                // Separate fresh processes for timings and counting, before even the preflight call.
                let result = match pass.as_str() {
                    "time" => {
                        let start = Instant::now();
                        let result = black_box(run(first));
                        let ns = start.elapsed().as_nanos();
                        println!("cold_ns,{prefix}.{reader},{ns}");
                        result
                    }
                    "count" => {
                        meter::COUNTS.set(Some((0, 0)));
                        let result = black_box(run(first));
                        let (calls, bytes) = meter::COUNTS.take().unwrap();
                        println!("cold_alloc,{prefix}.{reader},{calls},{bytes}");
                        result
                    }
                    _ => panic!("expected time or count"),
                };
                assert!(!result.as_ref().is_empty());
            }
            continue;
        }
        for &(_, request) in batch {
            assert!(!run(request).as_ref().is_empty());
        }
        meter::bench(&format!("{prefix}.{name}"), meter::SAMPLES, |_, meter| {
            meter.run(|| {
                for &(_, request) in batch {
                    black_box(run(request));
                }
            });
        });
    }
    assert_eq!(readers, expected_readers);
}
