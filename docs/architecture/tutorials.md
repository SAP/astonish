# Tutorials (Markdown Scripts + Browser Recording)

## Overview

Tutorials are regenerable product training videos. The agent explores the live
UI, writes a **markdown script** (Scene | Voiceover | Visual | Steps), gets the
creator's approval through an in-chat card, and then records only the **screen**
scenes by calling the browser tools itself. When recording is done, the agent
saves a **scene manifest** (the ordered cut list). Studio Chat shows that
manifest as a persistent scene slideshow.

This feature has no separate test engine or runner. The script is plain
markdown, recording uses the regular `browser` tool group, and the script is
saved as a skill, so it can be re-recorded after the UI changes.

Avatar (A-roll) and b-roll scenes are scripted only. **No avatar, b-roll or
voiceover provider is implemented** (HeyGen, Synthesia and similar services are
future work). These scenes appear in the manifest and slideshow as placeholders
that show their narration and have no media path.

Tutorials are a Studio feature. They are **not available in the desktop app**.

## Script format

`pkg/tutorial.ParseScriptMarkdown` parses the script and
`pkg/tutorial.RenderScriptMarkdown` renders it back to canonical form:

```markdown
# Tutorial: Open Studio
Audience: new users
Tone: friendly

## Scene: intro
Voiceover: "Welcome to Astonish. Let's build a bot."
Visual: avatar — presenter explains the goal

## Scene: open-studio — Open Studio
Voiceover: "Open Studio and find the Bots button."
Visual: screen
Duration: 4s
Steps:
- navigate to /studio
- highlight the "Bots" button
- click "Bots" with an animated cursor
```

| Line | Meaning |
|---|---|
| `# Tutorial: <title>` | Script title. Required. It is also the source of the slug (`tutorial.Slug`: `[a-z0-9-]`, gets an `s-` prefix if it starts with a digit, falls back to `tutorial`). |
| `Audience:` / `Tone:` | Optional metadata lines under the title. |
| `## Scene: <id>[ — <title>]` | Starts a scene. The id must be unique. |
| `Voiceover: "..."` | Narration. Required for every scene. |
| `Visual: screen\|avatar\|broll[ — description]` | `VisualKind`. Avatar and b-roll scenes need a description. |
| `Duration: 5s` | Optional duration hint. |
| `Steps:` + `- ...` | UI steps to perform. Required for screen scenes. |

`tutorial.ValidateScript` enforces these rules:

- a title is present
- there is at least one scene
- every scene has an id, and ids are unique
- every scene has a voiceover
- every visual is a valid kind
- avatar and b-roll scenes have a description
- screen scenes have at least one step
- the script has at least one screen scene

`tutorial.EstimateHoldMs` estimates hold time from the narration at about
150 wpm, with a minimum of 2 s.

## Flow

```
/tutorial [hint]  (legacy alias /tutorial-drill)
   ─▶ SSE tutorial_redirect {hint, wizard_system_prompt, wizard_kind:"tutorial",
                             pinned_tool_groups:["tutorial","browser"]}
   ─▶ Studio starts the wizard turn (interview → REQUIRED explore pass)
   ─▶ draft_tutorial_blueprint → validate_tutorial_blueprint → present_tutorial_blueprint
   ─▶ SSE tutorial_blueprint_preview → TutorialBlueprintCard (Approve / Request changes / Cancel)
   ─▶ __tutorial_blueprint_approve__
        ─▶ SSE tutorial_blueprint_approved {title, script_markdown}
        ─▶ same turn resumes with a RECORDING CHECKLIST + approved script
   ─▶ save_tutorial_script  (skill tutorial-<slug>)
   ─▶ per screen scene: browser_start_recording → browser_highlight /
        browser_click(animate_cursor:true) / browser_pause → browser_stop_recording
   ─▶ save_tutorial_manifest(title, scenes)
   ─▶ SSE tutorial_scene_slideshow (+ persisted marker) → TutorialSceneSlideshowCard
```

1. **Slash command.** `pkg/api/chat_handlers.go` handles `/tutorial [hint]`
   (`tutorialHint` also accepts the legacy `/tutorial-drill`). It emits the
   `tutorial_redirect` SSE event with the wizard prompt
   (`tools.GetTutorialWizardPrompt`) and the pinned `tutorial` and `browser`
   tool groups, then sends `done`. Studio (`StudioChat.tsx`) handles the event
   by starting a new wizard turn. The terminal chat treats `tutorial_redirect`
   as a soft-degraded, Studio-only event.
2. **Explore before drafting.** The wizard prompt requires the agent to click
   through every must-show beat and take both `browser_snapshot` and
   `browser_take_screenshot` before it drafts any voiceover. A human demo
   through `browser_request_human(capture_actions:true)` followed by
   `browser_get_action_log` can add to the explore pass but cannot replace it.
