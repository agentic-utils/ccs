# Codex event notices

In a live Codex thread with CCS MCP installed, call `subscribe_events` with
`{"target":"https://github.com/example/sample/pull/42"}` or
`{"target":"CABC12345:1700000000.000001"}` (Slack channel ID and root
thread timestamp). Use `list_events` with `{}` to see your subscriptions
and queue failures. Call `unsubscribe_events` with the same target when
finished. A busy response means retry after the current delivery.
Cancellation cannot recall queued notices.

Run an updated `ccs watch` for PR notices. Each full pass (default every
three minutes) groups targets by URL, reuses discovered results and tracks
other PRs separately from claims and nudges. The first read establishes a
baseline for check, conflict, review and closure transitions. New general
comments are identified by their issue comment ID, including on the first
poll from the subscription second. Edits and deletions have no notices.
The watcher persists the newest creation second and IDs at that second.
It retries failed page sets from the previous cursor.

For Slack, run slack-inbox with an existing events.jsonl (set
`SLACK_INBOX_LOG` for a custom log). CCS atomically replaces its own
`subscriptions/ccs-codex-<thread id>.json` in the listener state directory.
The listener combines those files and refreshes on traffic after two seconds.
Only exact C-channel threads qualify. Own and external replies, reactions,
whole channels and D/G conversations are excluded from delivery. Registration
cannot confirm listener health, permissions or watch coverage. Both sources
age out after 72 hours without renewal. The live MCP renews every minute.
Existing saved targets enrol on restart.

Each verified Codex thread keeps up to 16 targets beside settings in a
private file. New subscriptions start at EOF. The same thread resumes its
cursors on MCP startup (call list_events if identity was unavailable at
startup). Unsubscribe explicitly, including after merge. The reader checks
the current files every three seconds, attempting one bounded queue call per
tick in rotation. Failed deliveries retry. Replacement or truncation resets
reading to the current file's beginning. Only the last 128 delivered hashes
per target suppress repeats. Rotation can lose unread lines or replay old
ones, as can a crash between queue and cursor commit. Malformed or oversized
lines (128 KiB) are skipped. Notices quote untrusted identifiers and event
types only. Verify the original before acting.
