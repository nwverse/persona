//! Host reducer timing: cargo run --locked --release -p persona-core --example continuity_merge_cost
//! Use the boundary diagnostics' sample counts. Parsing and input cloning stay outside the timed interval.

use std::time::Instant;

use persona_core::{Item, continuity::Reducer};

fn main() {
    const WARM_UP: usize = 100;
    const SAMPLES: usize = 1_000;
    let rows = (1..=4096)
        .map(|seq| format!(r#"{{"id":"{seq}#0","seq":{seq},"role":"assistant","kind":"text"}}"#))
        .collect::<Vec<_>>();
    let items = Item::list_from_json(&format!("[{}]", rows.join(","))).unwrap();
    for (name, page) in [("tail", &items[items.len() - 1..]), ("older", &items[..64])] {
        let mut reducer = Reducer::new();
        reducer.older(items.clone(), Some(true));
        let mut samples = Vec::with_capacity(SAMPLES);
        for iteration in 0..WARM_UP + SAMPLES {
            let batch = page.to_vec();
            let start = Instant::now();
            reducer.older(batch, Some(true));
            let nanos = start.elapsed().as_nanos();
            if iteration >= WARM_UP {
                samples.push(nanos);
            }
        }
        assert!(
            reducer
                .items()
                .iter()
                .map(|item| item.json())
                .eq(rows.iter().map(String::as_str))
        );
        println!("{name} samples_ns={samples:?}");
        samples.sort_unstable();
        println!("{name} p50_ns={} p99_ns={}", samples[499], samples[989]);
    }
}
