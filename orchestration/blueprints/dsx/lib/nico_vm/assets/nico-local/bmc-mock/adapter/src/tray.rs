// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//! The AC power cycle of the compute tray, for a host BMC whose DPUs are separate VMs.
//!
//! The vm-bmc-virsh shim reaches only this BMC's own power target, so the BMC
//! can neither power off the DPUs that share its tray nor see their power
//! state. Where something outside the BMC powers a tray's DPUs off when their
//! host stops, the BMC can serve the cycle by keeping the host off long enough
//! for that to happen: it answers the request a settle time after the host is
//! off. The settle time is an assumption about that other party, not a check.
//!
//! When the settle time is over the BMC powers the host on again, as a server
//! set to power on when AC power returns does, and then answers. The power-on
//! is the BMC's ordinary one, so the event log records it and whatever starts
//! the tray's DPUs with their host does so here too. A client that only waits
//! for the server to come back needs no power-on of its own.
//!
//! A client that gives up on its request and sends it again must not get a
//! second cycle. The backend serves one cycle at a time and makes the next
//! request wait, so a repeated request gets here only when the cycle it
//! overlapped is over. It is told apart by when it reached the BMC
//! ([`ARRIVAL`]): a request that arrived before that cycle's power-on was sent
//! belongs to that cycle. It is answered at once, with no second settle time
//! and no second power-on, and the power-on already sent runs as soon as the
//! backend is free. A request that arrived later is a cycle of its own.

use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::time::Duration;

use axum::extract::Request;
use axum::http::Method;
use axum::middleware::Next;
use axum::response::Response;
use bmc_mock::ActionError;
use tokio::time::Instant;

tokio::task_local! {
    /// When the request being served reached the BMC. [`note_arrival`] sets it
    /// around an AC power cycle request; the backend runs the cycle inside
    /// that request, so [`TraySettle::cycle`] reads it there.
    pub(crate) static ARRIVAL: Instant;
}

/// HPE iLO's OEM system reset action, which carries the AC power cycle.
const HPE_SYSTEM_RESET_ACTION: &str = "/Actions/Oem/Hpe/HpeComputerSystemExt.SystemReset";

/// A layer for the BMC's Redfish router: notes when an AC power cycle request
/// (HPE `AuxCycle`) reached the BMC. The backend may make the request wait for
/// an earlier cycle, so the time it starts to serve it says nothing about when
/// it arrived.
pub(crate) async fn note_arrival(request: Request, next: Next) -> Response {
    let is_cycle = request.method() == Method::POST
        && request.uri().path().ends_with(HPE_SYSTEM_RESET_ACTION);
    if !is_cycle {
        return next.run(request).await;
    }
    ARRIVAL.scope(Instant::now(), next.run(request)).await
}

/// Powers the host on the way a Redfish `On` does.
pub(crate) type PowerOn =
    Arc<dyn Fn() -> Pin<Box<dyn Future<Output = Result<(), ActionError>> + Send>> + Send + Sync>;

/// One cycle: when its settle time ends, and when the host's power-on was
/// sent for it, if it has been.
struct Cycle {
    deadline: Instant,
    power_on_sent: Option<Instant>,
}

pub(crate) struct TraySettle {
    delay: Duration,
    power_on: PowerOn,
    /// The cycle in progress or the last one.
    cycle: tokio::sync::Mutex<Option<Cycle>>,
}

impl TraySettle {
    pub(crate) fn new(delay: Duration, power_on: PowerOn) -> Self {
        Self {
            delay,
            power_on,
            cycle: tokio::sync::Mutex::new(None),
        }
    }

