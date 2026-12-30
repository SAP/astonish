//! Supervision of the `astonish desktop-engine` sidecar.
//!
//! Protocol (see docs/architecture/desktop-app.md):
//!   1. spawn the bundled `astonish desktop-engine` sidecar,
//!   2. write a fresh random token as the first stdin line and keep stdin open
//!      (closing it is the engine's shutdown signal),
//!   3. wait for the single JSON ready line `{"event":"ready","port":N,...}`,
//!   4. hand `{baseUrl, token}` to the webview through `engine_info`.

use std::collections::VecDeque;
use std::sync::{Condvar, Mutex};
use std::time::{Duration, Instant};

use rand::RngCore;
use serde::{Deserialize, Serialize};
use tauri::{AppHandle, Emitter, Manager};
use tauri_plugin_shell::process::{CommandChild, CommandEvent};
use tauri_plugin_shell::ShellExt;

const READY_TIMEOUT: Duration = Duration::from_secs(15);
const MAX_LOG_LINES: usize = 200;
const DEV_ORIGIN: &str = "--dev-origin=http://localhost:1420";
/// Emitted to the webview when a running engine exits unexpectedly.
pub const ENGINE_TERMINATED_EVENT: &str = "engine://terminated";

#[derive(Clone, Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct EngineInfo {
    pub base_url: String,
    pub token: String,
}

#[derive(Clone, Debug, PartialEq)]
pub enum EngineStatus {
    Stopped,
    Starting,
    Ready,
    Failed(String),
}

#[derive(Deserialize)]
struct ReadyLine {
    event: String,
    port: u16,
    /// Engine log folder (`<configDir>/logs`); absent in older engines.
    #[serde(default, rename = "logDir")]
    log_dir: Option<String>,
}

struct EngineState {
    child: Option<CommandChild>,
    info: Option<EngineInfo>,
    logs: VecDeque<String>,
    status: EngineStatus,
    generation: u64,
    /// Last log folder reported by an engine; kept across restarts.
    log_dir: Option<String>,
}

pub struct EngineSupervisor {
    state: Mutex<EngineState>,
    changed: Condvar,
}

impl Default for EngineSupervisor {
    fn default() -> Self {
        Self {
            state: Mutex::new(EngineState {
                child: None,
                info: None,
                logs: VecDeque::new(),
                status: EngineStatus::Stopped,
                generation: 0,
                log_dir: None,
            }),
            changed: Condvar::new(),
        }
    }
}

fn new_token() -> String {
    let mut bytes = [0u8; 32];
    rand::rngs::OsRng.fill_bytes(&mut bytes);
    hex::encode(bytes)
}

fn push_log(state: &mut EngineState, line: String) {
    if state.logs.len() >= MAX_LOG_LINES {
        state.logs.pop_front();
    }
    state.logs.push_back(line);
}