3. **Approval.** `present_tutorial_blueprint` stores a pending blueprint on the
   `ChatAgent` (`SetPendingTutorialBlueprint`) and emits
   `tutorial_blueprint_preview`.
   `pkg/api/tutorial_blueprint_handlers.go` (`handleTutorialBlueprintIntent`)
   handles the three sentinels:
   - `__tutorial_blueprint_approve__` re-parses and validates the script, then
     calls `MarkTutorialBlueprintApproved` and clears the pending blueprint. It
     emits and persists `tutorial_blueprint_approved`, then rewrites the user
     message into a recording checklist (save the script, dry-run each screen
     scene, do an unrecorded warm-up with `browser_fullscreen`, record each
     scene, save the manifest), so ChatRunner continues in the same SSE stream.
   - `__tutorial_blueprint_cancel__` clears both the approved flag and the
     pending blueprint.
   - `__tutorial_blueprint_revise__` and free-text replies fall through to the
     agent and leave the blueprint pending.
4. **Recording.** The agent records each screen scene by calling the browser
   tools directly, in script order:
   1. `browser_snapshot` first. If it shows an error or an empty page, the
      agent stops; it never films a broken page.
   2. `browser_start_recording(filename="<scene id>.mp4")`.
   3. `browser_highlight`, then `browser_click(animate_cursor:true)` (or
      `browser_move_cursor` for reveals), then `browser_pause(hold_ms)`.
   4. `browser_stop_recording`. The agent keeps the returned `path` and
      `duration_seconds`.

   The agent prefers in-app navigation clicks to a cold `browser_navigate`
   between scenes.
5. **Manifest.** `save_tutorial_manifest` takes the title and every scene
   (avatar, b-roll and screen) in script order, and writes the manifest. The
   manifest result drives the slideshow.

## Tools (tool group `tutorial`)

`tools.GetTutorialTools()` registers the deferred `tutorial` group in
`pkg/launcher/chat_catalog.go` ("Author and record tutorial videos (markdown
scripts)"). Recording tools come from the `browser` group.

| Tool | Purpose |
|---|---|
| `draft_tutorial_blueprint` | Normalizes `script_markdown`, or builds the script from `title`/`audience`/`tone` + `scenes_yaml`, into canonical markdown. It fills in missing scene ids and duration hints. |
| `validate_tutorial_blueprint` | Parses the script and runs `ValidateScript`. Returns `valid` and `errors`. |
| `present_tutorial_blueprint` | Shows the approval card and returns `status: awaiting_approval`. The turn ends after this tool. |
| `save_tutorial_script` | Saves the approved script as the skill `tutorial-<slug>` (numbered `-2`, `-3`, … if that name belongs to another skill). It takes no name argument. See below. |
| `save_tutorial_manifest` | Builds and validates the manifest and returns it in full (`manifest`) with a unique `manifest_id` and warnings (for example, a screen scene with no clip path). Where it is stored depends on the mode; see Storage. |

### Approval gate

`agent.CheckTutorialToolGate` (`pkg/agent/tutorial_gate.go`) is called from the
tool-execution path in `pkg/agent/chat_agent_run.go`. It rejects
`save_tutorial_script` and `save_tutorial_manifest` with
`{status: "error", message: ...}` until the session has an approved blueprint.
On Approve, `MarkTutorialBlueprintApproved(sessionID, script)` stores the
approved script in canonical form (`CanonicalTutorialScript`: parse + render).
`save_tutorial_script` is also rejected unless its `script_markdown`
canonicalizes to exactly that approved script, so the saved skill is always the
script the creator approved. Changing the script needs a new
`present_tutorial_blueprint` and a new approval. All other tools pass through.

## Storage

| Artifact | Location |
|---|---|
| Script | Skill store, as a SKILL.md whose body is the rendered script (`TutorialScriptSkillContent`; YAML-marshalled frontmatter with `metadata.astonish_tutorial_script: true`). In platform mode it goes to the team `SkillStore`; in personal mode to the user skills dir. An existing skill is updated only when it is a tutorial script (marker set) and, in the team store, was created by the same user; any other skill with the name is never touched and the next free name `tutorial-<slug>-N` is used. With no store the tool returns `status: "unavailable"`, the script stays in the chat, and recording continues. |
| Manifest | The full manifest is in the `save_tutorial_manifest` tool result, which is part of the session history; the slideshow is built from it live and on restore. **Platform sessions** (tenant identity in the context) never write the manifest to server disk. **Local code/personal mode** also writes `<configDir>/tutorials/<session>/<slug>-<timestamp>/scene_manifest.json`, a new directory per recording. If a generated-artifact sink is bound in the tool context, the manifest is saved as a session artifact instead (`artifact` in the result); the Studio and platform chat paths do not bind one today. |
| Clips | MP4s from `browser_stop_recording`, registered as **session artifacts** (Studio Files list / download). |

