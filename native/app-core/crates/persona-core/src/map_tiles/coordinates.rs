//! The inclusion rectangles, cutouts and Krasovsky ellipsoid in web/src/lib/gcj02.ts.

use std::f64::consts::PI;

use serde::{Deserialize, Deserializer, Serialize, de::Error};
use serde_json::value::RawValue;

// West, south, east, north. Every edge is inclusive, with exclusions taking priority.
const INCLUDE: [[f64; 4]; 7] = [
    [79.4462, 42.8899, 96.33, 49.2204],
    [109.6872, 39.3742, 135.0002, 54.1415],
    [73.1246, 29.5297, 124.143255, 42.8899],
    [82.9684, 26.7186, 97.0352, 29.5297],
    [97.0253, 20.4986, 124.367395, 29.5297],
    [107.975793, 17.871542, 111.744104, 20.4986],
    [119.3, 21.8, 122.1, 25.4],
];
const EXCLUDE: [[f64; 4]; 5] = [
    [101.865234, 20.098899, 106.665039, 22.284305],
    [106.452637, 20.487448, 108.051758, 21.542627],
    [109.032715, 50.325122, 119.127197, 55.81731],
    [127.456055, 49.557533, 137.022705, 55.81731],
    [131.266479, 42.569264, 137.022705, 44.892162],
];
const A: f64 = 6_378_245.0;
const EE: f64 = 0.006_693_421_622_965_943;

// Parse the original decimal once. A one-ULP shift at a box edge changes the branch.
fn degrees<'de, D: Deserializer<'de>>(d: D) -> Result<f64, D::Error> {
    <&RawValue>::deserialize(d)?
        .get()
        .parse::<f64>()
        .ok()
        .filter(|n| n.is_finite())
        .ok_or_else(|| D::Error::custom("expected finite degrees"))
}

#[derive(Clone, Copy, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Point {
    #[serde(deserialize_with = "degrees")]
    lat: f64,
    #[serde(deserialize_with = "degrees")]
    lon: f64,
}

impl Point {
    pub(super) fn is_shifted(self) -> bool {
        let inside = |&[w, s, e, n]: &[f64; 4]| (w..=e).contains(&self.lon) && (s..=n).contains(&self.lat);
        !EXCLUDE.iter().any(inside) && INCLUDE.iter().any(inside)
    }

    pub(super) fn shift(self) -> Self {
        if !self.is_shifted() {
            return self;
        }
        self.shift_inside()
    }

    fn shift_inside(self) -> Self {
        let (x, y) = (self.lon - 105.0, self.lat - 35.0);
        let common = (20.0 * (6.0 * x * PI).sin() + 20.0 * (2.0 * x * PI).sin()) * 2.0 / 3.0;
        let mut lat = -100.0 + 2.0 * x + 3.0 * y + 0.2 * y * y + 0.1 * x * y + 0.2 * x.abs().sqrt();
        lat += common;
        lat += (20.0 * (y * PI).sin() + 40.0 * (y / 3.0 * PI).sin()) * 2.0 / 3.0;
        lat += (160.0 * (y / 12.0 * PI).sin() + 320.0 * (y * PI / 30.0).sin()) * 2.0 / 3.0;
        let mut lon = 300.0 + x + 2.0 * y + 0.1 * x * x + 0.1 * x * y + 0.1 * x.abs().sqrt();
        lon += common;
        lon += (20.0 * (x * PI).sin() + 40.0 * (x / 3.0 * PI).sin()) * 2.0 / 3.0;
        lon += (150.0 * (x / 12.0 * PI).sin() + 300.0 * (x / 30.0 * PI).sin()) * 2.0 / 3.0;
        let rad = self.lat / 180.0 * PI;
        let sin = rad.sin();
        let m = 1.0 - EE * sin * sin;
        let s = m.sqrt();
        Self {
            lat: self.lat + lat * 180.0 / (A * (1.0 - EE) / (m * s) * PI),
            lon: self.lon + lon * 180.0 / (A / s * rad.cos() * PI),
        }
    }

    pub(super) fn unshift(self) -> Self {
        if !self.is_shifted() {
            return self;
        }
        let mut point = self;
        // Only the initial point has already passed the inclusion test. A correction can cross an edge.
        for i in 0..10 {
            let shifted = if i == 0 { point.shift_inside() } else { point.shift() };
            let (lat, lon) = (self.lat - shifted.lat, self.lon - shifted.lon);
            point.lat += lat;
            point.lon += lon;
            if lat.abs() < 1e-8 && lon.abs() < 1e-8 {
                break;
            }
        }
        point
    }
}
