//! Host-only Markdown costs. Use the binding that already enables the optional parser.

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
