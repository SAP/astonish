// Astonish desktop app (Tauri v2). Local-first shell: supervises the bundled
// `astonish desktop-engine` sidecar and serves the UI from web/dist-desktop.
#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod engine;
mod menu;
mod updater;

use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::time::Duration;

use engine::{EngineInfo, EngineSupervisor};
use tauri::{Emitter, Manager, RunEvent};

const ENGINE_INFO_TIMEOUT: Duration = Duration::from_secs(15);

/// How long the UI has to answer `app://quit-requested` (by calling
/// `quit_app`) before the shell quits anyway.
const QUIT_FALLBACK: Duration = Duration::from_secs(5);

/// Event asking the UI to confirm quitting (it checks for working sessions).
const QUIT_REQUESTED_EVENT: &str = "app://quit-requested";
/// Menu: Settings… (⌘,).
const OPEN_SETTINGS_EVENT: &str = "app://open-settings";
/// Menu: Check for Updates…
const CHECK_UPDATES_EVENT: &str = "app://check-updates";
/// Short informational message for the UI to show.
const NOTICE_EVENT: &str = "app://notice";

/// Set once the app has decided to exit; later exit requests are let through.
static ALLOW_EXIT: AtomicBool = AtomicBool::new(false);

/// Bumped on every quit request and by `quit_ack`. A fallback thread only
/// fires if the generation it was armed with is still current, so a UI that
/// acknowledged the request (and may be showing the dialog, or got Cancel)
/// is never quit from under the user.
static QUIT_GEN: AtomicU64 = AtomicU64::new(0);

/// Marks the app as exiting. Returns true only for the first caller, so the
/// fallback thread and `quit_app` never both drive the exit.
fn begin_exit() -> bool {
    !ALLOW_EXIT.swap(true, Ordering::SeqCst)
}

/// Lets the next exit through without the quit handshake (used before an
/// update restart).
pub(crate) fn allow_exit() {
    ALLOW_EXIT.store(true, Ordering::SeqCst);
}

/// Asks the UI to confirm quitting and arms the 5 s fallback.
fn request_quit(handle: &tauri::AppHandle) {
    let generation = QUIT_GEN.fetch_add(1, Ordering::SeqCst) + 1;
    let _ = handle.emit(QUIT_REQUESTED_EVENT, ());
    let fallback = handle.clone();
    std::thread::spawn(move || {
        std::thread::sleep(QUIT_FALLBACK);
        // Skip if the UI acknowledged or a newer request re-armed;
        // only exit if neither quit_app nor another fallback has.
        if QUIT_GEN.load(Ordering::SeqCst) == generation && begin_exit() {
            exit_now(&fallback);
        }
    });
}

fn focus_main(app: &tauri::AppHandle) {
    if let Some(window) = app.get_webview_window("main") {
        let _ = window.show();
        let _ = window.unminimize();
        let _ = window.set_focus();
    }
}

fn show_logs(app: &tauri::AppHandle) {
    match app.state::<EngineSupervisor>().log_dir() {
        Some(dir) => {
            if let Err(err) = std::process::Command::new("open").arg(&dir).spawn() {
                let _ = app.emit(NOTICE_EVENT, format!("Could not open {dir}: {err}"));
            }
        }
        None => {
            let _ = app.emit(NOTICE_EVENT, "Logs are not available yet");
        }
    }
}

fn on_menu_event(app: &tauri::AppHandle, id: &str) {
    match id {
        menu::SETTINGS_ID => {
            focus_main(app);
            let _ = app.emit(OPEN_SETTINGS_EVENT, ());
        }
        menu::CHECK_UPDATES_ID => {
            focus_main(app);
            let _ = app.emit(CHECK_UPDATES_EVENT, ());
        }
        menu::SHOW_LOGS_ID => show_logs(app),
        menu::QUIT_ID => {
            if !ALLOW_EXIT.load(Ordering::SeqCst) {
                request_quit(app);
            }
        }
        #[cfg(debug_assertions)]
        menu::RELOAD_ID => {
            if let Some(window) = app.get_webview_window("main") {
                let _ = window.eval("window.location.reload()");
            }
        }
        _ => {}
    }
}

fn exit_now(app: &tauri::AppHandle) {
    app.state::<EngineSupervisor>().stop();
    app.exit(0);
}

#[tauri::command]
async fn engine_info(app: tauri::AppHandle) -> Result<EngineInfo, String> {
    tauri::async_runtime::spawn_blocking(move || {
        app.state::<EngineSupervisor>().wait_info(ENGINE_INFO_TIMEOUT)
    })
    .await
    .map_err(|e| e.to_string())?
}

#[tauri::command]
fn engine_logs(state: tauri::State<'_, EngineSupervisor>) -> Vec<String> {
    state.logs()
}

#[tauri::command]
async fn restart_engine(app: tauri::AppHandle) -> Result<(), String> {
    tauri::async_runtime::spawn_blocking(move || {
        app.state::<EngineSupervisor>().start(&app);
    })
    .await
    .map_err(|e| e.to_string())
}

/// Called by the UI once the user confirmed quitting (or nothing is working):
/// stops the engine (and with it every session child) and exits.
#[tauri::command]
fn quit_app(app: tauri::AppHandle) {
    ALLOW_EXIT.store(true, Ordering::SeqCst);
    exit_now(&app);
}

/// Optional: the UI calls this when it handles `app://quit-requested`
/// itself (before asking the user), which disarms the 5 s fallback.
#[tauri::command]
fn quit_ack() {
    QUIT_GEN.fetch_add(1, Ordering::SeqCst);
}

fn main() {
    let app = tauri::Builder::default()
        // Must be first: a second launch only focuses the running window.
        .plugin(tauri_plugin_single_instance::init(|app, _args, _cwd| {
            focus_main(app);
        }))
        .plugin(tauri_plugin_window_state::Builder::default().build())
        // Always registered; it only contacts the feed when the build is
        // configured (see updater.rs).
        .plugin(tauri_plugin_updater::Builder::new().build())
        .plugin(tauri_plugin_process::init())
        .plugin(tauri_plugin_shell::init())
        .plugin(tauri_plugin_dialog::init())
        .plugin(tauri_plugin_notification::init())
        .manage(EngineSupervisor::default())
        .invoke_handler(tauri::generate_handler![
            engine_info,
            engine_logs,
            restart_engine,
            quit_app,
            quit_ack,
            updater::check_for_update,
            updater::install_update
        ])
        .setup(|app| {
            let handle = app.handle().clone();
            let app_menu = menu::build(&handle)?;
            app.set_menu(app_menu)?;
            app.on_menu_event(|app, event| on_menu_event(app, event.id().as_ref()));
            app.state::<EngineSupervisor>().start(&handle);
            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("failed to build the Astonish desktop app");

    app.run(|handle, event| match event {
        // code is None for user-initiated exits (Cmd+Q, last window closed);
        // app.exit(n) sets it. Ask the UI to confirm while sessions may work.
        RunEvent::ExitRequested { code, api, .. }
            if code.is_none() && !ALLOW_EXIT.load(Ordering::SeqCst) =>
        {
            api.prevent_exit();
            request_quit(handle);
        }
        RunEvent::ExitRequested { .. } | RunEvent::Exit => {
            handle.state::<EngineSupervisor>().stop();
        }
        _ => {}
    });
}
