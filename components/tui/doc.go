// Package tui is lipstick's terminal face: the components the interactive
// `lipstick run` shell is assembled from.
//
// The layer is deliberately thin. Everything that already exists in the Charm
// stack is composed, not reimplemented (ADR-0003): scrolling is bubbles
// viewport, the input line is bubbles textarea, the busy indicator is bubbles
// spinner, key bindings are bubbles/key, styling is lipgloss and markdown is
// glamour. What this package adds is lipstick-specific glue:
//
//   - protocol.Event -> display items, with the same semantics the event log
//     and the gateway use (text deltas coalesce, tool calls upsert by
//     tool_call_id, approvals close on approval_resolved);
//   - renderers that speak lipstick's vocabulary: tool calls, approvals,
//     usage, session state;
//   - an app shell that composes the components and forwards user intent to a
//     Controller.
//
// Components hold no I/O and no agent logic. Feed them protocol events and they
// render; the app forwards submit/interrupt/approve to a Controller implemented
// by the host. That keeps the whole layer testable without a terminal, a
// harness, or a goroutine.
package tui
