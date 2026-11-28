# Automation

Every tool runs the same from CI, cron or a chat bot as from a terminal. The exit code says how a
run ended, `--non-interactive` (the default when stdin isn't a terminal) means it never waits for
an answer, and `--output json` gives a program one event per line. This page says where each part
of automating a tool is explained.

| To | Read |
|---|---|
| Run a tool from CI, cron or a bot, and read its exit code and JSON events | [Running from CI, cron and bots](ci-cron-and-bots.md), [Exit codes](../reference/exit-codes.md) and [JSON events](../reference/json-events.md) |
| See whether a system has drifted from what the process leaves, for one action or all | [Checking for drift](ci-cron-and-bots.md#checking-for-drift) |
| Paste a run into a ticket or a postmortem | [A change record](run-history.md#a-change-record) |
| Allow changes only at agreed times | [Maintenance windows](safe-production-changes.md#maintenance-windows) |
| Need a plan that someone else approved | [Approved plans](safe-production-changes.md#approved-plans) |
| Say who may run, approve and override | [Who may change what](teams.md#who-may-change-what) |
| Undo a run, or a failed one automatically | [Undoing a run](rollback.md#undoing-a-run) |