The skill store was chosen over a new table because it is team-scoped, is
included in backups, already has CRUD and UI, and a Bot can follow a skill as a
process.

## Manifest JSON

`tutorial.SceneManifest` / `tutorial.SceneClip`:

```json
{
  "mode": "tutorial",
  "title": "Open Studio",
  "scenes": [
    {"id": "intro", "narration": "Welcome…", "voiceover": "Welcome…",
     "hold_ms": 2400, "visual_kind": "avatar",
     "visual_description": "presenter explains the goal"},
    {"id": "open-studio", "narration": "Open Studio…", "voiceover": "Open Studio…",
     "hold_ms": 4000, "path": "/…/open-studio.mp4", "duration_seconds": 4.2,
     "visual_kind": "screen"}
  ]
}
```

- `suite` and `drill` are **legacy, read-only** keys. They are kept so that
  manifests and persisted slideshow markers from the retired drill runner still
  decode. New manifests never set them.
- `DisplayTitle()` returns `title`, then the legacy `drill`, then
  "Tutorial scenes".
- `SanitizeSceneFilename` turns a scene id into a safe `.mp4` basename.

## Slideshow emission and history restore

- **Live.** When `save_tutorial_manifest` succeeds,
  `ChatRunner.maybeEmitTutorialSceneSlideshow` (`pkg/api/chat_runner.go`)
  builds a payload with `tutorialSlideshowPayloadFromToolResponse` (title,
  scenes, manifest_path). It emits `tutorial_scene_slideshow` and persists a
  `[tutorial_scene_slideshow]<json>` session marker. Results with
  `status: "error"` or no manifest emit nothing.
- **Reload.** `tryParseTutorialSceneSlideshowMessage` restores persisted
  markers, including legacy markers that carry only `drill`/`suite`.
  `injectTutorialSceneSlideshows` (`pkg/api/chat_utils.go`) covers sessions
  that have no marker: it rebuilds the slideshow from the
  `save_tutorial_manifest` function responses in the session events, and
  de-duplicates by `manifest_id` (unique per save), then manifest path, then title
  (legacy markers only), so two recordings with the same title are both kept.
- **Studio.** `TutorialSceneSlideshowCard` shows prev/next navigation through
  every scene. Screen MP4s play inline; avatar and b-roll scenes are
  placeholders with their narration.

## Key files

| File | Role |
|---|---|
| `pkg/tutorial/script.go` | `Script`, `Scene`, `VisualKind`, `ParseScriptMarkdown`, `RenderScriptMarkdown`, `ValidateScript`, `EstimateHoldMs`, `Slug` |
| `pkg/tutorial/manifest.go` | `SceneClip`, `SceneManifest`, `DisplayTitle`, `WriteSceneManifest`, `SanitizeSceneFilename` |
| `pkg/tools/tutorial_blueprint.go` | `ParseTutorialScript`, approval-card scene views, normalization |
| `pkg/tools/tutorial_blueprint_tools.go` | draft / validate / present tools; `GetTutorialTools` |
| `pkg/tools/tutorial_script_tool.go` | `save_tutorial_script` |
| `pkg/tools/tutorial_manifest_tool.go` | `save_tutorial_manifest`, `BuildTutorialManifest` |
| `pkg/tools/tutorial_prompt.go` | Wizard system prompt |
| `pkg/agent/tutorial_gate.go` | `CheckTutorialToolGate` |
| `pkg/agent/chat_tutorial_blueprint.go` | Pending and approved blueprint state per session |
| `pkg/api/chat_handlers.go` | `/tutorial` → `tutorial_redirect` |
| `pkg/api/tutorial_blueprint_handlers.go` | Approve / Cancel / Revise handling |
| `pkg/api/chat_runner.go`, `pkg/api/chat_utils.go` | Slideshow emission, persistence, history restore |
| `pkg/launcher/chat_catalog.go` | `tutorial` tool group |
| `web/src/components/chat/TutorialBlueprintCard.tsx` | Approval card |
| `web/src/components/chat/TutorialSceneSlideshowCard.tsx` | Scene slideshow |

## Interactions

- **Browser** ([browser.md](browser.md)): recording, highlight, cursor, pause
  and action capture tools. Their contracts are unchanged, and tutorials simply
  call them.
- **Skills** ([skills.md](skills.md)): script persistence.
- **Chat rendering** ([chat-rendering-pipeline.md](chat-rendering-pipeline.md)):
  the `tutorial_redirect`, `tutorial_blueprint_preview`,
  `tutorial_blueprint_approved` and `tutorial_scene_slideshow` events.
- **Migrations** ([migrations.md](migrations.md)): the `2027-01-remove-drills`
  upgrade step removed the former drill tables and flow rows.
