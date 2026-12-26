# Bots

A Bot is a durable agent team the user talks to: an **Employee** (the team's Orchestrator) that answers in the Bot's conversation, plus **specialists** (roles of the Bot's team pack) that do the work it hands them. Bots run on the shared agent-team engine (`pkg/agentteam`, see [agent-teams.md](agent-teams.md)), exactly like Code Cloud Factory runs: compare-and-set run record, one driver per run under a lease, exact recovery after a restart, rule-checked handoffs and Orchestrator interrupts.

The previous Bot implementation (the Employee runtime, Supervisor, BotWorker, mandates, retained Bot homes and the file-first backup format) was never released and has been removed. Releases up to v3.9.7 created its tables; the first open by a newer version removes them automatically with the versioned upgrade step `2026-12-remove-legacy-bots` ([migrations.md](migrations.md#versioned-upgrade-steps)). No data is migrated.

## Model

| Piece | Where | What |
|---|---|---|
| Bot | `agent_bots` (personal or team store) | Identity: owner, name, description, main `session_id`, `pack_id`, status (`active`, `paused`, `deleted`), avatar, pinned |
| Team pack | `agent_packs`, scope key `bot:<id>` | The Bot's copy of a process pack (initially the built-in `assistant` pack). The Employee grows it; every write is a digest CAS |
| Team run | `agent_runs`, id = main session id | The `process.Run` the engine drives (board, handoffs, roles, inbox, role proposals, routine history) |
| Conversation | chat session, app `astonish_bot` | The Employee's transcript. Specialists have hidden role sessions (parent = main session) |
| Computer | retained sandbox container of the main session | The Bot's workspace (`/root/workspace`, `/sandbox/workspace` on OpenShell): `IDENTITY.md`, `MEMORY.md` (its memory), `skills/<name>/` (its skills), `uploads/`, `outputs/` |

Personal Bots live in the user's personal store; team Bots in the team store (`scope: team`). A Bot resolves only in its own scope and only for its owner; there is no fallback between scopes (`Services.AgentTeams(scope)`).

## Session and computer

`POST /api/studio/bots {name, message, scope}` creates the Bot record, the main chat session, the Bot's pack (a copy of `assistant`) and the team run with the first message queued for the Employee (`OrchPending`), and returns 201 at once. The container starts in the background through the same provisioning as a Code Cloud session (`codeProvisionContainer`: retained across daemon restarts, tenant-scoped registry row, startup steps shown in the session view). The run's lease is held while the computer starts, so the recovery sweep never takes a brand-new run over. When the computer is ready, `IDENTITY.md` (from the name and first message), `MEMORY.md` and `outputs/` are seeded and the driver starts.

An idle Bot's container pauses like a Code Cloud session (`CodeCloudIdleSweep` includes `astonish_bot` main sessions; a running driver or turn keeps it awake). The next message (a chat turn, a routine run or `POST .../resume`) starts it again; data is kept.

## Computer view

The Bot panel's Computer tab is Code Cloud's Compute pane (`web/src/code/BrowserPane.tsx`) on the Bot's container, not a separate viewer. It shows the container browser that the Employee's and the specialists' browser tools drive (role sessions are aliased to the main session, so every agent uses the one browser). `POST /api/studio/bots/{id}/browser` starts or reuses it through the same function as Code Cloud's `POST /api/code/sessions/{id}/browser` (`startSessionComputeBrowser`); its status is the shared `GET /api/sessions/{sessionId}/browser`, and the viewer is the shared KasmVNC proxy.

- New browser activity opens the tab and launches the viewer (`useBotCompute`): the Employee's browser tool calls in its chat, and running specialists' browser actions in the handoff progress samples the team view already carries. Loaded history does not.
- A human step uses the existing `browser_request_human`. While the Employee's call has no user reply after it, or a running specialist's latest progress shows the call, the tab opens with a badge and a "Your turn" bar with the agent's reason and Done. Done ends the visual share (`POST /api/browser/handoff-done`, as in Studio Chat); for the Employee it also sends a short message so its turn continues, while a specialist sees the result itself (the Bot context tells agents to poll with `browser_pause` and `browser_snapshot` after the request).
- The Bot context limits the tool to steps that need a person (login, CAPTCHA, MFA, consent, payment), never to work or checks an agent can do.

## Files in the chat and the Files tab

- The delivery message lists the produced files as links with the `workspace:` scheme (`[report.pdf](workspace:outputs/report.pdf)`, `botFileLinks`). The Bot context asks the Employee to link files the same way. The transcript (`CodeTranscript` with `onDownloadFile`) renders a link to a workspace file — `workspace:` paths, absolute paths inside the workspace, or bare relative paths — as a card with a Download button. Web links stay links (opened in a new tab).
- In the Files tab every file has a Download button, and an open text file has one in its header. Opening a file with a known binary extension (zip, pdf, images, office files, archives…) downloads it. Any other file is previewed; when the server finds it is not text (NUL bytes or invalid UTF-8) it answers 415 and the tab shows a download card instead of the bytes.
- Code Cloud sessions use the same handler (`serveSessionWorkspaceFiles`, `/api/code/sessions/{id}/files/download`) and the same UI.

## Attached files

The Bot composer accepts files by paste, drag and drop or the paperclip button (at most 20 per message, 100 MB each). On send, each file is uploaded with `POST /api/studio/bots/{id}/files/upload?name=` (raw body, `Content-Type` of the file) before the chat turn starts:

- The handler resumes an idle-paused container (`botEnsureContainer`), pushes the body to a temp path (`PushFile`) and moves it to `<workspace>/uploads/<name>`. The name is reduced to one path element; an existing name gets ` (2)`, ` (3)`… so nothing is overwritten.
- A `.zip` (by name or `application/zip`) is also extracted into `uploads/<base>/` with `unzip` (or `python3 -m zipfile`). `extract=0` keeps it packed. Before extraction the server reads the zip's central directory (`botZipCheck`) and keeps the zip packed, with the reason in `extractError`, when it would unpack to more than 1 GB or more than 10,000 entries, or contains symbolic links or paths outside its folder. In the container, extraction runs a small Python extractor (`botUnzipPy`) that repeats those checks and stops once the bytes it has actually written exceed 1 GB in total, so a zip whose declared sizes lie is still bounded (the partial folder is removed). The daemon spools a zip to its temp directory (`TMPDIR`, at most 100 MB) to read the central directory first; at most 4 uploads run at once per daemon process (`botUploadSlots`), so this needs about 400 MB of temp space; on Kubernetes give the pod that much `ephemeral-storage`, or point `TMPDIR` at a volume. A failed extraction keeps the zip, removes the partial folder and reports `extractError`.
- A failed push or move removes the temporary file in the container. Upload errors are logged; the client gets a generic message.
- The files live in the Bot's retained container, so they stay in its Files tab across pauses, resumes and daemon restarts, and specialists (whose role sessions share the container) read the same paths.
- The client then sends the user's text plus the absolute paths (and the extracted folder) to the Employee as an ordinary message. The per-turn Bot context says where uploads land. Nothing is sent inline to the model, so large files and zips cost no tokens until a tool reads them.

A failed upload keeps the draft and the files that were not uploaded yet, and shows the error in the composer; no turn is sent.

## The Employee

The user talks to the Employee with ordinary `POST /api/studio/chat {appName: "astonish_bot", sessionId}` turns. For a Bot main session the chat handler:

- starts the paused computer and reopens a delivered run before the turn (`botBeforeUserTurn`);
- adds the Bot context (`BotSystemContext`, `IDENTITY.md` bounded at 16 KiB, `MEMORY.md` bounded at 12 KiB, the rendered playbook and the board) to the turn;
- gives the Employee the Orchestrator tools (`process_create_items`, `process_assign`, `process_status`, `process_cancel_items`, `process_interrupt`, `process_deliver`), the team tools and the routine tools, as native tools chosen server-side from the Bot record, never from client fields;
- wakes the team when the turn ends (`botAfterUserTurn`).

Driver-started Employee turns (new reports, queued input, routine runs) run through the same handler with `codeRunTurn`. Bot drivers set `Config.OrchWhileWorking`: an Employee turn about new user input runs while specialists still work, so the user always gets an answer; a change of direction becomes `process_interrupt`.

Delivery (`delivery: message`) posts the Employee's summary, with the files the specialists listed (`outputs/<name>`), as the final message of the run.

**Playbook (pack `assistant`, `pkg/process/builtin/assistant.yaml`).** The Employee plans, hands off and checks; agents do the work. It reads only enough to write the handoff (the process's main file, a quick search to pin the topic). Research, in-depth reading of the process files, writing, building and checking go to an agent, the Generalist included. It creates an item and calls `process_assign` in the same turn. When the Bot's job is a recurring production line (videos, reports, campaigns), its first reply proposes the specialist roles with `team_propose_role`. The first-message prompt repeats this. Models differ here: Opus 5.5 proposed a Video Producer unprompted, while Astra 6.3 did the research itself and created an item without assigning it. These rules make the expected behaviour explicit for every model.

**Responsibility (`botResponsibilityNote`, every Employee turn).** The user hands the Bot the work so they do not have to do it; the Employee owns the decisions inside it and the quality of the result. It decides routine and reversible choices itself (approach, treatment, wording, evidence, fallbacks, who does what) and records why; it does not offer the user menus of options it can judge. It asks the user only when (1) their process explicitly requires their approval or review there, (2) the request is ambiguous and a wrong guess would waste real work, (3) permission, money, credentials, access or a real-world action is needed, or (4) a choice changes the scope, and then once, with a recommendation. Quality checks belong to the team: an independent check is done by another agent, and a rule no agent can meet as written (listening, watching, a person reading) gets the closest agent check, recorded with what it cannot prove, never handed to the user. Blocked items and unmet rules are resolved inside the team (answer, hand back with the exact correction, reassign or change approach); what remains is a note in the result. Improving a process or skill means agent checks, validations and tests, never a new human step the user did not ask for, and every approval the user's process already has stays. Limits: stay within the request and process, never skip a required gate, never fake evidence or claim an unrun check, and no irreversible or outside action (publish, send, spend, delete, contact others) without permission. The note is in the per-turn context, so Bots whose pack was copied earlier get it, and it overrides playbook lines that say to ask the user; the playbook's "blocked" and "unmet" rules now say the same. Specialists get the matching rule: run the closest check they can, report blocked only when they cannot continue, decide routine choices within the handoff, and never add a human step to a process unless the handoff says so. This came from a session in which the Bot, asked to fix its own skill after a reviewer's feedback, wrote a mandatory human listening step and a signed approval for every run into the skill and then kept routing those steps back to the user.

## Specialists

Each role has hidden, persistent chat sessions (app `astonish_bot`, parent = main session; session lists skip them). Role turns are server-started (`codeTurnRole` marker) and their tools are limited to the role's `tool_groups` (`browser`, `web`, `files`, `shell`, `mcp`, `memory`; default `files` and `shell`) by the runtime factory (`restrictToolViewToGroups`); roles get `role_report` and never the Orchestrator tools. A browser post into a role session is refused with `403 "This is an agent's session; talk to the Employee"`.

**Works.** The Employee groups related tasks into a **work** (`work` on `process_create_items`, a short slug such as `market-report`; a task with a parent inherits its work) and hands off one work at a time (a mixed handoff is refused with rule `work`). A specialist gets a fresh conversation per work (`agentteam.Config.SessionPerWork`; session title "Role · work · Bot", map `RoleState.Sessions`), so unrelated requests never share context; follow-ups go in the same work and continue that conversation, and each handoff message starts with "**Work:** <work>". What must outlive a work goes in `MEMORY.md` or files. Tasks without a work, including those of runs created before works, use the role's single legacy session. The Team panel shows each specialist's current work, and "Open conversation" (and the role tab, and `GET …/team/roles/{role}/history`) opens that work's session. Deleting a Bot deletes every role session of every work.

**What each agent is.** A specialist is its role in the Bot's pack: a name, a one-line description, instructions (its brief: what it does and how) and tool groups (plus an optional model). The Employee writes all of it with `team_propose_role` and chooses the tool groups itself; the user approves the proposal and can ask the Employee to change a role later. The Team panel and the proposal card show the description and, under "How it works", the instructions as Markdown; the specialist's tab shows the same brief above its conversation (`RoleBrief`). Tool groups and model are deliberately not shown: the run view (`CodeProcessPackRole`) carries id, name, description and instructions only. Specialists have no identity file of their own; `IDENTITY.md`, `MEMORY.md` and `skills/` belong to the Bot.

**Reports.** `role_report` takes `artifacts` (files for the user) and `docs`; each name is a relative path inside the outputs folder, 1 to 4 segments of mixed case, spaces and `._()+-` (e.g. `gpt-ada/GPT-Ada.script.json`), never `.`, `..` or an absolute path (`process.validArtifactPath`). A report may list `unmet`: requirements of the request or of the user's process (skill, workflow, rules files) the role could not meet (at most 20 entries of 500 characters, trimmed). The role context tells specialists to read the parts of the user's process that apply in full and to list every rule they could not meet. The Employee's team update shows each `unmet:` line and `file:` path; its playbook says a report with unmet entries is not done: it hands the item back with the exact correction (`process_assign`) or tells the user and delivers only after they accept. This is guidance plus visibility; `process_deliver` does not refuse. Artifacts are what the user receives from that step (at an approval gate of the user's process, the single review document); docs are working records (QC records, ledgers, notes) that stay in the workspace and the Files tab. The delivery message appends a download card for each artifact of the latest report per item that the Employee's summary does not already link (`botDeliveredFiles`); docs are never linked. The Files tab renders Markdown (with a Source toggle) and shows code and JSON read-only with syntax highlighting (`FileContentView`, shared with Code Cloud). The playbook also says handoffs name the exact files and sections of the user's process, and role instructions never add steps the process forbids.

## Memory and skills

Everything a Bot learns lives in its own workspace; nothing it writes reaches the shared team memory or the team's skills.

- **Memory.** `MEMORY.md` is the Bot's memory: its first 12 KiB are part of every Employee turn. A Bot turn (Employee or role) carries `tools.WithBotWorkspace`, set by the chat handler from the Bot's container (`newBotContainerWorkspace`, the main session's workspace, also for role sessions). In such a turn:
  - `memory_save` merges into `MEMORY.md` under `## <category>`. It appends to an existing section, replaces it with `overwrite=true`, or adds the section at the end. A save that would grow the file past 12 KiB is refused with a hint to condense.
  - `memory_delete` is refused: facts are removed by editing `MEMORY.md`.
  - `memory_search` still reads team memory, read-only.
  - Before this change, Bot saves went to the team memory store and could surface in other chats and Bots.
  - **Memory review after each user turn.** Remembering is not the Bot's task, so `MEMORY.md` is not left to the model calling `memory_save` (in practice it rarely does). After each of the user's own turns with the Employee ends, the server reviews that exchange and updates `MEMORY.md` (`botReflectMemory` → `tools.ReflectBotMemory`), in the background, after the team is woken:
    - Only the user's own Employee turns are reviewed: lasting preferences and corrections come from the user, who talks only to the Employee; specialists' results reach the Employee as team updates. Role turns, team updates, routines and other server-started turns, slash commands, failed or empty turns and scripted Bots are not reviewed, so there is one writer per Bot (reviews of one Bot are serialized).
    - The review model gets the current `MEMORY.md`, the Bot's own skills (name and description), the user's message and the Employee's reply. It keeps lasting preferences, corrections of how the Bot or its team works, decisions that still apply and standing facts about the user, and skips what a Bot skill covers (process rules belong in the skill), work state and results, one-off details, what memory already holds and secrets. It answers JSON `{"updates":[{"section","content","replace"}]}`; most turns change nothing.
    - Updates merge like `memory_save` (append to or replace `## <section>`), credential values become placeholders, and a result over 12 KiB is not written. Any failure (model error, non-JSON reply) is logged and leaves `MEMORY.md` unchanged; the user's turn is never affected.
    - The shared platform reflector stays off for Bot turns (they have no team memory store); its skip is logged at debug level.
- **Skills.** A Bot skill is `skills/<name>/SKILL.md` in the workspace, plus its references and scripts. In a Bot turn, `skill_lookup(name)` resolves the Bot's own skills before team, org, platform and built-in skills, by frontmatter name or folder name, case-insensitive. `skill_lookup(name, file)` reads a file of that folder; `..`, absolute paths and symbolic links are refused. Files up to 512 KiB load whole (a 350 KB `workflow.md` is a real case); a larger file is refused with the path to read it in parts with `read_file`. No skill content is ever cut silently:
  - `skill_lookup` is in every role's tool view, whatever its tool groups (`restrictToolViewToGroups`).
  - The agent's 50 KiB tool-result cap exempts `skill_lookup`, also when it is called through `execute_tool`: the cap resolves the inner tool from the matching call (`executeToolTargets`).
  - `read_file` ends each page on a whole line within 40 KiB (`readFilePageBytes`, under the 50 KiB cap), so a page reaches the model complete. A partial page says "NOT the whole file" with the offset and last line to continue.
  - The role context tells agents to load skill files with `skill_lookup`, or to page `read_file` to the last line.
  - Any cut that still happens puts its notice ("the end of the output is MISSING", with the reported range) before the content. An unknown name lists Bot skills as `<name> (Bot)`. The Employee's context lists the Bot's skills ("The Bot's skills") and says they win over a platform skill of the same name. Outside a Bot turn the lookup is unchanged.
- **Getting skills.** A Bot skill can come from three places:
  - **Uploaded:** an uploaded zip is extracted as before, and every folder in it with a `SKILL.md` (at most two folders below the zip root, at most 20) is copied to `skills/<frontmatter name>/`, sanitised to `[A-Za-z0-9._-]`. A re-upload replaces the copy. The upload result lists them (`skills`), and the message to the Employee says "saved as the Bot's own skill (used instead of any platform skill with the same name): skills/<name>". The Employee context tells it to describe such a skill to the user the same way and never as "the installed skill", which reads as the platform skill.
  - **Downloaded:** the Bot writes it into `skills/<name>/` with its file and shell tools.
  - **Written by the Bot:** likewise. The Bot context tells the Employee to keep every skill there; a skill that sits only under `uploads/` is not a Bot skill.

## Research and tools

- **Web search.** The configured search tool (`perplexity_web_search` for Perplexity, the MCP tool otherwise) is in the request group `configured_search`, which role turns treat as part of the `web` tool group (`restrictToolViewToGroups`); MCP groups still need `mcp`. `BotSystemContext(workspace, searchTool)` names it and the research order: the search tool first, `web_fetch` only for known URLs, the browser only for interactive pages, logins or media.
- **Finding tools.** When any discovery tool (`search_tools`, `describe_tools`, `execute_tool`) is reachable, the system prompt has a "Finding Tools" section (`SystemPromptBuilder.ToolDiscoveryAvailable`): search before claiming a capability is missing, `search_tools(query="*")` lists all, `describe_tools` then `execute_tool` for deferred tools. The Bot context repeats it, with a note that `sh` is dash (`bash -lc`) and that pip packages go in a virtual environment.
- **Prompt overrides are merged.** `ChatRunner.turnPromptOverrides` starts from the overrides already bound for the request (web search, skill index, A2A context) and appends the turn's session context; it never replaces them. This also restores the web search line for Code Cloud turns.
- **Speed.** Every turn compacts at the configured threshold (default 80%) of the model's own context window; there is no agent-team cap. When the session store keeps the full history (Studio, Bot and Code Cloud turns have no persistence hook), the compactor remembers per session which history prefix it already summarized and reuses that summary on later model calls, so the summarizer runs once per threshold crossing and the steps after a compaction reach the model in full (`Compactor.stickyCompact`). Anthropic models on SAP AI Core get prompt-cache markers on the last tool, the system prompt and the last block of each of the last two messages (`bedrock.ApplyPromptCache`); marking the message before a per-call suffix (retrieved knowledge) keeps the growing history cacheable. A 400 that mentions `cache_control` turns caching off for that provider and the request is retried once without it. `read_file` refuses binary files with a pointer to better tools; `grep_search` and `find_files` accept `path` as an alias of `search_path`, and `find_files` defaults `pattern` to `*`. The configured web extract/search tool is advertised only when the turn can call it.
- **Seeing images.** `view_image` (files group, runs in the Bot's container like `read_file`) loads 1–4 PNG/JPEG/GIF/WebP files, resizes them to at most 1568 px (`max_side` 256–2000) and returns their sizes plus `model_images`. `browser_take_screenshot` returns `model_images` too, in both the base64 and the artifact-sink path, so the Employee and specialists see their screenshots. The agent moves those bytes into a per-turn ring keyed by function-call ID (`pkg/agent/model_images.go`) and stores only a placeholder, so session events, SSE and the UI never carry them; a BeforeModelCallback attaches the images to copies of their own FunctionResponse (`FunctionResponse.Parts`) on the next model call. Images follow the history rule: once a result is in the conversation it is sent byte for byte the same on every later model call of the turn, so the prompt cache stays valid. A result's images stay attached for the whole turn and are never dropped or re-labelled; the turn carries at most 40 images and 16 MB (decoded), inside provider request limits. A result that arrives once that budget is spent is stored with a note that says so (work from the images already seen, or combine frames into one contact sheet); nothing earlier changes. Later turns carry no image bytes, only the stored notes. `read_file` on an image points to `view_image`. The Bot context says to look at images and video frames (extracted with ffmpeg) with `view_image`, to use OCR only for exact text, and to use the browser for pages `web_fetch` cannot read.
- **Image.** The sandbox base image ships `poppler-utils` (`pdftotext`) and `python3-jsonschema`; existing Bots get them after the base image is rebuilt.

## Growing the team

`team_propose_role{id, name, description, instructions, tool_groups}` records a proposal on the run (`Run.RoleProposals`) and the Employee asks the user with the ordinary `ask_user` card (Approve / Change / Skip). The answer arrives as an ordinary message; `team_apply_proposal{proposal, decision}` then adds the role to the Bot's pack (digest CAS) and to the open run (`Run.AdoptPack`, which only adds roles). `team_update_role` changes a role; `team_remove_role` is refused while the role has work. The assistant pack's `TASK` and `REVIEW` kinds are `any_owner`: each item names the role it is for, so new roles can get work without changing the rules.

## Routines

A routine is a scheduled job (`mode: bot_routine`, payload `bot_id`, `bot_scope`, `bot_routine_id`, `instructions`) in the scheduler store of the Bot's scope. The Employee creates them with `routine_create{name, cron, tz, instruction}` (after confirming with the user), `routine_update` and `routine_pause`. When a routine fires, the multi-tenant scheduler builds the owner's request-scoped services through the tenant middleware and calls `api.BotRoutineRun`, which re-resolves the Bot in the payload's scope, checks the owner, starts the computer when it is paused and queues `**Routine** <name>: <instruction>` for the Employee. Each run is recorded on the team run (`Run.Events`, kind `routine`).

**Where results go.** A routine's result is always delivered **in the Bot's own session**: the Employee works the instruction (with its team when needed) and its reply or delivery is the result. The scheduler never sends Bot routines to channels (`scheduler.JobMode.UsesChannelDelivery` is false for `bot_routine`, like `fleet_poll`), whatever channels the owner has linked.

**Optional channel notification, in addition.** A routine can also notify the owner's linked channels: the job's delivery settings hold `mode: owner` and the channel types in `channel_filter` (empty: every linked channel); no delivery settings mean session only (the default). Set it with `routine_create` / `routine_update` (`notify`, `notify_channels`; the Employee sets it only when the user asks), `PUT .../routines/{rid}/notify {notify, channels}`, or the Routines panel ("Also send to my linked channels" plus per-channel checkboxes). When such a routine runs, `api.BotRoutineRun` records it on the team run (`Run.Requesters`, type `routine`). When the run delivers, `botNotifyRoutines` sends the delivery summary (and the files) through `scheduler.NewPlatformNotifyFunc` (the same owner resolution, channel filter and team scoping as job delivery) and records `notified` or `notify failed: <reason>` in the routine's history; a routine the Employee answered without team work notifies with that reply. Each routine run notifies once.

`GET /api/studio/bots/{id}/routines` returns `{id, name, whenText, cron, tz, paused, nextRun, lastRun, history[], notify, notifyChannels}`; `POST .../routines/{rid}/test` runs a routine once now; `POST .../routines/{rid}/{pause|resume}`; `PUT .../routines/{rid}/notify`.

Example: a weekly competitor scan is a routine with `cron: "0 9 * * 1"` and the instruction "Scan the competitors' release notes and list features we lack"; the Employee hands it to a Researcher and delivers the list.

## Multi-Bot handoffs

A user can have several Bots, each with one job (Grok-style roster). `bot_handoff{bot, request, reply_expected}` lets an Employee give a request to another of the user's Bots by name:

- **Target.** Any Bot of the same owner, personal or team scope (`botFindTarget` lists `Bots.List(owner)` in each scope; another user's Bot never matches). A Bot cannot hand work to itself. Refusals are `{ok:false, refused:true, reason}`.
- **Effect.** `**From <source>** <request>` is queued for the target's Employee (`botInputWith`, which reopens a delivered run and starts its driver) and the source is recorded on the target's run (`Run.Requesters`, with the hop count).
- **Tracking.** With `reply_expected` (default) the source's board gets an **external item** (`process.Item.External{type:"bot", botId, scope, name}`): active, ownerless, never assignable; the source cannot deliver while it is open (`CheckDeliver`). Cancelling it is allowed.
- **Reply.** When the target delivers, `botNotifyRequesters` queues `**<target> replied** <summary>` for each requester and closes its item (`Run.CloseExternal`) in the same write; requesters are then cleared so a follow-up delivery or a repeated delivery after a restart does not reply twice.
- **Guards.** At most three hops (`botHandoffMaxHops`); the same (source, target, normalized request) is refused for ten minutes. The repeat window is kept in memory per process, so on a multi-pod deployment it applies per pod; the hop limit travels with the request (`ExternalRef.Hop`) and bounds loops across pods.

## Code Cloud bridge

`code_request{project, request, track?}` is offered when Code Cloud is enabled and the owner has a project (the tool description lists them). It runs with the caller's own Code Cloud permissions and GitHub token, through the same internal paths as the HTTP routes:

1. Missing required project secrets are refused with their names (`codeRequireProjectSecrets` logic).
2. A project session is created and bound (as `POST /api/code/projects/{id}/sessions`) and its computer starts.
3. An external item `{type:"code", sessionId, projectId, name}` is added to the Bot's board.
4. In the background, once the session is ready, a Factory run starts (as `POST /api/code/sessions/{id}/process`); the Bot is set as the run's requester through an internal context value (`withCodeRunRequester`), never from client input.
5. When the Code run delivers, the Code deliverer calls `codeNotifyRequesters`: `**Code Cloud** delivered · PR <url>` (with the Orchestrator's summary) reaches the Bot, the item closes with the PR URL, and the Code run's requesters are cleared. A run owned by another user never notifies a Bot.

If the run cannot start, the Bot is told (`**Code Cloud** could not start the run: …`) and the item is cancelled. In the UI an external item renders as a link card: another Bot opens `#/bots/<scope>/<id>`, a Code Cloud item opens `#/code/s/<sessionId>` and shows the pull-request link once delivered.

Example: a support Bot investigates a customer report, then calls `code_request{project: "shop", request: "Fix the coupon field…"}`; a weekly routine "scan the competitors' release notes; open a code_request for each feature we lack" turns research into Factory runs.

## Recovery

`pkg/daemon/bot_team_recover.go` sweeps every 15 s (test routes: `ASTONISH_CODE_PROCESS_RECOVER_INTERVAL`) on every API-serving process: for each active org it scans the team store of every team and the personal store of every member for running runs whose lease expired (`AgentRunStore.ListRecoverable`). For a team Bot the owner must still be a member of the team. Each run continues as its owner through the tenant middleware and `api.BotTeamRecover` (the owner-scoped `code_process_recovery` identity): the Bot is re-resolved in scope, the container is brought back under the held lease, `Run.Recover` is applied (a submitted report is applied, a cut-off handoff re-runs once with "interrupted by a server restart", a cut-off Employee turn is repeated) and the driver starts. Recoveries share Code Cloud's bound of four concurrent preparations per process. On shutdown the drivers stop and release their leases with Code Cloud's (`CodeProcessShutdown`).

## HTTP

| Route | Purpose |
|---|---|
| `GET/POST /api/studio/bots` | Roster (the caller's personal and team Bots, with a team summary) / create |
| `GET/PATCH/DELETE /api/studio/bots/{id}` | One Bot; delete cancels the run, stops every turn, deletes role and main sessions, routines, the container (and its workspace), the team run, the Bot's team pack (`bot:<id>`, `AgentPackDeleter`) and the record |
| `POST /api/studio/bots/{id}/{pause,resume}` | Container and team run |
| `GET /api/studio/bots/{id}/team` | The team run in the `CodeProcessView` shape plus `proposals` and `events` |
| `POST /api/studio/bots/{id}/team/{pause,continue,cancel}` | Team run lifecycle |
| `GET /api/studio/bots/{id}/team/roles/{role}/history` | The role session id (its transcript is read through the session API) |
| `GET /api/studio/bots/{id}/files[/content\|/download]` | The Bot's workspace: listing, capped text preview (415 for binary files), download as an attachment |
| `POST /api/studio/bots/{id}/browser` | Start or reuse the Bot computer's browser for the Computer tab (shared with Code Cloud's Compute start) |
| `POST /api/studio/bots/{id}/files/upload?name=[&extract=0]` | Store one attached file in `uploads/` (zip also extracted); returns `{path, relPath, size, extractedTo, extractedRelPath, extractedFiles, extractError}` |
| `.../routines`, `.../routines/{rid}/{test,pause,resume}` | Routines |

Test routes only (`ASTONISH_CODE_TEST_ROUTES=1`): scripted Bots (`scripted`, `script` on create; script ops add `reply`, `propose_role`, `bot_handoff` and `code_request`), `POST .../team/_input`, `POST .../team/_proposal`, `POST .../team/_handoff` and `POST .../routines/_create`.

## Safety boundaries

- Every Bot lookup is scoped to the owner; team Bots are the owner's too. A lookup without a user identity resolves nothing, and a routine runs only when its recorded owner is the Bot's owner (a routine without an owner is refused).
- The model-facing scheduler tools (`schedule_job`, `update_scheduled_job`, `remove_scheduled_job`) cannot create, change or remove Bot routines (`pkg/tools/bot_schedule_guard.go`, `store.ErrBotForbidden`); routines are managed only from their Bot. Routine channel notification accepts only `telegram`, `slack` and `email`.
- Unexpected server errors on Bot routes are logged and answered with a generic message. Cross-Bot messages go only between Bots of the same owner.
- `code_request` acts as the Bot's owner (their project store, secrets and GitHub token); the requester reaches a Code run only through a server-side context value.
- No new SSE event types: replies and Code Cloud results are ordinary queued messages and board items.
- Turns started by the server (Employee and role turns) are unattended: a network denial never stops them to wait for an approval nobody can give; the tool error stays visible to the model. A connection to a loopback host (`localhost`, `127.0.0.0/8`, `::1`, `0.0.0.0`) is never a network denial in any mode (`netpolicy.IsLoopbackHost`), so it never opens the approval prompt.

## Tests

- `pkg/api/bot_team_test.go`: creation, the proposal and approval flow through delivery, an Employee answer while a specialist works, tool-group restriction, recovery after a crash, role-session refusal, scope isolation, routines, and the shared workspace helper leaving Code Cloud unchanged.
- `pkg/api/bot_uploads_test.go`: name sanitising, the in-container store/extract script run on the host (unique names, zip extraction, broken zip, shell metacharacters), and the upload handler (owner-only, pushes into the Bot's container).
- `pkg/api/bot_team_bridge_test.go`: handoff scope refusal, reply closing the item, hop and repeat limits, `code_request` starting a Factory run, missing secrets refused, Code delivery notifying the Bot.
- `pkg/daemon/bot_team_recover_test.go`: the sweep across personal and team scopes.
- `tests/botteamsmoke` (`bash tests/botteamsmoke/run.sh team restart routine idle ui handoff code-bridge upload`): a throwaway daemon with scripted turns. `upload` stores a file and a zip in a Bot's computer, checks they survive pause and resume, and attaches a zip in the browser composer. `ui` drives the Bots workspace in headless Chrome; `handoff` runs two Bots end to end; `code-bridge` imports a project from the fake GitHub, and a Bot's `code_request` produces a delivered Factory run whose PR link reaches the Bot. `run-k8s.sh` runs the `team` stage on the local Kubernetes stack.
