//! In-app updates through tauri-plugin-updater.
//!
//! The plugin is always registered (tauri.conf.json carries
//! `plugins.updater` with the release feed endpoint and an empty pubkey, which
//! the plugin accepts at init). A build only talks to the network when it was
//! compiled with `ASTONISH_UPDATER_CONFIGURED` set, which
//! desktop/scripts/build-dmg.sh does together with injecting the real
//! `TAURI_UPDATER_PUBKEY` through a temporary `--config`. Every other build
//! reports `not_configured` without contacting anything.

use serde::Serialize;
use tauri::ipc::Channel;
use tauri::{AppHandle, Manager};
use tauri_plugin_updater::UpdaterExt;

use crate::engine::EngineSupervisor;

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum UpdateStatus {
    NotConfigured,
    UpToDate,
    Available,
}

#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct UpdateInfo {
    pub status: UpdateStatus,
    pub current: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub version: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub notes: Option<String>,
}

/// True when this build was produced with an updater public key.
pub fn updater_configured() -> bool {
    configured_from(option_env!("ASTONISH_UPDATER_CONFIGURED"))
}

fn configured_from(value: Option<&str>) -> bool {
    matches!(value.map(str::trim), Some(v) if !v.is_empty() && v != "0" && v != "false")
}

fn not_configured(current: String) -> UpdateInfo {
    UpdateInfo { status: UpdateStatus::NotConfigured, current, version: None, notes: None }
}

#[tauri::command]
pub async fn check_for_update(app: AppHandle) -> Result<UpdateInfo, String> {
    let current = app.package_info().version.to_string();
    if !updater_configured() {
        return Ok(not_configured(current));
    }
    let updater = app.updater().map_err(|e| e.to_string())?;
    match updater.check().await.map_err(|e| e.to_string())? {
        Some(update) => Ok(UpdateInfo {
            status: UpdateStatus::Available,
            current,
            version: Some(update.version.clone()),
            notes: update.body.clone().filter(|b| !b.trim().is_empty()),
        }),
        None => Ok(UpdateInfo { status: UpdateStatus::UpToDate, current, version: None, notes: None }),
    }
}

/// Downloads and installs the available update, reporting the downloaded
/// byte count on `on_progress`, then stops the engine and restarts the app.
#[tauri::command]
pub async fn install_update(app: AppHandle, on_progress: Channel<u64>) -> Result<(), String> {
    if !updater_configured() {
        return Err("Updates are not configured in this build.".into());
    }
    let updater = app.updater().map_err(|e| e.to_string())?;
    let update = updater
        .check()
        .await
        .map_err(|e| e.to_string())?
        .ok_or_else(|| "No update is available.".to_string())?;
    let mut downloaded: u64 = 0;
    update
        .download_and_install(
            |chunk, _total| {
                downloaded += chunk as u64;
                let _ = on_progress.send(downloaded);
            },
            || {},
        )
        .await
        .map_err(|e| e.to_string())?;
    crate::allow_exit();
    app.state::<EngineSupervisor>().stop();
    app.restart();
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn configured_flag_parsing() {
        assert!(!configured_from(None));
        assert!(!configured_from(Some("")));
        assert!(!configured_from(Some("0")));
        assert!(!configured_from(Some("false")));
        assert!(configured_from(Some("1")));
    }

    #[test]
    fn update_info_serializes_snake_case_and_skips_empty() {
        let v = serde_json::to_value(not_configured("2.4.0".into())).unwrap();
        assert_eq!(v, serde_json::json!({"status": "not_configured", "current": "2.4.0"}));
        let v = serde_json::to_value(UpdateInfo {
            status: UpdateStatus::Available,
            current: "2.4.0".into(),
            version: Some("2.5.0".into()),
            notes: Some("fixes".into()),
        })
        .unwrap();
        assert_eq!(v["status"], "available");
        assert_eq!(v["version"], "2.5.0");
        assert_eq!(v["notes"], "fixes");
        let v = serde_json::to_value(UpdateStatus::UpToDate).unwrap();
        assert_eq!(v, "up_to_date");
    }
}
