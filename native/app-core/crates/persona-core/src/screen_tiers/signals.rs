//! Time-windowed receiver measurements. Each `take` returns a full snapshot, draining only bursts.

use super::{finite, number, optional_number};
use crate::projection_input::Record;
use serde::{Deserialize, Deserializer, Serialize};
use serde_json::value::RawValue;
use std::collections::VecDeque;

fn burst_rates<'de, D: Deserializer<'de>>(d: D) -> Result<Vec<f64>, D::Error> {
    Vec::<&RawValue>::deserialize(d)?.into_iter().map(finite).collect()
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

struct Queued {
    at: u64,
    bytes: u32,
    ms: f64,
    late: bool,
    wake: bool,
}

#[derive(Default)]
struct ReceiverSignals {
    baseline: VecDeque<(u64, i128)>,
    queue: Vec<Queued>,
    wake_until: Option<u64>,
    arrivals: Vec<(u64, u32)>,
    bursts: Vec<f64>,
    decodes: Vec<(u64, f64)>,
    shown: Vec<(u64, bool)>,
}

fn percentile(mut samples: Vec<f64>, p: f64) -> Option<f64> {
    let last = samples.len().checked_sub(1)?;
    let index = (last as f64 * p).round() as usize;
    Some(*samples.select_nth_unstable_by(index, f64::total_cmp).1)
}

fn mean(values: impl Iterator<Item = f64>) -> Option<f64> {
    let (sum, count) = values.fold((0., 0u32), |(sum, n), value| (sum + value, n + 1));
    (count != 0).then(|| sum / f64::from(count))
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
        self.queue.push(Queued {
            at,
            bytes: f.bytes,
            ms,
            late: ms > 2. * interval,
            wake,
        });
        self.arrivals.push((at, f.bytes));
        self.prune(at);
    }

    fn prune(&mut self, now: u64) {
        // Arrival timestamps need not be ordered. Evict on each event, not just at take.
        self.queue.retain(|q| now.saturating_sub(q.at) <= 2_000_000);
        self.arrivals.retain(|&(at, _)| now.saturating_sub(at) <= 1_000_000);
        self.decodes.retain(|&(at, _)| now.saturating_sub(at) <= 2_000_000);
        self.shown.retain(|&(at, _)| now.saturating_sub(at) <= 2_000_000);
    }

    fn delivered(&self) -> Option<f64> {
        // A run starts at the first *interval* between busy reads. Count further frames
        // arriving together, but never charge the bytes already there at the first read.
        let (mut bytes, mut micros, mut intervals) = (0., 0., 0);
        let mut counting = false;
        for pair in self.queue.windows(2) {
            let (a, b) = (&pair[0], &pair[1]);
            if a.ms <= 50. || b.ms <= 50. || b.at < a.at {
                counting = false;
                continue;
            }
            if b.at > a.at {
                counting = true;
                micros += (b.at - a.at) as f64;
                intervals += 1;
            }
            if counting {
                bytes += f64::from(b.bytes);
            }
        }
        if intervals >= 3 && micros >= 50_000. {
            return Some(bytes * 8_000. / micros);
        }
        let span = self.arrivals.last()?.0.saturating_sub(self.arrivals[0].0);
        if self.arrivals.len() < 4 || span < 200_000 {
            return None;
        }
        let bytes: f64 = self.arrivals[1..].iter().map(|&(_, n)| f64::from(n)).sum();
        Some(bytes * 8_000. / span as f64)
    }

    fn take(&mut self, now: u64) -> TierSignals {
        self.prune(now);
        let age = |q: &Queued| now.saturating_sub(q.at);
        let recent: Vec<_> = self.queue.iter().filter(|q| age(q) <= 500_000).collect();
        let early = mean(
            self.queue
                .iter()
                .filter(|q| (750_001..=1_000_000).contains(&age(q)))
                .map(|q| q.ms),
        );
        let late = mean(self.queue.iter().filter(|q| age(q) <= 250_000).map(|q| q.ms));
        let trend = early.zip(late).map_or(0., |(a, b)| b - a);
        TierSignals {
            frames: recent.len(),
            queue_p50_ms: percentile(recent.iter().map(|q| q.ms).collect(), 0.5),
            queue_p95_ms: percentile(recent.iter().filter(|q| !q.wake).map(|q| q.ms).collect(), 0.95),
            queue_last_ms: recent.last().map(|q| q.ms),
            queue_rising: trend > 10.,
            queue_falling: trend < -10.,
            delivered_kbps: self.delivered(),
            burst_kbps: std::mem::take(&mut self.bursts),
            late_share: share(recent.iter().map(|q| q.late)),
            decode_p95_ms: percentile(self.decodes.iter().map(|&(_, ms)| ms).collect(), 0.95),
            replaced_share: share(self.shown.iter().map(|&(_, replaced)| replaced)),
        }
    }

    fn apply(&mut self, step: SignalStep) -> Option<TierSignals> {
        match step {
            SignalStep::Frame(f) => self.frame(&f),
            SignalStep::Decoded(d) => {
                self.decodes.push((d.at, d.ms));
                self.prune(d.at);
            }
            SignalStep::Shown(s) => {
                self.shown.push((s.at, s.replaced));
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

/// Replay `{steps}` in the supplied order; return one measurement object per `take`.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    #[derive(Deserialize)]
    #[serde(deny_unknown_fields)]
    struct Timeline {
        steps: Vec<SignalStep>,
    }
    super::project(json, "screen_tier_signals: invalid input", |q: Timeline| {
        let mut receiver = ReceiverSignals::default();
        q.steps
            .into_iter()
            .filter_map(|s| receiver.apply(s))
            .collect::<Vec<_>>()
    })
}
