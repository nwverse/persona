//! Host-only Markdown and projection codec costs. No NAPI runtime or device work.

#[path = "../../../tests/hotpath_codecs.rs"]
mod codecs;
use persona_core as domain;

#[path = "../../../tests/hotpath_readers.rs"]
mod readers;

#[path = "../../../tests/hotpath_projections.rs"]
mod projections;

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn batch_hotpaths() {
    // Measure the string-to-string work of the NAPI readers, not a second JSON conversion.
    projections::measure("ohos_codec", |project, input| project(input).unwrap());
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn reader_hotpaths() {
    readers::measure("ohos_codec", |project, input| project(input).unwrap());
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn string_codec_hotpaths() {
    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    codecs::measure("ohos_codec", |project, input| project(input).unwrap());
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn message_and_list_hotpaths() {
    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    codecs::message_and_list("ohos_codec", |project, input| project(input).unwrap());
}

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn snapshot_hotpaths() {
    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    codecs::snapshots("ohos_codec", |project, input| project(input).unwrap());
}

#[path = "../../../tests/hotpath_meter.rs"]
mod meter;

use std::hint::black_box;

use meter::{SAMPLES, bench};
use persona_core::markdown;

#[test]
#[ignore = "host-only release benchmark; see native/app-core/README.md"]
fn hotpaths() {
    assert!(!black_box(cfg!(debug_assertions)), "use --release");
    let mut input = markdown::Input {
        text: meter::mixed_reply(),
        extract_slots: false,
        inline_only: false,
    };
    let parsed = markdown::project(&input);
    assert_eq!(parsed.blocks.len(), 32 * 4);
    assert_eq!(parsed.blocks.last().unwrap().kind, "table");
    println!("\ncase,n,mean_us,p50_us,p99_us,alloc_calls,requested_bytes");
    bench("markdown.full", SAMPLES, |_, meter| {
        meter.run(|| markdown::project(black_box(&input)));
    });
    let chars: Vec<_> = input.text.chars().collect();
    bench("markdown.prefix", chars.len(), |i, meter| {
        if i == 0 {
            input.text.clear();
        }
        input.text.push(chars[i]);
        meter.run(|| markdown::project(black_box(&input)));
    });
}
