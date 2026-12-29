// Astonish desktop app (Tauri v2). Local-first shell: supervises the bundled
// `astonish desktop-engine` sidecar and serves the UI from web/dist-desktop.
#![cfg_attr(not(debug_assertions), windows_subsystem = "windows")]

mod engine;

use std::time::Duration;

use engine::{EngineInfo, EngineSupervisor};
use tauri::{Manager, RunEvent};

const ENGINE_INFO_TIMEOUT: Duration = Duration::from_secs(15);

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

fn main() {
    let app = tauri::Builder::default()
        .plugin(tauri_plugin_shell::init())
        .plugin(tauri_plugin_dialog::init())
        .manage(EngineSupervisor::default())
        .invoke_handler(tauri::generate_handler![engine_info, engine_logs, restart_engine])
        .setup(|app| {
            let handle = app.handle().clone();
            app.state::<EngineSupervisor>().start(&handle);
            Ok(())
        })
        .build(tauri::generate_context!())
        .expect("failed to build the Astonish desktop app");

    app.run(|handle, event| {
        if matches!(event, RunEvent::ExitRequested { .. } | RunEvent::Exit) {
            handle.state::<EngineSupervisor>().stop();
        }
    });
}
