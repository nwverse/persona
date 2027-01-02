//! Deterministic tier decisions on caller-supplied times (seconds). A helper report
//! has no reply; every other step has one, including an explicit null for no change.

use super::ladder::{Bias, Codec, Display, Ladder, STEPS, Tier};
use super::signals::TierSignals;
use super::{number, optional_number};
use crate::projection_input::{Record, word};
use serde::{Deserialize, Serialize};

const EARLY_SECONDS: f64 = 10.;
const EARLY_WINDOW: f64 = 3.;
const STABLE_WINDOW: f64 = 8.;
const QUIET_MS: f64 = 50.;
const DOWN_MS: f64 = 150.;
const BURST_PROOFS: u8 = 3;

#[derive(Deserialize)]
#[serde(rename_all = "lowercase")]
enum RouteKind {
    Lan,
    // Both direct route spellings use the measured RTT, never a provider-specific rule.
    #[serde(rename = "ipv6", alias = "tailscale")]
    Direct,
    Relay,
}

#[derive(Deserialize)]
#[serde(rename_all = "lowercase")]
enum Medium {
    Wifi,
    Cellular,
    Wired,
    Other,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct Route {
    #[serde(deserialize_with = "word")]
    kind: RouteKind,
    #[serde(deserialize_with = "word")]
    via: Medium,
    #[serde(default, deserialize_with = "optional_number")]
    min_rtt_ms: Option<f64>,
    #[serde(default, deserialize_with = "optional_number")]
    srtt_ms: Option<f64>,
}

impl Route {
    fn rung(&self) -> usize {
        match self.kind {
            RouteKind::Lan => 0,
            RouteKind::Direct => {
                if self.min_rtt_ms.or(self.srtt_ms).is_some_and(|ms| ms < 30.) {
                    0
                } else {
                    1
                }
            }
            RouteKind::Relay => match self.via {
                Medium::Cellular => 2,
                Medium::Wifi | Medium::Wired | Medium::Other => 1,
            },
        }
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct PolicyInit {
    display: Record<Display>,
    #[serde(deserialize_with = "word")]
    bias: Bias,
    cap_kbps: i32,
    max_fps: i32,
    #[serde(default, deserialize_with = "optional_number")]
    max_scale: Option<f64>,
    #[serde(deserialize_with = "Option::deserialize")]
    link: Option<Record<Route>>,
    remembered: Option<i32>,
    #[serde(deserialize_with = "number")]
    now: f64,
}

#[derive(Clone, Copy, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct HelperTiming {
    target_kbps: Option<u32>,
    kbps: u32,
    skipped: Option<u32>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Tick {
    signals: Record<TierSignals>,
    #[serde(deserialize_with = "number")]
    now: f64,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PathChange {
    to: Record<Route>,
    #[serde(deserialize_with = "number")]
    now: f64,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct SetBias {
    #[serde(deserialize_with = "word")]
    bias: Bias,
    #[serde(deserialize_with = "number")]
    now: f64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
struct SetBudget {
    cap_kbps: i32,
    max_fps: i32,
    #[serde(default, deserialize_with = "optional_number")]
    max_scale: Option<f64>,
    #[serde(deserialize_with = "number")]
    now: f64,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
enum PolicyStep {
    Helper(Record<HelperTiming>),
    Tick(Record<Tick>),
    Path(Record<PathChange>),
    SetBias(Record<SetBias>),
    SetBudget(Record<SetBudget>),
}

#[derive(Clone, Copy, Serialize)]
#[serde(rename_all = "snake_case")]
enum TierReason {
    Start,
    LinkSlowed,
    LinkSteady,
    NetworkChanged,
    PhoneWarm,
    PhoneBehind,
    Choice,
}

#[derive(Clone, Copy, Serialize)]
#[serde(rename_all = "camelCase")]
struct Change {
    index: usize,
    #[serde(flatten)]
    tier: Tier,
    reason: TierReason,
    target_kbps: u32,
}

#[derive(Clone, Copy, PartialEq)]
struct Budget {
    cap_kbps: i32,
    max_fps: i32,
    max_scale: Option<f64>,
}

impl Budget {
    fn tiers(self, display: Display, bias: Bias) -> Ladder {
        let mut tiers = display.make(bias, self.cap_kbps, self.max_fps, Codec::Hevc);
        if let Some(limit) = self.max_scale {
            tiers.retain_or_last(|t| t.pixels_per_point <= limit + 1e-9);
        }
        tiers
    }

    fn index_for(self, tiers: &[Tier], display: Display, bias: Bias, route: Option<&Route>) -> usize {
        let rung = route.map_or(1, Route::rung);
        let rate = display.reference_rate(bias, rung, self.max_fps, self.max_scale);
        tiers
            .iter()
            .position(|t| t.pixel_rate() <= rate)
            .unwrap_or(tiers.len() - 1)
    }
}

#[derive(Default)]
struct Calm {
    since: Option<f64>,
    heaviest_sent: Option<u32>,
    motion_kbps: u32,
    bursts: u8,
    burst_kbps: Option<u32>,
}

impl Calm {
    fn observe(&mut self, helper: Option<HelperTiming>, bursts: &[f64], floor: u32) {
        if let Some(h) = helper {
            self.heaviest_sent = Some(self.heaviest_sent.unwrap_or(0).max(h.kbps));
            let sent = f64::from(h.kbps);
            if h.target_kbps.is_some_and(|target| sent >= 0.8 * f64::from(target)) && sent >= 1.25 * f64::from(floor) {
                self.motion_kbps = self.motion_kbps.max(h.kbps);
            }
        }
        for &b in bursts {
            if b >= 1.5 * f64::from(floor) {
                self.bursts = (self.bursts + 1).min(BURST_PROOFS);
                self.burst_kbps = Some(self.burst_kbps.unwrap_or(u32::MAX).min((b / 1.5) as u32));
            }
        }
    }

    fn proven_rate(&self, elapsed: f64, wait: f64, floor: u32) -> Option<u32> {
        if elapsed < wait {
            return None;
        }
        let burst = self.burst_kbps.filter(|_| self.bursts >= BURST_PROOFS).unwrap_or(0);
        let proven = burst.max(self.motion_kbps);
        if proven > 0 {
            return Some(proven);
        }
        // Light content may never fill a frame. It needs two windows and an actual report.
        (elapsed >= 2. * wait && self.heaviest_sent.is_some_and(|v| v <= floor / 2)).then_some(floor)
    }
}

struct TierPolicy {
    display: Display,
    bias: Bias,
    budget: Budget,
    tiers: Ladder,
    last: Change,
    short_until: f64,
    last_down: Option<(f64, f64)>,
    emergency_since: Option<f64>,
    behind_since: Option<f64>,
    calm: Calm,
    windows: [f64; STEPS],
    last_up: Option<(f64, usize)>,
    tier_since: f64,
    helper: Option<HelperTiming>,
    helper_at: Option<f64>,
}

impl TierPolicy {
    fn new(init: &PolicyInit) -> Self {
        let display = *init.display;
        let bias = init.bias;
        let budget = Budget {
            cap_kbps: init.cap_kbps,
            max_fps: init.max_fps,
            max_scale: init.max_scale,
        };
        let tiers = budget.tiers(display, bias);
        let index = match init.remembered {
            Some(i) => (i.max(0) as usize).min(tiers.len() - 1),
            None => budget.index_for(&tiers, display, bias, init.link.as_deref()),
        };
        let tier = tiers[index];
        Self {
            display,
            bias,
            budget,
            tiers,
            last: Change {
                index,
                tier,
                reason: TierReason::Start,
                target_kbps: tier.min_kbps,
            },
            short_until: init.now + EARLY_SECONDS,
            last_down: None,
            emergency_since: None,
            behind_since: None,
            calm: Calm::default(),
            windows: [0.; STEPS],
            last_up: None,
            tier_since: init.now,
            helper: None,
            helper_at: None,
        }
    }

    fn move_to(&mut self, index: usize, target: u32, reason: TierReason, now: f64) -> Change {
        let tier = self.tiers[index];
        self.tier_since = now;
        self.calm = Calm::default();
        self.behind_since = None;
        self.last = Change {
            index,
            tier,
            reason,
            target_kbps: target.clamp(tier.min_kbps, tier.max_kbps),
        };
        self.last
    }

    fn rebuild(&mut self, reason: TierReason, now: f64) -> Change {
        let old = self.last.tier;
        let rate = self
            .helper
            .and_then(|h| h.target_kbps)
            .unwrap_or(self.last.target_kbps)
            .max(old.min_kbps);
        self.tiers = self.budget.tiers(self.display, self.bias);
        self.windows.fill(0.);
        self.last_up = None;
        let index = self
            .tiers
            .iter()
            .position(|t| t.min_kbps <= rate && t.pixel_rate() <= old.pixel_rate())
            .unwrap_or(self.tiers.len() - 1);
        self.move_to(index, rate, reason, now)
    }

    fn down(&mut self, index: usize, delivered: Option<f64>, queue: f64, reason: TierReason, now: f64) -> Change {
        let current = self.last.index;
        if self.last_up.is_some_and(|(at, into)| into == current && now - at < 15.) {
            self.windows[current] = (self.windows[current].max(STABLE_WINDOW) * 2.).min(60.);
        }
        self.last_down = Some((now, queue));
        self.emergency_since = None;
        let target = delivered.map_or(self.tiers[index].min_kbps, |v| (0.85 * v) as u32);
        self.move_to(index, target, reason, now)
    }

    fn tick(&mut self, s: &TierSignals, now: f64) -> Option<Change> {
        // The bitrate is evidence only once. Skips stay fresh for 1.25 s after the
        // first tick; the target remains available for floor and rebuild decisions.
        let fresh = self.helper.filter(|_| self.helper_at.is_none());
        if fresh.is_some() {
            self.helper_at = Some(now);
        }
        let skipping =
            self.helper.and_then(|h| h.skipped).unwrap_or(0) > 0 && self.helper_at.is_some_and(|at| now - at < 1.25);
        let Change { index, tier, .. } = self.last;
        let queue = s.queue_p50_ms.unwrap_or(0.);
        let backlog = s.queue_last_ms.unwrap_or(queue) > QUIET_MS;
        let emergency = if backlog && (queue > 400. || (skipping && queue > DOWN_MS)) {
            now - *self.emergency_since.get_or_insert(now) >= 0.25
        } else {
            self.emergency_since = None;
            false
        };
        let exhausted = self
            .helper
            .and_then(|h| h.target_kbps)
            .is_some_and(|target| f64::from(target) <= 1.15 * f64::from(tier.min_kbps));
        let fits = |t: &Tier| s.delivered_kbps.is_some_and(|v| f64::from(t.min_kbps) <= 0.8 * v);
        let can_down = self.last_down.is_none_or(|(at, then)| {
            (now - at >= 1. && !s.queue_falling) || (s.queue_rising && queue > 2. * then + 100.)
        });
        if (emergency || (backlog && queue > DOWN_MS && exhausted))
            && !fits(&tier)
            && can_down
            && index + 1 < self.tiers.len()
        {
            let next = if s.delivered_kbps.is_none() {
                index + 1
            } else {
                (index + 1..self.tiers.len())
                    .find(|&i| fits(&self.tiers[i]))
                    .unwrap_or(self.tiers.len() - 1)
            };
            return Some(self.down(next, s.delivered_kbps, queue, TierReason::LinkSlowed, now));
        }

        let interval = 1000. / f64::from(tier.fps);
        let behind =
            s.decode_p95_ms.is_some_and(|ms| ms > 1.5 * interval) || s.replaced_share.is_some_and(|v| v > 1. / 3.);
        if behind {
            if now - *self.behind_since.get_or_insert(now) >= 2.
                && let Some(slower) = (index + 1..self.tiers.len()).find(|&i| self.tiers[i].fps < tier.fps)
            {
                return Some(self.down(slower, s.delivered_kbps, queue, TierReason::PhoneBehind, now));
            }
        } else {
            self.behind_since = None;
        }

        if s.frames > 0 && (s.queue_p95_ms.unwrap_or(0.) >= QUIET_MS || skipping || behind) {
            self.calm = Calm::default();
            return None;
        }
        let elapsed = now - *self.calm.since.get_or_insert(now);
        if self.last_up.is_some_and(|(_, into)| into == index) && now - self.tier_since >= 120. {
            self.windows[index] = 0.;
        }
        let next = index.checked_sub(1)?;
        let floor = self.tiers[next].min_kbps;
        self.calm.observe(fresh, &s.burst_kbps, floor);
        let base = if now < self.short_until {
            EARLY_WINDOW
        } else {
            STABLE_WINDOW
        };
        let target = self.calm.proven_rate(elapsed, base.max(self.windows[next]), floor)?;
        self.last_up = Some((now, next));
        Some(self.move_to(next, target, TierReason::LinkSteady, now))
    }

    fn path(&mut self, change: &PathChange) -> Option<Change> {
        self.calm = Calm::default();
        self.short_until = change.now + EARLY_SECONDS;
        let start = self
            .budget
            .index_for(&self.tiers, self.display, self.bias, Some(&change.to));
        (start > self.last.index).then(|| {
            self.move_to(
                start,
                self.tiers[start].min_kbps,
                TierReason::NetworkChanged,
                change.now,
            )
        })
    }

    fn set_budget(&mut self, b: &SetBudget) -> Option<Change> {
        let budget = Budget {
            cap_kbps: b.cap_kbps,
            max_fps: b.max_fps,
            max_scale: b.max_scale,
        };
        if self.budget == budget {
            return None;
        }
        let reason = if budget.max_fps < self.budget.max_fps {
            TierReason::PhoneWarm
        } else {
            TierReason::NetworkChanged
        };
        self.budget = budget;
        Some(self.rebuild(reason, b.now))
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Timeline {
    init: Record<PolicyInit>,
    steps: Vec<PolicyStep>,
}

#[derive(Serialize)]
struct Decisions {
    start: Change,
    changes: Vec<Option<Change>>,
}

fn replay(q: Timeline) -> (Decisions, usize) {
    let mut policy = TierPolicy::new(&q.init);
    let start = policy.last;
    let mut changes = Vec::with_capacity(q.steps.len());
    let mut estimate = 224;
    for step in q.steps {
        let change = match step {
            PolicyStep::Helper(h) => {
                policy.helper = Some(*h);
                policy.helper_at = None;
                continue;
            }
            PolicyStep::Tick(t) => policy.tick(&t.signals, t.now),
            PolicyStep::Path(p) => policy.path(&p),
            PolicyStep::SetBias(b) => (policy.bias != b.bias).then(|| {
                policy.bias = b.bias;
                policy.rebuild(TierReason::Choice, b.now)
            }),
            PolicyStep::SetBudget(b) => policy.set_budget(&b),
        };
        estimate += if change.is_some() { 192 } else { 5 };
        changes.push(change);
    }
    (Decisions { start, changes }, estimate)
}

/// Replay `{init, steps}` and return `{start, changes}` without any internal policy state.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    super::project(json, "screen_tier_policy: invalid input", replay)
}
