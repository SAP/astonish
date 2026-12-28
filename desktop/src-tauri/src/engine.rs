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
use tauri::{AppHandle, Manager};
use tauri_plugin_shell::process::{CommandChild, CommandEvent};
use tauri_plugin_shell::ShellExt;

const READY_TIMEOUT: Duration = Duration::from_secs(15);
const MAX_LOG_LINES: usize = 200;
const DEV_ORIGIN: &str = "--dev-origin=http://localhost:1420";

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
}

struct EngineState {
    child: Option<CommandChild>,
    info: Option<EngineInfo>,
    logs: VecDeque<String>,
    status: EngineStatus,
    generation: u64,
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
        self.state.lock().unwrap().child = Some(child);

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
                        sup.on_terminated(generation, msg);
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
                sup.stop();
                sup.fail(generation, "local engine did not report ready within 15 seconds".into());
            }
        });
    }

    fn on_stdout_line(&self, generation: u64, line: &str, token: &str) {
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
                    st.status = EngineStatus::Ready;
                    self.changed.notify_all();
                    return;
                }
                _ => {}
            }
        }
        push_log(&mut st, format!("stdout: {line}"));
    }

    fn on_terminated(&self, generation: u64, msg: String) {
        let mut st = self.state.lock().unwrap();
        if st.generation != generation {
            return;
        }
        push_log(&mut st, msg.clone());
        st.child = None;
        st.info = None;
        if st.status != EngineStatus::Stopped {
            st.status = EngineStatus::Failed(msg);
        }
        self.changed.notify_all();
    }

    fn fail(&self, generation: u64, msg: String) {
        let mut st = self.state.lock().unwrap();
        if st.generation != generation {
            return;
        }
        push_log(&mut st, msg.clone());
        st.status = EngineStatus::Failed(msg);
        st.info = None;
        self.changed.notify_all();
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
