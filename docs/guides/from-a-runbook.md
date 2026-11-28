# Starting from a runbook

You don't have to write an action's first steps. Most teams already have a runbook, in Markdown or
exported to it from a wiki. `zoidberg new` with `--from` makes the action from it, with one
manual step for each step of the runbook, each showing the runbook's text. On the first day the
team has a tool that walks someone through the runbook, records who confirmed each step,
continues after an interruption and keeps an audit log. Then you replace the manual steps with
automated ones, one at a time. [Getting started](../getting-started.md) makes the tool this adds to.

A runbook, `restore-orders.md`:

````markdown
# Restore the orders database

Use this when the primary is lost.

1. **Page the on-call DBA** in [#db-oncall](https://chat.example.com/db).
2. Stop the writers:

   ```sh
   systemctl stop orders-api
   ```

   Wait for the queue to drain.
3. Restore the latest snapshot with `pg_restore`.
   - check the `--jobs` flag
4. Confirm the row count looks right.
````

```console
$ zoidberg new db orders restore --from restore-orders.md
created db_orders_restore_action.go with 4 manual steps from restore-orders.md and updated registry.go
next: check the instructions for anything that must not be committed, then update the docs: go run . docs > DOCS.md
$ go run . db orders restore
asking      page-the-on-call
    Use this when the primary is lost.

    **Page the on-call DBA** in [#db-oncall](https://chat.example.com/db).
Type yes when this is done; anything else stops the run: yes
confirmed   page-the-on-call
asking      stop-the-writers
    Stop the writers:

    ```sh
    systemctl stop orders-api
    ```

    Wait for the queue to drain.
Type yes when this is done; anything else stops the run: yes
confirmed   stop-the-writers
asking      restore-the-latest-snapshot
    Restore the latest snapshot with `pg_restore`.
    - check the `--jobs` flag
Type yes when this is done; anything else stops the run: no
refused     restore-the-latest-snapshot
Error: step "restore-the-latest-snapshot": ask: not confirmed
$ go run . db orders restore --resume
resumed     page-the-on-call
resumed     stop-the-writers
asking      restore-the-latest-snapshot
    Restore the latest snapshot with `pg_restore`.
    - check the `--jobs` flag
Type yes when this is done; anything else stops the run: yes
confirmed   restore-the-latest-snapshot
asking      confirm-the-row-count
    Confirm the row count looks right.
Type yes when this is done; anything else stops the run: yes
confirmed   confirm-the-row-count
```

The generated file is plain, gofmt'd Go. Each step is an `engine.Manual` with a comment saying
which line of the runbook it came from, so you can turn it into a real step in place. Nothing
in the runbook is run or evaluated; its text is only copied into the instructions.

The steps come from these rules:

- **A numbered list.** Every numbered item (`1.` or `1)`) that isn't indented under another
  item is a step, in order, even when the list is split by headings. Its instruction is the
  item's text up to the next numbered item or heading: nested lists, paragraphs and code
  blocks are part of it, as written. This is the rule that fits how runbooks are written: each step is one thing to do.
- **Headings, when there is no numbered list.** The steps are the top-level headings: the
  shallowest level the runbook uses, except that level 1 is for titles and sections such as an
  appendix when there are level 2 headings (the steps are then the level 2 ones), and the next
  level down when a single title stands above all
  the others. A step is the heading's text and what is under it, down to the next heading of
  that level.
- Lines inside fenced code blocks are never read as items or headings.
- **Nothing is left out.** Text that no step holds goes into a step: an introduction, or a
  heading with the warning under it, in front of the next step's instruction, and text after
  the last step, such as a `## Rollback` section, at the end of the last step's. The operator
  sees it when they reach that step. Only the first heading isn't repeated, since it is the
  action's description.

Step names are short and unique, and follow the text, not the number: the first four words
of the step in lower case with hyphens (`stop-the-writers`), then `-2`, `-3` for a name that
repeats. Words are letters and digits of any alphabet, so `Déployer la base` is
`déployer-la-base`. A step with no words, such as one that is only a code block, is called
`step-3` for its position. Adding a step above doesn't
rename the others, except the steps named by position, which renumber; changing a step's
words does rename it. Give those steps words of your own in the action's file. The
action's `--help` text is the runbook's first heading.

Some shapes don't split the way you'd expect. A front matter block (`---`) goes into the first
step. Setext headings (`Title` over `====`), tables, HTML and an item written `1.` then a tab
aren't read as steps, so a runbook made only of them is refused: turn its steps into a numbered
list or `##` headings first. A runbook whose steps are level 1 headings, with a level 2 heading
under one of them, is split at the level 2 headings: use one heading level for the steps.

A runbook with nothing to split into steps, an empty one, one that isn't UTF-8 text or has a
NUL byte, one over 1 MiB or with more than 500 steps, is refused with a message, and nothing
is written. The instructions are the runbook's own words and end up in the Go source, in
`DOCS.md` and in the `ask` events a run emits, so read them before you commit: a runbook may hold a
password or a token.
