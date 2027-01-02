//! Time-windowed receiver measurements. Each `take` returns a full snapshot, draining only bursts.

use super::{finite, number, optional_number};
use crate::projection_input::Record;
use serde::de::{SeqAccess, Visitor};
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::value::RawValue;
use std::collections::VecDeque;

fn burst_rates<'de, D: Deserializer<'de>>(d: D) -> Result<Vec<f64>, D::Error> {
    struct Rates;
    impl<'de> Visitor<'de> for Rates {
        type Value = Vec<f64>;

        fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            f.write_str("burst measurements")
        }

        fn visit_seq<A: SeqAccess<'de>>(self, mut seq: A) -> Result<Self::Value, A::Error> {
            let mut out = Vec::new();
            while let Some(raw) = seq.next_element::<&RawValue>()? {
                out.push(finite(raw)?);
            }
            Ok(out)
        }
    }
    d.deserialize_seq(Rates)
}

// The same shape is both a receiver snapshot and a policy tick. Unmeasured fields are
// explicit nulls, not zeros or missing keys.
#[derive(Deserialize, Serialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub(super) struct TierSignals {
    pub frames: usize,
    #[serde(deserialize_with = "optional_number")]
    pub queue_p50_ms: Option<f64>,
    #[serde(deserialize_with = "optional_number")]
    pub queue_p95_ms: Option<f64>,
    #[serde(deserialize_with = "optional_number")]
    pub queue_last_ms: Option<f64>,
    pub queue_rising: bool,
    pub queue_falling: bool,
    #[serde(deserialize_with = "optional_number")]
    pub delivered_kbps: Option<f64>,
    #[serde(deserialize_with = "burst_rates")]
    pub burst_kbps: Vec<f64>,
    #[serde(deserialize_with = "optional_number")]
    late_share: Option<f64>,
    #[serde(deserialize_with = "optional_number")]
    pub decode_p95_ms: Option<f64>,
    #[serde(deserialize_with = "optional_number")]
    pub replaced_share: Option<f64>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct Frame {
    capture: u64,
    arrival: u64,
    #[serde(deserialize_with = "Option::deserialize")]
    first_byte: Option<u64>,
    bytes: u32,
    refinement: bool,
    keyframe: bool,
    fps: i32,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Decoded {
    #[serde(deserialize_with = "number")]
    ms: f64,
    at: u64,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Shown {
    replaced: bool,
    at: u64,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PathChanged {}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Take {
    now: u64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
enum SignalStep {
    Frame(Record<Frame>),
    Decoded(Record<Decoded>),
    Shown(Record<Shown>),
    PathChanged(Record<PathChanged>),
    Take(Record<Take>),
}

#[derive(Default)]
struct Queued {
    bytes: u32,
    ms: f64,
    late: bool,
    wake: bool,
}

// Ordered arrivals only expire at the front. After a clock reversal, retain in input
// order until the window is ordered again. An evicted sample must never reappear.
#[derive(Default)]
struct Window<T, const SPAN: u64> {
    samples: VecDeque<(u64, T)>,
    unordered: bool,
}

impl<T, const SPAN: u64> Window<T, SPAN> {
    fn push(&mut self, at: u64, value: T) {
        self.unordered |= self.samples.back().is_some_and(|&(last, _)| at < last);
        self.samples.push_back((at, value));
    }

    fn prune(&mut self, now: u64) {
        let cutoff = now.saturating_sub(SPAN);
        if self.unordered {
            let mut previous = 0;
            self.unordered = false;
            self.samples.retain(|&(at, _)| {
                if at < cutoff {
                    return false;
                }
                self.unordered |= at < previous;
                previous = at;
                true
            });
        } else {
            while self.samples.front().is_some_and(|&(at, _)| at < cutoff) {
                self.samples.pop_front();
            }
        }
    }

    fn clear(&mut self) {
        self.samples.clear();
        self.unordered = false;
    }
}

#[derive(Default)]
struct ReceiverSignals {
    baseline: VecDeque<(u64, i128)>,
    queue: Window<Queued, 2_000_000>,
    wake_until: Option<u64>,
    arrivals: Window<u32, 1_000_000>,
    bursts: Vec<f64>,
    decodes: Window<f64, 2_000_000>,
    shown: Window<bool, 2_000_000>,
    scratch: Vec<f64>,
}

fn percentile(samples: &mut [f64], p: f64) -> Option<f64> {
    let last = samples.len().checked_sub(1)?;
    let index = (last as f64 * p).round() as usize;
    Some(*samples.select_nth_unstable_by(index, f64::total_cmp).1)
}

#[derive(Default)]
struct Mean {
    sum: f64,
    count: u32,
}

impl Mean {
    fn push(&mut self, value: f64) {
        self.sum += value;
        self.count += 1;
    }

    fn get(&self) -> Option<f64> {
        (self.count != 0).then(|| self.sum / f64::from(self.count))
    }
}

fn share(values: impl ExactSizeIterator<Item = bool>) -> Option<f64> {
    let total = values.len();
    (total != 0).then(|| values.filter(|v| *v).count() as f64 / total as f64)
}

impl ReceiverSignals {
    fn frame(&mut self, f: &Frame) {
        let at = f.arrival;
        let span = at.saturating_sub(f.first_byte.unwrap_or(at));
        if f.bytes >= 32_000 && span >= 5_000 {
            // Unlike the device's 256-sample ring, the Web replay keeps every unread
            // sample in the bounded request, including bursts on refinement frames.
            self.bursts.push(f64::from(f.bytes) * 8_000. / span as f64);
        }
        if f.refinement {
            return;
        }
        // Only minima can become the delay floor. The two clocks can have either offset.
        let delay = i128::from(at) - i128::from(f.capture);
        while self.baseline.back().is_some_and(|&(_, d)| d >= delay) {
            self.baseline.pop_back();
        }
        self.baseline.push_back((at, delay));
        while at.saturating_sub(self.baseline[0].0) > 10_000_000 {
            self.baseline.pop_front();
        }
        let ms = (delay - self.baseline[0].1) as f64 / 1000.;
        let interval = 1000. / f64::from(f.fps.max(1));
        if f.keyframe {
            // Web replaces the deadline, even when this wake ends before the previous one.
            self.wake_until = Some(at.saturating_add(span).saturating_add((2. * interval * 1000.) as u64));
        }
        let wake = self.wake_until.is_some_and(|end| at <= end);
        self.queue.push(
            at,
            Queued {
                bytes: f.bytes,
                ms,
                late: ms > 2. * interval,
                wake,
            },
        );
        self.arrivals.push(at, f.bytes);
        self.prune(at);
    }

    fn prune(&mut self, now: u64) {
        // Arrival timestamps need not be ordered. Evict on each event, not just at take.
        self.queue.prune(now);
        self.arrivals.prune(now);
        self.decodes.prune(now);
        self.shown.prune(now);
    }

    fn delivered(&self) -> Option<f64> {
        // A run starts at the first *interval* between busy reads. Count further frames
        // arriving together, but never charge the bytes already there at the first read.
        let (mut bytes, mut micros, mut intervals) = (0., 0., 0);
        let mut counting = false;
        let queue = &self.queue.samples;
        for ((start, a), (end, b)) in queue.iter().zip(queue.iter().skip(1)) {
            if a.ms <= 50. || b.ms <= 50. || end < start {
                counting = false;
                continue;
            }
            if end > start {
                counting = true;
                micros += (end - start) as f64;
                intervals += 1;
            }
            if counting {
                bytes += f64::from(b.bytes);
            }
        }
        if intervals >= 3 && micros >= 50_000. {
            return Some(bytes * 8_000. / micros);
        }
        let arrivals = &self.arrivals.samples;
        let span = arrivals.back()?.0.saturating_sub(arrivals[0].0);
        if arrivals.len() < 4 || span < 200_000 {
            return None;
        }
        let bytes: f64 = arrivals.iter().skip(1).map(|&(_, n)| f64::from(n)).sum();
        Some(bytes * 8_000. / span as f64)
    }

    fn take(&mut self, now: u64) -> TierSignals {
        self.prune(now);
        let (mut early, mut late) = (Mean::default(), Mean::default());
        let (mut queue_last_ms, mut delayed) = (None, 0usize);
        let samples = &mut self.scratch;
        samples.clear();
        for (at, q) in &self.queue.samples {
            let age = now.saturating_sub(*at);
            if age <= 500_000 {
                queue_last_ms = Some(q.ms);
                delayed += usize::from(q.late);
                samples.push(q.ms);
                if age <= 250_000 {
                    late.push(q.ms);
                }
            } else if (750_001..=1_000_000).contains(&age) {
                early.push(q.ms);
            }
        }
        let trend = early.get().zip(late.get()).map_or(0., |(a, b)| b - a);
        let frames = samples.len();
        let queue_p50_ms = percentile(samples, 0.5);
        samples.clear();
        samples.extend(
            self.queue
                .samples
                .iter()
                .filter_map(|(at, q)| (!q.wake && now.saturating_sub(*at) <= 500_000).then_some(q.ms)),
        );
        let queue_p95_ms = percentile(samples, 0.95);
        samples.clear();
        samples.extend(self.decodes.samples.iter().map(|&(_, ms)| ms));
        let decode_p95_ms = percentile(samples, 0.95);
        TierSignals {
            frames,
            queue_p50_ms,
            queue_p95_ms,
            queue_last_ms,
            queue_rising: trend > 10.,
            queue_falling: trend < -10.,
            delivered_kbps: self.delivered(),
            burst_kbps: std::mem::take(&mut self.bursts),
            late_share: (frames != 0).then(|| delayed as f64 / frames as f64),
            decode_p95_ms,
            replaced_share: share(self.shown.samples.iter().map(|&(_, replaced)| replaced)),
        }
    }

    fn apply(&mut self, step: SignalStep) -> Option<TierSignals> {
        match step {
            SignalStep::Frame(f) => self.frame(&f),
            SignalStep::Decoded(d) => {
                self.decodes.push(d.at, d.ms);
                self.prune(d.at);
            }
            SignalStep::Shown(s) => {
                self.shown.push(s.at, s.replaced);
                self.prune(s.at);
            }
            SignalStep::PathChanged(_empty) => {
                self.baseline.clear();
                self.queue.clear();
                self.arrivals.clear();
                self.wake_until = None;
            }
            SignalStep::Take(t) => return Some(self.take(t.now)),
        }
        None
    }
}

// Apply events while decoding. A malformed suffix or outer object still rejects the entire
// result; the receiver has no effects outside this request.
fn snapshots<'de, D: Deserializer<'de>>(d: D) -> Result<Vec<TierSignals>, D::Error> {
    struct Steps;
    impl<'de> Visitor<'de> for Steps {
        type Value = Vec<TierSignals>;

        fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            f.write_str("receiver steps")
        }

        fn visit_seq<A: SeqAccess<'de>>(self, mut seq: A) -> Result<Self::Value, A::Error> {
            let mut receiver = ReceiverSignals::default();
            let mut takes = Vec::new();
            while let Some(step) = seq.next_element()? {
                if let Some(snapshot) = receiver.apply(step) {
                    takes.push(snapshot);
                }
            }
            Ok(takes)
        }
    }
    d.deserialize_seq(Steps)
}

/// Replay `{steps}` in the supplied order; return one measurement object per `take`.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    #[derive(Deserialize)]
    #[serde(deny_unknown_fields)]
    struct Timeline {
        #[serde(deserialize_with = "snapshots")]
        steps: Vec<TierSignals>,
    }
    super::project(json, "screen_tier_signals: invalid input", |q: Timeline| {
        let bursts: usize = q.steps.iter().map(|s| s.burst_kbps.len()).sum();
        let estimate = 2 + q.steps.len() * 272 + bursts * 12;
        (q.steps, estimate)
    })
}
