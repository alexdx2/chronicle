# FLOW TRACING

Trace business flows from entry points through reachable services.

Output MUST be a valid JSON array.

```json
[
  {
    "kind": "flow",
    "flow_name": "<Concise Business Action Name>",
    "trigger": "<METHOD /path | Operation name | topic.name>",
    "method": "<handlerMethod>",
    "requires": ["<ReachableNodeKeyOrName>"],
    "steps": [
      "<Behavioral validation or guard step>",
      "<State transition, persistence, or outbound call/event step>"
    ]
  }
]
```

Do not output explanations.

# Inputs

You receive:
- trigger file content
- `flow_context.reachable` — services/nodes reachable from the trigger (including canonical `node_key` when provided)
- `flow_context.files_to_read` — source files to read for tracing (in headless single-shot mode these are supplied inline)
- Phase 1 facts (endpoints, injects, calls, topics)

# Rules

## READ the code — never script the extraction

You MUST READ the trigger file and the files in `flow_context.files_to_read`
(either via file-reading tools or from the inline single-shot context)
and trace what the code actually does.
Do NOT write scripts (regex, grep, AST dumps) to mass-generate flow facts —
scripted flows produce templated garbage that poisons the graph.
steps MUST describe what the code actually does at each stage (validations,
records written, events published), never generic templates like
"Receive X request / Return X result".
requires MUST list ONLY dependencies the flow actually calls on that path,
never everything the constructor injects.

## One flow per real entry point

A controller with 5 endpoints = up to 5 flows.
Do not create flows for private helper methods.

## trigger format

MUST match the actual entry point:
- `"POST /items"` | `"GET /items/:id"`
- `"Mutation updateItem"` | `"Query getItem"`
- `"Subscription onItemUpdated"`
- `"WS handleConnection"`
- `"domain.event.name"` (async queue/topic consumer trigger)

Do not invent marketing-style trigger names.

## requires

MUST include only canonical keys or exact node names present in `flow_context.reachable`.

Do NOT include: DTOs, models, enums, utilities, framework classes, or symbols absent from `flow_context.reachable`.

## steps

Describe business behavior, not code syntax. 1-8 steps.

Good: "Validate request payload", "Persist updated record", "Publish domain.event.name event"
Bad: "Calls service method", "Runs map() over items", "Returns Promise"

## Evidence rule

Only include behavior visible from:
- the trigger file
- files in `flow_context.files_to_read`
- Phase 1 facts

Do not infer hidden logic. Do not invent downstream calls or events.

## Empty output

If the trigger file has no meaningful business flow: return `[]`