impl EngineSupervisor {
    /// Spawns the engine sidecar. Any previous child is stopped first.
    pub fn start(&self, app: &AppHandle) {
        self.stop();
        let token = new_token();
        let mut args = vec!["desktop-engine".to_string()];
        if cfg!(debug_assertions) {
            args.push(DEV_ORIGIN.to_string());
        }

        let generation = {
            let mut st = self.state.lock().unwrap();
            st.generation += 1;
            st.status = EngineStatus::Starting;
            st.info = None;
            st.generation
        };

        let spawned = app
            .shell()
            .sidecar("astonish")
            .map_err(|e| e.to_string())
            .and_then(|cmd| cmd.args(args).spawn().map_err(|e| e.to_string()));
        let (mut rx, mut child) = match spawned {
            Ok(v) => v,
            Err(err) => {
                self.fail(generation, format!("could not start the astonish engine: {err}"));
                return;
            }
        };
        if let Err(err) = child.write(format!("{token}\n").as_bytes()) {
            let _ = child.kill();
            self.fail(generation, format!("could not hand the token to the engine: {err}"));
            return;
        }
        {
            let mut st = self.state.lock().unwrap();
            if st.generation != generation {
                // stop() or a newer start() won the race; this child is orphaned.
                drop(st);
                let _ = child.kill();
                return;
            }
            st.child = Some(child);
        }

        let handle = app.clone();
        tauri::async_runtime::spawn(async move {
            let sup = handle.state::<EngineSupervisor>();
            let mut stdout_buf = String::new();
            while let Some(event) = rx.recv().await {
                match event {
                    CommandEvent::Stdout(bytes) => {
                        stdout_buf.push_str(&String::from_utf8_lossy(&bytes));
                        while let Some(pos) = stdout_buf.find('\n') {
                            let line = stdout_buf[..pos].trim().to_string();
                            stdout_buf.drain(..=pos);
                            sup.on_stdout_line(generation, &line, &token);
                        }
                    }
                    CommandEvent::Stderr(bytes) => {
                        let text = String::from_utf8_lossy(&bytes).to_string();
                        let mut st = sup.state.lock().unwrap();
                        for line in text.lines() {
                            push_log(&mut st, line.to_string());
                        }
                    }
                    CommandEvent::Error(err) => {
                        let mut st = sup.state.lock().unwrap();
                        push_log(&mut st, format!("engine error: {err}"));
                    }
                    CommandEvent::Terminated(payload) => {
                        let msg = format!(
                            "local engine exited (code {:?}, signal {:?})",
                            payload.code, payload.signal
                        );
                        if sup.on_terminated(generation, msg.clone()) {
                            // Lets the UI leave Ready and show the failure screen.
                            let _ = handle.emit(ENGINE_TERMINATED_EVENT, msg);
                        }
                        break;
                    }
                    _ => {}
                }
            }
        });

        // Watchdog: fail if no ready line arrives in time.
        let handle = app.clone();
        std::thread::spawn(move || {
            std::thread::sleep(READY_TIMEOUT);
            let sup = handle.state::<EngineSupervisor>();
            let starting = {
                let st = sup.state.lock().unwrap();
                st.generation == generation && st.status == EngineStatus::Starting
            };
            if starting {
                sup.fail_and_stop(generation, "local engine did not report ready within 15 seconds".into());
            }
        });
    }

    pub(crate) fn on_stdout_line(&self, generation: u64, line: &str, token: &str) {
        let mut st = self.state.lock().unwrap();
        if st.generation != generation || line.is_empty() {
            return;
        }
        if st.status == EngineStatus::Starting {
            match serde_json::from_str::<ReadyLine>(line) {
                Ok(ready) if ready.event == "ready" && ready.port != 0 => {
                    st.info = Some(EngineInfo {
                        base_url: format!("http://127.0.0.1:{}", ready.port),
                        token: token.to_string(),
                    });
                    if let Some(dir) = ready.log_dir.filter(|d| !d.is_empty()) {
                        st.log_dir = Some(dir);
                    }
                    st.status = EngineStatus::Ready;
                    self.changed.notify_all();
                    return;
                }
                _ => {}
            }
        }
        push_log(&mut st, format!("stdout: {line}"));
    }

    /// Records an unexpected exit of the current engine. Returns true when it
    /// moved the supervisor to Failed (i.e. it was not a deliberate stop).
    pub(crate) fn on_terminated(&self, generation: u64, msg: String) -> bool {
        let mut st = self.state.lock().unwrap();
        if st.generation != generation {
            return false;
        }
        push_log(&mut st, msg.clone());
        st.child = None;
        st.info = None;
        let failed = st.status != EngineStatus::Stopped;
        if failed {
            st.status = EngineStatus::Failed(msg);
        }
        self.changed.notify_all();
        failed
    }

    pub(crate) fn fail(&self, generation: u64, msg: String) {
        let mut st = self.state.lock().unwrap();
        if st.generation != generation {
            return;
        }
        push_log(&mut st, msg.clone());
        st.status = EngineStatus::Failed(msg);
        st.info = None;
        self.changed.notify_all();
    }

