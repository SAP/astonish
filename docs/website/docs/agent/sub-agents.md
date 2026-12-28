# Sub-agents

The `delegate_tasks` tool spawns parallel child agents that work independently on subtasks. This enables the primary agent to break complex work into concurrent streams, each with its own isolated session and filtered tool access.

## How Delegation Works

1. The primary agent identifies subtasks suitable for parallel execution
2. It calls `delegate_tasks` with a list of task descriptions and tool groups
3. Up to 10 child agents spawn, each with its own isolated session
4. Children execute independently, using their assigned tools
5. Results return to the primary agent as concise summaries for synthesis

```
Primary Agent
├── Child 1: "Research competitor pricing"     [browser, web]
├── Child 2: "Analyze our usage metrics"       [core]
└── Child 3: "Draft pricing recommendations"   [core, web]
```

## Planning with `announce_plan`

For complex multi-step tasks, the agent first calls `announce_plan` to show you a structured checklist of its approach. Plan steps are automatically tracked as sub-tasks complete, giving you real-time visibility into progress.

## Isolated Sessions

Each child agent operates in its own session context:

- Separate conversation history
- Independent tool execution
- No cross-talk between children
- Only concise result summaries enter the parent's context (not raw output)
- No short time limit per child: it runs while active (a running tool call such as a test run counts) and is stopped when idle or stuck repeating the same tool call (checked every 10 minutes, `sub_agents.progress_check_interval_sec`), retried once if it had made progress
- Backstops: one tool call may run at most 30 minutes (`sub_agents.tool_timeout_sec`), and one task attempt at most 90 minutes (`sub_agents.max_task_duration_sec`); a task stopped by the 90-minute cap is not retried. `sub_agents.task_timeout_sec` is deprecated and ignored (a warning is logged). The tool limit is clamped to the task cap, and Settings rejects a tool limit above it
- Cost: one delegation batch can now run up to `max_task_duration_sec` × `max_concurrent` (default 90 minutes × 5 children) instead of the former 25-minute batch deadline; lower `max_task_duration_sec` to bound spend

## Tool Groups

Child agents receive tools via named groups. Available groups:

| Group | Tools Included |
|-------|---------------|
| `core` | File operations, shell, search, memory, git diff, file tree |
| `browser` | Full browser automation (34 tools) |
| `web` | web_fetch, read_pdf, http_request |
| `credentials` | Save, list, remove, test, resolve credentials |
| `process` | Process read, write, list, kill |
| `scheduler` | Schedule and manage recurring jobs |
| `skill` | Skill lookup |

MCP server tools can also be assigned: `mcp:<server_name>`

## When to Use Delegation

Good use cases:
- Researching multiple topics simultaneously
- Running independent analysis tasks
- Processing multiple files in parallel
- Gathering information from different sources
- Any task producing large raw output (keeps parent context clean)

Poor use cases:
- Tasks with sequential dependencies (use separate delegation calls instead)
- Work requiring shared state between subtasks
- Simple tasks faster done inline

## Limits

- Maximum 10 concurrent child agents per delegation call
- Each child has its own token budget
- No fixed time limit per child (stopped only when idle or looping; retried once if making progress)
- Children have read-only memory access

See [Chat](./chat.md) for the primary agent loop and [Tools Overview](./tools/index.md) for available tools.
