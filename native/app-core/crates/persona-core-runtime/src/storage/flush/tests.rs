use super::*;
use std::sync::mpsc::channel;

fn save(i: usize) -> Action {
    Action::SaveLaunch {
        scope: String::new(),
        snapshot: LaunchSnapshot {
            sessions_json: format!("[{i:03}]"),
            saved_at_unix: i as i64,
            ..Default::default()
        },
    }
}

fn queue(actions: &[Action]) -> Receiver<Message> {
    let (tx, rx) = channel();
    for action in actions {
        tx.send(Message::Action(wire::encode(action))).unwrap();
    }
    tx.send(Message::Stop).unwrap();
    rx
}

#[test]
fn only_a_bounded_prefix_ending_in_a_flush_shares_one_commit() {
    let mut launch = Throttle::default();
    let Action::SaveLaunch { snapshot, .. } = save(0) else {
        unreachable!()
    };
    launch.save(None, snapshot);
    let actions: Vec<_> = (1..=40).flat_map(|i| [save(i), Action::FlushStorage]).collect();
    let rx = queue(&actions);
    let mut ahead = VecDeque::new();
    let result = commit("", &mut launch, None, &rx, &mut ahead, |s| {
        assert_eq!(s.saved_at_unix, 31);
        true
    });
    assert_eq!(result, Some(Ok(62)));
    assert!(launch.pending().is_none());
    let Message::Action(bytes) = ahead.pop_front().unwrap() else {
        unreachable!()
    };
    assert_eq!(wire::decode::<Action>(&bytes).unwrap(), save(32));
    assert!(ahead.is_empty());
    assert_eq!(rx.try_iter().count(), 18); // 17 actions and Stop
}

#[test]
fn a_parent_sync_failure_never_republishes_an_older_snapshot_on_retry() {
    // Model an atomic rename visible to readers, followed by a failed parent sync. Force each
    // possible number of failed attempts before recovery, with a restore behind the last flush.
    for n in 2..=8 {
        for failed in 1..n {
            let mut actions: Vec<_> = (0..n).flat_map(|i| [save(i), Action::FlushStorage]).collect();
            actions.push(Action::RestoreLaunch { scope: String::new() });
            let rx = queue(&actions);
            let mut ahead = VecDeque::new();
            let mut launch = Throttle::default();
            let mut published = Vec::new();
            loop {
                let Message::Action(bytes) = ahead.pop_front().unwrap_or_else(|| rx.recv().unwrap()) else {
                    panic!("lost restore")
                };
                let mut write = |s: &LaunchSnapshot| {
                    published.push(s.saved_at_unix);
                    published.len() > failed
                };
                match wire::decode(&bytes).unwrap() {
                    Action::SaveLaunch { snapshot, .. } => launch.save(None, snapshot),
                    Action::FlushStorage => {
                        if commit("", &mut launch, None, &rx, &mut ahead, &mut write).is_none()
                            && launch.ready(None, true).is_some_and(write)
                        {
                            launch.saved();
                        }
                    }
                    Action::RestoreLaunch { .. } => break,
                    _ => unreachable!(),
                }
            }
            assert_eq!(published, vec![(n - 1) as i64; failed + 1]);
            assert!(launch.pending().is_none());
        }
    }
}

#[derive(Debug, Default, Eq, PartialEq)]
struct Observations {
    reads: Vec<Option<LaunchSnapshot>>,
    rejected: usize,
    disk: Option<LaunchSnapshot>,
    pending: Option<LaunchSnapshot>,
}

// Compare execution to a serial worker. A write may fail until the filesystem recovers. Every
// failure must consume just that flush; no restore, clock change or unpair may see a later save.
fn replay(actions: &[Action], batch: bool, mut failures: usize) -> Observations {
    let rx = queue(actions);
    let mut ahead = VecDeque::new();
    let mut launch = Throttle::default();
    let mut observed = Observations::default();
    let mut now = None;
    let mut paired = true;
    let mut processed = 0;
    while let Some(message) = ahead.pop_front().or_else(|| rx.recv().ok()) {
        let Message::Action(bytes) = message else { break };
        processed += 1;
        let mut write = |s: &LaunchSnapshot| {
            if failures > 0 {
                failures -= 1;
                false
            } else {
                observed.disk = Some(s.clone());
                true
            }
        };
        match wire::decode(&bytes).unwrap() {
            Action::SaveLaunch { scope, snapshot } if paired && scope.is_empty() => launch.save(now, snapshot),
            Action::RestoreLaunch { .. } => observed.reads.push(observed.disk.clone().filter(|_| paired)),
            Action::RemoveScope { .. } => {
                launch = Throttle::default();
                paired = false;
            }
            Action::Tick { now_unix } => {
                now = Some(now_unix);
                if launch.ready(now, false).is_some_and(write) {
                    launch.saved();
                }
            }
            Action::FlushStorage => {
                if batch && let Some(result) = commit("", &mut launch, now, &rx, &mut ahead, &mut write) {
                    match result {
                        Ok(extra) => processed += extra,
                        Err(()) => observed.rejected += 1,
                    }
                } else if let Some(s) = launch.ready(now, true) {
                    if write(s) {
                        launch.saved();
                    } else {
                        observed.rejected += 1;
                    }
                }
            }
            _ => (),
        }
    }
    assert_eq!(processed, actions.len());
    observed.pending = launch.pending().cloned();
    observed
}

#[test]
fn bounded_backlogs_match_serial_flushes_at_every_observation() {
    for mut seed in 0..7_usize.pow(4) {
        let mut actions = vec![save(0), Action::FlushStorage];
        for i in 1..=4 {
            actions.push(match seed % 7 {
                0 => save(i),
                1 => Action::FlushStorage,
                2 => Action::RestoreLaunch { scope: String::new() },
                3 => Action::Tick {
                    now_unix: i as i64 * 100,
                },
                4 => Action::RemoveScope { id: String::new() },
                5 => Action::SaveLaunch {
                    scope: "other".into(),
                    snapshot: LaunchSnapshot::default(),
                },
                _ => Action::SaveLaunch {
                    scope: String::new(),
                    snapshot: LaunchSnapshot::default(),
                },
            });
            seed /= 7;
        }
        for initial_tick in [false, true] {
            if initial_tick {
                actions.insert(0, Action::Tick { now_unix: 50 });
            }
            for failures in [0, 1, 2, usize::MAX] {
                assert_eq!(
                    replay(&actions, true, failures),
                    replay(&actions, false, failures),
                    "{actions:?}, {failures}"
                );
            }
        }
    }
}