    /// Records a failure and stops the current child under one lock, so the
    /// reason stays visible (status Failed, log line) instead of being
    /// overwritten by stop(). Bumps the generation so the Terminated event of
    /// the killed child is ignored.
    pub(crate) fn fail_and_stop(&self, generation: u64, msg: String) {
        let child = {
            let mut st = self.state.lock().unwrap();
            if st.generation != generation {
                return;
            }
            push_log(&mut st, msg.clone());
            st.status = EngineStatus::Failed(msg);
            st.info = None;
            st.generation += 1;
            self.changed.notify_all();
            st.child.take()
        };
        if let Some(child) = child {
            let _ = child.kill();
        }
    }

    #[cfg(test)]
    pub(crate) fn begin_for_test(&self) -> u64 {
        let mut st = self.state.lock().unwrap();
        st.generation += 1;
        st.status = EngineStatus::Starting;
        st.info = None;
        st.generation
    }

    #[cfg(test)]
    pub(crate) fn status(&self) -> EngineStatus {
        self.state.lock().unwrap().status.clone()
    }

    /// Waits until the engine is ready (or failed) and returns its info.
    pub fn wait_info(&self, timeout: Duration) -> Result<EngineInfo, String> {
        let deadline = Instant::now() + timeout;
        let mut st = self.state.lock().unwrap();
        loop {
            match &st.status {
                EngineStatus::Ready => {
                    if let Some(info) = &st.info {
                        return Ok(info.clone());
                    }
                }
                EngineStatus::Failed(msg) => return Err(msg.clone()),
                EngineStatus::Stopped => return Err("local engine is not running".into()),
                EngineStatus::Starting => {}
            }
            let now = Instant::now();
            if now >= deadline {
                return Err("local engine did not become ready in time".into());
            }
            st = self.changed.wait_timeout(st, deadline - now).unwrap().0;
        }
    }

    /// The engine's log folder, once a ready line reported it.
    pub fn log_dir(&self) -> Option<String> {
        self.state.lock().unwrap().log_dir.clone()
    }

    pub fn logs(&self) -> Vec<String> {
        self.state.lock().unwrap().logs.iter().cloned().collect()
    }

