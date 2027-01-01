//! Relative time classification, independent of language and of the device's time zone database.

#![forbid(unsafe_code)]

use std::borrow::Cow;
use std::fmt::Write;

use crate::projection_input::Record;
use crate::state::{days_in_month, utc_timestamp};
use crate::turns::civil_from_days;
use serde::{Deserialize, Serialize};

const SECOND: i128 = 1_000_000_000;
const INVALID: &str = "time_rule: invalid instant or calendar";

#[derive(Debug, Eq, PartialEq, Serialize)]
#[serde(tag = "form", rename_all = "snake_case")]
pub enum TimeForm {
    JustNow,
    Minutes { count: u8 },
    Hours { count: u8 },
    Date { date: String, shows_year: bool },
}

#[derive(Clone, Copy, Debug, Deserialize, Eq, PartialEq)]
pub struct LocalDay(pub u16, pub u8, pub u8);

impl LocalDay {
    fn checked(self) -> Option<Self> {
        let Self(year, month, day) = self;
        (year <= 9999 && (1..=days_in_month(year.into(), month.into())).contains(&day)).then_some(self)
    }

    fn at_offset(ns: i128, minutes: i16) -> Option<Self> {
        if !(-1439..=1439).contains(&minutes) {
            return None;
        }
        let days = (ns + i128::from(minutes) * 60 * SECOND).div_euclid(86_400 * SECOND);
        let (y, m, d) = civil_from_days(days);
        Self(y.try_into().ok()?, m as u8, d as u8).checked()
    }
}

#[derive(Debug, Deserialize)]
#[serde(tag = "source", rename_all = "snake_case", deny_unknown_fields)]
pub enum Calendar {
    /// Both timestamps already carry the viewing zone's offsets at their respective instants.
    Timestamps {},
    /// A fixed offset east of UTC, independent of the offsets in the wire timestamps.
    Offset { minutes: i16 },
    /// Host-resolved days, including zones with daylight saving or historical offset changes.
    Local { at: LocalDay, now: LocalDay },
}

pub fn classify(at: &str, now: &str, calendar: &Calendar) -> Option<TimeForm> {
    let start = utc_timestamp(at)?;
    let end = utc_timestamp(now)?;
    // Validate the supplied calendar even for future instants. The wire days have
    // already passed the RFC 3339 parser and are canonical YYYY-MM-DD strings.
    let days = match *calendar {
        Calendar::Timestamps {} => None,
        Calendar::Offset { minutes } => {
            Some((LocalDay::at_offset(start, minutes)?, LocalDay::at_offset(end, minutes)?))
        }
        Calendar::Local { at, now } => Some((at.checked()?, now.checked()?)),
    };
    let elapsed = end - start;
    if elapsed < 0 {
        return Some(TimeForm::JustNow);
    }
    if let Some((day, today)) = days {
        if day != today {
            let LocalDay(y, m, d) = day;
            let mut date = String::with_capacity(10);
            write!(date, "{y:04}-{m:02}-{d:02}").expect("writing to a string");
            return Some(TimeForm::Date {
                date,
                shows_year: y != today.0,
            });
        }
    } else if at[..10] != now[..10] {
        return Some(TimeForm::Date {
            date: at[..10].to_owned(),
            shows_year: at[..4] != now[..4],
        });
    }
    if elapsed < 45 * SECOND {
        return Some(TimeForm::JustNow);
    }
    // Round each unit from elapsed time, not from an already rounded smaller unit.
    let rounded = |seconds| (elapsed + seconds * SECOND / 2) / (seconds * SECOND);
    let minutes = rounded(60);
    Some(if minutes < 60 {
        TimeForm::Minutes { count: minutes as u8 }
    } else {
        TimeForm::Hours {
            count: rounded(3600).min(23) as u8,
        }
    })
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Input<'a> {
    #[serde(borrow)]
    at: Cow<'a, str>,
    #[serde(borrow)]
    now: Cow<'a, str>,
    calendar: Record<Calendar>,
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let input: Record<Input> = serde_json::from_str(json).map_err(|_| INVALID)?;
    let form = classify(&input.at, &input.now, &input.calendar).ok_or(INVALID)?;
    serde_json::to_string(&form).map_err(|_| "time_rule: invalid result")
}
