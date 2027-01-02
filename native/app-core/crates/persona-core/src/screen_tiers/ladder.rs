//! Quality steps before and after the display and encoding limits are applied.

use crate::projection_input::word;
use serde::{Deserialize, Serialize};

const MIN_KBPS: u32 = 200;
const MAX_KBPS: u32 = 50_000;
pub(super) const STEPS: usize = 5;

#[derive(Clone, Copy, Deserialize, PartialEq)]
#[serde(rename_all = "lowercase")]
pub(super) enum Bias {
    Auto,
    Sharper,
    Smoother,
}

impl Bias {
    fn steps(self) -> [(f64, i32); STEPS] {
        match self {
            Self::Auto => [(2., 60), (1.5, 60), (1.5, 30), (1., 30), (1., 15)],
            Self::Sharper => [(2., 60), (2., 30), (2., 15), (1.5, 15), (1., 15)],
            Self::Smoother => [(2., 60), (1.5, 60), (1., 60), (1., 30), (1., 15)],
        }
    }
}

#[derive(Clone, Copy, Default, Deserialize)]
#[serde(try_from = "String")]
pub(super) enum Codec {
    #[default]
    Hevc,
    H264,
}

impl TryFrom<String> for Codec {
    type Error = &'static str;

    fn try_from(value: String) -> Result<Self, Self::Error> {
        match value.to_ascii_lowercase().as_str() {
            "hevc" => Ok(Self::Hevc),
            "h264" => Ok(Self::H264),
            _ => Err("unknown codec"),
        }
    }
}

#[derive(Clone, Copy, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub(super) struct Display {
    points: [i32; 2],
    pixels: [i32; 2],
    max_size: i32,
}

#[derive(Clone, Copy, Serialize)]
#[serde(rename_all = "camelCase")]
pub(super) struct Tier {
    scale: f64,
    pub fps: i32,
    width: i32,
    height: i32,
    pub min_kbps: u32,
    pub max_kbps: u32,
    pub pixels_per_point: f64,
}

impl Tier {
    pub fn pixel_rate(self) -> f64 {
        f64::from(self.width) * f64::from(self.height) * f64::from(self.fps)
    }
}

impl Display {
    fn size(self, scale: f64) -> [i32; 2] {
        let [width, height] = if self.points.iter().all(|&v| v > 0) {
            let s = scale.clamp(0.25, 4.0);
            std::array::from_fn(|i| ((f64::from(self.points[i]) * s).round() as i32).min(self.pixels[i].max(1)))
        } else {
            self.pixels
        };
        if width <= 0 || height <= 0 {
            return [2, 2];
        }
        let even = |v: i32| (v & !1).max(2);
        let long = width.max(height);
        let cap = self.max_size;
        if cap <= 0 || long <= cap {
            return [even(width), even(height)];
        }
        // Round the short side by integer division *before* clearing the low bit on either side.
        let short = (i64::from(width.min(height)) * i64::from(cap) + i64::from(long / 2)) / i64::from(long);
        if width >= height {
            [even(cap), even(short as i32)]
        } else {
            [even(short as i32), even(cap)]
        }
    }

    // A route selects a step before duplicate sizes or unaffordable tiers disappear.
    pub fn reference_rate(self, bias: Bias, rung: usize, max_fps: i32, max_scale: Option<f64>) -> f64 {
        let (scale, fps) = bias.steps()[rung];
        let [width, height] = self.size(scale.min(max_scale.unwrap_or(scale)));
        f64::from(width) * f64::from(height) * f64::from(max_fps.clamp(1, fps))
    }

    pub fn make(self, bias: Bias, cap_kbps: i32, max_fps: i32, codec: Codec) -> Vec<Tier> {
        let cap = if cap_kbps <= 0 {
            MAX_KBPS
        } else {
            (cap_kbps as u32).clamp(MIN_KBPS, MAX_KBPS)
        };
        // Both codecs currently use the same bits per pixel per frame.
        let (floor, ceiling) = match codec {
            Codec::Hevc | Codec::H264 => (0.02, 0.08),
        };
        let mut tiers = Vec::<Tier>::with_capacity(STEPS);
        for (scale, step_fps) in bias.steps() {
            let [width, height] = self.size(scale);
            let fps = max_fps.clamp(1, step_fps);
            if tiers.iter().any(|t| (t.width, t.height, t.fps) == (width, height, fps)) {
                continue;
            }
            let rate = f64::from(width) * f64::from(height) * f64::from(fps);
            let kbps = |bits: f64| (rate * bits / 1000.).round() as u32;
            let min_kbps = kbps(floor).max(MIN_KBPS);
            let max_kbps = kbps(ceiling).max(min_kbps).min(cap);
            let pixels_per_point = if self.points[0] > 0 {
                f64::from(width) / f64::from(self.points[0])
            } else {
                scale
            };
            tiers.push(Tier {
                scale,
                fps,
                width,
                height,
                min_kbps,
                max_kbps,
                pixels_per_point,
            });
        }
        // The last distinct step always survives, even if its calculated floor exceeds the cap.
        let last = tiers.last_mut().expect("each bias has at least one step");
        last.min_kbps = MIN_KBPS;
        tiers.retain(|t| t.min_kbps <= cap);
        tiers
    }
}

/// Return every distinct, affordable tier in best-first order, including the fallback tier.
pub fn project_json(json: &str) -> Result<String, &'static str> {
    #[derive(Deserialize)]
    #[serde(rename_all = "camelCase", deny_unknown_fields)]
    struct LadderInput {
        points: [i32; 2],
        pixels: [i32; 2],
        max_size: i32,
        #[serde(deserialize_with = "word")]
        bias: Bias,
        cap_kbps: i32,
        max_fps: i32,
        #[serde(default)]
        codec: Codec,
    }
    super::project(json, "screen_tier_ladder: invalid input", |q: LadderInput| {
        Display {
            points: q.points,
            pixels: q.pixels,
            max_size: q.max_size,
        }
        .make(q.bias, q.cap_kbps, q.max_fps, q.codec)
    })
}