    /// Returns once the host has been off for the settle time and its power-on
    /// has been sent. The backend calls this after it forced the host off, and
    /// holds its other power commands, the next cycle included, until this
    /// returns.
    ///
    /// A request that arrived while an earlier cycle was running joins it: it
    /// waits for the rest of that settle time if there is any, and the
    /// power-on is sent once, by the first request to reach the end of the
    /// settle time. If every request of a cycle was abandoned before then, the
    /// first request that overlapped it sends the power-on when it gets here,
    /// without a new settle time. A power-on that is refused or fails is
    /// logged and leaves the host off: the cycle itself took place, and the
    /// client's own power-on still works.
    pub(crate) async fn cycle(&self) -> Result<(), ActionError> {
        let arrival = ARRIVAL.try_with(|arrival| *arrival).unwrap_or_else(|_| Instant::now());
        let deadline = {
            let mut cycle = self.cycle.lock().await;
            let now = Instant::now();
            match cycle.as_ref() {
                // In progress: wait for the rest of its settle time.
                Some(current) if current.deadline > now => current.deadline,
                // Over, and this request arrived before its power-on was sent.
                Some(current)
                    if current
                        .power_on_sent
                        .is_some_and(|sent| arrival < sent) =>
                {
                    tracing::info!(
                        "AC power cycle: a repeated request joined the cycle that has just ended"
                    );
                    return Ok(());
                }
                // Over with no power-on sent, and this request arrived during
                // its settle time: the host has been off that long already.
                Some(current) if current.power_on_sent.is_none() && arrival < current.deadline => {
                    current.deadline
                }
                _ => {
                    let deadline = now + self.delay;
                    *cycle = Some(Cycle {
                        deadline,
                        power_on_sent: None,
                    });
                    tracing::info!(
                        settle = ?self.delay,
                        "AC power cycle: keeping the host off for the settle time"
                    );
                    deadline
                }
            }
        };
        tokio::time::sleep_until(deadline).await;
        let send = {
            let mut cycle = self.cycle.lock().await;
            match cycle.as_mut() {
                Some(current) if current.deadline == deadline && current.power_on_sent.is_none() => {
                    current.power_on_sent = Some(Instant::now());
                    true
                }
                _ => false,
            }
        };
        if send {
            match (self.power_on)().await {
                Ok(()) => tracing::info!("AC power cycle: powering the host on"),
                Err(error) => tracing::warn!(
                    %error,
                    "AC power cycle: the host's power-on was not accepted; the host stays off"
                ),
            }
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use std::sync::atomic::{AtomicUsize, Ordering};

    use super::*;

    const SETTLE: Duration = Duration::from_millis(400);

    /// A tray whose power-on is counted, and fails if `fails` is set.
    fn tray(fails: bool) -> (Arc<TraySettle>, Arc<AtomicUsize>) {
        let sent = Arc::new(AtomicUsize::new(0));
        let count = sent.clone();
        let power_on: PowerOn = Arc::new(move || {
            count.fetch_add(1, Ordering::SeqCst);
            Box::pin(async move {
                if fails {
                    Err(ActionError::Internal(eyre::eyre!("start failed")))
                } else {
                    Ok(())
                }
            })
        });
        (Arc::new(TraySettle::new(SETTLE, power_on)), sent)
    }

    #[tokio::test]
    async fn a_cycle_answers_only_after_the_settle_time_and_powers_the_host_on() {
        let (tray, sent) = tray(false);
        let started = Instant::now();
        let cycle = tokio::spawn({
            let tray = tray.clone();
            async move { tray.cycle().await }
        });
        tokio::time::sleep(SETTLE / 2).await;
        assert_eq!(sent.load(Ordering::SeqCst), 0, "no power-on during the settle time");
        cycle.await.unwrap().unwrap();
        assert!(started.elapsed() >= SETTLE, "{:?}", started.elapsed());
        assert_eq!(sent.load(Ordering::SeqCst), 1);
    }

    #[tokio::test]
    async fn a_repeated_request_joins_the_cycle_in_progress_and_the_host_is_powered_on_once() {
        let (tray, sent) = tray(false);
        let started = Instant::now();
        let first = tokio::spawn({
            let tray = tray.clone();
            async move { tray.cycle().await }
        });
        tokio::time::sleep(Duration::from_millis(250)).await;
        // The client's second attempt, well into the first: it ends with the
        // first, not a full settle time after its own start.
        tray.cycle().await.unwrap();
        let elapsed = started.elapsed();
        assert!(elapsed >= SETTLE, "{elapsed:?}");
        assert!(elapsed < Duration::from_millis(600), "{elapsed:?}");
        first.await.unwrap().unwrap();
        assert_eq!(sent.load(Ordering::SeqCst), 1, "one power-on for one cycle");
    }

    #[tokio::test]
    async fn an_abandoned_request_leaves_the_power_on_to_the_one_that_joined() {
        let (tray, sent) = tray(false);
        let first = tokio::spawn({
            let tray = tray.clone();
            async move { tray.cycle().await }
        });
        tokio::time::sleep(Duration::from_millis(100)).await;
        // The client gave up on its first request.
        first.abort();
        assert!(first.await.unwrap_err().is_cancelled());
        tray.cycle().await.unwrap();
        assert_eq!(sent.load(Ordering::SeqCst), 1);
    }

    #[tokio::test]
    async fn a_cycle_nobody_waited_for_does_not_power_the_host_on() {
        let (tray, sent) = tray(false);
        let only = tokio::spawn({
            let tray = tray.clone();
            async move { tray.cycle().await }
        });
        tokio::time::sleep(Duration::from_millis(100)).await;
        only.abort();
        assert!(only.await.unwrap_err().is_cancelled());
        tokio::time::sleep(SETTLE).await;
        assert_eq!(sent.load(Ordering::SeqCst), 0, "the host stays off for the repeat");
        // The repeat is a new cycle with its own settle time and power-on.
        let started = Instant::now();
        tray.cycle().await.unwrap();
        assert!(started.elapsed() >= SETTLE, "{:?}", started.elapsed());
        assert_eq!(sent.load(Ordering::SeqCst), 1);
    }

    #[tokio::test]
    async fn a_later_cycle_settles_and_powers_on_again() {
        let (tray, sent) = tray(false);
        tray.cycle().await.unwrap();
        tokio::time::sleep(Duration::from_millis(50)).await;
        let started = Instant::now();
        tray.cycle().await.unwrap();
        assert!(started.elapsed() >= SETTLE, "{:?}", started.elapsed());
        assert_eq!(sent.load(Ordering::SeqCst), 2);
    }

    /// The backend makes a repeated request wait until the cycle it overlapped
    /// is over. It then joins that cycle: answered at once, no second power-on.
    #[tokio::test]
    async fn a_request_that_arrived_during_a_cycle_joins_it_after_it_ended() {
        let (tray, sent) = tray(false);
        let started = Instant::now();
        tray.cycle().await.unwrap();
        let repeated = Instant::now();
        ARRIVAL
            .scope(started + SETTLE / 2, async { tray.cycle().await })
            .await
            .unwrap();
        assert!(repeated.elapsed() < SETTLE / 2, "{:?}", repeated.elapsed());
        assert_eq!(sent.load(Ordering::SeqCst), 1, "one power-on for one cycle");
    }

    /// A request that arrived after the power-on was sent is a new cycle, even
    /// right after the last one.
    #[tokio::test]
    async fn a_request_that_arrived_after_the_power_on_is_a_new_cycle() {
        let (tray, sent) = tray(false);
        tray.cycle().await.unwrap();
        let started = Instant::now();
        ARRIVAL
            .scope(Instant::now(), async { tray.cycle().await })
            .await
            .unwrap();
        assert!(started.elapsed() >= SETTLE, "{:?}", started.elapsed());
        assert_eq!(sent.load(Ordering::SeqCst), 2);
    }

    /// Every request of a cycle was abandoned, so no power-on was sent. A
    /// request that arrived during its settle time finds the host off for
    /// that long already: it powers the host on without a new settle time.
    #[tokio::test]
    async fn a_request_that_overlapped_an_abandoned_cycle_powers_the_host_on_at_once() {
        let (tray, sent) = tray(false);
        let started = Instant::now();
        let only = tokio::spawn({
            let tray = tray.clone();
            async move { tray.cycle().await }
        });
        tokio::time::sleep(Duration::from_millis(100)).await;
        only.abort();
        assert!(only.await.unwrap_err().is_cancelled());
        tokio::time::sleep(SETTLE).await;
        let repeated = Instant::now();
        ARRIVAL
            .scope(started + SETTLE / 2, async { tray.cycle().await })
            .await
            .unwrap();
        assert!(repeated.elapsed() < SETTLE / 2, "{:?}", repeated.elapsed());
        assert_eq!(sent.load(Ordering::SeqCst), 1);
    }

    #[tokio::test]
    async fn a_failed_power_on_does_not_fail_the_cycle() {
        let (tray, sent) = tray(true);
        tray.cycle().await.unwrap();
        assert_eq!(sent.load(Ordering::SeqCst), 1);
    }
}
