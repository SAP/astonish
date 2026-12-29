//! The macOS application menu.

use tauri::menu::{AboutMetadataBuilder, Menu, MenuBuilder, MenuItemBuilder, PredefinedMenuItem, SubmenuBuilder};
use tauri::{AppHandle, Runtime};

pub const SETTINGS_ID: &str = "settings";
pub const CHECK_UPDATES_ID: &str = "check_updates";
pub const SHOW_LOGS_ID: &str = "show_logs";
pub const QUIT_ID: &str = "quit";
#[cfg(debug_assertions)]
pub const RELOAD_ID: &str = "reload";

pub fn build<R: Runtime>(app: &AppHandle<R>) -> tauri::Result<Menu<R>> {
    let info = app.package_info();
    let about = AboutMetadataBuilder::new()
        .name(Some(info.name.clone()))
        .version(Some(info.version.to_string()))
        .copyright(Some("© SAP SE"))
        .build();

    let settings = MenuItemBuilder::with_id(SETTINGS_ID, "Settings…")
        .accelerator("CmdOrCtrl+,")
        .build(app)?;
    let check_updates = MenuItemBuilder::with_id(CHECK_UPDATES_ID, "Check for Updates…").build(app)?;
    let show_logs = MenuItemBuilder::with_id(SHOW_LOGS_ID, "Show Logs").build(app)?;
    // A custom Quit (not the predefined one) so ⌘Q goes through the
    // `app://quit-requested` handshake in main.rs like every other exit.
    let quit = MenuItemBuilder::with_id(QUIT_ID, "Quit Astonish")
        .accelerator("CmdOrCtrl+Q")
        .build(app)?;

    let app_menu = SubmenuBuilder::new(app, "Astonish")
        .item(&PredefinedMenuItem::about(app, Some("About Astonish"), Some(about))?)
        .separator()
        .item(&settings)
        .item(&check_updates)
        .item(&show_logs)
        .separator()
        .hide()
        .hide_others()
        .show_all()
        .separator()
        .item(&quit)
        .build()?;

    let edit_menu = SubmenuBuilder::new(app, "Edit")
        .undo()
        .redo()
        .separator()
        .cut()
        .copy()
        .paste()
        .select_all()
        .build()?;

    #[allow(unused_mut)]
    let mut view = SubmenuBuilder::new(app, "View");
    #[cfg(debug_assertions)]
    {
        view = view.item(
            &MenuItemBuilder::with_id(RELOAD_ID, "Reload")
                .accelerator("CmdOrCtrl+R")
                .build(app)?,
        );
    }
    let view_menu = view.fullscreen().build()?;

    let window_menu = SubmenuBuilder::new(app, "Window")
        .minimize()
        .item(&PredefinedMenuItem::maximize(app, Some("Zoom"))?)
        .build()?;

    MenuBuilder::new(app)
        .items(&[&app_menu, &edit_menu, &view_menu, &window_menu])
        .build()
}
