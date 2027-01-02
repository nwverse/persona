//! Replay an already-known readiness snapshot. No probing, configuration values or client-side overrides.

use serde::{Deserialize, Serialize};

use crate::projection_input::{encode_sized, replay_record};

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Snapshot {
    model_configured: bool,
    launcher_installed: bool,
    hub_online: bool,
    push_enabled: bool,
    channel_connected: bool,
    work_queued: bool,
}

// Variant order is the severity order, independent of row order.
#[derive(Clone, Copy, Eq, Ord, PartialEq, PartialOrd, Serialize)]
#[serde(rename_all = "snake_case")]
enum Severity {
    Ok,
    Degraded,
    Blocked,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Capability {
    Model,
    Launcher,
    Hub,
    Push,
    Channel,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Reason {
    NoModel,
    NoLauncher,
    HubOffline,
    PushDisabled,
    NoChannel,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Step {
    ConfigureModel,
    InstallLauncher,
    ReconnectHub,
    EnablePush,
    ConnectChannel,
}

#[derive(Serialize)]
struct Row {
    id: Capability,
    state: Severity,
    #[serde(skip_serializing_if = "Option::is_none")]
    code: Option<Reason>,
    #[serde(skip_serializing_if = "Option::is_none")]
    next: Option<Step>,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    queued: bool,
}

#[derive(Serialize)]
struct Report {
    version: u8,
    state: Severity,
    capabilities: [Row; 5],
}

impl Snapshot {
    fn row(&self, id: Capability) -> Row {
        use Severity::{Blocked, Degraded};
        let (ready, failure, code, next) = match id {
            Capability::Model => (self.model_configured, Blocked, Reason::NoModel, Step::ConfigureModel),
            Capability::Launcher => (
                self.launcher_installed,
                Blocked,
                Reason::NoLauncher,
                Step::InstallLauncher,
            ),
            Capability::Hub => (self.hub_online, Degraded, Reason::HubOffline, Step::ReconnectHub),
            Capability::Push => (self.push_enabled, Degraded, Reason::PushDisabled, Step::EnablePush),
            Capability::Channel => (
                self.channel_connected,
                Degraded,
                Reason::NoChannel,
                Step::ConnectChannel,
            ),
        };
        Row {
            queued: matches!(id, Capability::Hub) && !ready && self.work_queued,
            id,
            state: if ready { Severity::Ok } else { failure },
            code: (!ready).then_some(code),
            next: (!ready).then_some(next),
        }
    }

    fn report(&self) -> Report {
        use Capability::{Channel, Hub, Launcher, Model, Push};
        let capabilities = [Model, Launcher, Hub, Push, Channel].map(|id| self.row(id));
        Report {
            version: 1,
            state: capabilities.iter().map(|row| row.state).max().unwrap_or(Severity::Ok),
            capabilities,
        }
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "capability_matrix: invalid input";
    let snapshot: Snapshot = replay_record(json).ok_or(INVALID)?;
    let report = snapshot.report();
    // Five fixed rows. Each unavailable capability adds a reason and a next step.
    let estimate = report
        .capabilities
        .iter()
        .map(|row| 56 * usize::from(row.code.is_some()) + 14 * usize::from(row.queued))
        .sum::<usize>();
    encode_sized(&report, 192 + estimate).ok_or(INVALID)
}