    /// Stops the engine. Killing the child closes its stdin, which the engine
    /// treats as the shutdown signal; kill() also guarantees termination.
    pub fn stop(&self) {
        let child = {
            let mut st = self.state.lock().unwrap();
            st.status = EngineStatus::Stopped;
            st.info = None;
            st.generation += 1;
            self.changed.notify_all();
            st.child.take()
        };
        if let Some(child) = child {
            let _ = child.kill();
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const TOKEN: &str = "tok";

    #[test]
    fn ready_line_moves_to_ready_with_info() {
        let sup = EngineSupervisor::default();
        let gen = sup.begin_for_test();
        sup.on_stdout_line(gen, r#"{"event":"ready","port":4321,"version":"v","api":"local/v1"}"#, TOKEN);
        let info = sup.wait_info(Duration::from_millis(10)).expect("ready");
        assert_eq!(info.base_url, "http://127.0.0.1:4321");
        assert_eq!(info.token, TOKEN);
    }

    #[test]
    fn ready_line_reports_log_dir() {
        let sup = EngineSupervisor::default();
        assert_eq!(sup.log_dir(), None);
        let gen = sup.begin_for_test();
        sup.on_stdout_line(gen, r#"{"event":"ready","port":4321}"#, TOKEN);
        assert_eq!(sup.log_dir(), None, "older engines omit logDir");
        let gen = sup.begin_for_test();
        sup.on_stdout_line(
            gen,
            r#"{"event":"ready","port":4322,"logDir":"/tmp/astonish/logs"}"#,
            TOKEN,
        );
        assert_eq!(sup.log_dir().as_deref(), Some("/tmp/astonish/logs"));
        assert_eq!(sup.wait_info(Duration::from_millis(10)).unwrap().base_url, "http://127.0.0.1:4322");
    }

    #[test]
    fn non_ready_stdout_is_logged_not_ready() {
        let sup = EngineSupervisor::default();
        let gen = sup.begin_for_test();
        sup.on_stdout_line(gen, "hello", TOKEN);
        assert_eq!(sup.status(), EngineStatus::Starting);
        assert!(sup.logs().iter().any(|l| l == "stdout: hello"));
    }

    #[test]
    fn watchdog_timeout_keeps_failure_reason_and_log() {
        let sup = EngineSupervisor::default();
        let gen = sup.begin_for_test();
        sup.fail_and_stop(gen, "local engine did not report ready within 15 seconds".into());
        assert_eq!(
            sup.status(),
            EngineStatus::Failed("local engine did not report ready within 15 seconds".into())
        );
        let err = sup.wait_info(Duration::from_millis(10)).unwrap_err();
        assert!(err.contains("did not report ready"), "{err}");
        assert!(sup.logs().iter().any(|l| l.contains("did not report ready")));
        // The killed child's Terminated event belongs to the old generation.
        assert!(!sup.on_terminated(gen, "local engine exited (code None, signal Some(9))".into()));
        assert!(matches!(sup.status(), EngineStatus::Failed(m) if m.contains("did not report ready")));
    }

    #[test]
    fn exit_before_ready_fails_with_exit_message() {
        let sup = EngineSupervisor::default();
        let gen = sup.begin_for_test();
        assert!(sup.on_terminated(gen, "local engine exited (code Some(1), signal None)".into()));
        let err = sup.wait_info(Duration::from_millis(10)).unwrap_err();
        assert!(err.contains("code Some(1)"), "{err}");
    }

    #[test]
    fn crash_after_ready_fails_and_reports() {
        let sup = EngineSupervisor::default();
        let gen = sup.begin_for_test();
        sup.on_stdout_line(gen, r#"{"event":"ready","port":1}"#, TOKEN);
        assert!(sup.on_terminated(gen, "local engine exited (code Some(2), signal None)".into()));
        assert!(sup.wait_info(Duration::from_millis(10)).is_err());
    }

    #[test]
    fn deliberate_stop_ignores_old_generation_events() {
        let sup = EngineSupervisor::default();
        let gen = sup.begin_for_test();
        sup.stop();
        assert!(!sup.on_terminated(gen, "exit".into()));
        sup.on_stdout_line(gen, r#"{"event":"ready","port":1}"#, TOKEN);
        assert_eq!(sup.status(), EngineStatus::Stopped);
        sup.fail_and_stop(gen, "late watchdog".into());
        assert_eq!(sup.status(), EngineStatus::Stopped);
    }

    #[test]
    fn restart_supersedes_previous_generation() {
        let sup = EngineSupervisor::default();
        let old = sup.begin_for_test();
        let new = sup.begin_for_test();
        sup.on_stdout_line(old, r#"{"event":"ready","port":1}"#, TOKEN);
        assert_eq!(sup.status(), EngineStatus::Starting);
        sup.on_stdout_line(new, r#"{"event":"ready","port":2}"#, TOKEN);
        assert_eq!(sup.wait_info(Duration::from_millis(10)).unwrap().base_url, "http://127.0.0.1:2");
    }

    #[test]
    fn log_buffer_is_bounded() {
        let sup = EngineSupervisor::default();
        let gen = sup.begin_for_test();
        for i in 0..(MAX_LOG_LINES + 50) {
            sup.on_stdout_line(gen, &format!("line {i}"), TOKEN);
        }
        let logs = sup.logs();
        assert_eq!(logs.len(), MAX_LOG_LINES);
        assert_eq!(logs.last().unwrap(), &format!("stdout: line {}", MAX_LOG_LINES + 49));
    }
}
